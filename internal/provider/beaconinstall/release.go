package beaconinstall

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"

	"github.com/Jaws-Platform/core/internal/workload/beaconupgrade"
)

const BeaconRepository = "Jaws-Platform/beacon"

var (
	releaseTag = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
	digestText = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// GitHub reads published Beacon releases. The base URLs are replaced in tests.
type GitHub struct {
	Client        *http.Client
	API, Download string
	Token         string
}

func NewGitHub() *GitHub {
	return &GitHub{Client: http.DefaultClient, API: "https://api.github.com", Download: "https://github.com", Token: os.Getenv("GITHUB_TOKEN")}
}

func (g *GitHub) get(ctx context.Context, url string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if g.Token != "" && strings.HasPrefix(url, g.API) {
		request.Header.Set("Authorization", "Bearer "+g.Token)
	}
	response, err := g.Client.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		return nil, fmt.Errorf("GET %s: %s", url, response.Status)
	}
	return response, nil
}

func (g *GitHub) text(ctx context.Context, url string) (string, error) {
	response, err := g.get(ctx, url)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	return string(data), err
}

func (g *GitHub) asset(tag, name string) string {
	return g.Download + "/" + BeaconRepository + "/releases/download/" + tag + "/" + name
}

// Resolve reads the image archives of a release, or of the latest release
// for an empty tag, with the checksums and manifest digests it published.
func (g *GitHub) Resolve(ctx context.Context, tag string) (beaconupgrade.Release, error) {
	release := beaconupgrade.Release{Repository: BeaconRepository, Archives: map[string]beaconupgrade.Archive{}}
	url := g.API + "/repos/" + BeaconRepository + "/releases/latest"
	if tag != "" {
		if !releaseTag.MatchString(tag) {
			return release, fmt.Errorf("expected a Beacon release tag such as v0.10.1, not %q", tag)
		}
		url = g.API + "/repos/" + BeaconRepository + "/releases/tags/" + tag
	}
	body, err := g.text(ctx, url)
	if err != nil {
		return release, fmt.Errorf("read Beacon release: %w", err)
	}
	var published struct {
		Tag        string `json:"tag_name"`
		Draft      bool
		Prerelease bool
		Assets     []struct {
			Name, Digest string
			Size         int64
		}
	}
	if err := json.Unmarshal([]byte(body), &published); err != nil {
		return release, fmt.Errorf("read Beacon release: %w", err)
	}
	if published.Draft || published.Prerelease || !releaseTag.MatchString(published.Tag) || (tag != "" && published.Tag != tag) {
		return release, errors.New("the Beacon release is not a published, final release with the requested tag")
	}
	release.Tag = published.Tag
	sums, err := g.table(ctx, release.Tag, "SHA256SUMS", "sha256:")
	if err != nil {
		return release, err
	}
	manifests, err := g.table(ctx, release.Tag, "oci-manifests.txt", "")
	if err != nil {
		return release, err
	}
	for _, component := range beaconupgrade.Components {
		archive := beaconupgrade.Archive{Name: "jaws-" + component + "-linux-arm64.oci.tar"}
		archive.SHA256, archive.Manifest = sums[archive.Name], manifests[archive.Name]
		for _, asset := range published.Assets {
			if asset.Name == archive.Name {
				archive.Size = asset.Size
				// GitHub records its own digest for newer uploads.
				if asset.Digest != "" && asset.Digest != archive.SHA256 {
					return release, fmt.Errorf("%s: SHA256SUMS differs from the digest GitHub recorded", archive.Name)
				}
			}
		}
		if archive.Size == 0 || archive.SHA256 == "" || archive.Manifest == "" {
			return release, fmt.Errorf("Beacon %s does not publish %s with a checksum and manifest digest", release.Tag, archive.Name)
		}
		release.Archives[component] = archive
	}
	return release, nil
}

// table reads "DIGEST  FILE" lines into a map from file to sha256 digest.
func (g *GitHub) table(ctx context.Context, tag, name, prefix string) (map[string]string, error) {
	text, err := g.text(ctx, g.asset(tag, name))
	if err != nil {
		return nil, fmt.Errorf("read %s of Beacon %s: %w", name, tag, err)
	}
	rows := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || !digestText.MatchString(prefix+fields[0]) {
			return nil, fmt.Errorf("%s of Beacon %s is malformed", name, tag)
		}
		rows[fields[1]] = prefix + fields[0]
	}
	return rows, nil
}

// Fetch downloads an archive into a new temporary file and verifies its size
// and checksum. The caller removes the file.
func (g *GitHub) Fetch(ctx context.Context, tag string, archive beaconupgrade.Archive) (string, error) {
	response, err := g.get(ctx, g.asset(tag, archive.Name))
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	file, err := os.CreateTemp("", "jaws-beacon-*.oci.tar")
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(response.Body, archive.Size+1))
	err = errors.Join(err, file.Close())
	if err == nil && (size != archive.Size || "sha256:"+hex.EncodeToString(hash.Sum(nil)) != archive.SHA256) {
		err = fmt.Errorf("%s differs from its published size or checksum", archive.Name)
	}
	if err != nil {
		os.Remove(file.Name())
		return "", err
	}
	return file.Name(), nil
}
