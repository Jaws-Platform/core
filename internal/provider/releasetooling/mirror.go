package releasetooling

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/aws/aws-sdk-go-v2/service/ecr/types"
)

const (
	dockerManifest = "application/vnd.docker.distribution.manifest.v2+json"
	ociManifest    = "application/vnd.oci.image.manifest.v1+json"
	maxManifest    = 4 << 20
	maxBlob        = int64(10 << 30)
	maxPartBytes   = 20 << 20
)

var (
	publicReference = regexp.MustCompile("^public[.]ecr[.]aws/([a-z][a-z0-9._-]+(/[a-z0-9]+([._-][a-z0-9]+)*)+)@(sha256:[a-f0-9]{64})$")
	digestPattern   = regexp.MustCompile("^sha256:[a-f0-9]{64}$")
	tagPattern      = regexp.MustCompile("^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$")
)

type ecrMirrorClient interface {
	DescribeRepositories(context.Context, *ecr.DescribeRepositoriesInput, ...func(*ecr.Options)) (*ecr.DescribeRepositoriesOutput, error)
	BatchGetImage(context.Context, *ecr.BatchGetImageInput, ...func(*ecr.Options)) (*ecr.BatchGetImageOutput, error)
	BatchCheckLayerAvailability(context.Context, *ecr.BatchCheckLayerAvailabilityInput, ...func(*ecr.Options)) (*ecr.BatchCheckLayerAvailabilityOutput, error)
	InitiateLayerUpload(context.Context, *ecr.InitiateLayerUploadInput, ...func(*ecr.Options)) (*ecr.InitiateLayerUploadOutput, error)
	UploadLayerPart(context.Context, *ecr.UploadLayerPartInput, ...func(*ecr.Options)) (*ecr.UploadLayerPartOutput, error)
	CompleteLayerUpload(context.Context, *ecr.CompleteLayerUploadInput, ...func(*ecr.Options)) (*ecr.CompleteLayerUploadOutput, error)
	PutImage(context.Context, *ecr.PutImageInput, ...func(*ecr.Options)) (*ecr.PutImageOutput, error)
}

type ImageReceipt struct {
	AccountID string    `json:"account_id"`
	Region    string    `json:"region"`
	Source    string    `json:"source"`
	Mirror    string    `json:"mirror"`
	Digest    string    `json:"digest"`
	Tag       string    `json:"tag"`
	Actor     string    `json:"actor"`
	CheckedAt time.Time `json:"checked_at"`
}

type descriptor struct {
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
}

type imageManifest struct {
	Version   int          `json:"schemaVersion"`
	MediaType string       `json:"mediaType"`
	Config    descriptor   `json:"config"`
	Layers    []descriptor `json:"layers"`
}

type imageMirror struct {
	client                     ecrMirrorClient
	account, repo, digest, tag string
}

func imageHash(data []byte) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256(data))
}

// EnsureWorkerMirror copies the reviewed public release via signed private
// ECR APIs, then checks the raw destination manifest by digest and tag.
func (s OnboardingSpec) EnsureWorkerMirror(ctx context.Context, f FoundationOutputs) (ImageReceipt, error) {
	return s.workerMirror(ctx, f, "publisher", true)
}

// VerifyWorkerMirror independently reads the private manifest before preparing
// a runtime root. An earlier copy receipt never substitutes for this check.
func (s OnboardingSpec) VerifyWorkerMirror(ctx context.Context, f FoundationOutputs) (ImageReceipt, error) {
	return s.workerMirror(ctx, f, "runtime", false)
}

func (s OnboardingSpec) workerMirror(ctx context.Context, f FoundationOutputs, actor string, copyImage bool) (ImageReceipt, error) {
	if err := s.Validate(); err != nil {
		return ImageReceipt{}, err
	}
	if err := s.VerifyFoundation(f); err != nil {
		return ImageReceipt{}, err
	}
	publicPath, digest, _ := strings.Cut(strings.TrimPrefix(s.Worker.Source, "public.ecr.aws/"), "@")
	if !publicReference.MatchString(s.Worker.Source) || !tagPattern.MatchString(s.Worker.Tag) || strings.EqualFold(s.Worker.Tag, "latest") {
		return ImageReceipt{}, errors.New("worker requires a digest-pinned ECR Public reference and an explicit immutable release tag")
	}
	cfg, caller, err := s.verifiedConfig(ctx, actor, s.RoleARNs[actor])
	if err != nil {
		return ImageReceipt{}, err
	}
	repository, _ := s.repositoryName() // Verified with the foundation binding.
	mirror := imageMirror{
		client: ecr.NewFromConfig(cfg, func(o *ecr.Options) {
			o.BaseEndpoint = aws.String("https://api.ecr." + s.Region + ".amazonaws.com")
		}),
		account: s.AccountID, repo: repository, digest: digest, tag: s.Worker.Tag,
	}
	registry, err := openPublicRegistry(ctx, publicPath)
	if err != nil {
		return ImageReceipt{}, err
	}
	raw, blobs, mediaType, err := registry.checkedManifest(ctx, digest)
	if err != nil {
		return ImageReceipt{}, err
	}
	if copyImage {
		if err := mirror.verifyRepository(ctx, f.RepositoryURL); err != nil {
			return ImageReceipt{}, err
		}
		if err := mirror.copy(ctx, registry, raw, blobs, mediaType); err != nil {
			return ImageReceipt{}, err
		}
	} else if err := mirror.compare(ctx, raw); err != nil {
		return ImageReceipt{}, err
	}
	return ImageReceipt{
		AccountID: s.AccountID, Region: s.Region, Actor: caller, Source: s.Worker.Source,
		Mirror: f.RepositoryURL + "@" + mirror.digest, Digest: mirror.digest, Tag: mirror.tag, CheckedAt: time.Now().UTC(),
	}, nil
}

func (m imageMirror) verifyRepository(ctx context.Context, expectedURL string) error {
	response, err := m.client.DescribeRepositories(ctx, &ecr.DescribeRepositoriesInput{
		RegistryId: aws.String(m.account), RepositoryNames: []string{m.repo},
	})
	if err != nil {
		return err
	}
	if len(response.Repositories) != 1 {
		return errors.New("private ECR did not return the reviewed repository")
	}
	repo := response.Repositories[0]
	if aws.ToString(repo.RegistryId) != m.account || aws.ToString(repo.RepositoryName) != m.repo ||
		aws.ToString(repo.RepositoryUri) != expectedURL || repo.ImageTagMutability != types.ImageTagMutabilityImmutable {
		return errors.New("worker mirror requires the reviewed private repository with immutable tags")
	}
	return nil
}

func (m imageMirror) fetch(ctx context.Context, id types.ImageIdentifier) ([]byte, error) {
	response, err := m.client.BatchGetImage(ctx, &ecr.BatchGetImageInput{
		RegistryId: aws.String(m.account), RepositoryName: aws.String(m.repo), ImageIds: []types.ImageIdentifier{id},
	})
	if err != nil {
		return nil, err
	}
	if len(response.Failures) == 1 && len(response.Images) == 0 && response.Failures[0].FailureCode == types.ImageFailureCodeImageNotFound {
		return nil, nil
	}
	if len(response.Failures) != 0 || len(response.Images) != 1 {
		return nil, errors.New("private ECR did not return the requested manifest")
	}
	image := response.Images[0]
	raw := []byte(aws.ToString(image.ImageManifest))
	if len(raw) == 0 || len(raw) > maxManifest || image.ImageId == nil || imageHash(raw) != aws.ToString(image.ImageId.ImageDigest) {
		return nil, errors.New("private ECR manifest bytes do not match the returned digest")
	}
	return raw, nil
}

func (m imageMirror) verify(ctx context.Context) ([]byte, error) {
	raw, err := m.fetch(ctx, types.ImageIdentifier{ImageDigest: aws.String(m.digest)})
	if err != nil {
		return nil, err
	}
	if raw == nil || imageHash(raw) != m.digest {
		return nil, errors.New("private ECR manifest does not match the public release digest")
	}
	return raw, nil
}

func (m imageMirror) compare(ctx context.Context, raw []byte) error {
	private, err := m.verify(ctx)
	if err != nil {
		return err
	}
	tagDigest, err := m.tagDigest(ctx)
	if err != nil {
		return err
	}
	if !bytes.Equal(private, raw) || tagDigest != m.digest {
		return errors.New("private digest or release tag does not match the public manifest")
	}
	return nil
}

func (source publicRegistry) checkedManifest(ctx context.Context, digest string) ([]byte, []descriptor, string, error) {
	raw, err := source.small(ctx, "manifests/"+digest, maxManifest)
	if err != nil {
		return nil, nil, "", err
	}
	var manifest imageManifest
	if imageHash(raw) != digest || json.Unmarshal(raw, &manifest) != nil || manifest.Version != 2 ||
		(manifest.MediaType != dockerManifest && manifest.MediaType != ociManifest) || len(manifest.Layers) == 0 || len(manifest.Layers) > 128 {
		return nil, nil, "", errors.New("public registry did not serve the expected single-image manifest")
	}
	var total int64
	blobs := append([]descriptor{manifest.Config}, manifest.Layers...)
	for _, blob := range blobs {
		if !digestPattern.MatchString(blob.Digest) || blob.Size <= 0 || blob.Size > maxBlob-total {
			return nil, nil, "", errors.New("invalid worker image blob size or digest")
		}
		total += blob.Size
	}
	if manifest.Config.Size > maxManifest {
		return nil, nil, "", errors.New("worker image config exceeds size limit")
	}
	config, err := source.small(ctx, "blobs/"+manifest.Config.Digest, manifest.Config.Size)
	if err != nil {
		return nil, nil, "", err
	}
	var platform struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
	}
	if int64(len(config)) != manifest.Config.Size || imageHash(config) != manifest.Config.Digest ||
		json.Unmarshal(config, &platform) != nil || platform.OS != "linux" || platform.Architecture != "amd64" {
		return nil, nil, "", errors.New("worker config does not match the pinned Linux/amd64 image")
	}
	return raw, blobs, manifest.MediaType, nil
}

func (m imageMirror) copy(ctx context.Context, source publicRegistry, raw []byte, blobs []descriptor, mediaType string) error {
	// Read by digest to compare raw bytes. ECR may convert a manifest to a
	// different media type on a pull by tag, so use ECR's tag-to-digest identity.
	tagDigest, err := m.tagDigest(ctx)
	if err != nil {
		return err
	}
	if tagDigest != "" && tagDigest != m.digest {
		return errors.New("worker release tag already points to a different private digest")
	}
	if tagDigest == "" {
		for _, blob := range blobs {
			if err := m.ensureBlob(ctx, source, blob); err != nil {
				return err
			}
		}
		_, err := m.client.PutImage(ctx, &ecr.PutImageInput{
			RegistryId: aws.String(m.account), RepositoryName: aws.String(m.repo),
			ImageDigest: aws.String(m.digest), ImageTag: aws.String(m.tag), ImageManifest: aws.String(string(raw)),
			ImageManifestMediaType: aws.String(mediaType),
		})
		var alreadyExists *types.ImageAlreadyExistsException
		var tagExists *types.ImageTagAlreadyExistsException
		if err != nil && !errors.As(err, &alreadyExists) && !errors.As(err, &tagExists) {
			return err
		}
	}
	return m.compare(ctx, raw)
}

func (m imageMirror) tagDigest(ctx context.Context) (string, error) {
	response, err := m.client.BatchGetImage(ctx, &ecr.BatchGetImageInput{
		RegistryId: aws.String(m.account), RepositoryName: aws.String(m.repo),
		ImageIds: []types.ImageIdentifier{{ImageTag: aws.String(m.tag)}},
	})
	if err != nil {
		return "", err
	}
	if len(response.Failures) == 1 && len(response.Images) == 0 && response.Failures[0].FailureCode == types.ImageFailureCodeImageNotFound {
		return "", nil
	}
	if len(response.Failures) != 0 || len(response.Images) != 1 || response.Images[0].ImageId == nil {
		return "", errors.New("private ECR did not return the requested release tag")
	}
	digest := aws.ToString(response.Images[0].ImageId.ImageDigest)
	if !digestPattern.MatchString(digest) {
		return "", errors.New("private ECR returned an invalid release tag digest")
	}
	return digest, nil
}

func (m imageMirror) ensureBlob(ctx context.Context, source publicRegistry, blob descriptor) error {
	registry, repo := aws.String(m.account), aws.String(m.repo)
	have, err := m.client.BatchCheckLayerAvailability(ctx, &ecr.BatchCheckLayerAvailabilityInput{
		RegistryId: registry, RepositoryName: repo, LayerDigests: []string{blob.Digest},
	})
	if err != nil {
		return err
	}
	switch {
	case len(have.Failures) == 0 && len(have.Layers) == 1 && aws.ToString(have.Layers[0].LayerDigest) == blob.Digest:
		switch have.Layers[0].LayerAvailability {
		case types.LayerAvailabilityAvailable:
			return nil
		case types.LayerAvailabilityUnavailable:
		default:
			return errors.New("unknown ECR layer availability")
		}
	case len(have.Layers) == 0 && len(have.Failures) == 1 &&
		have.Failures[0].FailureCode == types.LayerFailureCodeMissingLayerDigest &&
		aws.ToString(have.Failures[0].LayerDigest) == blob.Digest:
	default:
		return errors.New("private ECR returned an invalid layer availability response")
	}
	file, err := os.CreateTemp("", "jaws-worker-blob-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	response, err := source.open(ctx, "blobs/"+blob.Digest)
	if err != nil {
		return err
	}
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(response.Body, blob.Size+1))
	if err := errors.Join(err, response.Body.Close()); err != nil {
		return err
	}
	if size != blob.Size || fmt.Sprintf("sha256:%x", hash.Sum(nil)) != blob.Digest {
		return errors.New("public worker blob does not match its descriptor")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	started, err := m.client.InitiateLayerUpload(ctx, &ecr.InitiateLayerUploadInput{RegistryId: registry, RepositoryName: repo})
	if err != nil {
		return err
	}
	sizePerPart := aws.ToInt64(started.PartSize)
	if aws.ToString(started.UploadId) == "" || sizePerPart <= 0 || sizePerPart > maxPartBytes {
		return errors.New("private ECR did not return a supported layer upload ID and part size")
	}
	part := make([]byte, min(sizePerPart, size))
	for offset := int64(0); offset < size; {
		piece := part[:min(int64(len(part)), size-offset)]
		if _, err := io.ReadFull(file, piece); err != nil {
			return err
		}
		end := offset + int64(len(piece)) - 1
		uploaded, err := m.client.UploadLayerPart(ctx, &ecr.UploadLayerPartInput{
			RegistryId: registry, RepositoryName: repo, UploadId: started.UploadId,
			PartFirstByte: aws.Int64(offset), PartLastByte: aws.Int64(end), LayerPartBlob: piece,
		})
		if err != nil {
			return err
		}
		if uploaded.LastByteReceived == nil || *uploaded.LastByteReceived != end {
			return errors.New("private ECR did not acknowledge the complete layer part")
		}
		offset = end + 1
	}
	completed, err := m.client.CompleteLayerUpload(ctx, &ecr.CompleteLayerUploadInput{
		RegistryId: registry, RepositoryName: repo, UploadId: started.UploadId, LayerDigests: []string{blob.Digest},
	})
	var exists *types.LayerAlreadyExistsException
	if errors.As(err, &exists) {
		return nil
	}
	if err != nil {
		return err
	}
	if aws.ToString(completed.LayerDigest) != blob.Digest {
		return errors.New("private ECR completed a different layer digest")
	}
	return nil
}

type publicRegistry struct {
	origin string
	token  string
	http   *http.Client
}

func openPublicRegistry(ctx context.Context, repo string) (publicRegistry, error) {
	httpClient := &http.Client{
		Timeout: 5 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" || len(via) > 5 {
				return errors.New("unsafe ECR Public redirect")
			}
			if req.URL.Host != "public.ecr.aws" {
				req.Header.Del("Authorization")
			}
			return nil
		},
	}
	query := url.Values{"service": {"public.ecr.aws"}, "scope": {"repository:" + repo + ":pull"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://public.ecr.aws/token/?"+query.Encode(), nil)
	if err != nil {
		return publicRegistry{}, err
	}
	response, err := httpClient.Do(req)
	if err != nil {
		return publicRegistry{}, err
	}
	defer response.Body.Close()
	var token struct{ Token string }
	if response.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&token) != nil || token.Token == "" {
		return publicRegistry{}, errors.New("could not obtain an anonymous ECR Public pull token")
	}
	return publicRegistry{origin: "https://public.ecr.aws/v2/" + repo + "/", token: token.Token, http: httpClient}, nil
}

func (r publicRegistry) open(ctx context.Context, segment string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.origin+segment, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+r.token)
	req.Header.Set("Accept", dockerManifest+", "+ociManifest)
	req.Header.Set("Accept-Encoding", "identity")
	response, err := r.http.Do(req)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		return nil, fmt.Errorf("ECR Public read %s returned status %d", segment, response.StatusCode)
	}
	return response, nil
}

func (r publicRegistry) small(ctx context.Context, segment string, limit int64) ([]byte, error) {
	response, err := r.open(ctx, segment)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, errors.New("ECR Public response exceeds the reviewed size limit")
	}
	return body, nil
}
