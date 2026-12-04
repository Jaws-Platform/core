package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Jaws-Platform/core/internal/provider/bucketengine"
	"github.com/Jaws-Platform/core/internal/record"
	"github.com/Jaws-Platform/core/internal/workload/bucket"
)

func TestBucketRegistrySelectionRequiresReview(t *testing.T) {
	f := newBucketFixture(t)
	var op bucketOperator
	must(t, record.Read(f.operator, &op))
	save := func() {
		t.Helper()
		data, err := json.Marshal(op)
		must(t, err)
		write(t, f.operator, string(data))
	}
	path, original := f.preview(t, "results")
	_, err := f.call("apply", "results", path, "--signature", f.sign(t, original))
	must(t, err)

	// A new-allocation default never changes an installed generation.
	target := op.Targets["reports"]["prod"]
	target.NewBucketModule = bucketengine.RegistryDigest
	op.Targets["reports"]["prod"] = target
	save()
	oldPath, old := f.preview(t, "results")
	if old != original || old.Module != moduleDigest || old.ModuleSource != "" {
		t.Fatal("original binding or module changed without qualification")
	}
	op.QualifiedModules = map[string]string{old.Binding.ID: "unreviewed"}
	save()
	if _, err := f.call("preview", "results", ""); err == nil {
		t.Fatal("unknown qualified digest was accepted")
	}
	op.QualifiedModules[old.Binding.ID] = bucketengine.RegistryDigest
	save()
	_, err = f.call("apply", "results", oldPath, "--signature", f.sign(t, old))
	if err == nil || !strings.Contains(err.Error(), "preview again") {
		t.Fatalf("original approval accepted after a pin change: %v", err)
	}
	newPath, next := f.preview(t, "results")
	assertRegistryPlan(t, next)
	if next.Binding != old.Binding || next.StateBucket != old.StateBucket || next.StateRegion != old.StateRegion || next.StateKMSKey != old.StateKMSKey || f.usage(t) != 1 {
		t.Fatal("reselecting module changed binding, quota or backend")
	}
	_, err = f.call("apply", "results", newPath, "--signature", f.sign(t, old))
	if err == nil || !strings.Contains(err.Error(), "approval required") {
		t.Fatalf("old signature authorized a different module: %v", err)
	}
	_, err = f.call("apply", "results", newPath, "--signature", f.sign(t, next))
	must(t, err)
}

func TestBucketNewAllocationKeepsReviewedModule(t *testing.T) {
	f := newBucketFixture(t)
	var op bucketOperator
	must(t, record.Read(f.operator, &op))
	target := op.Targets["reports"]["prod"]
	target.NewBucketModule = bucketengine.RegistryDigest
	op.Targets["reports"]["prod"] = target
	data, err := json.Marshal(op)
	must(t, err)
	write(t, f.operator, string(data))
	path, p := f.preview(t, "results")
	assertRegistryPlan(t, p)
	if p.Binding.InitialModule != p.Module {
		t.Fatal("new allocation did not bind its reviewed module")
	}
	_, err = f.call("apply", "results", path, "--signature", f.sign(t, p))
	must(t, err)
	target.NewBucketModule = ""
	op.Targets["reports"]["prod"] = target
	data, err = json.Marshal(op)
	must(t, err)
	write(t, f.operator, string(data))
	_, retry := f.preview(t, "results")
	if retry != p {
		t.Fatal("changing the target default redirected an existing registry generation")
	}
}

func assertRegistryPlan(t *testing.T, p bucket.Plan) {
	t.Helper()
	if p.Module == "" || p.Module != bucketengine.RegistryDigest || p.ModuleSource != bucketengine.RegistrySource || p.ModuleVersion != bucketengine.RegistryVersion || p.ModuleCommit != bucketengine.RegistryCommit {
		t.Fatalf("reviewed plan omitted the qualified registry release: %+v", p)
	}
}
