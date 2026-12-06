package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Jaws-Platform/core/internal/provider/bucketengine"
	"github.com/Jaws-Platform/core/internal/record"
	"github.com/Jaws-Platform/core/internal/workload/bucket"
)

const reportsReader = "arn:aws:iam::333333333333:role/reports/reader"

func (f *bucketFixture) setBucketReader(t *testing.T, reader, digest string) {
	t.Helper()
	var op bucketOperator
	must(t, record.Read(f.operator, &op))
	target := op.Targets["reports"]["prod"]
	target.ReaderRole, target.NewBucketModule = reader, digest
	op.Targets["reports"]["prod"] = target
	data, err := json.Marshal(op)
	must(t, err)
	write(t, f.operator, string(data))
}

func TestBucketReaderRequiresReviewedModule(t *testing.T) {
	f := newBucketFixture(t)
	for _, digest := range []string{"", bucketengine.LegacyRegistryDigest, "unreviewed"} {
		f.setBucketReader(t, reportsReader, digest)
		for _, command := range []string{"bootstrap", "preview"} {
			if _, err := f.call(command, "results", ""); err == nil || !strings.Contains(err.Error(), "reader_role") {
				t.Fatalf("%s accepted reader with module %q: %v", command, digest, err)
			}
		}
	}
	if len(f.engine.probes) != 0 || f.engine.preflights != 0 || f.usage(t) != 0 {
		t.Fatal("unsupported module reached name selection, preflight or reservation")
	}

	b := bucket.Binding{ID: "generation", ReaderRole: reportsReader, InitialModule: bucketengine.RegistryDigest}
	op := bucketOperator{QualifiedModules: map[string]string{b.ID: bucketengine.LegacyRegistryDigest}}
	if _, err := op.registryModule(b); err == nil {
		t.Fatal("qualification downgraded a reader binding")
	}
	b.InitialModule = bucketengine.LegacyRegistryDigest
	op.QualifiedModules[b.ID] = bucketengine.RegistryDigest
	if _, err := op.registryModule(b); err == nil {
		t.Fatal("qualification retrofitted a reader onto an older generation")
	}
}

func TestBucketReaderRoleBoundaries(t *testing.T) {
	f := newBucketFixture(t)
	var op bucketOperator
	must(t, record.Read(f.operator, &op))
	target := op.Targets["reports"]["prod"]
	for _, invalid := range []string{"invalid", "arn:aws:iam::111111111111:role/reader", target.DataRole, target.ProvisionRole, target.RecoveryRole} {
		target.ReaderRole = invalid
		if err := target.validate(target.Account, "111111111111"); err == nil {
			t.Fatalf("invalid reader accepted: %q", invalid)
		}
	}
	target.ReaderRole = reportsReader
	must(t, target.validate(target.Account, "111111111111"))
	op.Targets["reports"]["prod"] = target
	must(t, op.checkDataRoles())
	target.DataRole = ""
	if err := target.validateAdopted(target.Account, "111111111111"); err == nil {
		t.Fatal("adoption accepted a new reader")
	}
	for _, other := range []bucketTarget{
		{ReaderRole: reportsReader}, {DataRole: reportsReader},
		{ProvisionRole: reportsReader}, {RecoveryRole: reportsReader},
	} {
		op.Targets["cost-reports"]["prod"] = other
		if err := op.checkDataRoles(); err == nil {
			t.Fatalf("shared reader accepted: %+v", other)
		}
	}
	delete(op.Targets, "cost-reports")
	op.Targets["reports"]["dev"] = bucketTarget{DataRole: reportsReader}
	if err := op.checkDataRoles(); err == nil {
		t.Fatal("reader can write through another target")
	}
}

func TestBucketReaderApprovalAndReservation(t *testing.T) {
	exerciseBucketReader(t, newBucketFixture(t))
}

func exerciseBucketReader(t *testing.T, f *bucketFixture) {
	t.Helper()
	f.setBucketReader(t, reportsReader, bucketengine.RegistryDigest)
	path, p := f.preview(t, "results")
	assertRegistryPlan(t, p)
	if p.Binding.ReaderRole != reportsReader || intent(p.Binding).ReaderRole != reportsReader {
		t.Fatal("reader missing from saved plan or provider intent")
	}
	sig := f.sign(t, p)
	for _, reader := range []string{"", reportsReader + "-changed"} {
		f.setBucketReader(t, reader, bucketengine.RegistryDigest)
		f.requireApprovalHold(t, path, sig, "preview again")
		f.setBucketReader(t, reportsReader, bucketengine.RegistryDigest)
		tampered := p
		tampered.Binding.ReaderRole = reader
		f.requireApprovalHold(t, path, f.sign(t, tampered), "approval required")
	}
	f.engine.interrupt = true
	if _, err := f.call("apply", "results", path, "--signature", sig); err == nil || !strings.Contains(err.Error(), "lost create response") {
		t.Fatalf("expected interrupted creation, got %v", err)
	}
	checkRow := func(status string) {
		t.Helper()
		r, err := f.ledger.Lookup(t.Context(), "reports", bucket.Kind, "results")
		must(t, err)
		if r == nil || r.Binding != p.Binding || r.Status != status || f.usage(t) != 1 {
			t.Fatalf("expected one %s reservation recording the approved reader, got %+v", status, r)
		}
	}
	checkRow(bucket.InFlight)
	f.setBucketReader(t, reportsReader+"-changed", bucketengine.RegistryDigest)
	if _, err := f.call("apply", "results", path, "--signature", sig); err == nil || !strings.Contains(err.Error(), "reconciliation") || f.engine.ensures != 1 {
		t.Fatalf("changed reader reached the interrupted reservation: %v", err)
	}
	checkRow(bucket.InFlight)
	// Changing defaults must never select a legacy module for a retry.
	f.setBucketReader(t, reportsReader, bucketengine.LegacyRegistryDigest)
	_, retry := f.preview(t, "results")
	if retry != p {
		t.Fatal("retry changed the approved reader or module")
	}
	out, err := f.call("apply", "results", path, "--signature", sig)
	must(t, err)
	if !strings.Contains(out, reportsReader) {
		t.Fatal("apply receipt omitted reader")
	}
	checkRow(bucket.Ready)
	f.setBucketReader(t, "", bucketengine.RegistryDigest)
	if _, err := f.call("preview", "results", ""); err == nil || !strings.Contains(err.Error(), "reconciliation") {
		t.Fatalf("ready binding lost reader without reconciliation: %v", err)
	}
}

func TestBucketLegacyRegistryPlan(t *testing.T) {
	const original = "d4cbcb75403ee9b8810fdad0eedea95b622478808f05b9c7fc1d369a0c5fecd4"
	f := newBucketFixture(t)
	f.setBucketReader(t, "", original)
	path, p := f.preview(t, "results")
	if p.Module != original || p.ModuleSource != bucketengine.RegistrySource || p.ModuleCommit != "6a0cea71390a78f634f25cd407538621d25de87f" ||
		p.ModuleVersion != "0.1.0" || strings.Contains(read(t, path), "reader_role") {
		t.Fatalf("legacy preview changed: %+v", p)
	}
	_, err := f.call("apply", "results", path, "--signature", f.sign(t, p))
	must(t, err)
	f.setBucketReader(t, "", bucketengine.RegistryDigest)
	_, again := f.preview(t, "results")
	if again != p {
		t.Fatal("legacy registry generation changed after a new release")
	}
	f.setBucketReader(t, reportsReader, bucketengine.RegistryDigest)
	if _, err := f.call("preview", "results", ""); err == nil || !strings.Contains(err.Error(), "reconciliation") {
		t.Fatalf("reader added to legacy registry generation: %v", err)
	}
}
