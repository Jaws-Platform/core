package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Jaws-Platform/core/internal/provider/releasetooling"
	"github.com/Jaws-Platform/core/internal/record"
)

type onboardingCLIFixture struct {
	module, digest, specPath, outputsPath string
	spec                                  map[string]any
	outputs                               map[string]any
}

func newOnboardingCLIFixture(t *testing.T) onboardingCLIFixture {
	t.Helper()
	dir := t.TempDir()
	module := filepath.Join(dir, "module")
	must(t, os.Mkdir(module, 0700))
	write(t, filepath.Join(module, "main.tf"), "# reviewed test module\n")
	digest, err := releasetooling.ModuleDigest(module)
	must(t, err)
	pin := "@sha256:" + strings.Repeat("e", 64)
	spec := map[string]any{
		"account_id": "111111111111", "region": "us-east-1",
		"bootstrap": map[string]any{
			"bucket_name": "example-state-111111111111-us-east-1-an",
			"roots": map[string]any{
				"foundation": map[string]string{"key": "tooling/foundation.tfstate"},
				"runtime":    map[string]string{"key": "tooling/runtime.tfstate"},
			},
		},
		"foundation": map[string]any{
			"beacon_role_name": "scheduler", "release_table_name": "release-state",
			"worker_repository_name": "tooling/worker",
			"network": map[string]any{"existing": map[string]any{
				"vpc_id":             "vpc-01234567",
				"subnet_ids":         []string{"subnet-12345678", "subnet-12345679"},
				"security_group_ids": []string{"sg-01234567"},
			}},
		},
		"runtime": map[string]any{
			"beacon_role_name": "scheduler", "task_execution_role_name": "pull-images",
			"table_name": "release-state", "cluster_name": "tooling", "service_name": "beacon",
			"beacon_image": "public.ecr.aws/example/beacon" + pin,
			"qualification": map[string]any{
				"project_name": "verify-only", "function_name": "verify-work", "role_name": "verify-role",
			},
		},
		"worker": map[string]string{
			"source": "public.ecr.aws/example/worker" + pin, "tag": "v0.1.0",
		},
		"profiles": map[string]string{
			"bootstrap": "bootstrap", "foundation": "foundation", "foundation_state": "foundation-state",
			"runtime": "runtime", "runtime_state": "runtime-state", "publisher": "publisher",
		},
	}
	outputs := map[string]any{}
	for name, value := range map[string]string{
		"account_id": "111111111111", "region": "us-east-1", "vpc_id": "vpc-01234567",
		"network_mode":          "existing",
		"worker_repository_url": "111111111111.dkr.ecr.us-east-1.amazonaws.com/tooling/worker",
		"worker_repository_arn": "arn:aws:ecr:us-east-1:111111111111:repository/tooling/worker",
	} {
		outputs[name] = map[string]any{"type": "string", "value": value, "sensitive": false}
	}
	outputs["subnet_ids"] = map[string]any{
		"type": []any{"set", "string"}, "value": []string{"subnet-12345679", "subnet-12345678"}, "sensitive": false,
	}
	outputs["security_group_ids"] = map[string]any{
		"type": []any{"list", "string"}, "value": []string{"sg-01234567"}, "sensitive": false,
	}
	fixture := onboardingCLIFixture{module, digest, filepath.Join(dir, "spec.json"), filepath.Join(dir, "outputs.json"), spec, outputs}
	writeOnboardingJSON(t, fixture.specPath, fixture.spec)
	writeOnboardingJSON(t, fixture.outputsPath, fixture.outputs)
	return fixture
}

func writeOnboardingJSON(t *testing.T, path string, data any) {
	t.Helper()
	body, err := json.Marshal(data)
	must(t, err)
	write(t, path, string(body))
}

func (f onboardingCLIFixture) args(phase, out string) []string {
	args := []string{
		"--phase", phase, "--spec", f.specPath, "--module", f.module,
		"--module-sha256", f.digest, "--out", out,
	}
	if phase == "runtime" {
		args = append(args, "--foundation-output", f.outputsPath)
	}
	return args
}

func approvedWorkerReceipt(s releasetooling.OnboardingSpec, _ context.Context, f releasetooling.FoundationOutputs) (releasetooling.ImageReceipt, error) {
	_, digest, _ := strings.Cut(s.Worker.Source, "@")
	return releasetooling.ImageReceipt{
		AccountID: s.AccountID, Region: s.Region, Source: s.Worker.Source, Tag: s.Worker.Tag,
		Digest: digest, Mirror: f.RepositoryURL + "@" + digest,
	}, nil
}

func TestOnboardingCLIPhases(t *testing.T) {
	f := newOnboardingCLIFixture(t)
	checkCLI(t, 0, []string{"service", "onboarding-module-digest", "--module", f.module}, f.digest)
	for _, phase := range []string{"bootstrap", "foundation"} {
		t.Run(phase, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "bundle")
			checkCLI(t, 0, append([]string{"service", "prepare-onboarding"}, f.args(phase, out)...), "Prepared private "+phase)
			root := read(t, filepath.Join(out, "main.tf.json"))
			if !strings.Contains(root, "\"allowed_account_ids\"") {
				t.Fatal("onboarding root lacks provider account allowlist")
			}
			if phase == "bootstrap" {
				if !strings.Contains(read(t, filepath.Join(out, "encryption.tf")), "enforced = true") {
					t.Fatal("bootstrap root lacks enforced state encryption")
				}
			} else if !strings.Contains(root, "\"key\": \"tooling/foundation.tfstate\"") ||
				!strings.Contains(root, "\"use_lockfile\": true") {
				t.Fatal("foundation root lacks native locking on its reviewed state key")
			}
		})
	}
}

func TestPrepareOnboardingRuntimeWithVerifiedMirror(t *testing.T) {
	f := newOnboardingCLIFixture(t)
	out := filepath.Join(t.TempDir(), "bundle")
	verifications := 0
	verify := func(spec releasetooling.OnboardingSpec, ctx context.Context, found releasetooling.FoundationOutputs) (releasetooling.ImageReceipt, error) {
		verifications++
		return approvedWorkerReceipt(spec, ctx, found)
	}
	must(t, prepareToolingOnboarding(context.Background(), f.args("runtime", out), &bytes.Buffer{}, &bytes.Buffer{}, verify))
	if verifications != 1 {
		t.Fatalf("expected one live receipt verification, got %d", verifications)
	}
	var result struct {
		Module    map[string]map[string]json.RawMessage `json:"module"`
		Terraform json.RawMessage                       `json:"terraform"`
		Provider  json.RawMessage                       `json:"provider"`
		Output    json.RawMessage                       `json:"output"`
	}
	must(t, record.Read(filepath.Join(out, "main.tf.json"), &result))
	tooling := result.Module["tooling"]
	expected := `"111111111111.dkr.ecr.us-east-1.amazonaws.com/tooling/worker@sha256:` + strings.Repeat("e", 64) + `"`
	if string(tooling["worker_image"]) != expected || string(tooling["projects"]) != "{}" ||
		!strings.Contains(string(tooling["qualification"]), "verify-only") {
		t.Fatal("qualification runtime must carry the verified image, isolated check, and no ordinary projects")
	}
	var receipt struct {
		Enrollment   onboardingRuntimeReview `json:"enrollment"`
		Format       string                  `json:"format"`
		Phase        string                  `json:"phase"`
		AccountID    string                  `json:"account_id"`
		Region       string                  `json:"region"`
		ModuleDigest string                  `json:"module_sha256"`
	}
	must(t, record.Read(filepath.Join(out, "onboarding-review.json"), &receipt))
	if receipt.Enrollment.WorkerMirror.Mirror != strings.Trim(expected, "\"") {
		t.Fatal("the runtime review omitted the verified manifest pin")
	}
}

func TestOnboardingRuntimeRejectsUnboundInputsBeforeVerification(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*onboardingCLIFixture)
		message string
	}{
		{"sensitive output", func(f *onboardingCLIFixture) {
			f.outputs["region"].(map[string]any)["sensitive"] = true
		}, "sensitive foundation output region"},
		{"incorrect output type", func(f *onboardingCLIFixture) {
			f.outputs["region"].(map[string]any)["type"] = []any{"list", "string"}
		}, "foundation output region"},
		{"changed existing subnet", func(f *onboardingCLIFixture) {
			f.outputs["subnet_ids"].(map[string]any)["value"] = []string{"subnet-12345679", "subnet-12345680"}
		}, "approved customer network IDs"},
		{"wrong account", func(f *onboardingCLIFixture) {
			f.outputs["account_id"].(map[string]any)["value"] = "555555555555"
		}, "reviewed account"},
		{"mismatched table", func(f *onboardingCLIFixture) {
			f.spec["runtime"].(map[string]any)["table_name"] = "other-release-state"
		}, "release_table_name"},
		{"runtime worker override", func(f *onboardingCLIFixture) {
			f.spec["runtime"].(map[string]any)["worker_image"] = "other-image"
		}, "derived runtime field worker_image"},
		{"overlapping qualification worker role", func(f *onboardingCLIFixture) {
			f.spec["runtime"].(map[string]any)["qualification"].(map[string]any)["role_name"] = "Scheduler"
		}, "distinct worker role"},
		{"ordinary worker without enrollment", func(f *onboardingCLIFixture) {
			f.spec["runtime"].(map[string]any)["projects"] = map[string]any{
				"ordinary": map[string]any{"function_name": "ordinary-worker", "role_name": "ordinary-role"},
			}
		}, "requires --platform"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			f := newOnboardingCLIFixture(t)
			tt.mutate(&f)
			writeOnboardingJSON(t, f.outputsPath, f.outputs)
			writeOnboardingJSON(t, f.specPath, f.spec)
			out := filepath.Join(t.TempDir(), "bundle")
			verificationCalled := false
			verify := func(releasetooling.OnboardingSpec, context.Context, releasetooling.FoundationOutputs) (releasetooling.ImageReceipt, error) {
				verificationCalled = true
				return releasetooling.ImageReceipt{}, fmt.Errorf("unexpected live verification")
			}
			err := prepareToolingOnboarding(context.Background(), f.args("runtime", out), &bytes.Buffer{}, &bytes.Buffer{}, verify)
			if err == nil || !strings.Contains(err.Error(), tt.message) || verificationCalled {
				t.Fatalf("expected %s before verification, got %v (called %t)", tt.message, err, verificationCalled)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatalf("invalid runtime produced a bundle: %v", err)
			}
		})
	}
}

func TestOnboardingRuntimeRejectsDifferentVerifiedDigest(t *testing.T) {
	f := newOnboardingCLIFixture(t)
	out := filepath.Join(t.TempDir(), "bundle")
	verify := func(s releasetooling.OnboardingSpec, ctx context.Context, found releasetooling.FoundationOutputs) (releasetooling.ImageReceipt, error) {
		receipt, _ := approvedWorkerReceipt(s, ctx, found)
		receipt.Digest = "sha256:" + strings.Repeat("a", 64)
		return receipt, nil
	}
	err := prepareToolingOnboarding(context.Background(), f.args("runtime", out), &bytes.Buffer{}, &bytes.Buffer{}, verify)
	if err == nil || !strings.Contains(err.Error(), "receipt differs") {
		t.Fatalf("expected rejection of unplanned mirror digest, got %v", err)
	}
}

func TestOnboardingMirrorWorkerReceipt(t *testing.T) {
	f := newOnboardingCLIFixture(t)
	var out bytes.Buffer
	must(t, mirrorToolingWorker(context.Background(), []string{"--spec", f.specPath, "--foundation-output", f.outputsPath}, &out, &bytes.Buffer{}, approvedWorkerReceipt))
	var receipt releasetooling.ImageReceipt
	must(t, json.Unmarshal(out.Bytes(), &receipt))
	if receipt.Tag != "v0.1.0" || !strings.HasSuffix(receipt.Mirror, "@sha256:"+strings.Repeat("e", 64)) {
		t.Fatal("missing verified release receipt")
	}
}

func TestOnboardingMatchesOrdinaryPlatformEnrollment(t *testing.T) {
	f := newOnboardingCLIFixture(t)
	platform := newFixture(t).platform
	runtime := f.spec["runtime"].(map[string]any)
	runtime["projects"] = map[string]any{
		"forecast": map[string]any{"function_name": "forecast-worker", "role_name": "forecast-worker-role"},
	}
	writeOnboardingJSON(t, f.specPath, f.spec)
	out := filepath.Join(t.TempDir(), "bundle")
	args := append(f.args("runtime", out), "--platform", platform)
	must(t, prepareToolingOnboarding(context.Background(), args, &bytes.Buffer{}, &bytes.Buffer{}, approvedWorkerReceipt))
	review := read(t, filepath.Join(out, "onboarding-review.json"))
	if !strings.Contains(review, "\"platform_enrollment\"") || !strings.Contains(review, "\"forecast\"") {
		t.Fatal("runtime did not retain its registered ordinary project and route review")
	}

	runtime["qualification"].(map[string]any)["project_name"] = "docs"
	writeOnboardingJSON(t, f.specPath, f.spec)
	out = filepath.Join(t.TempDir(), "bundle")
	args = append(f.args("runtime", out), "--platform", platform)
	if err := prepareToolingOnboarding(context.Background(), args, &bytes.Buffer{}, &bytes.Buffer{}, approvedWorkerReceipt); err == nil ||
		!strings.Contains(err.Error(), "independent of ordinary release projects") {
		t.Fatalf("qualification name overlaps a registered platform project: %v", err)
	}
}

func TestOnboardingPreflightReceipt(t *testing.T) {
	f := newOnboardingCLIFixture(t)
	checkCLI(t, 0, []string{"service", "--help"}, "onboarding-preflight")
	var out bytes.Buffer
	preflight := func(spec releasetooling.OnboardingSpec, _ context.Context, phase string) (releasetooling.PreflightReceipt, error) {
		return releasetooling.PreflightReceipt{
			Phase: phase, AccountID: spec.AccountID, Region: spec.Region,
			StateKey: "tooling/runtime.tfstate", StateLockKey: "tooling/runtime.tfstate.tflock",
		}, nil
	}
	args := []string{"--phase", "runtime", "--spec", f.specPath}
	must(t, preflightToolingOnboarding(context.Background(), args, &out, &bytes.Buffer{}, preflight))
	var receipt releasetooling.PreflightReceipt
	must(t, json.Unmarshal(out.Bytes(), &receipt))
	if receipt.Phase != "runtime" || receipt.StateLockKey != "tooling/runtime.tfstate.tflock" {
		t.Fatalf("invalid preflight receipt %#v", receipt)
	}
}
