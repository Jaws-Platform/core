package beaconinstall

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/Jaws-Platform/core/internal/workload/beaconupgrade"
)

// PublicRegistryVariable overrides JAWS's ECR Public registry, public.ecr.aws/<alias>,
// where Beacon releases push the same images, with the same digests, as their
// archives. Images are copied from the registry, and from the release archives
// only when it does not serve them. Set it empty to use the archives alone.
const PublicRegistryVariable = "JAWS_BEACON_PUBLIC_REGISTRY"

// DefaultPublicRegistry is JAWS's ECR Public registry in jaws-production.
const DefaultPublicRegistry = "public.ecr.aws/y5x7d1s2"

// PublicRegistry returns the registry to read images from: the variable's
// value when it is set, even empty, and DefaultPublicRegistry otherwise.
func PublicRegistry(lookup func(string) (string, bool)) string {
	if registry, ok := lookup(PublicRegistryVariable); ok {
		return registry
	}
	return DefaultPublicRegistry
}

var publicRegistry = regexp.MustCompile(`^public\.ecr\.aws/[a-z0-9][a-z0-9._-]*$`)

// Public reads release images anonymously from ECR Public.
type Public struct {
	Client   *http.Client
	Registry string // public.ecr.aws/<alias>
	Endpoint string // the registry's HTTP API, replaced in tests
}

func NewPublic(registry string) (*Public, error) {
	if !publicRegistry.MatchString(registry) {
		return nil, fmt.Errorf("%s is not public.ecr.aws/<alias>: %q", PublicRegistryVariable, registry)
	}
	return &Public{Client: http.DefaultClient, Registry: registry, Endpoint: "https://public.ecr.aws"}, nil
}

// Fetch writes the release's image, read by its manifest digest, as an OCI
// layout archive in a new temporary file. Every blob is checked against its
// digest and size. The caller removes the file.
func (p *Public) Fetch(ctx context.Context, tag string, archive beaconupgrade.Archive) (string, error) {
	image, ok := strings.CutSuffix(archive.Name, "-linux-arm64.oci.tar")
	if !ok {
		return "", fmt.Errorf("%s is not an image archive", archive.Name)
	}
	repository := strings.TrimPrefix(p.Registry, "public.ecr.aws/") + "/" + image
	token, err := p.token(ctx, repository)
	if err != nil {
		return "", err
	}
	raw, err := p.read(ctx, token, repository, "manifests", archive.Manifest)
	if err != nil {
		return "", err
	}
	var m manifest
	if sha(raw) != archive.Manifest || json.Unmarshal(raw, &m) != nil || m.Config.Digest == "" {
		return "", fmt.Errorf("%s/%s@%s is not the release's image manifest", p.Registry, image, archive.Manifest)
	}
	file, err := os.CreateTemp("", "jaws-beacon-*.oci.tar")
	if err != nil {
		return "", err
	}
	w := tar.NewWriter(file)
	err = entry(w, "blobs/"+strings.Replace(archive.Manifest, ":", "/", 1), int64(len(raw)), strings.NewReader(string(raw)))
	for _, d := range append([]descriptor{m.Config}, m.Layers...) {
		if err != nil {
			break
		}
		err = p.blob(ctx, w, token, repository, d)
	}
	err = errors.Join(err, w.Close(), file.Close())
	if err != nil {
		os.Remove(file.Name())
		return "", fmt.Errorf("read %s/%s@%s: %w", p.Registry, image, archive.Manifest, err)
	}
	return file.Name(), nil
}

func (p *Public) token(ctx context.Context, repository string) (string, error) {
	query := url.Values{"service": {"public.ecr.aws"}, "scope": {"repository:" + repository + ":pull"}}
	response, err := p.get(ctx, p.Endpoint+"/token/?"+query.Encode(), "", "")
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	var answer struct{ Token string }
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<16)).Decode(&answer); err != nil || answer.Token == "" {
		return "", errors.Join(err, errors.New("ECR Public gave no pull token"))
	}
	return answer.Token, nil
}

func (p *Public) get(ctx context.Context, url, token, accept string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if accept != "" {
		request.Header.Set("Accept", accept)
	}
	response, err := p.Client.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		return nil, fmt.Errorf("GET %s: %s", url, response.Status)
	}
	return response, nil
}

func (p *Public) read(ctx context.Context, token, repository, kind, digest string) ([]byte, error) {
	response, err := p.get(ctx, p.Endpoint+"/v2/"+repository+"/"+kind+"/"+digest, token,
		"application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json")
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	return io.ReadAll(io.LimitReader(response.Body, 1<<22))
}

// blob streams one blob into the archive, checking its size and digest.
func (p *Public) blob(ctx context.Context, w *tar.Writer, token, repository string, d descriptor) error {
	response, err := p.get(ctx, p.Endpoint+"/v2/"+repository+"/blobs/"+d.Digest, token, "")
	if err != nil {
		return err
	}
	defer response.Body.Close()
	hash := sha256.New()
	if err := entry(w, "blobs/"+strings.Replace(d.Digest, ":", "/", 1), d.Size, io.TeeReader(response.Body, hash)); err != nil {
		return err
	}
	if "sha256:"+hex.EncodeToString(hash.Sum(nil)) != d.Digest {
		return fmt.Errorf("blob %s differs from its digest", d.Digest)
	}
	return nil
}

func entry(w *tar.Writer, name string, size int64, body io.Reader) error {
	if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: size, Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	n, err := io.Copy(w, io.LimitReader(body, size+1))
	if err == nil && n != size {
		err = fmt.Errorf("%s is %d bytes, not %d", name, n, size)
	}
	return err
}

// Fallback reads from the first source, and from the second when the first fails.
type Fallback struct {
	First, Second archiveSource
	Log           func(string, ...any)
}

func (f Fallback) Fetch(ctx context.Context, tag string, archive beaconupgrade.Archive) (string, error) {
	path, err := f.First.Fetch(ctx, tag, archive)
	if err == nil {
		return path, nil
	}
	f.Log("  %s: not read from ECR Public (%v); using the release archive.", archive.Name, err)
	return f.Second.Fetch(ctx, tag, archive)
}
