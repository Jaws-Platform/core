package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Jaws-Platform/contract/examples"
)

const generatedInventory = `contract_version = "0.16.0"
tooling_account = "tools"

locals {
 inventory = {
   tools = { id = "111111111111", environment = environment.automation }
   origin = { id = "222222222222", environment = environment["qa.eu"] }
   next = { id = "333333333333", environment = environment.next }
   root = { id = "444444444444", environment = environment.admin }
 }
}
dynamic "account" {
 for_each = local.inventory
 iterator = row
 labels = [row.key]
 content {
  aws_account_id = row.value.id
  environment = row.value.environment
 }
}
environment "automation" { kind = "tooling" }
environment "admin" { kind = "management" }
environment "qa.eu" { description = "Review" }
environment "next" {}
environment "future" {}

application "alpha" {
 region = "us-west-2"
 supported_environments = [environment.next, environment["qa.eu"]]
 environments = [account.origin, account.next]
 projects = {
   first = {
     repository = "https://github.com/example/first"
     environments = [environment["qa.eu"]]
   }
   empty = {
     repository = "https://github.com/example/empty"
     environments = []
   }
 }
}
application "publishing" {
 placement = "operator"
 projects = {
  docs = { repository = "https://github.com/example/docs", environments = [] }
 }
}
`

func readPlacement(t *testing.T, source string) (*Platform, error) {
	t.Helper()
	return LoadPlatform(writePlatform(t, map[string]string{"platform.hcl": source}))
}

func TestGeneratedPlacement(t *testing.T) {
	p, err := readPlacement(t, generatedInventory)
	if err != nil {
		t.Fatal(err)
	}
	if p.Environments["qa.eu"].Description != "Review" || p.Environments["qa.eu"].Kind != "workload" || !slices.Equal(p.ProjectIDsByApplication["alpha"], []string{"empty", "first"}) {
		t.Fatal("catalog or application index incomplete")
	}
	if err := p.BindManagement("444444444444"); err != nil {
		t.Fatal(err)
	}
	if err := p.CheckManagement("222222222222"); err == nil {
		t.Fatal("accepted mislabeled verified management")
	}
	if err := p.CheckProjectTarget("docs", "222222222222", "us-east-1"); err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct{ id, account string }{
		{"docs", "111111111111"}, {"docs", "444444444444"}, {"first", "333333333333"}, {"empty", "222222222222"},
	} {
		if err := p.CheckProjectTarget(check.id, check.account, "us-west-2"); err == nil {
			t.Error("accepted", check)
		}
	}
	for _, tc := range []struct {
		before, after string
		same          bool
	}{
		{"description = \"Review\"", "kind = \"workload\"", true},
		{"environment.next, environment[\"qa.eu\"]", "environment[\"qa.eu\"], environment.next", true},
		{"account.origin, account.next", "account.next, account.origin", false},
		{"environment \"future\" {}", "environment \"future\" { kind = \"management\" }", false},
		{"333333333333", "555555555555", false},
		{"us-west-2", "us-east-1", false},
	} {
		changed, err := readPlacement(t, strings.Replace(generatedInventory, tc.before, tc.after, 1))
		if err != nil {
			t.Fatal(err)
		}
		if (p.PolicyRevision == changed.PolicyRevision) != tc.same {
			t.Errorf("incorrect revision for %s", tc.after)
		}
	}
}

// An owner with no tooling account runs tooling in a workload account, which
// stays an application destination.
func TestToolingInWorkloadAccount(t *testing.T) {
	single := strings.Replace(generatedInventory, `tooling_account = "tools"`, `tooling_account = "next"`, 1)
	if _, err := readPlacement(t, single); err == nil || !strings.Contains(err.Error(), `account "tools" is registered for tooling`) {
		t.Fatalf("workload tooling beside a tooling account: %v", err)
	}
	single = strings.Replace(single, `   tools = { id = "111111111111", environment = environment.automation }`, "", 1)
	p, err := readPlacement(t, single)
	if err != nil {
		t.Fatal(err)
	}
	if p.Accounts[p.Tooling].ID != "333333333333" {
		t.Fatal("tooling account not selected")
	}
	if err := p.CheckDestination("333333333333", ""); err != nil {
		t.Fatal(err)
	}
	if err := p.CheckDestination("444444444444", ""); err == nil {
		t.Fatal("accepted the management account as a destination")
	}
	root := strings.Replace(single, `tooling_account = "next"`, `tooling_account = "root"`, 1)
	if _, err := readPlacement(t, root); err == nil || !strings.Contains(err.Error(), "kind tooling or workload") {
		t.Fatalf("management tooling: %v", err)
	}
}

func TestInvalidGeneratedPlacement(t *testing.T) {
	for _, tc := range []struct{ before, after, reason string }{
		{"environment = environment.admin", "environment = null", "environment"},
		{", environment = environment.admin", "", "environment"},
		{"environment.admin", "\"admin\"", "expected environment reference"},
		{"environment.admin", "{ name = \"admin\" }", "expected environment reference"},
		{"environment.admin", "environment.absent", "undeclared environment"},
		{"environment.admin", "account.root", "expected environment reference"},
		{"iterator = row", "iterator = account", "already in use"},
		{"account.next", "account.tools", "forbidden kind"},
		{"account.next", "account.root", "forbidden kind"},
		{"account.next", "account[local.inventory.next.id]", "literal selector"},
		{"account.next", "account.next.id", "literal reference"},
		{"account.next", "\"${account.next}\"", "interpolation"},
		{"account.next", "\"next\"", "expected account reference"},
		{"environments = []", "environments = [environment.future]", "environments[0]"},
		{"environments = [account.origin, account.next]", "environments = [account.next]", "first.environments[0]: supported environment"},
		{"first = {", "empty = {", "first declared at"},
		{"first = {", "(local.inventory.next.id) = {}, \"333333333333\" = {", "duplicate field"},
		{"333333333333", "222222222222", "already registered"},
	} {
		t.Run(tc.after, func(t *testing.T) {
			_, err := readPlacement(t, strings.Replace(generatedInventory, tc.before, tc.after, 1))
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("want %q, got %v", tc.reason, err)
			}
		})
	}
}

func TestCustomAndSharedContracts(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(dir, examples.Files()); err != nil {
		t.Fatal(err)
	}
	for _, suite := range []string{"custom", "shared"} {
		path := filepath.Join(dir, suite, "platform.hcl")
		p, err := LoadPlatform(path)
		if err != nil {
			t.Fatal(err)
		}
		review, err := p.ToolingEnrollment()
		if err != nil {
			t.Fatal(err)
		}
		if review.ContractVersion != "0.19.0" {
			t.Fatal("missing version")
		}
		if suite == "shared" {
			if !slices.Equal(p.ApplicationsByAccount["shared-development"], []string{"catalog", "search"}) || !slices.Equal(review.Projects["search-api"].EnvironmentOrder, []string{"dev"}) {
				t.Fatal("invalid shared scope")
			}
			if err := p.CheckProjectTarget("search-api", "444444444444", "us-east-1"); err == nil {
				t.Fatal("shared account widened authority")
			}
			continue
		}
		project := review.Projects["atlas-api"]
		if !slices.Equal(project.EnvironmentOrder, []string{"omega", "alpha", "beta", "gamma", "zeta"}) || len(project.Deployments["release"].Stages) != 5 {
			t.Fatal("unexpected review")
		}
		pipe := p.Pipelines["atlas-release"]
		pipe.Stages[1].Target = "automation"
		if review, err := p.ToolingEnrollment(); err == nil || review.Projects != nil {
			t.Fatal("forbidden route emitted a review")
		}
	}
}

func TestActivationDoesNotGrantPromotion(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(dir, examples.Files()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "shared")
	registry := func(file, from, to string) {
		t.Helper()
		file = filepath.Join(path, "registries", file+".hcl")
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), from) {
			t.Fatal("fixture edit missed", from)
		}
		if err := os.WriteFile(file, []byte(strings.Replace(string(raw), from, to, 1)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	registry("environments", "", "environment \"stage\" {}\n")
	registry("accounts", "", `account "candidate" {
  aws_account_id = "555555555555"
  environment = environment.stage
}
`)
	registry("applications", "[environment.dev, environment.prod]", "[environment.stage,environment.prod,environment.dev]")
	registry("applications", "account.catalog-production", "account.candidate,account.catalog-production")
	load := func() (*Platform, error) { return LoadPlatform(filepath.Join(path, "platform.hcl")) }
	p, err := load()
	if err != nil {
		t.Fatal(err)
	}
	if err = p.CheckProjectTarget("catalog-api", "555555555555", "us-east-1"); err == nil {
		t.Fatal("activation expanded permission")
	}
	registry("pipelines", `{ target = "prod"`, `{ target = "stage" }, { target = "prod"`)
	if _, err = load(); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatal("ungranted stage", err)
	}
	registry("applications", "[environment.dev, environment.prod]", "[environment.prod,environment.stage,environment.dev]")
	p, err = load()
	if err != nil {
		t.Fatal(err)
	}
	r, err := p.ToolingEnrollment()
	if err != nil {
		t.Fatal(err)
	}
	steps := r.Projects["catalog-api"].Deployments["release"].Stages
	if len(steps) != 3 || steps[1].AccountAlias != "candidate" || len(steps[2].Before) != 1 {
		t.Fatal("lost step or gate")
	}
	registry("pipelines", `{ target = "stage" }, { target = "prod"`, `{ target = "prod" }, { target = "stage"`)
	if _, err = load(); err == nil || !strings.Contains(err.Error(), "forward") {
		t.Fatal("permitted reversal", err)
	}
}

func TestSharedOUAndAdministrativeExclusions(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(dir, examples.Files()); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "shared", "platform.hcl")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	original := string(raw) + `
organization "company" {
 ou "products" { applications = ["search","catalog"] }
}
`
	if err := os.WriteFile(file, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := LoadPlatform(file)
	if err != nil {
		t.Fatal(err)
	}
	got := p.Organizations["company"].OUs["products"].Accounts
	if !slices.Equal(got, []string{"catalog-production", "search-production", "shared-development"}) {
		t.Fatal(got)
	}
	competing := strings.Replace(original, `ou "products"`, "ou \"other\" { accounts = [\"shared-development\"] }\n ou \"products\"", 1)
	if err := os.WriteFile(file, []byte(competing), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = LoadPlatform(file); err == nil || !strings.Contains(err.Error(), "already placed") {
		t.Fatal(err)
	}
	p, err = readPlacement(t, generatedInventory)
	if err != nil {
		t.Fatal(err)
	}
	if err = p.BindManagement("999999999999"); err != nil {
		t.Fatal(err)
	}
	if err = p.CheckProjectTarget("docs", "999999999999", "us-east-1"); err == nil {
		t.Fatal("unregistered verified management destination")
	}
}
