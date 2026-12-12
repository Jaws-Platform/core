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
	"os"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
	"github.com/aws/smithy-go"

	"github.com/Jaws-Platform/core/internal/workload/beaconupgrade"
)

type ecrAPI interface {
	BatchGetImage(context.Context, *ecr.BatchGetImageInput, ...func(*ecr.Options)) (*ecr.BatchGetImageOutput, error)
	BatchCheckLayerAvailability(context.Context, *ecr.BatchCheckLayerAvailabilityInput, ...func(*ecr.Options)) (*ecr.BatchCheckLayerAvailabilityOutput, error)
	GetAuthorizationToken(context.Context, *ecr.GetAuthorizationTokenInput, ...func(*ecr.Options)) (*ecr.GetAuthorizationTokenOutput, error)
	InitiateLayerUpload(context.Context, *ecr.InitiateLayerUploadInput, ...func(*ecr.Options)) (*ecr.InitiateLayerUploadOutput, error)
	UploadLayerPart(context.Context, *ecr.UploadLayerPartInput, ...func(*ecr.Options)) (*ecr.UploadLayerPartOutput, error)
	CompleteLayerUpload(context.Context, *ecr.CompleteLayerUploadInput, ...func(*ecr.Options)) (*ecr.CompleteLayerUploadOutput, error)
	PutImage(context.Context, *ecr.PutImageInput, ...func(*ecr.Options)) (*ecr.PutImageOutput, error)
}

type archiveSource interface {
	Fetch(ctx context.Context, tag string, archive beaconupgrade.Archive) (string, error)
}

// Registry is the installation's private ECR registry.
type Registry struct {
	account, region string
	ecr             ecrAPI
	source          archiveSource
	blobs           *http.Client
	endpoint        string // the registry's HTTP API, replaced in tests
	log             func(string, ...any)
}

func NewRegistry(cfg aws.Config, account string, source archiveSource, log func(string, ...any)) *Registry {
	return &Registry{account, cfg.Region, ecr.NewFromConfig(cfg), source, http.DefaultClient,
		"https://" + account + ".dkr.ecr." + cfg.Region + ".amazonaws.com", log}
}

type descriptor struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
}

type manifest struct {
	MediaType string       `json:"mediaType"`
	Config    descriptor   `json:"config"`
	Layers    []descriptor `json:"layers"`
}

func sha(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Mirror copies each missing target image from its release archive, then
// checks that every target matches the platform, and for PostgreSQL the
// major version, of the image it replaces.
func (r *Registry) Mirror(ctx context.Context, release beaconupgrade.Release, current, target map[string]string) error {
	for _, component := range beaconupgrade.Components {
		name, digest, err := repository(r.account, r.region, target[component])
		if err != nil {
			return err
		}
		archive := release.Archives[component]
		if digest != archive.Manifest {
			return fmt.Errorf("the planned %s image differs from the release manifest", component)
		}
		if _, err := r.manifest(ctx, name, digest); err == nil {
			r.log("  %s %s is already in %s.", component, release.Tag, name)
		} else if !errors.Is(err, errImageNotFound) {
			return err
		} else {
			r.log("  %s: downloading %s (%d MB).", component, archive.Name, archive.Size>>20)
			path, err := r.source.Fetch(ctx, release.Tag, archive)
			if err != nil {
				return fmt.Errorf("download %s: %w", archive.Name, err)
			}
			err = r.push(ctx, path, name, release.Tag, digest)
			os.Remove(path)
			if err != nil {
				return fmt.Errorf("copy %s into %s: %w", archive.Name, name, err)
			}
			r.log("  %s: pushed %s@%s.", component, name, digest)
		}
		oldName, oldDigest, err := repository(r.account, r.region, current[component])
		if err != nil {
			return err
		}
		before, err := r.platform(ctx, oldName, oldDigest)
		if err != nil {
			return err
		}
		after, err := r.platform(ctx, name, digest)
		if err != nil {
			return err
		}
		if before != after {
			return fmt.Errorf("the %s image of Beacon %s is %s, and the installed one is %s; this upgrade needs a migration, not an image change", component, release.Tag, after, before)
		}
	}
	return nil
}

var errImageNotFound = errors.New("image not found")

// manifest reads an image manifest by digest and verifies its bytes.
func (r *Registry) manifest(ctx context.Context, name, digest string) (manifest, error) {
	var m manifest
	out, err := r.ecr.BatchGetImage(ctx, &ecr.BatchGetImageInput{RegistryId: &r.account, RepositoryName: &name,
		ImageIds:           []ecrtypes.ImageIdentifier{{ImageDigest: &digest}},
		AcceptedMediaTypes: []string{"application/vnd.oci.image.manifest.v1+json", "application/vnd.docker.distribution.manifest.v2+json"}})
	if err != nil {
		return m, fmt.Errorf("read image %s@%s: %w", name, digest, err)
	}
	if len(out.Images) != 1 {
		return m, fmt.Errorf("%s@%s: %w", name, digest, errImageNotFound)
	}
	raw := []byte(aws.ToString(out.Images[0].ImageManifest))
	if sha(raw) != digest || json.Unmarshal(raw, &m) != nil || m.Config.Digest == "" {
		return m, fmt.Errorf("%s@%s is not a single-platform image manifest", name, digest)
	}
	return m, nil
}

// platform summarizes what must stay equal across an image change.
func (r *Registry) platform(ctx context.Context, name, digest string) (string, error) {
	m, err := r.manifest(ctx, name, digest)
	if err != nil {
		return "", err
	}
	// The registry API serves the configuration blob as image pulls read it.
	login, err := r.ecr.GetAuthorizationToken(ctx, &ecr.GetAuthorizationTokenInput{})
	if err != nil || len(login.AuthorizationData) != 1 {
		return "", errors.Join(err, errors.New("no ECR authorization for reading image configurations"))
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, r.endpoint+"/v2/"+name+"/blobs/"+m.Config.Digest, nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Authorization", "Basic "+aws.ToString(login.AuthorizationData[0].AuthorizationToken))
	response, err := r.blobs.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<22))
	if err != nil || response.StatusCode != http.StatusOK || sha(raw) != m.Config.Digest {
		return "", fmt.Errorf("image configuration of %s@%s could not be verified", name, digest)
	}
	var config struct {
		OS, Architecture string
		Config           struct{ Env []string }
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		return "", err
	}
	summary := config.OS + "/" + config.Architecture
	for _, pair := range config.Config.Env {
		if major, ok := strings.CutPrefix(pair, "PG_MAJOR="); ok {
			summary += " with PostgreSQL " + major
		}
	}
	return summary, nil
}

// push uploads the image with the given manifest digest from an OCI layout archive.
func (r *Registry) push(ctx context.Context, path, name, tag, digest string) error {
	blob := "blobs/" + strings.Replace(digest, ":", "/", 1)
	var raw []byte
	err := walk(path, func(entry string, body io.Reader) (err error) {
		if entry == blob {
			raw, err = io.ReadAll(io.LimitReader(body, 1<<22))
		}
		return err
	})
	var m manifest
	if err != nil || sha(raw) != digest || json.Unmarshal(raw, &m) != nil || m.Config.Digest == "" {
		return errors.Join(err, errors.New("the archive does not contain the published image manifest"))
	}
	sizes := map[string]int64{}
	for _, d := range append([]descriptor{m.Config}, m.Layers...) {
		sizes["blobs/"+strings.Replace(d.Digest, ":", "/", 1)] = d.Size
	}
	digests := make([]string, 0, len(sizes))
	for entry := range sizes {
		digests = append(digests, "sha256:"+strings.TrimPrefix(entry, "blobs/sha256/"))
	}
	slices.Sort(digests)
	have, err := r.ecr.BatchCheckLayerAvailability(ctx, &ecr.BatchCheckLayerAvailabilityInput{RegistryId: &r.account, RepositoryName: &name, LayerDigests: digests})
	if err != nil {
		return err
	}
	for _, layer := range have.Layers {
		if layer.LayerAvailability == ecrtypes.LayerAvailabilityAvailable {
			delete(sizes, "blobs/"+strings.Replace(aws.ToString(layer.LayerDigest), ":", "/", 1))
		}
	}
	err = walk(path, func(entry string, body io.Reader) error {
		size, missing := sizes[entry]
		if !missing {
			return nil
		}
		delete(sizes, entry)
		return r.upload(ctx, name, "sha256:"+strings.TrimPrefix(entry, "blobs/sha256/"), size, body)
	})
	if err != nil {
		return err
	}
	if len(sizes) != 0 {
		return errors.New("the archive is missing blobs its manifest names")
	}
	_, err = r.ecr.PutImage(ctx, &ecr.PutImageInput{RegistryId: &r.account, RepositoryName: &name, ImageManifest: aws.String(string(raw)),
		ImageManifestMediaType: &m.MediaType, ImageTag: &tag, ImageDigest: &digest})
	if err != nil && !apiError(err, "ImageAlreadyExistsException") {
		return err
	}
	_, err = r.manifest(ctx, name, digest)
	return err
}

func (r *Registry) upload(ctx context.Context, name, digest string, size int64, body io.Reader) error {
	started, err := r.ecr.InitiateLayerUpload(ctx, &ecr.InitiateLayerUploadInput{RegistryId: &r.account, RepositoryName: &name})
	if err != nil {
		return err
	}
	hash := sha256.New()
	body = io.TeeReader(body, hash)
	part := make([]byte, aws.ToInt64(started.PartSize))
	var offset int64
	for offset < size {
		n, err := io.ReadFull(body, part)
		if err != nil && err != io.ErrUnexpectedEOF {
			return err
		}
		_, err = r.ecr.UploadLayerPart(ctx, &ecr.UploadLayerPartInput{RegistryId: &r.account, RepositoryName: &name, UploadId: started.UploadId,
			PartFirstByte: aws.Int64(offset), PartLastByte: aws.Int64(offset + int64(n) - 1), LayerPartBlob: part[:n]})
		if err != nil {
			return err
		}
		offset += int64(n)
	}
	if offset != size || "sha256:"+hex.EncodeToString(hash.Sum(nil)) != digest {
		return fmt.Errorf("blob %s differs from its manifest entry", digest)
	}
	_, err = r.ecr.CompleteLayerUpload(ctx, &ecr.CompleteLayerUploadInput{RegistryId: &r.account, RepositoryName: &name, UploadId: started.UploadId, LayerDigests: []string{digest}})
	if err != nil && !apiError(err, "LayerAlreadyExistsException") {
		return err
	}
	return nil
}

func apiError(err error, code string) bool {
	var api smithy.APIError
	return errors.As(err, &api) && api.ErrorCode() == code
}

// walk calls visit for each regular file of a tar archive.
func walk(path string, visit func(name string, body io.Reader) error) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	reader := tar.NewReader(file)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		if err := visit(strings.TrimPrefix(header.Name, "./"), reader); err != nil {
			return err
		}
	}
}
