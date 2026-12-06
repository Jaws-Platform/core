package site

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	jsonrecord "github.com/Jaws-Platform/core/internal/record"
	"io"
	"slices"

	"github.com/Jaws-Platform/core/internal/artifact"
)

// S3Destination identifies the origin and cache authorized by the operator binding.
type S3Destination struct {
	Bucket          string `json:"bucket"`
	Prefix          string `json:"prefix"`
	Region          string `json:"region"`
	Owner           string `json:"expected_bucket_owner"`
	DistributionID  string `json:"distribution_id"`
	PrivateEdgeETag string `json:"private_edge_etag,omitempty"`
}

type ObjectVersion struct {
	Digest    string `json:"sha256"`
	ETag      string `json:"etag"`
	VersionID string `json:"version_id"`
}

// Other contains names only. Only publisher-owned objects are read.
type S3Snapshot struct {
	Owned map[string]ObjectVersion `json:"owned"`
	Other []string                 `json:"other"`
}

type S3Observer interface {
	Snapshot(ctx context.Context, owned []string) (S3Snapshot, error)
}

// A writer conditionally changes the prior object, checks the staged bytes, and
// preserves version history. A nil prior object requires create-if-absent.
type S3Writer interface {
	S3Observer
	Put(ctx context.Context, key string, prior *ObjectVersion, digest string, source io.Reader) (ObjectVersion, error)
	Remove(ctx context.Context, key string, prior ObjectVersion) error
}

type s3Plan struct {
	Format      string             `json:"format"`
	ID          string             `json:"id"`
	Request     Request            `json:"request"`
	Destination S3Destination      `json:"destination"`
	Before      S3Snapshot         `json:"before"`
	Build       artifact.Inventory `json:"build"`
	Ownership   *ownershipReview   `json:"ownership,omitempty"`
}

const s3PlanFormat = "jaws-site-s3/v1"

func (s S3Snapshot) digests() artifact.Inventory {
	digests := make(artifact.Inventory, len(s.Owned))
	for key, version := range s.Owned {
		digests[key] = version.Digest
	}
	return digests
}

// check validates provider results and persisted plans with the same ownership rules.
func (s S3Snapshot) check(owned []string) error {
	if s.Owned == nil {
		return fmt.Errorf("missing S3 owned object inventory")
	}
	allowed := make(map[string]bool, len(owned))
	for _, key := range owned {
		allowed[key] = true
	}
	if err := s.digests().Validate(); err != nil {
		return err
	}
	for key, obj := range s.Owned {
		if !allowed[key] || obj.ETag == "" || obj.VersionID == "" || obj.VersionID == "null" {
			return fmt.Errorf("unexpected ownership or incomplete version evidence for %q", key)
		}
	}
	slices.Sort(s.Other)
	for i, key := range s.Other {
		if err := artifact.ValidateKey(key); err != nil {
			return err
		}
		if allowed[key] || i > 0 && key == s.Other[i-1] {
			return fmt.Errorf("unexpected retained key %q", key)
		}
	}
	return nil
}

// PlanS3 records a reviewed write plan only for an authorized, conflict-free build.
func PlanS3(ctx context.Context, req Request, build Build, dest S3Destination, remote S3Observer, tracked *Ownership, path string) (Preview, error) {
	review, err := tracked.review(ctx, req)
	if err != nil {
		return Preview{}, err
	}
	hashes, scope, err := previewBuild(req, build, review)
	if err != nil {
		return Preview{}, err
	}
	before, err := remote.Snapshot(ctx, scope.keys)
	if err != nil {
		return Preview{}, err
	}
	if err := before.check(scope.keys); err != nil {
		return Preview{}, err
	}
	result := previewChanges(hashes, before.digests(), scope)
	appendRetained(&result, hashes, before.Other)
	if result.Blocked {
		return result, nil
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return Preview{}, err
	}
	record := s3Plan{Format: s3PlanFormat, ID: hex.EncodeToString(id[:]), Request: req, Destination: dest, Before: before, Build: hashes, Ownership: review}
	return result, jsonrecord.WriteNew(path, record)
}
