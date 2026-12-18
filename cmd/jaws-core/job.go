package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/record"
	"golang.org/x/sys/unix"
)

// This is a review of local inputs. Only the managed admission path can
// verify live grants, placement, immutable inputs and execution evidence.
type gpuReview struct {
	Kind         string `json:"kind"`
	Dispatchable bool   `json:"dispatchable"`
	config.GPUPreview
	ProjectCommit string `json:"project_commit,omitempty"`
	ConfigSHA256  string `json:"config_sha256,omitempty"`
}

const jobUsage = `Usage: jaws core job <command> [options]

  preview     Review local inputs and limits. The report cannot be submitted.
  plan        Check the signed enrollment and write a new plan with --plan FILE.
  install     Stage one private GPU role locally. Never provisions or activates.
  enrollment  Compile an unsigned policy from owner declarations and --bindings FILE.

Use --platform PATH and --job NAME. For preview and plan, supply --image-digest sha256:HEX.
Managed plans require a private mTLS or loopback Beacon endpoint and a protected JAWS_GPU_ROOT.
Run jaws core job <command> --help for flags or jaws beacon gpu --help for submission.`

func runJob(args []string, out, stderr io.Writer) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		fmt.Fprintln(out, jobUsage)
		return nil
	}
	if len(args) > 0 && args[0] == "install" {
		return installGPU(args[1:], out, stderr)
	}
	if len(args) > 0 && args[0] == "enrollment" {
		return gpuEnrollment(args[1:], out, stderr)
	}
	if len(args) == 0 || args[0] != "preview" && args[0] != "plan" {
		return errors.New(jobUsage)
	}
	flags := flag.NewFlagSet("job "+args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	opts := map[string]string{}
	for name, help := range map[string]string{
		"platform": platformHelp, "project": projectHelp, "repository": "expected enrolled repository URL",
		"job": "enrolled GPU job", "image-digest": "immutable trainer image digest", "compute-profile": "compute profile from the owner's platform.hcl",
		"snapshot": "training input snapshot ID", "config": "committed experiments/ file in the project",
		"wall-time": "elapsed limit (100m)", "gpu-time": "cumulative GPU allowance (80m)", "retries": "Spot replacements, including zero",
		"plan": "new private file for the selected review or managed plan",
	} {
		flags.Func(name, help, func(value string) error {
			if _, exists := opts[name]; exists || strings.TrimSpace(value) == "" {
				return fmt.Errorf("supply --%s once with a nonempty value", name)
			}
			opts[name] = value
			return nil
		})
	}
	if err := renamedFlag(args[1:], map[string]string{"profile": "compute-profile"}); err != nil {
		return err
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() > 0 || opts["platform"] == "" || opts["job"] == "" {
		return errors.New("expected --platform and --job and no positional arguments")
	}
	path := opts["project"]
	if path == "" {
		path = "."
	}
	platform, err := config.LoadPlatform(opts["platform"])
	if err != nil {
		return err
	}
	project, err := platform.LoadProject(path, opts["repository"])
	if err != nil {
		return err
	}
	limits := map[string]string{}
	for _, key := range []string{"wall-time", "gpu-time", "retries"} {
		if raw, ok := opts[key]; ok {
			limits[strings.ReplaceAll(key, "-", "_")] = raw
		}
	}
	v, err := platform.PreviewGPU(project, config.GPURequest{Job: opts["job"], ImageDigest: opts["image-digest"], Profile: opts["compute-profile"], Snapshot: opts["snapshot"], Config: opts["config"], Limits: limits})
	if err != nil {
		return err
	}
	review := gpuReview{Kind: "gpu-offline-review", GPUPreview: v}
	if filepath.Ext(path) == ".hcl" {
		path = filepath.Dir(path)
		if filepath.Base(path) == ".jaws" {
			path = filepath.Dir(path)
		}
	}
	var frozen []byte
	if v.Config != "" {
		review.ProjectCommit, review.ConfigSHA256, frozen, err = readExperiment(path, v.Config)
		if err != nil {
			return err
		}
	}
	if args[0] == "plan" {
		return managedPlan(platform, review, path, frozen, opts["plan"], out)
	}
	if file := opts["plan"]; file != "" {
		if err := record.WriteNew(file, review); err != nil {
			return err
		}
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(review)
}

func committedExperiment(dir, name string) (string, string, error) {
	rev, digest, _, err := readExperiment(dir, name)
	return rev, digest, err
}

// Never execute a project script, Git filter or checkout hook to read a config.
func readExperiment(dir, name string) (string, string, []byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", "", nil, err
	}
	defer root.Close()
	prefix := ""
	for part := range strings.SplitSeq(name, "/") {
		prefix = filepath.Join(prefix, part)
		info, err := root.Lstat(prefix)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || (prefix == name && !info.Mode().IsRegular()) {
			return "", "", nil, errors.New("expected a regular experiment file without links")
		}
	}
	f, err := root.OpenFile(name, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return "", "", nil, err
	}
	defer f.Close()
	const maxBytes = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil || len(raw) > maxBytes || !utf8.Valid(raw) {
		return "", "", nil, errors.New("expected a readable UTF-8 experiment up to 1 MiB")
	}
	var obj map[string]json.RawMessage
	if err := record.Decode(raw, &obj); err != nil || obj == nil {
		return "", "", nil, errors.New("expected one JSON object without duplicate keys")
	}
	// Resolve HEAD once. The Git blob ID is computed over the exact bytes,
	// bypassing working-tree conversions and avoiding a second content read.
	git := func(stdin []byte, args ...string) (string, error) {
		cmd := exec.Command("git", append([]string{"--no-replace-objects", "--literal-pathspecs", "-C", dir}, args...)...)
		cmd.Stdin = bytes.NewReader(stdin)
		cmd.Env = append(os.Environ(), "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=", "GIT_TERMINAL_PROMPT=0")
		result, err := cmd.Output()
		return strings.TrimSpace(string(result)), err
	}
	rev, err := git(nil, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", "", nil, errors.New("training preview requires a committed project checkout")
	}
	id, err := git(raw, "hash-object", "--no-filters", "--stdin")
	if err != nil {
		return "", "", nil, errors.New("cannot verify experiment contents")
	}
	tree, err := git(nil, "ls-tree", "--format=%(objectmode) %(objectname)", rev, "--", name)
	if err != nil || (tree != "100644 "+id && tree != "100755 "+id) {
		return "", "", nil, errors.New("selected experiment must be a regular file committed unchanged at HEAD")
	}
	return rev, fmt.Sprintf("%x", sha256.Sum256(raw)), raw, nil
}
