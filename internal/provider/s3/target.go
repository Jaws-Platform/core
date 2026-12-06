package s3

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"github.com/Jaws-Platform/core/internal/artifact"
	"github.com/Jaws-Platform/core/internal/workload/site"
)

type writerClient interface {
	reader
	GetBucketVersioning(context.Context, *awss3.GetBucketVersioningInput, ...func(*awss3.Options)) (*awss3.GetBucketVersioningOutput, error)
	GetBucketOwnershipControls(context.Context, *awss3.GetBucketOwnershipControlsInput, ...func(*awss3.Options)) (*awss3.GetBucketOwnershipControlsOutput, error)
	GetObjectLockConfiguration(context.Context, *awss3.GetObjectLockConfigurationInput, ...func(*awss3.Options)) (*awss3.GetObjectLockConfigurationOutput, error)
	GetPublicAccessBlock(context.Context, *awss3.GetPublicAccessBlockInput, ...func(*awss3.Options)) (*awss3.GetPublicAccessBlockOutput, error)
	HeadObject(context.Context, *awss3.HeadObjectInput, ...func(*awss3.Options)) (*awss3.HeadObjectOutput, error)
	GetObjectTagging(context.Context, *awss3.GetObjectTaggingInput, ...func(*awss3.Options)) (*awss3.GetObjectTaggingOutput, error)
	PutObject(context.Context, *awss3.PutObjectInput, ...func(*awss3.Options)) (*awss3.PutObjectOutput, error)
	DeleteObject(context.Context, *awss3.DeleteObjectInput, ...func(*awss3.Options)) (*awss3.DeleteObjectOutput, error)
}

// Target applies version-preserving conditional writes in an externally serialized
// publishing window. A fresh Snapshot verifies the bucket policy prerequisites.
type Target struct {
	client      writerClient
	binding     Binding
	owned       []string
	ready       bool
	mirrorPaths []string
}

func NewTarget(cfg aws.Config, b Binding) *Target {
	client := awss3.NewFromConfig(cfg, func(o *awss3.Options) { o.Region = b.Region })
	return &Target{client: client, binding: b}
}

func NewMirrorTarget(cfg aws.Config, b Binding, paths []string) *Target {
	target := NewTarget(cfg, b)
	target.mirrorPaths = slices.Clone(paths)
	return target
}

func (t *Target) Snapshot(ctx context.Context, owned []string) (site.S3Snapshot, error) {
	t.ready = false
	if err := t.checkBucket(ctx); err != nil {
		return site.S3Snapshot{}, err
	}
	snapshot, err := t.snapshot(ctx, owned)
	if err != nil {
		return site.S3Snapshot{}, err
	}
	for key, v := range snapshot.Owned {
		if !versioned(v.VersionID) {
			return site.S3Snapshot{}, fmt.Errorf("owned key %q lacks a version ID", key)
		}
	}
	t.owned = slices.Clone(owned)
	t.ready = true
	return snapshot, nil
}

func (t *Target) snapshot(ctx context.Context, keys []string) (site.S3Snapshot, error) {
	if len(t.mirrorPaths) == 0 {
		return snapshotObjects(ctx, t.client, t.binding, keys)
	}
	for _, key := range keys {
		if !slices.ContainsFunc(t.mirrorPaths, func(prefix string) bool { return strings.HasPrefix(key, prefix) }) {
			return site.S3Snapshot{}, fmt.Errorf("S3 key %q is outside mirror scope", key)
		}
	}
	result := site.S3Snapshot{Owned: map[string]site.ObjectVersion{}}
	for _, prefix := range t.mirrorPaths {
		page, err := snapshotPrefix(ctx, t.client, t.binding, keys, t.binding.Prefix+prefix, true)
		if err != nil {
			return site.S3Snapshot{}, err
		}
		maps.Copy(result.Owned, page.Owned)
		result.Other = append(result.Other, page.Other...)
	}
	return result, nil
}

func versioned(id string) bool { return id != "" && id != "null" }

func (t *Target) checkBucket(ctx context.Context) error {
	bucket, owner := &t.binding.Bucket, &t.binding.Owner
	versioning, err := t.client.GetBucketVersioning(ctx, &awss3.GetBucketVersioningInput{Bucket: bucket, ExpectedBucketOwner: owner})
	if err != nil {
		return fmt.Errorf("inspect bucket versioning: %w", err)
	}
	if versioning.Status != types.BucketVersioningStatusEnabled {
		return fmt.Errorf("S3 publication requires enabled bucket versioning")
	}
	ownership, err := t.client.GetBucketOwnershipControls(ctx, &awss3.GetBucketOwnershipControlsInput{Bucket: bucket, ExpectedBucketOwner: owner})
	if err != nil {
		return fmt.Errorf("inspect bucket ownership controls: %w", err)
	}
	if ownership.OwnershipControls == nil || len(ownership.OwnershipControls.Rules) != 1 || ownership.OwnershipControls.Rules[0].ObjectOwnership != types.ObjectOwnershipBucketOwnerEnforced {
		return fmt.Errorf("S3 publication requires BucketOwnerEnforced ownership")
	}
	// Object-level retention and hold headers can be hidden by permissions. Check
	// the bucket directly before publishing a new current version.
	_, err = t.client.GetObjectLockConfiguration(ctx, &awss3.GetObjectLockConfigurationInput{Bucket: bucket, ExpectedBucketOwner: owner})
	if err == nil {
		return fmt.Errorf("S3 publication does not support Object Lock buckets")
	}
	var api smithy.APIError
	if !errors.As(err, &api) || api.ErrorCode() != "ObjectLockConfigurationNotFoundError" {
		return fmt.Errorf("inspect bucket Object Lock configuration: %w", err)
	}
	if t.binding.PrivateEdgeETag != "" || len(t.mirrorPaths) > 0 {
		publicAccess, err := t.client.GetPublicAccessBlock(ctx, &awss3.GetPublicAccessBlockInput{Bucket: bucket, ExpectedBucketOwner: owner})
		if err != nil {
			return fmt.Errorf("inspect private bucket public access block: %w", err)
		}
		block := publicAccess.PublicAccessBlockConfiguration
		if block == nil || !aws.ToBool(block.BlockPublicAcls) || !aws.ToBool(block.IgnorePublicAcls) ||
			!aws.ToBool(block.BlockPublicPolicy) || !aws.ToBool(block.RestrictPublicBuckets) {
			return fmt.Errorf("private publication requires all four S3 public access blocks")
		}
	}
	return nil
}

func (t *Target) objectKey(key string) (string, error) {
	if !t.ready {
		return "", fmt.Errorf("S3 publication requires a successful snapshot")
	}
	if err := artifact.ValidateKey(key); err != nil {
		return "", err
	}
	if !slices.Contains(t.owned, key) {
		return "", fmt.Errorf("S3 key %q is outside publisher ownership", key)
	}
	return t.binding.Prefix + key, nil
}

func (t *Target) current(ctx context.Context, key string, prior site.ObjectVersion) (*awss3.HeadObjectOutput, error) {
	if !versioned(prior.VersionID) || prior.ETag == "" {
		return nil, fmt.Errorf("incomplete S3 revision for %q", key)
	}
	head, err := t.client.HeadObject(ctx, &awss3.HeadObjectInput{Bucket: &t.binding.Bucket, ExpectedBucketOwner: &t.binding.Owner, Key: &key, IfMatch: &prior.ETag})
	if err != nil {
		return nil, err
	}
	if aws.ToString(head.VersionId) != prior.VersionID || aws.ToString(head.ETag) != prior.ETag {
		return nil, fmt.Errorf("S3 version changed at %q; create a fresh preview", key)
	}
	return head, nil
}

func (t *Target) Remove(ctx context.Context, key string, prior site.ObjectVersion) error {
	full, err := t.objectKey(key)
	if err != nil {
		return err
	}
	if _, err = t.current(ctx, full, prior); err != nil {
		return fmt.Errorf("verify removal of %q: %w", key, err)
	}
	// Delete the current name conditionally. Supplying VersionId would permanently
	// delete that version instead of creating a recoverable delete marker.
	result, err := t.client.DeleteObject(ctx, &awss3.DeleteObjectInput{Bucket: &t.binding.Bucket, ExpectedBucketOwner: &t.binding.Owner, Key: &full, IfMatch: &prior.ETag})
	if err != nil {
		return fmt.Errorf("delete %q: %w", key, err)
	}
	if !aws.ToBool(result.DeleteMarker) || !versioned(aws.ToString(result.VersionId)) {
		return fmt.Errorf("missing delete-marker evidence for %q; inspect the current version before retrying", key)
	}
	return nil
}
