package bucketengine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRegistryExecutionRoot(t *testing.T) {
	// v0.6.0's backend, provider, role session and inputs stay in Core.
	settings, _, _ := bytes.Cut(module, []byte("resource "))
	if !bytes.HasPrefix(registryRoot, settings) {
		t.Fatal("registry caller changed the original execution settings")
	}
	root := string(registryRoot)
	if !strings.Contains(root, `source  = "`+RegistrySource+`"`) || !strings.Contains(root, `version = "`+RegistryVersion+`"`) || strings.Count(root, "moved {") != 6 {
		t.Fatal("incomplete registry module call or address moves")
	}
	for _, base := range addresses {
		if !strings.Contains(root, "moved {\n  from = "+base+"\n  to   = "+childLayout.address(base)+"\n}") {
			t.Fatal("missing exact address move for", base)
		}
	}
}

const testManifest = `{"Modules":[{"Key":"","Source":"","Dir":"."},{"Key":"private_bucket","Source":"` + RegistrySource + `","Version":"` + RegistryVersion + `","Dir":"` + moduleDir + `"}]}`

func TestInstalledModuleCheckedBeforeExecution(t *testing.T) {
	dir := t.TempDir()
	installed := filepath.Join(dir, moduleDir)
	if err := os.MkdirAll(installed, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(dir, ".terraform/modules/modules.json")
	write := func(path, contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write(manifest, testManifest)
	main := filepath.Join(installed, "main.tf")
	write(main, "reviewed")
	digest, err := treeDigest(installed)
	if err != nil {
		t.Fatal(err)
	}
	r := run{dir: dir, registryDigest: digest, env: []string{"HOME=" + dir}}
	write(filepath.Join(dir, "tofu"), "#!/bin/sh\nprintf '%s' \"$1\"")
	for _, command := range []string{"init", "import", "plan", "apply"} {
		output, err := r.tofu(t.Context(), command)
		if err != nil || string(output) != command {
			t.Fatalf("%s: %s, %v", command, output, err)
		}
		write(main, "changed")
		output, err = r.tofu(t.Context(), command)
		if err == nil || !strings.Contains(err.Error(), "checksum mismatch") || len(output) != 0 {
			t.Fatalf("executed %s after modification: %s, %v", command, output, err)
		}
		write(main, "reviewed")
	}
	for _, extra := range []string{"override.tf.json", ".extra"} {
		path := filepath.Join(installed, extra)
		write(path, "")
		if verifyRegistry(dir, digest) == nil {
			t.Fatal("accepted additional file", extra)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(installed, "module.tf")
	if err := os.Symlink(main, link); err != nil {
		t.Fatal(err)
	}
	if _, err := treeDigest(installed); err == nil {
		t.Fatal("hashed module symlink")
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	for _, wrong := range []string{
		strings.Replace(testManifest, RegistrySource, "another/module/aws", 1),
		strings.Replace(testManifest, RegistryVersion, "9.9.9", 1),
		strings.Replace(testManifest, moduleDir, "../private_bucket", 1),
		strings.Replace(testManifest, `{"Key":"","Source":"","Dir":"."},`, "", 1),
		strings.Replace(testManifest, `"Modules":[`, `"Modules":[{"Key":"","Source":"","Dir":"."},`, 1),
		strings.Replace(testManifest, `"Modules":[`, `"Modules":[{"Key":"private_bucket.other"},`, 1),
	} {
		write(manifest, wrong)
		if verifyRegistry(dir, digest) == nil {
			t.Fatalf("accepted a different manifest: %s", wrong)
		}
	}
}

func TestRegistryAddressPlans(t *testing.T) {
	type change struct {
		Address  string `json:"address"`
		Previous string `json:"previous_address,omitempty"`
		Change   struct {
			Actions []string `json:"actions"`
		} `json:"change"`
	}
	plan := func(changes []change) []byte {
		data, err := json.Marshal(map[string]any{"format_version": "1.2", "resource_changes": changes})
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	var moves []change
	for _, base := range addresses {
		c := change{Address: childLayout.address(base), Previous: base}
		c.Change.Actions = []string{"no-op"}
		moves = append(moves, c)
	}
	if err := childLayout.checkPlan(plan(moves), true, true); err != nil {
		t.Fatal(err)
	}
	if rootLayout.checkPlan(plan(moves), true, true) == nil || childLayout.checkPlan(plan(moves), true, false) == nil {
		t.Fatal("accepted unrequested migration")
	}
	for _, action := range [][]string{{"update"}, {"create"}, {"delete"}, {"delete", "create"}} {
		changes := slices.Clone(moves)
		changes[4].Change.Actions = action
		if childLayout.checkPlan(plan(changes), true, true) == nil {
			t.Fatal("moving with", action)
		}
	}
	for _, previous := range []string{"", addresses[1], childLayout.address(addresses[0])} {
		changes := slices.Clone(moves)
		changes[0].Previous = previous
		if childLayout.checkPlan(plan(changes), true, true) == nil {
			t.Fatal("accepted wrong previous address", previous)
		}
	}
	for _, wrong := range []string{addresses[0], "module.other." + addresses[0], childLayout.address(addresses[1])} {
		changes := slices.Clone(moves)
		changes[0].Address = wrong
		if childLayout.checkPlan(plan(changes), true, true) == nil {
			t.Fatal("accepted wrong destination", wrong)
		}
	}
	for _, present := range []bool{false, true} {
		changes := slices.Clone(moves)
		for i := range changes {
			changes[i].Previous = ""
			if !present {
				changes[i].Change.Actions = []string{"create"}
			}
		}
		if err := childLayout.checkPlan(plan(changes), present, false); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRegistryAddressState(t *testing.T) {
	i := testIntent()
	type object = map[string]any
	resources := func(l layout) []object {
		var rr []object
		for _, base := range addresses {
			rr = append(rr, object{"address": l.address(base), "values": object{"bucket": i.PhysicalName, "id": i.PhysicalName, "tags": map[string]string{"JAWSBinding": i.BindingID}}})
		}
		return rr
	}
	child := func(fields object) object {
		return object{"child_modules": []object{fields}}
	}
	for _, tc := range []struct {
		name                            string
		root                            object
		permitRoot, permitChild, moving bool
	}{
		{"complete original", object{"resources": resources(rootLayout)}, true, true, true},
		{"partial original", object{"resources": resources(rootLayout)[:2]}, true, false, false},
		{"duplicate", object{"resources": append(resources(rootLayout), resources(rootLayout)[0])}, false, false, false},
		{"expected child", child(object{"address": childName, "resources": resources(childLayout)}), false, true, false},
		{"another child", child(object{"address": "module.other", "resources": resources(childLayout)}), false, false, false},
		{"relabelled resource", child(object{"address": childName, "resources": resources(rootLayout)}), false, false, false},
		{"nested module", child(object{"address": childName, "child_modules": []object{{}}}), false, false, false},
		{"multiple layouts", object{"resources": resources(rootLayout), "child_modules": []object{{"address": childName}}}, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, _ := json.Marshal(object{"format_version": "1.0", "values": object{"root_module": tc.root}})
			old, err := rootLayout.checkState(data, i)
			if (err == nil && old.tracked) != tc.permitRoot {
				t.Fatalf("original root: %+v %v", old, err)
			}
			newState, err := childLayout.checkState(data, i)
			if (err == nil && newState.tracked) != tc.permitChild || newState.moving != tc.moving {
				t.Fatalf("registry root: %+v %v", newState, err)
			}
		})
	}
}

func TestRegistryCreateConflictAddress(t *testing.T) {
	const message = "creating S3 Bucket (results): operation error S3: CreateBucket, https response error StatusCode: 409, RequestID: EXAMPLE, HostID: example=, BucketAlreadyExists: unavailable"
	for _, l := range []layout{rootLayout, childLayout} {
		output := []byte(fmt.Sprintf(`{"type":"diagnostic","diagnostic":{"severity":"error","address":%q,"summary":%q}}`, l.address(addresses[0]), message))
		err := childLayout.applyError(output, errors.New("apply failed"), "results", true)
		if errors.Is(err, ErrNameTaken) != (l == childLayout) {
			t.Fatalf("unexpected conflict classification: %v", err)
		}
	}
}

// Exercise the production archive verifier, module downloader, content check,
// provider lock and calling root against the actual registry. The mock provider
// allows the plan check without access to a customer account or its state.
func TestPublishedRegistryInstallation(t *testing.T) {
	archive := os.Getenv("JAWS_TEST_TOFU_ARCHIVE")
	if archive == "" {
		t.Skip("set JAWS_TEST_TOFU_ARCHIVE to the pinned official ZIP to verify the published module online")
	}
	e, err := New(Config{TofuPath: archive, ToolingAccount: "444455556666", StateBucket: "example-state", StateRegion: "us-west-2"})
	if err != nil {
		t.Fatal(err)
	}
	e, err = e.WithBackend("example-state", "us-west-2", "", RegistryDigest)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	r, err := e.installRoot(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	r.env = []string{"HOME=" + dir, "PATH=" + dir, "AWS_EC2_METADATA_DISABLED=true"}
	if err := os.CopyFS(filepath.Join(dir, "tests"), os.DirFS("registry/tests")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.tofu(t.Context(), "init", "-backend=false", "-lockfile=readonly", "-no-color", "-input=false"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.tofu(t.Context(), "validate", "-no-color"); err != nil {
		t.Fatal(err)
	}
	out, err := r.tofu(t.Context(), "test", "-json", "-verbose")
	if err != nil {
		t.Fatalf("registry caller plan: %v\n%s", err, out)
	}
	checkRegistryPlans(t, out)
}

func checkRegistryPlans(t *testing.T, out []byte) {
	t.Helper()
	i := testIntent()
	i.PhysicalName, i.Prefix = "results", "data/"
	count := 0
	for _, line := range bytes.Split(out, []byte("\n")) {
		var event struct {
			Type string
			Plan json.RawMessage `json:"test_plan"`
		}
		if len(line) == 0 {
			continue
		}
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatal(err)
		}
		if event.Type == "test_plan" {
			if err := childLayout.checkPlan(event.Plan, false, false); err != nil {
				t.Fatalf("production plan check: %v", err)
			}
			if count == 1 {
				i.ReaderRole = "arn:aws:iam::111122223333:role/reader"
			}
			if err := checkPlannedPolicy(event.Plan, i); err != nil {
				t.Fatalf("plan %d: %v", count, err)
			}
			count++
		}
	}
	if count != 2 {
		t.Fatalf("expected both the original and reader plans, got %d", count)
	}
}

func TestConflictReleaseRequiresEmptyExpectedChild(t *testing.T) {
	empty := `{"format_version":"1.0","values":{"root_module":{"child_modules":[{"address":"module.private_bucket"}]}}}`
	if err := childLayout.checkEmptyState([]byte(empty)); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		strings.Replace(empty, childName, "module.other", 1),
		strings.Replace(empty, `"address":`, `"resources":[{}],"address":`, 1),
		strings.Replace(empty, `"address":`, `"child_modules":[{}],"address":`, 1),
	} {
		if childLayout.checkEmptyState([]byte(invalid)) == nil {
			t.Fatal("unexpected state accepted for release")
		}
	}
	if rootLayout.checkEmptyState([]byte(empty)) == nil {
		t.Fatal("legacy release accepted child state")
	}
}
