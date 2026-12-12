package config

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Jaws-Platform/contract/examples"
)

func applicationFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, examples.Files()); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "applications")
}

func changeRegistry(t *testing.T, dir, registry, before, after string) {
	t.Helper()
	path := filepath.Join(dir, "registries", registry+".hcl")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), before) {
		t.Fatalf("missing %q in %s", before, registry)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(data), before, after, 1)), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestApplicationPlacement(t *testing.T) {
	dir := applicationFixture(t)
	load := func() *Platform {
		t.Helper()
		p, err := LoadPlatform(filepath.Join(dir, "platform.hcl"))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := load()
	request, err := p.LoadProject(filepath.Join(dir, "project.hcl"), "https://git.example.org/science/datasets")
	if err != nil {
		t.Fatal(err)
	}
	grant, err := p.ResolveBucket(request, "inputs")
	if err != nil || grant.Region != "us-west-2" || grant.AccountID != "333333333333" || !grant.ApprovalRequired {
		t.Fatalf("unexpected placement %+v, %v", grant, err)
	}
	if !maps.Equal(p.Projects["datasets"].Environments, map[string]string{"prod": "production"}) ||
		!maps.Equal(p.Projects["models"].Environments, map[string]string{"dev": "development"}) {
		t.Fatal("one project inherited another project's targets")
	}
	science := p.Organizations["company"].OUs["Workloads"].OUs["Science"]
	if !slices.Equal(science.Accounts, []string{"development", "production"}) {
		t.Fatalf("expected union of application accounts, got %v", science.Accounts)
	}
	if err := p.CheckProjectTarget("datasets", grant.AccountID, grant.Region); err != nil {
		t.Fatal(err)
	}
	if err := p.CheckProjectTarget("datasets", "222222222222", grant.Region); err == nil {
		t.Fatal("dev account accepted for prod-only project")
	}
	changeRegistry(t, dir, "projects", `targets     = ["dev"]`, "targets = []")
	if empty := load(); len(empty.Projects["models"].Environments) != 0 ||
		empty.CheckProjectTarget("models", "222222222222", grant.Region) == nil {
		t.Fatal("empty selection granted access")
	}
	changeRegistry(t, dir, "organizations", `applications = ["research", "analytics"]`,
		"accounts = [\"production\"]\n      applications = [\"research\"]")
	science = load().Organizations["company"].OUs["Workloads"].OUs["Science"]
	if !slices.Equal(science.Accounts, []string{"development", "production"}) {
		t.Fatal("the full environment map must be included exactly once, even with no dev grants")
	}
}

func TestRootAndSplitPlacement(t *testing.T) {
	dir := applicationFixture(t)
	load := func() WorkforceScope {
		t.Helper()
		p, err := LoadPlatform(filepath.Join(dir, "platform.hcl"))
		if err != nil {
			t.Fatal(err)
		}
		return p.Organizations["company"]
	}
	changeRegistry(t, dir, "organizations", `applications = ["research", "analytics"]`, `accounts = ["development"]`)
	changeRegistry(t, dir, "organizations", `accounts     = ["tooling"]`, "accounts = [\"tooling\"]\n  applications = [\"analytics\"]")
	root := load()
	if !slices.Equal(root.Accounts, []string{"production", "tooling"}) {
		t.Fatalf("unexpected root membership %v", root.Accounts)
	}
	changeRegistry(t, dir, "organizations", `applications = ["analytics"]`, `ou "Live" { accounts = ["production"] }`)
	root = load()
	if !slices.Equal(root.OUs["Live"].Accounts, []string{"production"}) ||
		!slices.Equal(root.OUs["Workloads"].OUs["Science"].Accounts, []string{"development"}) {
		t.Fatal("explicit split across OUs was lost")
	}
}

func TestManagedGroupNameRemainsOperational(t *testing.T) {
	dir := filepath.Join(filepath.Dir(applicationFixture(t)), "platform")
	load := func() string {
		t.Helper()
		p, err := LoadPlatform(filepath.Join(dir, "platform.hcl"))
		if err != nil {
			t.Fatal(err)
		}
		return p.PolicyRevision
	}
	before := load()
	changeRegistry(t, dir, "identities", "Research Operators", "Science Operators")
	if load() == before {
		t.Fatal("a directory identity change must affect policy")
	}
}

func TestApplicationPolicyRevision(t *testing.T) {
	dir := applicationFixture(t)
	revision := func() string {
		t.Helper()
		p, err := LoadPlatform(filepath.Join(dir, "platform.hcl"))
		if err != nil {
			t.Fatal(err)
		}
		return p.PolicyRevision
	}
	original := revision()
	changeRegistry(t, dir, "applications", "Research Lab", "New name")
	changeRegistry(t, dir, "applications", "team = \"science\"", "team = \"lab\"")
	changeRegistry(t, dir, "organizations", `ou "Science" {`, "ou \"Science\" {\n      description = \"Research\"")
	changeRegistry(t, dir, "projects", `project "datasets" {`, "project \"datasets\" {\n  icon = \"assets/inputs.svg\"")
	if revision() != original {
		t.Fatal("presentation metadata changed the governing policy")
	}
	changeRegistry(t, dir, "applications", "us-west-2", "us-east-2")
	if revision() == original {
		t.Fatal("region missing from governing policy")
	}
}

func TestInvalidApplicationBindings(t *testing.T) {
	for _, tc := range []struct{ registry, before, after, want string }{
		{"applications", `dev = "development"`, `dev = "missing"`, "unknown account"},
		{"applications", `dev = "development"`, `dev = "production"`, "multiple stages"},
		{"organizations", `["research", "analytics"]`, `["missing"]`, "unknown application"},
		{"organizations", `accounts     = ["tooling"]`, `accounts = ["production"]`, "already placed"},
		{"projects", `application = "research"`, `application = "missing"`, "unknown application"},
		{"projects", `targets     = ["prod"]`, `targets = ["stage"]`, "has no environment"},
		{"projects", `targets     = ["prod"]`, `targets = ["dev"]`, "must map to a registered account"},
		{"projects", `targets     = ["prod"]`, "targets = [\"prod\"]\n  environments = { prod = \"production\" }", "project.datasets"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			dir := applicationFixture(t)
			changeRegistry(t, dir, tc.registry, tc.before, tc.after)
			if _, err := LoadPlatform(filepath.Join(dir, "platform.hcl")); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("wanted %q, got %v", tc.want, err)
			}
		})
	}
}

func TestAccountEnvironmentBinding(t *testing.T) {
	dir := applicationFixture(t)
	_, err := LoadPlatform(filepath.Join(dir, "..", "rejected", "account-environment.hcl"))
	for _, want := range []string{
		`application.research.environments.prod: account "development" serves environment "dev", not "prod"`,
		`application.research.environments.dev: account "shared" declares no environment`,
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("want denial containing %q, got %v", want, err)
		}
	}

	// Unselected application environments are checked too. Tooling serves none.
	changeRegistry(t, dir, "applications", `environments = { prod = "production" }`, `environments = { prod = "tooling" }`)
	if _, err := LoadPlatform(filepath.Join(dir, "platform.hcl")); err == nil ||
		!strings.Contains(err.Error(), `application.analytics.environments.prod: account "tooling" declares no environment`) {
		t.Fatalf("unselected binding accepted: %v", err)
	}

	// Standalone projects bind accounts directly and obey the same rule.
	dir = applicationFixture(t)
	changeRegistry(t, dir, "projects", "application = \"research\"\n  targets     = [\"dev\"]", `environments = { dev = "tooling" }`)
	if _, err := LoadPlatform(filepath.Join(dir, "platform.hcl")); err == nil ||
		!strings.Contains(err.Error(), `project.models.environments.dev: account "tooling" declares no environment`) {
		t.Fatalf("standalone binding accepted: %v", err)
	}
}
