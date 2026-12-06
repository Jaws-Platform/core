package releasetooling

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Jaws-Platform/core/internal/provider/bucketengine"
)

type RegistryPin struct {
	Source  string `json:"source"`
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Digest  string `json:"sha256"`
}

var (
	stateBackendRelease = RegistryPin{
		Source:  "registry.opentofu.org/jaws-platform/state-backend/aws",
		Version: "0.1.0",
		Commit:  "70e7818d5b983884242030de7ef30d045adde7e3",
		Digest:  "31d95ec729107a8ee5fc2d8861605b37af27691cf947e723c418334fcccc2569",
	}
	releaseToolingRelease = RegistryPin{
		Source:  "registry.opentofu.org/jaws-platform/release-tooling/aws",
		Version: "0.1.0",
		Commit:  "491d0584156184202f01f3dd341bc3a34e4da2fd",
		Digest:  "8e014300233134242c13cb11c42319978a38efe4d01518900fc87d8dda0b228b",
	}
)

const installedModulePath = ".terraform/modules/published"

// ResolvePublishedModule lets OpenTofu resolve the pinned Registry release
// in a disposable root with no backend or providers, then verifies its source,
// version and complete file tree before the normal bundle snapshot.
func ResolvePublishedModule(ctx context.Context, phase, tofu string) (ModuleSource, func(), error) {
	var pin RegistryPin
	switch phase {
	case "bootstrap":
		pin = stateBackendRelease
	case "foundation", "runtime":
		pin = releaseToolingRelease
	default:
		return ModuleSource{}, nil, fmt.Errorf("unknown onboarding phase %q", phase)
	}
	binary, err := exec.LookPath(tofu)
	if err != nil {
		return ModuleSource{}, nil, err
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		return ModuleSource{}, nil, err
	}
	dir, err := os.MkdirTemp("", "jaws-tooling-registry-")
	if err != nil {
		return ModuleSource{}, nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	source, err := downloadPublishedModule(ctx, binary, dir, pin)
	if err != nil {
		cleanup()
		return ModuleSource{}, nil, err
	}
	return source, cleanup, nil
}

func downloadPublishedModule(ctx context.Context, binary, dir string, pin RegistryPin) (ModuleSource, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	run := func(args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Dir = dir
		for _, entry := range os.Environ() {
			key, _, _ := strings.Cut(entry, "=")
			if !strings.HasPrefix(key, "AWS_") && !strings.HasPrefix(key, "TF_") && !strings.HasPrefix(key, "TOFU_") {
				cmd.Env = append(cmd.Env, entry)
			}
		}
		cmd.Env = append(cmd.Env,
			"AWS_CONFIG_FILE="+os.DevNull, "AWS_SHARED_CREDENTIALS_FILE="+os.DevNull, "AWS_EC2_METADATA_DISABLED=true",
			"TF_IN_AUTOMATION=1", "TF_CLI_CONFIG_FILE="+os.DevNull,
			"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		)
		return cmd
	}
	info, err := run("version", "-json").Output()
	if err != nil {
		return ModuleSource{}, fmt.Errorf("read OpenTofu version: %w", err)
	}
	var version struct {
		Tool string `json:"terraform_version"`
	}
	if json.Unmarshal(info, &version) != nil || version.Tool != bucketengine.Version {
		return ModuleSource{}, fmt.Errorf("onboarding modules require OpenTofu %s", bucketengine.Version)
	}
	config := fmt.Sprintf("module \"published\" {\n  source = %q\n  version = %q\n}\n", pin.Source, pin.Version)
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(config), 0600); err != nil {
		return ModuleSource{}, err
	}
	if output, err := run("get", "-no-color").CombinedOutput(); err != nil {
		return ModuleSource{}, fmt.Errorf("download %s %s: %w\n%s", pin.Source, pin.Version, err, output)
	}
	return verifyPublishedModule(dir, pin)
}

func verifyPublishedModule(dir string, pin RegistryPin) (ModuleSource, error) {
	data, err := os.ReadFile(filepath.Join(dir, ".terraform/modules/modules.json"))
	if err != nil {
		return ModuleSource{}, err
	}
	var manifest struct {
		Modules []struct{ Key, Source, Version, Dir string }
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return ModuleSource{}, err
	}
	var root, published bool
	for _, module := range manifest.Modules {
		switch module.Key {
		case "":
			if root || module.Source != "" || module.Version != "" || module.Dir != "." {
				return ModuleSource{}, errors.New("unexpected OpenTofu Registry root module")
			}
			root = true
		case "published":
			if published || module.Source != pin.Source || module.Version != pin.Version || module.Dir != installedModulePath {
				return ModuleSource{}, errors.New("OpenTofu installation differs from the pinned source, version or path")
			}
			published = true
		default:
			return ModuleSource{}, errors.New("unexpected additional OpenTofu module")
		}
	}
	if !root || !published {
		return ModuleSource{}, errors.New("missing pinned OpenTofu Registry module")
	}
	workspace, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return ModuleSource{}, err
	}
	expected := filepath.Join(workspace, installedModulePath)
	installed, err := filepath.EvalSymlinks(filepath.Join(dir, installedModulePath))
	if err != nil {
		return ModuleSource{}, err
	}
	if installed != expected {
		return ModuleSource{}, errors.New("redirected OpenTofu Registry module path")
	}
	digest, err := ModuleDigest(installed)
	if err != nil {
		return ModuleSource{}, err
	}
	if digest != pin.Digest {
		return ModuleSource{}, errors.New("installed OpenTofu module tree differs from the reviewed release SHA-256")
	}
	return ModuleSource{Directory: installed, Digest: digest, Registry: &pin}, nil
}
