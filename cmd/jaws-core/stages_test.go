package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Jaws-Platform/core/internal/workload/bucket"
)

func TestLegacyStageUpgradeReview(t *testing.T) {
	f := newFixture(t)
	pinnedVersion, _, _ := strings.Cut(read(t, f.platform), "\n")
	platform := `contract_version = "0.5.0"
account "first" { aws_account_id = "111111111111" }
account "second" { aws_account_id = "222222222222" }
pipeline "service" {
  workload = "container-service"
  project_inputs = []
  stages = [{target = "preview"}, {target = "prod"}]
}
onboarding "api" {
  repository = "https://git.example.org/api"
  pipelines = ["service"]
  image_sources = ["api"]
  environments = {preview = "first", prod = "second"}
}
onboarding "jobs" {
  repository = "https://git.example.org/jobs"
  pipelines = []
  environments = {prod = "first", dev = "second"}
}
`
	for _, version := range []string{"0.5.0", "0.6.0"} {
		t.Run(version, func(t *testing.T) {
			legacyPlatform := strings.Replace(platform, "0.5.0", version, 1)
			write(t, f.platform, legacyPlatform)
			write(t, f.project, fmt.Sprintf("contract_version = %q\nproject = \"jobs\"\n", version))
			args := []string{"validate", "--platform", f.platform, "--project", f.project}
			want := []string{
				"contract upgrade warning", "111111111111", "222222222222",
				`project "api", stage "preview", account alias "first"`, `project "jobs", stage "prod", account alias "first"`,
				`project "api", stage "prod", account alias "second"`, `project "jobs", stage "dev", account alias "second"`,
				`pipeline.service.stages.0.target: target "preview"`,
			}
			code := 0
			if !strings.Contains(pinnedVersion, version) {
				code = 2
				want = append(want, "validate rejected:")
			}
			out := checkCLI(t, code, args, want...)
			warnings, _, _ := strings.Cut(out, "validate rejected:")
			second, _, _ := strings.Cut(checkCLI(t, code, args), "validate rejected:")
			if second != warnings || read(t, f.platform) != legacyPlatform {
				t.Fatal("upgrade review changed a declaration or reordered its findings")
			}
		})
	}
}

func TestServiceEnrollmentRoutes(t *testing.T) {
	f := newFixture(t)
	version, _, _ := strings.Cut(read(t, f.platform), "\n")
	project := version + "\n" + `project = "api"
deployment "release" {
  uses = "ship"
  inputs = {}
}
`
	platform := version + "\n" + `account "development" {
  aws_account_id = "111111111111"
  environment = "dev"
}
account "staging" {
  aws_account_id = "222222222222"
  environment = "stage"
}
account "production" {
  aws_account_id = "333333333333"
  environment = "prod"
}
pipeline "ship" {
  workload = "container-service"
  project_inputs = []
  stages = [%s]
}
project "api" {
  repository = "https://git.example.org/api"
  pipelines = ["ship"]
  image_sources = ["registry"]
  environments = {dev = "development", stage = "staging", prod = "production"}
}
`
	namedOperations := namedOperationsFixture(t, f.platform)
	if namedOperations {
		platform = strings.Replace(platform, `pipelines = ["ship"]`, `deployments = {release = {pipeline = "ship", service = "api"}}`, 1)
		project = strings.Replace(project, `uses = "ship"`, "", 1)
	}
	write(t, f.project, project)
	args := []string{"validate", "--platform", f.platform, "--project", f.project}
	setRoute := func(route string) {
		var entries []string
		for _, name := range strings.Fields(route) {
			entries = append(entries, fmt.Sprintf("{target = %q}", name))
		}
		write(t, f.platform, fmt.Sprintf(platform, strings.Join(entries, ", ")))
	}
	for _, route := range []string{"dev", "prod", "dev prod", "stage prod", "dev stage prod"} {
		t.Run(route, func(t *testing.T) {
			setRoute(route)
			checkCLI(t, 0, args, "deployment release -> ship")
		})
	}

	if namedOperations {
		for _, route := range []string{"prod dev", "dev prod prod", "stage", "dev stage", "sandbox prod"} {
			t.Run(route, func(t *testing.T) {
				setRoute(route)
				checkCLI(t, 2, args, "pipeline.ship.stages")
			})
		}
	}
	setRoute("dev stage prod")
	replace(t, f.platform, `stage = "staging", `, "")
	checkCLI(t, 2, args, "bound environments")
	setRoute("dev prod")
	replace(t, f.project, "inputs = {}", `inputs = {stages = ["prod"]}`)
	checkCLI(t, 2, args, "deployment.release.inputs")
}

func TestPhysicalStageIsolation(t *testing.T) {
	f := newFixture(t)
	if !namedOperationsFixture(t, f.platform) {
		t.Skip("enforcement activates with the next contract pin")
	}
	checkCLI(t, 0, f.local("preview"))
	accounts := filepath.Join(f.root, "platform/registries/accounts.hcl")
	enrollment := filepath.Join(f.root, "platform/registries/projects.hcl")
	write(t, accounts, read(t, accounts)+"\n"+`account "legacy" { aws_account_id = "222222222222" }`+"\n")
	write(t, enrollment, read(t, enrollment)+"\n"+`project "worker" {
  repository = "https://git.example.org/worker"
  environments = {prod = "legacy"}
}
`)
	args := []string{"validate", "--platform", f.platform, "--project", f.project}
	checkCLI(t, 2, args, "222222222222", `project "cost-reports", stage "dev", account alias "development"`,
		`project "forecast", stage "dev", account alias "development"`,
		`project "reports", stage "dev", account alias "development"`, `project "worker", stage "prod", account alias "legacy"`)
	checkCLI(t, 2, f.local("publish"), "bound to multiple stages")
	if read(t, f.target+"/index.html") != "old page" || read(t, f.target+"/notes.txt") != "operator\x00notes\n" {
		t.Fatal("conflict changed the published site")
	}

	// Rebind to the existing production account. Remove the now-unused duplicate
	// registration only after confirming that the enrollment no longer uses it.
	replace(t, enrollment, `prod = "legacy"`, `prod = "production"`)
	checkCLI(t, 2, args, "account ID already registered")
	replace(t, accounts, `account "legacy" { aws_account_id = "222222222222" }`, "")
	checkCLI(t, 0, args)
	checkCLI(t, 0, f.local("publish"), "2 file(s) changed")
}

func TestRetireUnusedStageBinding(t *testing.T) {
	f := newBucketFixture(t)
	if !namedOperationsFixture(t, f.platform) {
		t.Skip("enforcement activates with the next contract pin")
	}
	path, plan := f.preview(t, "results")
	sig := f.sign(t, plan)
	_, err := f.call("apply", "results", path, "--signature", sig)
	must(t, err)
	state := f.engine.buckets[plan.Binding.PhysicalName]
	state.versions["v1"] = "retained object"
	ensures, preflights := f.engine.ensures, f.engine.preflights
	reg := filepath.Join(f.root, "platform/registries/projects.hcl")
	replace(t, reg, `stage = "staging"`, `stage = "development"`)
	denied := filepath.Join(t.TempDir(), "denied.json")
	if _, err := f.call("preview", "results", denied); err == nil || !strings.Contains(err.Error(), "multiple stages") {
		t.Fatalf("expected collision before writing a plan: %v", err)
	}
	if _, err := os.Stat(denied); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created a plan despite collision")
	}
	if _, err := f.call("apply", "results", path, "--signature", sig); err == nil || !strings.Contains(err.Error(), "multiple stages") {
		t.Fatalf("expected collision before applying the saved plan: %v", err)
	}

	replace(t, reg, `stage = "development", `, "")
	f.preview(t, "results")
	stored, err := f.ledger.Lookup(t.Context(), "reports", bucket.Kind, "results")
	must(t, err)
	if stored == nil || stored.Binding != plan.Binding || stored.Status != bucket.Ready || f.usage(t) != 1 ||
		state.binding != stored.Binding || state.versions["v1"] != "retained object" ||
		f.engine.ensures != ensures || f.engine.preflights != preflights {
		t.Fatal("collision denial or retirement changed the bucket, its recovery binding, or its stored data")
	}
}
