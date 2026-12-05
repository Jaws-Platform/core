package site

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Jaws-Platform/core/internal/artifact"
	"github.com/Jaws-Platform/core/internal/config"
)

type memoryBuild map[string]string

func digest(value string) string { sum, _ := artifact.Hash(strings.NewReader(value)); return sum }
func (b memoryBuild) Snapshot() (artifact.Inventory, error) {
	i := artifact.Inventory{}
	for key, value := range b {
		i[key] = digest(value)
	}
	return i, nil
}
func (b memoryBuild) Open(key string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(b[key])), nil
}

type memoryS3 struct {
	snapshot   S3Snapshot
	count      int
	requests   []string
	failOn     string
	afterWrite func()
}

func version(content, id string) ObjectVersion {
	return ObjectVersion{Digest: digest(content), ETag: `"` + id + `"`, VersionID: id}
}
func (m *memoryS3) Snapshot(_ context.Context, keys []string) (S3Snapshot, error) {
	result := S3Snapshot{Owned: map[string]ObjectVersion{}, Other: slices.Clone(m.snapshot.Other)}
	for key, version := range m.snapshot.Owned {
		if slices.Contains(keys, key) {
			result.Owned[key] = version
		} else {
			result.Other = append(result.Other, key)
		}
	}
	return result, nil
}
func (m *memoryS3) Put(ctx context.Context, key string, prior *ObjectVersion, dgst string, source io.Reader) (ObjectVersion, error) {
	old, exists := m.snapshot.Owned[key]
	if (exists && (prior == nil || *prior != old)) || (!exists && prior != nil) {
		return ObjectVersion{}, errors.New("precondition failed")
	}
	buf, err := io.ReadAll(source)
	if err != nil {
		return ObjectVersion{}, err
	}
	m.count++
	v := version(string(buf), fmt.Sprint(m.count))
	if v.Digest != dgst {
		return ObjectVersion{}, errors.New("source changed")
	}
	m.requests = append(m.requests, "put "+key)
	m.snapshot.Owned[key] = v
	if key == m.failOn {
		return ObjectVersion{}, errors.New("lost response")
	}
	if m.afterWrite != nil {
		m.afterWrite()
	}
	return v, nil
}
func (m *memoryS3) Remove(ctx context.Context, key string, prior ObjectVersion) error {
	old, exists := m.snapshot.Owned[key]
	if !exists || old != prior {
		return errors.New("precondition failed")
	}
	m.requests = append(m.requests, "remove "+key)
	delete(m.snapshot.Owned, key)
	if key == m.failOn {
		return errors.New("lost response")
	}
	return nil
}

type fixture struct {
	req     Request
	dest    S3Destination
	build   memoryBuild
	remote  *memoryS3
	tracked *Ownership
	path    string
}

func newFixture(t *testing.T) fixture {
	return fixture{
		req:    Request{Repository: "https://github.com/example-org/product-docs", Deployment: "publish", Binding: config.SiteBinding{Site: "docs", Owned: []string{"index.html", "z.css", "old", "stable"}}},
		dest:   S3Destination{Bucket: "test", Prefix: "site/", Region: "us-east-1", Owner: "123456789012", DistributionID: "D1"},
		build:  memoryBuild{"index.html": "new page", "z.css": "new bytes", "stable": "stable"},
		remote: &memoryS3{snapshot: S3Snapshot{Owned: map[string]ObjectVersion{"index.html": version("prior page", "old1"), "old": version("old", "old2"), "stable": version("stable", "old3")}, Other: []string{"notes"}}},
		path:   filepath.Join(t.TempDir(), "plan.json"),
	}
}
func (f fixture) plan(t *testing.T) Preview {
	t.Helper()
	result, err := PlanS3(t.Context(), f.req, f.build, f.dest, f.remote, f.tracked, f.path)
	if err != nil {
		t.Fatal(err)
	}
	return result
}
func (f fixture) apply(t *testing.T, resume bool) (S3Result, error) {
	t.Helper()
	return PublishS3(t.Context(), f.req, f.build, f.dest, f.remote, f.tracked, f.path, resume)
}
func TestS3PlanApplyAndRepeat(t *testing.T) {
	f := newFixture(t)
	plan := f.plan(t)
	if plan.Blocked || !plan.Removals || !slices.Contains(plan.Changes, Change{"retain", "notes"}) {
		t.Fatalf("unexpected preview: %+v", plan)
	}
	result, err := f.apply(t, false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Changed != 3 || result.RefreshID == "" {
		t.Fatalf("unexpected receipt: %+v", result)
	}
	if !slices.Equal(f.remote.requests, []string{"put z.css", "put index.html", "remove old"}) {
		t.Fatalf("unsafe write order: %v", f.remote.requests)
	}
	again, err := f.apply(t, true)
	if err != nil || again.Changed != 0 || again.RefreshID != result.RefreshID {
		t.Fatalf("refresh retry: %+v, %v", again, err)
	}
	f.path = filepath.Join(t.TempDir(), "next.json")
	f.plan(t)
	noop, err := f.apply(t, false)
	if err != nil || noop.Changed != 0 || noop.RefreshID != "" {
		t.Fatalf("expected no-op without cache refresh, got %+v %v", noop, err)
	}
}
func TestS3PlanConflict(t *testing.T) {
	f := newFixture(t)
	f.build["notes"] = "project build"
	plan := f.plan(t)
	if !plan.Blocked || !slices.Contains(plan.Changes, Change{"conflict", "notes"}) {
		t.Fatalf("expected blocked preview: %+v", plan)
	}
	if _, err := os.Stat(f.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("blocked preview wrote a plan")
	}
}
func TestS3PlanRejectsDrift(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(*fixture)
	}{
		{"artifact", func(f *fixture) { f.build["z.css"] = "different" }},
		{"same bytes new version", func(f *fixture) { f.remote.snapshot.Owned["stable"] = version("stable", "v2") }},
		{"unrelated same-content rewrite", func(f *fixture) { f.remote.snapshot.Owned["index.html"] = version("prior page", "v3") }},
		{"retained key set", func(f *fixture) { f.remote.snapshot.Other = []string{"other"} }},
		{"site policy", func(f *fixture) { f.req.Binding.Owned = []string{"index.html"} }},
		{"physical destination", func(f *fixture) { f.dest.Prefix = "another/" }},
		{"cache", func(f *fixture) { f.dest.DistributionID = "D2" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.plan(t)
			tc.alter(&f)
			for _, resume := range []bool{false, true} {
				result, err := f.apply(t, resume)
				if err == nil || result.RefreshID != "" || len(f.remote.requests) != 0 {
					t.Fatalf("mutated stale target: %+v %v", result, err)
				}
			}
		})
	}
}
func TestS3ResumeAfterLostResponse(t *testing.T) {
	for _, key := range []string{"z.css", "index.html", "old"} {
		t.Run(key, func(t *testing.T) {
			f := newFixture(t)
			f.plan(t)
			f.remote.failOn = key
			partial, err := f.apply(t, false)
			if err == nil || partial.RefreshID != "" {
				t.Fatalf("expected interrupted publish: %+v %v", partial, err)
			}
			f.remote.failOn = ""
			if _, err := f.apply(t, false); err == nil {
				t.Fatal("accepted a partial release without --resume")
			}
			recovered, err := f.apply(t, true)
			if err != nil || recovered.RefreshID == "" {
				t.Fatalf("recovery: %+v %v", recovered, err)
			}
			if !slices.Equal(f.remote.requests, []string{"put z.css", "put index.html", "remove old"}) {
				t.Fatalf("repeated completed work: %v", f.remote.requests)
			}
		})
	}
}
func TestS3VerificationRejectsLaterVersionEvenIfBytesMatch(t *testing.T) {
	f := newFixture(t)
	f.plan(t)
	f.remote.afterWrite = func() {
		v := f.remote.snapshot.Owned["z.css"]
		v.VersionID = "changed"
		f.remote.snapshot.Owned["z.css"] = v
	}
	result, err := f.apply(t, false)
	if err == nil || result.RefreshID != "" {
		t.Fatalf("cache refresh allowed after unexpected version: %+v %v", result, err)
	}
}
