package main

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Jaws-Platform/contract/examples"
)

func gpuFixture(t *testing.T) (string, []string) {
	t.Helper()
	fixtures := examples.Files()
	root := t.TempDir()
	fixture, err := fs.Sub(fixtures, "gpu")
	must(t, err)
	must(t, os.CopyFS(root, fixture))
	project := filepath.Join(root, "app")
	must(t, os.MkdirAll(filepath.Join(project, ".jaws"), 0700))
	must(t, os.Rename(filepath.Join(root, "project.hcl"), filepath.Join(project, ".jaws/project.hcl")))
	must(t, os.Rename(filepath.Join(root, "experiments"), filepath.Join(project, "experiments")))
	for _, args := range [][]string{{"init", "-q"}, {"add", "--", "."}, {"-c", "user.name=Tester", "-c", "user.email=test@example.org", "-c", "commit.gpgSign=false", "commit", "-qm", "test fixture"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = project
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v", out, err)
		}
	}
	return root, []string{"preview", "--platform", filepath.Join(root, "platform.hcl"), "--project", project, "--image-digest", "sha256:" + strings.Repeat("a", 64)}
}
func TestGPUPreview(t *testing.T) {
	root, base := gpuFixture(t)
	preview := func(extra ...string) gpuReview {
		t.Helper()
		var out, stderr bytes.Buffer
		code := runJAWS(append(append([]string{"core", "job"}, base...), extra...), &out, &stderr)
		if code != 0 {
			t.Fatalf("%d %s", code, stderr.String())
		}
		var v gpuReview
		must(t, json.Unmarshal(out.Bytes(), &v))
		if v.Kind != "gpu-offline-review" || v.Dispatchable || len(v.Blockers) == 0 || v.Slots != 2 || v.ApprovalSeconds != 1800 {
			t.Fatalf("unsafe review %+v", v)
		}
		return v
	}
	reject := func(extra ...string) {
		t.Helper()
		if err := runJob(append(base, extra...), io.Discard, io.Discard); err == nil {
			t.Fatalf("accepted %v", extra)
		}
	}
	qualify := preview("--job", "qualify")
	if qualify.Profile != "single-regular" || qualify.GPU.Effective != 600 || qualify.Wall.Effective != 1200 || qualify.Retries != nil {
		t.Fatal(qualify)
	}
	for _, flag := range []string{"--wall-time", "--gpu-time", "--compute-profile", "--config", "--snapshot", "--retries"} {
		reject("--job", "qualify", flag, "1")
	}
	train := []string{"--job", "train", "--config", "experiments/run-42.json", "--snapshot", "s42", "--compute-profile"}
	regular := preview(append(train, "single-regular")...)
	if regular.Recovery != "review" || regular.Retries != nil || regular.GPU.Requested != nil {
		t.Fatal(regular)
	}
	reject(append(train, "single-regular", "--retries", "0")...)
	reject(append(train, "undelegated")...)
	spot := append(train, "single-spot")
	inherited := preview(spot...)
	if inherited.Wall.Effective != 7200 || inherited.GPU.Effective != 5400 || inherited.Retries.Requested != nil || inherited.Retries.Effective != 3 || inherited.QualificationProfile != qualify.Profile {
		t.Fatal(inherited)
	}
	zero := preview(append(spot, "--retries", "0")...)
	if zero.Retries.Requested == nil || zero.Retries.Effective != 0 {
		t.Fatal(zero)
	}
	filename := filepath.Join(root, "review.json")
	args := append(spot, "--wall-time", "100m", "--gpu-time", "80m", "--retries", "2", "--plan", filename)
	chosen := preview(args...)
	if chosen.Wall.Effective != 6000 || chosen.GPU.Effective != 4800 || chosen.Retries.Effective != 2 || chosen.ProjectCommit == "" || !strings.HasPrefix(chosen.ConfigSHA256, "113983af") {
		t.Fatal(chosen)
	}
	reject(args...)
	for _, pair := range [][]string{{"--gpu-time", "5401s"}, {"--wall-time", "7201s"}, {"--wall-time", "0s"}, {"--gpu-time", "-1h"}, {"--gpu-time", "1.5h"}, {"--retries", "4"}, {"--retries", "1.5"}, {"--retries", "-1"}, {"--retries", "0", "--retries", "1"}, {"--compute-profile", "single-regular"}} {
		reject(append(spot, pair...)...)
	}
	config := filepath.Join(root, "app/experiments/run-42.json")
	must(t, os.WriteFile(config, []byte("{}"), 0600))
	reject(spot...)
}
func TestGPUGrantDenials(t *testing.T) {
	root, base := gpuFixture(t)
	for _, tc := range []struct{ file, from, to string }{
		{"registries/pipelines.hcl", "rook/recovery", "rook/candidates/state"},
		{"registries/pipelines.hcl", "rook/qualification", "games/audited"},
		{"registries/pipelines.hcl", "1200", "7201"},
		{"registries/pipelines.hcl", `= "qualify"`, `= "train"`},
		{"registries/applications.hcl", "training_approvers", "wrong_field"},
		{"registries/applications.hcl", "max_concurrent_gpu_jobs = 2", ""},
		{"registries/applications.hcl", "gpu_approval_window     = \"30m\"", ""},
		{"app/.jaws/project.hcl", "bin/train", "../train"},
		{"app/.jaws/project.hcl", "tests/restore", "../restore"},
	} {
		file := filepath.Join(root, tc.file)
		data, err := os.ReadFile(file)
		must(t, err)
		replacement := strings.Replace(string(data), tc.from, tc.to, 1)
		if replacement == string(data) {
			t.Fatal(tc)
		}
		must(t, os.WriteFile(file, []byte(replacement), 0600))
		if err := runJob(append(base, "--job", "qualify"), io.Discard, io.Discard); err == nil {
			t.Errorf("accepted %+v", tc)
		}
		must(t, os.WriteFile(file, data, 0600))
	}
}
func TestGPUExperimentRejectsInvalidBytes(t *testing.T) {
	root := t.TempDir()
	must(t, os.Mkdir(filepath.Join(root, "experiments"), 0700))
	file := filepath.Join(root, "experiments/bad.json")
	for _, raw := range []string{`{"x":1,"x":2}`, "[]", "null", "{}{}"} {
		must(t, os.WriteFile(file, []byte(raw), 0600))
		if _, _, err := committedExperiment(root, "experiments/bad.json"); err == nil || !strings.Contains(err.Error(), "JSON object") {
			t.Fatal(err)
		}
	}
	must(t, os.Symlink(file, filepath.Join(root, "experiments/link.json")))
	if _, _, err := committedExperiment(root, "experiments/link.json"); err == nil || !strings.Contains(err.Error(), "without links") {
		t.Fatal(err)
	}
}
