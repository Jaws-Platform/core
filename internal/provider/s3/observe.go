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
	b, err := readBinding(path, logical)
	if err != nil {
		return site.Observation{}, "", err
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(b.region))
	if err != nil {
		return site.Observation{}, "", err
	}
	observed, err := observe(ctx, awss3.NewFromConfig(cfg), b, logical.Owned)
	return observed, "s3://" + b.bucket + "/" + b.prefix, err
}

func observe(ctx context.Context, client reader, b binding, owned []string) (site.Observation, error) {
	ownedKeys := map[string]bool{}
	for _, key := range owned {
		ownedKeys[key] = true
	}
	observed := site.Observation{Owned: artifact.Inventory{}}
	input := &awss3.ListObjectsV2Input{Bucket: &b.bucket, Prefix: &b.prefix, ExpectedBucketOwner: &b.owner}
	seenTokens := map[string]bool{}
	// General-purpose bucket listings are ordered by the bytes of the key. Reject
	// repeated or out-of-order entries, including at page boundaries.
	previous := ""
	for {
		page, err := client.ListObjectsV2(ctx, input)
		if err != nil {
			return site.Observation{}, fmt.Errorf("list S3 prefix: %w", err)
		}
		if page.IsTruncated == nil || len(page.CommonPrefixes) > 0 {
			return site.Observation{}, fmt.Errorf("incomplete listing of S3 prefix")
		}
		for _, obj := range page.Contents {
			full := aws.ToString(obj.Key)
			key, found := strings.CutPrefix(full, b.prefix)
			if !found || full <= previous || artifact.ValidateKey(key) != nil {
				return site.Observation{}, fmt.Errorf("unexpected S3 key %q in prefix listing", full)
			}
			previous = full
			if !ownedKeys[key] {
				observed.Other = append(observed.Other, key)
				continue
			}
			sum, err := hashObject(ctx, client, b, obj)
			if err != nil {
				return site.Observation{}, fmt.Errorf("read owned key %q: %w", key, err)
			}
			observed.Owned[key] = sum
		}
		token := aws.ToString(page.NextContinuationToken)
		if !*page.IsTruncated {
			if token != "" {
				return site.Observation{}, fmt.Errorf("unexpected continuation token on final S3 page")
			}
			return observed, nil
		}
		if token == "" || seenTokens[token] {
			return site.Observation{}, fmt.Errorf("missing or repeated S3 continuation token")
		}
		seenTokens[token] = true
		input.ContinuationToken = page.NextContinuationToken
	}
}

func hashObject(ctx context.Context, client reader, b binding, listed types.Object) (string, error) {
	if aws.ToString(listed.ETag) == "" {
		return "", fmt.Errorf("listed object is missing its ETag")
	}
	obj, err := client.GetObject(ctx, &awss3.GetObjectInput{Bucket: &b.bucket, Key: listed.Key, ExpectedBucketOwner: &b.owner, IfMatch: listed.ETag})
	if err != nil {
		return "", err
	}
	sum, readErr := artifact.Hash(obj.Body)
	return sum, errors.Join(readErr, obj.Body.Close())
}
