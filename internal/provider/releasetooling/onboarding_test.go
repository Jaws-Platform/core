package releasetooling

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testSpec() OnboardingSpec {
	return OnboardingSpec{
		AccountID: "111122223333", Region: "us-east-1",
		Bootstrap: map[string]any{
			"bucket_name": "example-state-111122223333-us-east-1-an",
			"roots": map[string]any{
				"foundation": map[string]any{"key": "tooling/foundation.tfstate"},
				"runtime":    map[string]any{"key": "tooling/runtime.tfstate"},
			},
		},
		Profiles:   map[string]string{"bootstrap": "owner", "foundation": "network", "foundation_state": "network-state"},
		Foundation: map[string]any{"worker_repository_name": "example/worker"},
	}
}

func TestOnboardingBundleSnapshotsReviewedModule(t *testing.T) {
	dir := t.TempDir()
	module := filepath.Join(dir, "source")
	if err := os.MkdirAll(filepath.Join(module, "modules/foundation"), 0700); err != nil {
		t.Fatal(err)
	}
	from := filepath.Join(module, "modules/foundation/main.tf")
	if err := os.WriteFile(from, []byte("# reviewed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	sum, err := ModuleDigest(module)
	if err != nil {
		t.Fatal(err)
	}
	spec := testSpec()
	out := filepath.Join(dir, "foundation")
	source := ModuleSource{Directory: module, Digest: sum}
	inputs := map[string]any{"tags": map[string]any{"label": "${file(\"secret\")}", "list": []any{"%{ if true }"}}}
	if err := spec.PrepareOnboarding(context.Background(), "foundation", out, source, inputs, nil); err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(filepath.Join(out, "main.tf.json"))
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(text, &root); err != nil {
		t.Fatal(err)
	}
	for key, expected := range map[string][]string{
		"module":    {"./module/modules/foundation", "$${file", "%%{ if true }"},
		"terraform": {"network-state", "tooling/foundation.tfstate", "use_lockfile", spec.AccountID},
		"provider":  {"network", spec.Region, spec.AccountID},
	} {
		for _, want := range expected {
			if !strings.Contains(string(root[key]), want) {
				t.Errorf("missing %q in %s", want, root[key])
			}
		}
	}
	if err := os.WriteFile(from, []byte("# tampered\n"), 0600); err != nil {
		t.Fatal(err)
	}
	wrong := filepath.Join(dir, "tampered")
	if err := spec.PrepareOnboarding(context.Background(), "foundation", wrong, source, inputs, nil); err == nil {
		t.Fatal("accepted modified module")
	}
	if _, err := os.Stat(wrong); !os.IsNotExist(err) {
		t.Errorf("unverified root became visible: %v", err)
	}
	frozen, err := os.ReadFile(filepath.Join(out, "module/modules/foundation/main.tf"))
	if err != nil || string(frozen) != "# reviewed\n" {
		t.Fatalf("original snapshot changed: %q, %v", frozen, err)
	}
}

func TestVerifyExistingFoundationRequiresApprovedIDs(t *testing.T) {
	s := testSpec()
	s.Foundation["network"] = map[string]any{"existing": map[string]any{
		"vpc_id": "vpc-11111111", "subnet_ids": []any{"subnet-11111111", "subnet-22222222"}, "security_group_ids": []any{"sg-11111111"},
	}}
	f := FoundationOutputs{
		AccountID: s.AccountID, Region: s.Region, VPCID: "vpc-11111111", NetworkMode: "existing",
		SubnetIDs: []string{"subnet-22222222", "subnet-11111111"}, SecurityGroupIDs: []string{"sg-11111111"},
		RepositoryURL: "111122223333.dkr.ecr.us-east-1.amazonaws.com/example/worker",
		RepositoryARN: "arn:aws:ecr:us-east-1:111122223333:repository/example/worker",
	}
	if err := s.VerifyFoundation(f); err != nil {
		t.Fatal(err)
	}
	f.SubnetIDs[0] = "subnet-44444444"
	if err := s.VerifyFoundation(f); err == nil {
		t.Fatal("substituted same-account subnet was accepted")
	}
}
