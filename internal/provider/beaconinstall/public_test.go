package beaconinstall

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Jaws-Platform/core/internal/workload/beaconupgrade"
)

// publicServer serves one image of example/jaws-postgres as ECR Public does.
func publicServer(i image, blobs map[string][]byte) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const repository = "/v2/example/jaws-postgres/"
		switch path := r.URL.Path; {
		case path == "/token/" && r.URL.Query().Get("scope") == "repository:example/jaws-postgres:pull":
			json.NewEncoder(w).Encode(map[string]string{"token": "anonymous"})
		case r.Header.Get("Authorization") != "Bearer anonymous":
			w.WriteHeader(http.StatusUnauthorized)
		case path == repository+"manifests/"+i.digest:
			w.Write(i.manifest)
		case strings.HasPrefix(path, repository+"blobs/") && blobs[strings.TrimPrefix(path, repository+"blobs/")] != nil:
			w.Write(blobs[strings.TrimPrefix(path, repository+"blobs/")])
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestPublicFetchesAnImageThatTheRegistryPushes(t *testing.T) {
	i := newImage("arm64", "PG_MAJOR=15", "public postgres layer")
	blobs := map[string][]byte{sha(i.config): i.config, sha(i.layer): i.layer}
	server := publicServer(i, blobs)
	defer server.Close()
	p, err := NewPublic("public.ecr.aws/example")
	if err != nil {
		t.Fatal(err)
	}
	p.Client, p.Endpoint = server.Client(), server.URL
	archive := beaconupgrade.Archive{Name: "jaws-postgres-linux-arm64.oci.tar", Manifest: i.digest}
	ctx := context.Background()

	path, err := p.Fetch(ctx, "v9.9.9", archive)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)
	f := &fakeECR{blobs: map[string][]byte{}, manifests: map[string][]byte{}, tags: map[string]string{}, uploads: map[string][]byte{}}
	r := &Registry{account: account, region: "us-east-1", ecr: f, log: func(string, ...any) {}}
	if err := r.push(ctx, path, "tooling/postgres", "v9.9.9", i.digest); err != nil {
		t.Fatal(err)
	}
	if f.tags["tooling/postgres:v9.9.9"] != i.digest || string(f.blobs["tooling/postgres/"+sha(i.layer)]) != "public postgres layer" {
		t.Fatalf("tags %v", f.tags)
	}

	// A blob that differs from its digest is refused.
	blobs[sha(i.layer)] = []byte("public postgres LAYER")
	if _, err := p.Fetch(ctx, "v9.9.9", archive); err == nil || !strings.Contains(err.Error(), "differs from its digest") {
		t.Fatalf("err = %v", err)
	}
	// So is a manifest the registry does not serve, and a registry that is not ECR Public.
	archive.Manifest = pin("a")
	if _, err := p.Fetch(ctx, "v9.9.9", archive); err == nil {
		t.Fatal("fetched a manifest that is not published")
	}
	for _, registry := range []string{"", "public.ecr.aws", "public.ecr.aws/example/jaws-beacon", "ghcr.io/example", "public.ecr.aws/Example"} {
		if _, err := NewPublic(registry); err == nil {
			t.Fatalf("accepted registry %q", registry)
		}
	}
}

type failing struct{}

func (failing) Fetch(context.Context, string, beaconupgrade.Archive) (string, error) {
	return "", errors.New("404 Not Found")
}

func TestFallbackUsesTheReleaseArchiveWhenThePublicImageIsMissing(t *testing.T) {
	dir := t.TempDir()
	archive := newImage("arm64", "A=1", "layer").archive(t, dir, "beacon")
	var logged int
	source := Fallback{First: failing{}, Second: directory(dir), Log: func(string, ...any) { logged++ }}
	path, err := source.Fetch(context.Background(), "v9.9.9", archive)
	if err != nil || logged != 1 {
		t.Fatalf("path %q, err %v, logged %d", path, err, logged)
	}
	os.Remove(path)
	source.First, logged = directory(dir), 0
	if path, err = source.Fetch(context.Background(), "v9.9.9", archive); err != nil || logged != 0 {
		t.Fatalf("err %v, logged %d", err, logged)
	}
	os.Remove(path)
}

func TestPublicRegistryDefaultsToJAWSAndCanBeOverriddenOrDisabled(t *testing.T) {
	env := func(values map[string]string) func(string) (string, bool) {
		return func(key string) (string, bool) { v, ok := values[key]; return v, ok }
	}
	for _, c := range []struct {
		name   string
		values map[string]string
		want   string
	}{
		{"unset", map[string]string{}, DefaultPublicRegistry},
		{"override", map[string]string{PublicRegistryVariable: "public.ecr.aws/other"}, "public.ecr.aws/other"},
		{"disabled", map[string]string{PublicRegistryVariable: ""}, ""},
	} {
		if got := PublicRegistry(env(c.values)); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	if _, err := NewPublic(DefaultPublicRegistry); err != nil {
		t.Fatalf("default registry rejected: %v", err)
	}
}
