package beaconinstall

import (
	"archive/tar"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"

	"github.com/Jaws-Platform/core/internal/workload/beaconupgrade"
)

// image is a single-platform OCI image: manifest, configuration and one layer.
type image struct {
	manifest, config, layer []byte
	digest                  string
}

func newImage(arch, env, layer string) image {
	config := []byte(fmt.Sprintf(`{"os":"linux","architecture":%q,"config":{"Env":["PATH=/bin",%q]}}`, arch, env))
	manifest, _ := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
		"config": descriptor{"application/vnd.oci.image.config.v1+json", sha(config), int64(len(config))},
		"layers": []descriptor{{"application/vnd.oci.image.layer.v1.tar+gzip", sha([]byte(layer)), int64(len(layer))}}})
	return image{manifest, config, []byte(layer), sha(manifest)}
}

// archive writes the image as an OCI layout tar and returns its release entry.
func (i image) archive(t *testing.T, dir, component string) beaconupgrade.Archive {
	t.Helper()
	name := "jaws-" + component + "-linux-arm64.oci.tar"
	file, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	w := tar.NewWriter(file)
	for _, blob := range [][]byte{[]byte(`{"imageLayoutVersion":"1.0.0"}`), i.layer, i.config, i.manifest} {
		entry := "blobs/" + strings.Replace(sha(blob), ":", "/", 1)
		if blob[0] == '{' && strings.Contains(string(blob), "imageLayoutVersion") {
			entry = "oci-layout"
		}
		w.WriteHeader(&tar.Header{Name: entry, Mode: 0644, Size: int64(len(blob)), Typeflag: tar.TypeReg})
		w.Write(blob)
	}
	if err := w.Close(); err != nil || file.Close() != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(file.Name())
	return beaconupgrade.Archive{Name: name, SHA256: sha(data), Size: int64(len(data)), Manifest: i.digest}
}

// fakeECR holds blobs and manifests per repository and serves blobs over HTTP.
type fakeECR struct {
	blobs     map[string][]byte // repository/digest
	manifests map[string][]byte
	tags      map[string]string
	uploads   map[string][]byte
	parts     int
}

func (f *fakeECR) BatchGetImage(_ context.Context, in *ecr.BatchGetImageInput, _ ...func(*ecr.Options)) (*ecr.BatchGetImageOutput, error) {
	out := &ecr.BatchGetImageOutput{}
	if raw, ok := f.manifests[aws.ToString(in.RepositoryName)+"/"+aws.ToString(in.ImageIds[0].ImageDigest)]; ok {
		out.Images = []ecrtypes.Image{{ImageManifest: aws.String(string(raw))}}
	}
	return out, nil
}
func (f *fakeECR) BatchCheckLayerAvailability(_ context.Context, in *ecr.BatchCheckLayerAvailabilityInput, _ ...func(*ecr.Options)) (*ecr.BatchCheckLayerAvailabilityOutput, error) {
	out := &ecr.BatchCheckLayerAvailabilityOutput{}
	for _, digest := range in.LayerDigests {
		if _, ok := f.blobs[aws.ToString(in.RepositoryName)+"/"+digest]; ok {
			out.Layers = append(out.Layers, ecrtypes.Layer{LayerDigest: aws.String(digest), LayerAvailability: ecrtypes.LayerAvailabilityAvailable})
		}
	}
	return out, nil
}
func (f *fakeECR) GetAuthorizationToken(context.Context, *ecr.GetAuthorizationTokenInput, ...func(*ecr.Options)) (*ecr.GetAuthorizationTokenOutput, error) {
	token := base64.StdEncoding.EncodeToString([]byte("AWS:secret"))
	return &ecr.GetAuthorizationTokenOutput{AuthorizationData: []ecrtypes.AuthorizationData{{AuthorizationToken: &token}}}, nil
}
func (f *fakeECR) InitiateLayerUpload(context.Context, *ecr.InitiateLayerUploadInput, ...func(*ecr.Options)) (*ecr.InitiateLayerUploadOutput, error) {
	id := fmt.Sprint("upload-", len(f.uploads))
	f.uploads[id] = nil
	return &ecr.InitiateLayerUploadOutput{UploadId: &id, PartSize: aws.Int64(4)}, nil
}
func (f *fakeECR) UploadLayerPart(_ context.Context, in *ecr.UploadLayerPartInput, _ ...func(*ecr.Options)) (*ecr.UploadLayerPartOutput, error) {
	id := aws.ToString(in.UploadId)
	if int64(len(f.uploads[id])) != aws.ToInt64(in.PartFirstByte) || aws.ToInt64(in.PartLastByte)-aws.ToInt64(in.PartFirstByte)+1 != int64(len(in.LayerPartBlob)) {
		return nil, fmt.Errorf("part out of order")
	}
	f.uploads[id] = append(f.uploads[id], in.LayerPartBlob...)
	f.parts++
	return &ecr.UploadLayerPartOutput{}, nil
}
func (f *fakeECR) CompleteLayerUpload(_ context.Context, in *ecr.CompleteLayerUploadInput, _ ...func(*ecr.Options)) (*ecr.CompleteLayerUploadOutput, error) {
	data := f.uploads[aws.ToString(in.UploadId)]
	if sha(data) != in.LayerDigests[0] {
		return nil, fmt.Errorf("digest mismatch")
	}
	f.blobs[aws.ToString(in.RepositoryName)+"/"+in.LayerDigests[0]] = data
	return &ecr.CompleteLayerUploadOutput{}, nil
}
func (f *fakeECR) PutImage(_ context.Context, in *ecr.PutImageInput, _ ...func(*ecr.Options)) (*ecr.PutImageOutput, error) {
	name := aws.ToString(in.RepositoryName)
	var m manifest
	json.Unmarshal([]byte(aws.ToString(in.ImageManifest)), &m)
	for _, d := range append(m.Layers, m.Config) {
		if _, ok := f.blobs[name+"/"+d.Digest]; !ok {
			return nil, fmt.Errorf("missing blob %s", d.Digest)
		}
	}
	f.manifests[name+"/"+aws.ToString(in.ImageDigest)] = []byte(aws.ToString(in.ImageManifest))
	f.tags[name+":"+aws.ToString(in.ImageTag)] = aws.ToString(in.ImageDigest)
	return &ecr.PutImageOutput{}, nil
}

func (f *fakeECR) install(name string, i image) string {
	f.blobs[name+"/"+sha(i.config)], f.blobs[name+"/"+sha(i.layer)] = i.config, i.layer
	f.manifests[name+"/"+i.digest] = i.manifest
	return registry + name + "@" + i.digest
}

type directory string

func (d directory) Fetch(_ context.Context, _ string, archive beaconupgrade.Archive) (string, error) {
	data, err := os.ReadFile(filepath.Join(string(d), archive.Name))
	if err != nil {
		return "", err
	}
	copy, err := os.CreateTemp("", "fetched-*.tar")
	if err != nil {
		return "", err
	}
	copy.Write(data)
	return copy.Name(), copy.Close()
}

func TestMirrorCopiesMissingImagesAndChecksTheirPlatform(t *testing.T) {
	f := &fakeECR{blobs: map[string][]byte{}, manifests: map[string][]byte{}, tags: map[string]string{}, uploads: map[string][]byte{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, digest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v2/"), "/blobs/")
		if user, password, _ := r.BasicAuth(); user != "AWS" || password != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write(f.blobs[name+"/"+digest])
	}))
	defer server.Close()
	dir := t.TempDir()
	current := map[string]string{
		"beacon":   f.install("tooling/beacon", newImage("arm64", "A=1", "old beacon")),
		"postgres": f.install("tooling/postgres", newImage("arm64", "PG_MAJOR=15", "old postgres")),
	}
	beacon, postgres := newImage("arm64", "A=2", "new beacon layer"), newImage("arm64", "PG_MAJOR=15", "new postgres layer")
	release := beaconupgrade.Release{Tag: "v9.9.9", Archives: map[string]beaconupgrade.Archive{
		"beacon": beacon.archive(t, dir, "beacon"), "postgres": postgres.archive(t, dir, "postgres")}}
	target := map[string]string{"beacon": registry + "tooling/beacon@" + beacon.digest, "postgres": registry + "tooling/postgres@" + postgres.digest}
	r := &Registry{account, "us-east-1", f, directory(dir), server.Client(), server.URL, func(string, ...any) {}}
	ctx := context.Background()

	if err := r.Mirror(ctx, release, current, target); err != nil {
		t.Fatal(err)
	}
	if f.tags["tooling/beacon:v9.9.9"] != beacon.digest || f.tags["tooling/postgres:v9.9.9"] != postgres.digest ||
		string(f.blobs["tooling/postgres/"+sha(postgres.layer)]) != "new postgres layer" || f.parts < 8 {
		t.Fatalf("tags %v after %d parts", f.tags, f.parts)
	}
	// Present images are not downloaded again.
	r.source = directory(t.TempDir())
	if err := r.Mirror(ctx, release, current, target); err != nil {
		t.Fatal(err)
	}

	// PostgreSQL 19 cannot open a PostgreSQL 15 data directory.
	newer := newImage("arm64", "PG_MAJOR=19", "postgres 19")
	release.Archives["postgres"] = newer.archive(t, dir, "postgres")
	target["postgres"] = registry + "tooling/postgres@" + newer.digest
	r.source = directory(dir)
	if err := r.Mirror(ctx, release, current, target); err == nil || !strings.Contains(err.Error(), "linux/arm64 with PostgreSQL 19") {
		t.Fatalf("err = %v", err)
	}
	// A plan must name the release's own manifest.
	target["postgres"] = registry + "tooling/postgres@" + pin("f")
	if err := r.Mirror(ctx, release, current, target); err == nil {
		t.Fatal("mirrored an image the release does not publish")
	}
	target["postgres"] = "public.ecr.aws/example/postgres@" + newer.digest
	if err := r.Mirror(ctx, release, current, target); err == nil {
		t.Fatal("accepted a repository outside the account's private registry")
	}
}

func TestGitHubResolvesAndFetchesARelease(t *testing.T) {
	dir := t.TempDir()
	beacon, postgres := newImage("arm64", "A=1", "b").archive(t, dir, "beacon"), newImage("arm64", "PG_MAJOR=15", "p").archive(t, dir, "postgres")
	sums := fmt.Sprintf("%s  %s\n%s  %s\n", strings.TrimPrefix(beacon.SHA256, "sha256:"), beacon.Name, strings.TrimPrefix(postgres.SHA256, "sha256:"), postgres.Name)
	manifests := fmt.Sprintf("%s  %s\n%s  %s\n", beacon.Manifest, beacon.Name, postgres.Manifest, postgres.Name)
	draft := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch path := r.URL.Path; {
		case path == "/repos/Jaws-Platform/beacon/releases/latest", path == "/repos/Jaws-Platform/beacon/releases/tags/v9.9.9":
			json.NewEncoder(w).Encode(map[string]any{"tag_name": "v9.9.9", "draft": draft, "assets": []map[string]any{
				{"name": beacon.Name, "size": beacon.Size, "digest": beacon.SHA256}, {"name": postgres.Name, "size": postgres.Size}}})
		case path == "/Jaws-Platform/beacon/releases/download/v9.9.9/SHA256SUMS":
			w.Write([]byte(sums))
		case path == "/Jaws-Platform/beacon/releases/download/v9.9.9/oci-manifests.txt":
			w.Write([]byte(manifests))
		case strings.HasSuffix(path, ".oci.tar"):
			http.ServeFile(w, r, filepath.Join(dir, filepath.Base(path)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	g := &GitHub{Client: server.Client(), API: server.URL, Download: server.URL}
	ctx := context.Background()
	for _, tag := range []string{"", "v9.9.9"} {
		release, err := g.Resolve(ctx, tag)
		if err != nil || release.Tag != "v9.9.9" || release.Archives["beacon"] != beacon || release.Archives["postgres"] != postgres {
			t.Fatalf("release = %+v, %v", release, err)
		}
	}
	path, err := g.Fetch(ctx, "v9.9.9", postgres)
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(path)
	altered := postgres
	altered.SHA256 = pin("0")
	if _, err := g.Fetch(ctx, "v9.9.9", altered); err == nil {
		t.Fatal("accepted an archive with another checksum")
	}
	for _, tag := range []string{"v9.9.8", "latest", "v9.9.9/../x"} {
		if _, err := g.Resolve(ctx, tag); err == nil {
			t.Fatalf("resolved %q", tag)
		}
	}
	draft = true
	if _, err := g.Resolve(ctx, "v9.9.9"); err == nil {
		t.Fatal("resolved a draft release")
	}
	draft = false
	sums = strings.Replace(sums, strings.TrimPrefix(beacon.SHA256, "sha256:"), strings.Repeat("0", 64), 1)
	if _, err := g.Resolve(ctx, "v9.9.9"); err == nil || !strings.Contains(err.Error(), "GitHub recorded") {
		t.Fatalf("err = %v", err)
	}
}
