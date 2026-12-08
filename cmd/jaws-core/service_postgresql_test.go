package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Jaws-Platform/core/internal/record"
)

const postgresqlExample = "../../examples/release-tooling/postgresql-operator.json"

func TestPreparePausedPostgreSQLTooling(t *testing.T) {
	fixture := ownerFixture(t)
	bundle := filepath.Join(t.TempDir(), "bundle")
	args := []string{"service", "prepare-tooling", "--runtime", "postgresql", "--platform", fixture.platform,
		"--operator", postgresqlExample, "--out", bundle}
	checkCLI(t, 0, args, "Prepared paused PostgreSQL Tooling", "1 project worker(s)")

	var variables map[string]any
	must(t, record.Read(filepath.Join(bundle, "tooling.auto.tfvars.json"), &variables))
	if variables["runtime_count"] != float64(0) || variables["tooling_account"] != "111111111111" {
		t.Fatalf("unexpected prepared runtime or account: %v, %v", variables["runtime_count"], variables["tooling_account"])
	}
	for file, required := range map[string]string{
		"core.tf":                "allowed_account_ids = [var.tooling_account]",
		"enrollment-review.json": `"forecast"`,
		"tooling-release.json":   "35722746b72925e2570b59548d1842f1db6bb8a6",
		"api.tf":                 "reserved_concurrent_executions = 0",
		"runtime.tf":             `BEACON_MODE              = "private-api-paused"`,
	} {
		if !strings.Contains(read(t, filepath.Join(bundle, file)), required) {
			t.Errorf("prepared %s is missing %q", file, required)
		}
	}
	checkCLI(t, 2, args, "exist")
}

func TestPreparePostgreSQLRejectsUnreviewedBindings(t *testing.T) {
	fixture := ownerFixture(t)
	base := read(t, postgresqlExample)
	for _, test := range []struct{ name, original, changed, problem string }{
		{"image archive hash substituted for manifest", "e2fee7f571c28d719fc61e0455ab351d06dc6bbb26c8a2e1fc6ad2df03d737f1", "a46f1eacb306f9dd4f774616fe801417e5a70f10ec8fbfd16640748235bb2c7d", "images.beacon must use the pinned manifest digest"},
		{"wrong account", "111111111111.dkr", "222222222222.dkr", "enrolled Tooling account and region"},
		{"wrong proxy", "CVgY9P81Kmd6kHXrKvs3/CchYSk1O9Vw0V00v9/w90I=", strings.Repeat("A", 43) + "=", "must match the pinned proxy release"},
		{"wrong access point", "fs-0123456789abcdef0/access-point/", "fs-fedcba98765432100/access-point/", "exact S3 Files access point"},
		{"unregistered project", `"forecast":`, `"other":`, "exactly the enrolled release projects"},
		{"conflicting role IDs", "example-beacon-issuer", "example-beacon-operator", "consistent IAM role ARNs"},
		{"operator with worker grant", `["issuer"]`, `["worker"]`, "invalid PostgreSQL Tooling operator settings"},
		{"runtime count override", `"region":`, `"runtime_count": 1, "region":`, "runtime_count"},
	} {
		t.Run(test.name, func(t *testing.T) {
			parent := t.TempDir()
			operator, bundle := filepath.Join(parent, "operator.json"), filepath.Join(parent, "bundle")
			modified := strings.Replace(base, test.original, test.changed, 1)
			if modified == base {
				t.Fatal("test fixture did not change")
			}
			write(t, operator, modified)
			checkCLI(t, 2, []string{"service", "prepare-tooling", "--runtime", "postgresql", "--platform", fixture.platform,
				"--operator", operator, "--out", bundle}, test.problem)
			if _, err := os.Stat(bundle); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("rejected bindings left a bundle: %v", err)
			}
		})
	}
}
