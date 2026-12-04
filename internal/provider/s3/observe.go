package s3

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/Jaws-Platform/core/internal/artifact"
	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/workload/site"
)

type reader interface {
	ListObjectsV2(context.Context, *awss3.ListObjectsV2Input, ...func(*awss3.Options)) (*awss3.ListObjectsV2Output, error)
	GetObject(context.Context, *awss3.GetObjectInput, ...func(*awss3.Options)) (*awss3.GetObjectOutput, error)
}

func Observe(ctx context.Context, path string, logical config.SiteBinding) (site.Observation, string, error) {
	b, err := ReadBinding(path, logical)
	if err != nil {
		return site.Observation{}, "", err
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(b.Region))
	if err != nil {
		return site.Observation{}, "", err
	}
	observed, err := observe(ctx, awss3.NewFromConfig(cfg), b, logical.Owned)
	return observed, "s3://" + b.Bucket + "/" + b.Prefix, err
}

func observe(ctx context.Context, client reader, b Binding, owned []string) (site.Observation, error) {
	snapshot, err := snapshotObjects(ctx, client, b, owned)
	if err != nil {
		return site.Observation{}, err
	}
	observed := site.Observation{Owned: artifact.Inventory{}, Other: snapshot.Other}
	for key, v := range snapshot.Owned {
		observed.Owned[key] = v.Digest
	}
	return observed, nil
}

func snapshotObjects(ctx context.Context, client reader, b Binding, owned []string) (site.S3Snapshot, error) {
	ownedKeys := map[string]bool{}
	for _, key := range owned {
		ownedKeys[key] = true
	}
	observed := site.S3Snapshot{Owned: map[string]site.ObjectVersion{}}
	input := &awss3.ListObjectsV2Input{Bucket: &b.Bucket, Prefix: &b.Prefix, ExpectedBucketOwner: &b.Owner}
	seenTokens := map[string]bool{}
	// General-purpose bucket listings are ordered by the bytes of the key. Reject
	// repeated or out-of-order entries, including at page boundaries.
	previous := ""
	for {
		page, err := client.ListObjectsV2(ctx, input)
		if err != nil {
			return site.S3Snapshot{}, fmt.Errorf("list S3 prefix: %w", err)
		}
		if page.IsTruncated == nil || len(page.CommonPrefixes) > 0 {
			return site.S3Snapshot{}, fmt.Errorf("incomplete listing of S3 prefix")
		}
		for _, obj := range page.Contents {
			full := aws.ToString(obj.Key)
			key, found := strings.CutPrefix(full, b.Prefix)
			if !found || full <= previous || artifact.ValidateKey(key) != nil {
				return site.S3Snapshot{}, fmt.Errorf("unexpected S3 key %q in prefix listing", full)
			}
			previous = full
			if !ownedKeys[key] {
				observed.Other = append(observed.Other, key)
				continue
			}
			version, err := readObjectVersion(ctx, client, b, obj)
			if err != nil {
				return site.S3Snapshot{}, fmt.Errorf("read owned key %q: %w", key, err)
			}
			observed.Owned[key] = version
		}
		token := aws.ToString(page.NextContinuationToken)
		if !*page.IsTruncated {
			if token != "" {
				return site.S3Snapshot{}, fmt.Errorf("unexpected continuation token on final S3 page")
			}
			return observed, nil
		}
		if token == "" || seenTokens[token] {
			return site.S3Snapshot{}, fmt.Errorf("missing or repeated S3 continuation token")
		}
		seenTokens[token] = true
		input.ContinuationToken = page.NextContinuationToken
	}
}

func readObjectVersion(ctx context.Context, client reader, b Binding, listed types.Object) (site.ObjectVersion, error) {
	if aws.ToString(listed.ETag) == "" {
		return site.ObjectVersion{}, fmt.Errorf("listed object is missing its ETag")
	}
	obj, err := client.GetObject(ctx, &awss3.GetObjectInput{Bucket: &b.Bucket, Key: listed.Key, ExpectedBucketOwner: &b.Owner, IfMatch: listed.ETag})
	if err != nil {
		return site.ObjectVersion{}, err
	}
	sum, readErr := artifact.Hash(obj.Body)
	if err := errors.Join(readErr, obj.Body.Close()); err != nil {
		return site.ObjectVersion{}, err
	}
	if obj.ETag != nil && aws.ToString(obj.ETag) != aws.ToString(listed.ETag) {
		return site.ObjectVersion{}, fmt.Errorf("S3 returned a different ETag from the listing")
	}
	return site.ObjectVersion{Digest: sum, ETag: aws.ToString(listed.ETag), VersionID: aws.ToString(obj.VersionId)}, nil
}
