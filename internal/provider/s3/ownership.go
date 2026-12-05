package s3

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Jaws-Platform/core/internal/workload/site"
	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

type ownershipClient interface {
	reader
	GetBucketVersioning(context.Context, *awss3.GetBucketVersioningInput, ...func(*awss3.Options)) (*awss3.GetBucketVersioningOutput, error)
	PutObject(context.Context, *awss3.PutObjectInput, ...func(*awss3.Options)) (*awss3.PutObjectOutput, error)
}

type ownershipStore struct {
	client  ownershipClient
	binding OwnershipBinding
}

func OpenOwnershipStore(ctx context.Context, cfg aws.Config, b OwnershipBinding) (site.OwnershipStore, error) {
	client := awss3.NewFromConfig(cfg, func(o *awss3.Options) { o.Region = b.Region })
	return openOwnershipStore(ctx, client, b)
}

func openOwnershipStore(ctx context.Context, client ownershipClient, b OwnershipBinding) (site.OwnershipStore, error) {
	versioning, err := client.GetBucketVersioning(ctx, &awss3.GetBucketVersioningInput{Bucket: &b.Bucket, ExpectedBucketOwner: &b.Owner})
	if err != nil {
		return nil, fmt.Errorf("inspect ownership bucket versioning: %w", err)
	}
	if versioning.Status != types.BucketVersioningStatusEnabled {
		return nil, fmt.Errorf("the ownership state bucket must have versioning enabled")
	}
	return &ownershipStore{client: client, binding: b}, nil
}

func (s *ownershipStore) Location() string {
	b := s.binding
	return fmt.Sprintf("s3://%s/%q (%s, %s)", b.Bucket, b.Key, b.Region, b.Owner)
}

func (s *ownershipStore) Read(ctx context.Context) ([]byte, string, error) {
	b := s.binding
	result, err := s.client.GetObject(ctx, &awss3.GetObjectInput{
		Bucket: &b.Bucket, Key: &b.Key, ExpectedBucketOwner: &b.Owner,
	})
	if err != nil {
		var api smithy.APIError
		if errors.As(err, &api) {
			switch api.ErrorCode() {
			case "NoSuchKey":
				return nil, "", nil
			case "AccessDenied":
				// With prefix-scoped ListBucket, S3 may return 403 for a missing key.
				// Prove absence with a list of this exact key prefix before initializing.
				list, listErr := s.client.ListObjectsV2(ctx, &awss3.ListObjectsV2Input{
					Bucket: &b.Bucket, Prefix: &b.Key, MaxKeys: aws.Int32(1), ExpectedBucketOwner: &b.Owner,
				})
				if listErr == nil && firstKeyProvesAbsence(b.Key, list) {
					return nil, "", nil
				}
			}
		}
		return nil, "", err
	}
	data, err := io.ReadAll(result.Body)
	if err := errors.Join(err, result.Body.Close()); err != nil {
		return nil, "", err
	}
	revision, err := ownershipRevision(result.ETag, result.VersionId)
	return data, revision, err
}

func (s *ownershipStore) Write(ctx context.Context, data []byte, previous string) (string, error) {
	b := s.binding
	req := &awss3.PutObjectInput{
		Bucket: &b.Bucket, Key: &b.Key, ExpectedBucketOwner: &b.Owner,
		Body: bytes.NewReader(data), ContentType: aws.String("application/json"),
	}
	if previous == "" {
		req.IfNoneMatch = aws.String("*")
	} else {
		etag, _, ok := strings.Cut(previous, "\n")
		if !ok || etag == "" {
			return "", fmt.Errorf("invalid previous S3 ownership revision")
		}
		req.IfMatch = &etag
	}
	result, err := s.client.PutObject(ctx, req)
	if err != nil {
		return "", err
	}
	return ownershipRevision(result.ETag, result.VersionId)
}

func ownershipRevision(etag, versionID *string) (string, error) {
	if aws.ToString(etag) == "" || !versioned(aws.ToString(versionID)) {
		return "", fmt.Errorf("ownership record requires an S3 version and ETag")
	}
	// A version can change while the bytes and ETag stay the same, for example
	// when an operator restores a prior record. Pin both in the reviewed plan.
	return *etag + "\n" + *versionID, nil
}

func firstKeyProvesAbsence(key string, list *awss3.ListObjectsV2Output) bool {
	if list.IsTruncated == nil || len(list.CommonPrefixes) != 0 {
		return false
	}
	switch len(list.Contents) {
	case 0:
		return !*list.IsTruncated && aws.ToString(list.NextContinuationToken) == ""
	case 1:
		// The exact key sorts before every longer key with the same prefix.
		first := aws.ToString(list.Contents[0].Key)
		return first != key && strings.HasPrefix(first, key)
	}
	return false
}
