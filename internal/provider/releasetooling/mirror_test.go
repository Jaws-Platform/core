package releasetooling

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/aws/aws-sdk-go-v2/service/ecr/types"
)

type fixtureRegistry map[string][]byte

func (r fixtureRegistry) RoundTrip(req *http.Request) (*http.Response, error) {
	data, ok := r[req.URL.Path]
	if !ok {
		return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(""))}, nil
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data))}, nil
}

type mirrorFixture struct {
	ecrMirrorClient
	blobs         map[string][]byte
	staged        []byte
	digest        string
	raw           []byte
	uploads, puts int
}

func (f *mirrorFixture) BatchGetImage(_ context.Context, _ *ecr.BatchGetImageInput, _ ...func(*ecr.Options)) (*ecr.BatchGetImageOutput, error) {
	if f.digest == "" {
		return &ecr.BatchGetImageOutput{Failures: []types.ImageFailure{{FailureCode: types.ImageFailureCodeImageNotFound}}}, nil
	}
	return &ecr.BatchGetImageOutput{Images: []types.Image{{
		ImageManifest: aws.String(string(f.raw)), ImageId: &types.ImageIdentifier{ImageDigest: aws.String(f.digest)},
	}}}, nil
}

func (f *mirrorFixture) BatchCheckLayerAvailability(_ context.Context, req *ecr.BatchCheckLayerAvailabilityInput, _ ...func(*ecr.Options)) (*ecr.BatchCheckLayerAvailabilityOutput, error) {
	availability := types.LayerAvailabilityUnavailable
	if f.blobs[req.LayerDigests[0]] != nil {
		availability = types.LayerAvailabilityAvailable
	}
	return &ecr.BatchCheckLayerAvailabilityOutput{Layers: []types.Layer{{
		LayerDigest: aws.String(req.LayerDigests[0]), LayerAvailability: availability,
	}}}, nil
}

func (f *mirrorFixture) InitiateLayerUpload(_ context.Context, _ *ecr.InitiateLayerUploadInput, _ ...func(*ecr.Options)) (*ecr.InitiateLayerUploadOutput, error) {
	f.staged = nil
	return &ecr.InitiateLayerUploadOutput{UploadId: aws.String("one"), PartSize: aws.Int64(5 << 20)}, nil
}

func (f *mirrorFixture) UploadLayerPart(_ context.Context, req *ecr.UploadLayerPartInput, _ ...func(*ecr.Options)) (*ecr.UploadLayerPartOutput, error) {
	f.staged = append(f.staged, req.LayerPartBlob...)
	f.uploads++
	return &ecr.UploadLayerPartOutput{LastByteReceived: aws.Int64(int64(len(f.staged) - 1))}, nil
}

func (f *mirrorFixture) CompleteLayerUpload(_ context.Context, req *ecr.CompleteLayerUploadInput, _ ...func(*ecr.Options)) (*ecr.CompleteLayerUploadOutput, error) {
	sum := imageHash(f.staged)
	f.blobs[req.LayerDigests[0]] = f.staged
	return &ecr.CompleteLayerUploadOutput{LayerDigest: aws.String(sum)}, nil
}

func (f *mirrorFixture) PutImage(_ context.Context, req *ecr.PutImageInput, _ ...func(*ecr.Options)) (*ecr.PutImageOutput, error) {
	f.raw, f.digest = []byte(aws.ToString(req.ImageManifest)), aws.ToString(req.ImageDigest)
	f.puts++
	return &ecr.PutImageOutput{}, nil
}

func TestMirrorPreservesManifestAndSafeRetry(t *testing.T) {
	ctx := context.Background()
	config := []byte(`{"os":"linux","architecture":"amd64"}`)
	layer := []byte("compressed blob bytes")
	describe := func(body []byte) descriptor { return descriptor{imageHash(body), int64(len(body))} }
	image := imageManifest{2, ociManifest, describe(config), []descriptor{describe(layer)}}
	raw, err := json.MarshalIndent(image, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	digest := imageHash(raw)
	data := fixtureRegistry{
		"/manifests/" + digest: raw, "/blobs/" + image.Config.Digest: config, "/blobs/" + image.Layers[0].Digest: layer,
	}
	registry := publicRegistry{origin: "https://registry.example/", http: &http.Client{Transport: data}}
	svc := &mirrorFixture{blobs: map[string][]byte{}}
	mirror := imageMirror{client: svc, account: "111122223333", repo: "example/worker", digest: digest, tag: "v1"}
	body, blobs, media, err := registry.checkedManifest(ctx, digest)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := mirror.copy(ctx, registry, body, blobs, media); err != nil {
			t.Fatal(err)
		}
	}
	if svc.puts != 1 || svc.uploads != 2 || !bytes.Equal(svc.raw, raw) {
		t.Fatalf("copy changed the manifest or repeated a write: %d puts, %d uploads", svc.puts, svc.uploads)
	}
	svc.raw = append(svc.raw, '\n')
	if err := mirror.compare(ctx, raw); err == nil {
		t.Fatal("accepted manifest bytes that differ from ECR's asserted digest")
	}
	svc.digest = imageHash([]byte("another release"))
	if err := mirror.copy(ctx, registry, body, blobs, media); err == nil || svc.puts != 1 || svc.uploads != 2 {
		t.Fatal("overwrote a tag owned by another digest")
	}
}
