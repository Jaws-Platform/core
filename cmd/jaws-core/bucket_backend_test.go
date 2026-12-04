package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Jaws-Platform/core/internal/workload/bucket"
)

func TestLegacyBackendRequiresArchivedBinding(t *testing.T) {
	const tooling = "111111111111"
	const table = "arn:aws:dynamodb:us-east-1:111111111111:table/provisioning"
	const id = "0123456789abcdef0123456789abcdef"
	b := bucket.Binding{ID: id, Project: "reports", Kind: bucket.Kind, Name: "results", PhysicalName: "jaws-0123456789abcdef0123456789abcdef0123456789abcdef"}
	original := bucket.Plan{
		Format: "jaws.private-bucket.v1", Action: "ensure", Module: legacyBucketModule, Binding: b, Table: table,
		ToolingAccount: tooling, StateBucket: "original-state", StateRegion: "us-east-1",
		StateKMSKey: "arn:aws:kms:us-east-1:111111111111:key/fixture",
	}
	op := bucketOperator{StateBucket: "new-state", StateRegion: "us-west-2", Table: table}
	if _, err := op.recordedBackend(b, tooling); err == nil {
		t.Fatal("missing archive redirected to current operator backend")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "original-plan.json")
	op.LegacyPlans = map[string]string{id: filepath.Base(path)}
	save := func(p bucket.Plan) {
		t.Helper()
		data, err := json.Marshal(p)
		must(t, err)
		must(t, os.WriteFile(path, data, 0600))
	}
	for _, tc := range []struct {
		name string
		edit func(*bucket.Plan)
	}{
		{"other binding", func(p *bucket.Plan) { p.Binding.ID = "different" }},
		{"different module", func(p *bucket.Plan) { p.Module = moduleDigest }},
		{"other recovery role", func(p *bucket.Plan) { p.Binding.RecoveryRole = "changed" }},
		{"other table", func(p *bucket.Plan) { p.Table += "-changed" }},
		{"other tooling", func(p *bucket.Plan) { p.ToolingAccount = "999999999999" }},
		{"missing backend", func(p *bucket.Plan) { p.StateBucket = "" }},
		{"different action", func(p *bucket.Plan) { p.Action = "retain" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := original
			tc.edit(&p)
			save(p)
			op.bindLegacyPlans(filepath.Join(dir, "operator.json"))
			if _, err := op.recordedBackend(b, tooling); err == nil {
				t.Fatalf("accepted %s", tc.name)
			}
		})
	}
	save(original)
	op.bindLegacyPlans(filepath.Join(dir, "operator.json"))
	want := bucketBackend{original.StateBucket, original.StateRegion, original.StateKMSKey}
	backend, err := op.recordedBackend(b, tooling)
	if err != nil || backend != want {
		t.Fatalf("backend = %+v, err = %v", backend, err)
	}
	// The provider must see the same snapshot the planner reviewed.
	other := original
	other.StateBucket = "different-state"
	save(other)
	backend, err = op.recordedBackend(b, tooling)
	if err != nil || backend != want {
		t.Fatalf("backend changed after review: %+v, %v", backend, err)
	}
	b.StateRegion = "us-west-2"
	if _, err := op.recordedBackend(b, tooling); err == nil {
		t.Fatal("incomplete modern binding treated as legacy")
	}
}
