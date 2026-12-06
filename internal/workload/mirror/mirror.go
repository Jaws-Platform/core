// Package mirror plans and applies version-preserving private mirror writes.
package mirror

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"reflect"
	"slices"

	"github.com/Jaws-Platform/core/internal/artifact"
	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/record"
	"github.com/Jaws-Platform/core/internal/workload/site"
)

const format = "jaws-mirror-s3/v1"

type Request struct {
	Binding     config.MirrorBinding `json:"binding"`
	Commit      string               `json:"commit"`
	Destination site.S3Destination   `json:"destination"`
}

type plan struct {
	Format  string                        `json:"format"`
	Request Request                       `json:"request"`
	Build   artifact.Inventory            `json:"build"`
	Before  map[string]site.ObjectVersion `json:"before"`
}

type Source interface {
	Inventory() (artifact.Inventory, error)
	Open(string) (io.ReadCloser, error)
}

type Writer interface {
	site.S3Observer
	Put(context.Context, string, *site.ObjectVersion, string, io.Reader) (site.ObjectVersion, error)
}

type Preview struct {
	Added, Updated, Unchanged, Retained int
}

func PreviewS3(ctx context.Context, req Request, source Source, target site.S3Observer, path string) (Preview, error) {
	build, err := source.Inventory()
	if err != nil {
		return Preview{}, err
	}
	if err := build.Validate(); err != nil {
		return Preview{}, err
	}
	before, err := target.Snapshot(ctx, slices.Sorted(maps.Keys(build)))
	if err != nil {
		return Preview{}, err
	}
	if err := validateVersions(before.Owned, build); err != nil {
		return Preview{}, err
	}
	result := Preview{Retained: len(before.Other)}
	for key, digest := range build {
		switch old := before.Owned[key].Digest; old {
		case "":
			result.Added++
		case digest:
			result.Unchanged++
		default:
			result.Updated++
		}
	}
	return result, record.WriteNew(path, plan{Format: format, Request: req, Build: build, Before: before.Owned})
}

func ApplyS3(ctx context.Context, req Request, source Source, target Writer, path, approvedDigest string, resume bool) (int, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	digest, err := artifact.Hash(bytes.NewReader(data))
	if err != nil || digest != approvedDigest {
		return 0, fmt.Errorf("saved mirror plan differs from the approved SHA-256")
	}
	var reviewed plan
	if err := record.Decode(data, &reviewed); err != nil {
		return 0, err
	}
	if reviewed.Format != format || !reflect.DeepEqual(reviewed.Request, req) {
		return 0, fmt.Errorf("mirror plan does not match the enrolled repository, source commit, paths, declaration or destination")
	}
	build, err := source.Inventory()
	if err != nil {
		return 0, err
	}
	if err := reviewed.Build.Validate(); err != nil {
		return 0, err
	}
	if !maps.Equal(build, reviewed.Build) {
		return 0, fmt.Errorf("mirror source inventory differs from the approved plan")
	}
	if err := validateVersions(reviewed.Before, build); err != nil {
		return 0, err
	}
	keys := slices.Sorted(maps.Keys(build))
	current, err := target.Snapshot(ctx, keys)
	if err != nil {
		return 0, err
	}
	if err := validateVersions(current.Owned, build); err != nil {
		return 0, err
	}
	for _, key := range keys {
		actual, prior := current.Owned[key], reviewed.Before[key]
		if actual == prior || (resume && prior.Digest != build[key] && actual.Digest == build[key]) {
			continue
		}
		return 0, fmt.Errorf("mirror destination changed at %q; create a fresh preview", key)
	}
	changed := 0
	expected := maps.Clone(current.Owned)
	for _, key := range keys {
		var previous *site.ObjectVersion
		if prior, exists := current.Owned[key]; exists {
			if prior.Digest == build[key] {
				continue
			}
			previous = &prior
		}
		blob, err := source.Open(key)
		if err != nil {
			return changed, err
		}
		version, writeErr := target.Put(ctx, key, previous, build[key], blob)
		if err := errors.Join(writeErr, blob.Close()); err != nil {
			return changed, err
		}
		expected[key] = version
		changed++
	}
	final, err := target.Snapshot(ctx, keys)
	if err != nil {
		return changed, err
	}
	if err := validateVersions(final.Owned, build); err != nil {
		return changed, err
	}
	if !maps.Equal(expected, final.Owned) {
		return changed, fmt.Errorf("published mirror versions differ from the verified release")
	}
	for key, digest := range build {
		if final.Owned[key].Digest != digest {
			return changed, fmt.Errorf("published mirror bytes differ at %q", key)
		}
	}
	return changed, nil
}

func validateVersions(versions map[string]site.ObjectVersion, build artifact.Inventory) error {
	if versions == nil {
		return fmt.Errorf("missing reviewed mirror versions")
	}
	digests := make(artifact.Inventory, len(versions))
	for key, version := range versions {
		if build[key] == "" || version.ETag == "" || version.VersionID == "" || version.VersionID == "null" {
			return fmt.Errorf("unexpected key or incomplete mirror version evidence at %q", key)
		}
		digests[key] = version.Digest
	}
	return digests.Validate()
}
