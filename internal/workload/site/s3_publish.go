package site

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"path"
	"reflect"
	"slices"
	"strings"

	jsonrecord "github.com/Jaws-Platform/core/internal/record"
)

// RefreshID is set after origin verification for a plan that changed content.
// It is stable across recovery attempts, including after a lost cache response.
type S3Result struct {
	Changed   int
	RefreshID string
	ownership *ownershipUpdate
}

// RecordOwnership completes the publication after the cache request succeeds.
func (r S3Result) RecordOwnership(ctx context.Context) error { return r.ownership.finish(ctx) }

func (p s3Plan) check(req Request, dest S3Destination) error {
	if p.Format != s3PlanFormat || !reflect.DeepEqual(p.Request, req) || p.Destination != dest {
		return fmt.Errorf("plan does not match this S3 destination, deployment or current site binding")
	}
	id, err := hex.DecodeString(p.ID)
	if err != nil || len(id) != 16 {
		return fmt.Errorf("invalid S3 plan ID")
	}
	return p.Build.Validate()
}

// A recovered changed key may already have its reviewed content. This relies on
// the operator's exclusive writer window. Unchanged keys always need the exact
// previewed version, even if their replacement has the same digest.
func (p s3Plan) checkCurrent(current S3Snapshot, keys []string, resume bool) error {
	if err := current.check(keys); err != nil {
		return err
	}
	if !slices.Equal(current.Other, p.Before.Other) {
		return fmt.Errorf("retained S3 key set changed; create a fresh preview")
	}
	for _, key := range keys {
		actual, prior := current.Owned[key], p.Before.Owned[key]
		if actual == prior {
			continue
		}
		if resume && p.Build[key] != prior.Digest && actual.Digest == p.Build[key] {
			continue
		}
		return fmt.Errorf("S3 target changed at %q; create a fresh preview", key)
	}
	return nil
}

// Upload assets before HTML and finish all uploads before any removal, matching
// the site publisher's serving order during multi-object updates.
func publishOrder(c Change) int {
	if c.Action == "remove" {
		return 2
	}
	lower := strings.ToLower(c.Key)
	if path.Ext(lower) == "" || strings.HasSuffix(lower, ".html") || strings.HasSuffix(lower, ".htm") {
		return 1
	}
	return 0
}

func PublishS3(ctx context.Context, req Request, build Build, dest S3Destination, remote S3Writer, tracked *Ownership, path string, resume bool) (S3Result, error) {
	var p s3Plan
	if err := jsonrecord.Read(path, &p); err != nil {
		return S3Result{}, err
	}
	if err := p.check(req, dest); err != nil {
		return S3Result{}, err
	}
	actualBuild, scope, err := previewBuild(req, build, p.Ownership)
	if err != nil {
		return S3Result{}, err
	}
	if err := verify(actualBuild, p.Build, nil, "artifact"); err != nil {
		return S3Result{}, err
	}
	if err := p.Before.check(scope.keys); err != nil {
		return S3Result{}, err
	}
	changes := compare(p.Build, p.Before.digests(), scope)
	for _, c := range changes {
		if c.Action == "conflict" {
			return S3Result{}, fmt.Errorf("publisher ownership conflict at %q", c.Key)
		}
	}
	update, err := tracked.prepare(ctx, req, p.Ownership, p, p.Build, resume)
	if err != nil {
		return S3Result{}, err
	}
	current, err := remote.Snapshot(ctx, scope.keys)
	if err != nil {
		return S3Result{}, err
	}
	if err := p.checkCurrent(current, scope.keys, resume); err != nil {
		return S3Result{}, err
	}
	if update.completed() {
		return S3Result{}, verify(current.digests(), p.Build, nil, "published S3 destination")
	}
	if err := update.claim(ctx); err != nil {
		return S3Result{}, err
	}
	slices.SortStableFunc(changes, func(a, b Change) int { return publishOrder(a) - publishOrder(b) })
	expected := maps.Clone(current.Owned)
	var result S3Result
	needsRefresh := false
	for _, c := range changes {
		if c.Action == "unchanged" {
			continue
		}
		needsRefresh = true
		key := c.Key
		prior, exists := current.Owned[key]
		digest := p.Build[key]
		// A prior attempt may have completed this key before it lost the response.
		if digest == prior.Digest {
			continue
		}
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if c.Action == "remove" {
			if err := remote.Remove(ctx, key, prior); err != nil {
				return result, fmt.Errorf("remove %q: %w", key, err)
			}
			delete(expected, key)
		} else {
			var previous *ObjectVersion
			if exists {
				previous = &prior
			}
			source, err := build.Open(key)
			if err != nil {
				return result, err
			}
			version, putErr := remote.Put(ctx, key, previous, digest, source)
			if err := errors.Join(putErr, source.Close()); err != nil {
				return result, fmt.Errorf("upload %q: %w", key, err)
			}
			if version.Digest != digest || version.VersionID == "" || version.VersionID == "null" || version.ETag == "" {
				return result, fmt.Errorf("missing or unexpected version receipt for %q; inspect the target before resuming", key)
			}
			expected[key] = version
		}
		result.Changed++
	}
	final, err := remote.Snapshot(ctx, scope.keys)
	if err != nil {
		return result, err
	}
	if err := final.check(scope.keys); err != nil {
		return result, err
	}
	if !slices.Equal(final.Other, p.Before.Other) {
		return result, fmt.Errorf("retained S3 key set changed during publication")
	}
	if !maps.Equal(expected, final.Owned) {
		return result, fmt.Errorf("published S3 object versions differ from the verified release")
	}
	if needsRefresh {
		result.RefreshID = "jaws-" + p.ID
	}
	result.ownership = update
	return result, nil
}
