package mirror

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Jaws-Platform/core/internal/artifact"
	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/workload/site"
)

type files map[string]string

func (f files) Inventory() (artifact.Inventory, error) {
	result := artifact.Inventory{}
	for key, data := range f {
		result[key], _ = artifact.Hash(strings.NewReader(data))
	}
	return result, nil
}

func (f files) Open(key string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(f[key])), nil
}

type bucket struct {
	objects map[string]site.ObjectVersion
	prior   map[string]site.ObjectVersion
	puts    int
	fail    bool
}

func (b *bucket) Snapshot(_ context.Context, keys []string) (site.S3Snapshot, error) {
	remaining := maps.Clone(b.objects)
	result := site.S3Snapshot{Owned: map[string]site.ObjectVersion{}}
	for _, key := range keys {
		if v, ok := remaining[key]; ok {
			result.Owned[key] = v
			delete(remaining, key)
		}
	}
	for key := range remaining {
		result.Other = append(result.Other, key)
	}
	return result, nil
}

func (b *bucket) Put(_ context.Context, key string, prior *site.ObjectVersion, digest string, body io.Reader) (site.ObjectVersion, error) {
	actual, exists := b.objects[key]
	if (prior != nil) != exists || (exists && *prior != actual) {
		return site.ObjectVersion{}, errors.New("conditional write failed")
	}
	sum, err := artifact.Hash(body)
	if err != nil || sum != digest {
		return site.ObjectVersion{}, errors.New("invalid upload")
	}
	if prior != nil {
		b.prior[key] = *prior
	}
	b.puts++
	version := site.ObjectVersion{Digest: digest, ETag: "etag", VersionID: fmt.Sprint(b.puts)}
	b.objects[key] = version
	if b.fail {
		b.fail = false
		return site.ObjectVersion{}, errors.New("lost upload response")
	}
	return version, nil
}

func TestMirrorReviewedApplyAndRetry(t *testing.T) {
	ctx := context.Background()
	const first, second, retained = "docs/a.txt", "docs/b.txt", "docs/retained.txt"
	oldDigest, _ := artifact.Hash(strings.NewReader("old"))
	old := site.ObjectVersion{Digest: oldDigest, ETag: "old", VersionID: "prior"}
	b := bucket{objects: map[string]site.ObjectVersion{first: old, retained: old}, prior: map[string]site.ObjectVersion{}}
	f := files{first: "one", second: "two"}
	req := Request{Binding: config.MirrorBinding{Repository: "https://github.com/example/docs", Paths: []string{"docs/"}}, Commit: "commit", Destination: site.S3Destination{Bucket: "example-bucket"}}
	path := filepath.Join(t.TempDir(), "plan.json")
	preview, err := PreviewS3(ctx, req, f, &b, path)
	if want := (Preview{Added: 1, Updated: 1, Retained: 1}); err != nil || preview != want || b.puts != 0 {
		t.Fatalf("preview = %+v, %v; want %+v with zero writes", preview, err, want)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	digest, _ := artifact.Hash(strings.NewReader(string(data)))
	for name, mutate := range map[string]func(*Request){
		"repository":  func(r *Request) { r.Binding.Repository += "-other" },
		"commit":      func(r *Request) { r.Commit += "-other" },
		"paths":       func(r *Request) { r.Binding.Paths = []string{"other/"} },
		"declaration": func(r *Request) { r.Binding.ProjectRevision = "other" },
		"bucket":      func(r *Request) { r.Destination.Bucket += "-other" },
		"owner":       func(r *Request) { r.Destination.Owner = "111111111111" },
	} {
		t.Run(name, func(t *testing.T) {
			changed := req
			mutate(&changed)
			if _, err := ApplyS3(ctx, changed, f, &b, path, digest, false); err == nil || b.puts != 0 {
				t.Fatalf("altered %s accepted or attempted a write: %v", name, err)
			}
		})
	}
	if _, err := ApplyS3(ctx, req, f, &b, path, "different", false); err == nil || b.puts != 0 {
		t.Fatalf("wrong approval digest accepted or attempted a write: %v", err)
	}
	if _, err := ApplyS3(ctx, req, files{first: "changed"}, &b, path, digest, false); err == nil || b.puts != 0 {
		t.Fatalf("different inventory accepted or attempted a write: %v", err)
	}
	b.objects[first] = site.ObjectVersion{Digest: oldDigest, ETag: "old", VersionID: "different"}
	if _, err := ApplyS3(ctx, req, f, &b, path, digest, false); err == nil || b.puts != 0 {
		t.Fatalf("destination version drift accepted or attempted a write: %v", err)
	}
	b.objects[first] = old
	b.fail = true
	if _, err := ApplyS3(ctx, req, f, &b, path, digest, false); err == nil || b.puts != 1 {
		t.Fatalf("expected first upload with a lost response, writes = %d: %v", b.puts, err)
	}
	if _, err := ApplyS3(ctx, req, f, &b, path, digest, false); err == nil || b.puts != 1 {
		t.Fatalf("partial state accepted without resume, writes = %d: %v", b.puts, err)
	}
	if n, err := ApplyS3(ctx, req, f, &b, path, digest, true); err != nil || n != 1 || b.puts != 2 {
		t.Fatalf("resume = %d, %v, total writes = %d", n, err, b.puts)
	}
	if n, err := ApplyS3(ctx, req, f, &b, path, digest, true); err != nil || n != 0 || b.puts != 2 {
		t.Fatalf("repeat resume = %d, %v, total writes = %d", n, err, b.puts)
	}
	if b.objects[retained] != old || b.prior[first] != old {
		t.Fatal("publication changed a destination-only file or lost the prior version")
	}
}
