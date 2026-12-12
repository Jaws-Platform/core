package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func ownerFixture(t *testing.T) fixture {
	t.Helper()
	f := newFixture(t)
	if !namedOperationsFixture(t, f.platform) {
		t.Skip("owner-bound operations require the candidate contract")
	}
	return f
}

func TestOwnerSelectedOperations(t *testing.T) {
	f := ownerFixture(t)
	f.project = filepath.Join(f.root, "projects/forecast.hcl")
	args := []string{"validate", "--platform", f.platform, "--project", f.project}
	checkCLI(t, 0, args,
		"deployment release -> api-release (service forecast-api, route dev -> prod)",
		"deployment release-status -> status-release (service forecast-status, route prod)",
		"job train -> model-training")
	original := read(t, f.project)
	for _, tc := range []struct{ old, new, want string }{
		{`job "train" {`, "job \"train\" {\n  uses = \"model-training\"", "job.train.uses"},
		{`deployment "release" {`, "deployment \"release\" {\n  uses = \"status-release\"", "deployment.release.uses"},
		{`deployment "release-status" {}`, `deployment "other" {}`, "enrollment does not bind this deployment"},
		{`job "train"`, `job "Train"`, "enrollment does not bind this job"},
		{`acceptance_test = "tests/smoke.sh"`, `acceptance_test = "tests/smoke.sh", service = "forecast-status"`, "deployment.release.inputs.service"},
		{`acceptance_test = "tests/smoke.sh"`, `acceptance_test = "tests/smoke.sh", stages = ["prod"]`, "deployment.release.inputs.stages"},
	} {
		write(t, f.project, original)
		replace(t, f.project, tc.old, tc.new)
		checkCLI(t, 2, args, tc.want)
	}
}

func TestOwnerBindingErrors(t *testing.T) {
	f := ownerFixture(t)
	reg := filepath.Join(f.root, "platform/registries/projects.hcl")
	original := read(t, reg)
	args := []string{"validate", "--platform", f.platform, "--project", f.project}
	for _, tc := range []struct{ old, new, want string }{
		{`pipeline = "model-training"`, `pipeline = "api-release"`, "requires a deployment binding"},
		{`pipeline = "public-site"`, `pipeline = "model-training"`, "requires a job binding"},
		{`pipeline = "public-site"`, `pipeline = "unknown"`, "unknown pipeline"},
		{`pipeline = "public-site"`, `pipeline = "public-site", service = "other"`, "only a container-service"},
		{`, service = "forecast-api"`, "", "requires its service target"},
		{`train = { pipeline = "model-training"`, `release = { pipeline = "model-training"`, "already bound as a job"},
		{`service = "forecast-status"`, `service = "forecast-api"`, "conflicting pipeline or route"},
	} {
		write(t, reg, original)
		replace(t, reg, tc.old, tc.new)
		checkCLI(t, 2, args, tc.want)
	}
}

func TestServiceGrantsAcrossEnrollments(t *testing.T) {
	f := ownerFixture(t)
	enroll := filepath.Join(f.root, "platform/registries/projects.hcl")
	accts := filepath.Join(f.root, "platform/registries/accounts.hcl")
	write(t, accts, read(t, accts)+"\n"+`account "dev-two" {
  aws_account_id = "777777777777"
  environment = "dev"
}
account "prod-two" {
  aws_account_id = "666666666666"
  environment = "prod"
}
`)
	original := read(t, enroll)
	bindSecond := func(pipeline, dev, prod string) {
		write(t, enroll, original+"\n"+fmt.Sprintf(`project "second" {
  repository = "https://git.example.org/services/second"
  deployments = { deploy = { pipeline = %q, service = "forecast-api" } }
  environments = { dev = %q, prod = %q }
  image_sources = ["second-images"]
}
`, pipeline, dev, prod))
	}
	args := []string{"validate", "--platform", f.platform, "--project", f.project}
	bindSecond("api-release", "development", "production")
	checkCLI(t, 0, args)
	write(t, f.platform, read(t, f.platform)+`
application "west" {
  region = "us-west-2"
  environments = { dev = "development", prod = "production" }
}
application "east" {
  region = "us-east-1"
  environments = { dev = "development", prod = "production" }
}
`)
	replace(t, enroll, `environments  = { dev = "development", prod = "production" }`,
		"application = \"west\"\n  targets = [\"dev\", \"prod\"]")
	replace(t, enroll, `environments = { dev = "development", prod = "production" }
  image_sources = ["second-images"]`, `application = "east"
  targets = ["dev", "prod"]
  image_sources = ["second-images"]`)
	checkCLI(t, 2, args, "conflicting application region")
	replace(t, enroll, `application = "east"`, `application = "west"`)
	checkCLI(t, 0, args)
	// The same service key and pipeline can resolve to different prerequisites
	// across projects. A common production target must have one complete route.
	bindSecond("api-release", "dev-two", "production")
	checkCLI(t, 2, args, `service "forecast-api" in account 333333333333`, "conflicting pipeline or route")
	bindSecond("api-release", "dev-two", "prod-two")
	checkCLI(t, 0, args) // disjoint physical accounts
	bindSecond("status-release", "development", "production")
	checkCLI(t, 2, f.local("preview"), "conflicting pipeline or route")
	if _, err := os.Stat(f.plan); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("wrote a plan despite a conflicting enrollment")
	}
	if read(t, f.target+"/index.html") != "old page" {
		t.Fatal("changed the target during a rejected operation")
	}
}

func TestBoundEvaluationProducer(t *testing.T) {
	f := ownerFixture(t)
	pipes := filepath.Join(f.root, "platform/registries/pipelines.hcl")
	enroll := filepath.Join(f.root, "platform/registries/projects.hcl")
	src := read(t, pipes) + "\n" + `pipeline "strength" {
  workload = "cpu-evaluation"
  project_inputs = []
  profile = "gpu-small"
  evaluation = "sprt"
}
`
	write(t, pipes, src)
	replace(t, pipes, `{ approval = "release-owner" }`, `{ verified_evaluation = {producer = "forecast/evaluate", baseline = "current-champion", reuse = "exact-match"} }`)
	args := []string{"validate", "--platform", f.platform, "--project", f.project}
	checkCLI(t, 2, args, "forecast/evaluate must be bound to an SPRT evaluation job")
	replace(t, enroll, `jobs          = {`, `jobs          = { evaluate = {pipeline = "strength"},`)
	checkCLI(t, 0, args)
	producer := filepath.Join(f.root, "projects/forecast.hcl")
	checkCLI(t, 2, append(args, producer), "forecast/evaluate must be an SPRT evaluation job")
	write(t, producer, read(t, producer)+"\njob \"evaluate\" {}\n")
	checkCLI(t, 0, append(args, producer), "job evaluate -> strength")
}

func TestSitePublishRechecksOwnerPipeline(t *testing.T) {
	f := ownerFixture(t)
	checkCLI(t, 0, f.local("preview"))
	pipes := filepath.Join(f.root, "platform/registries/pipelines.hcl")
	enroll := filepath.Join(f.root, "platform/registries/projects.hcl")
	write(t, pipes, read(t, pipes)+"\n"+`pipeline "alternate" {
  workload = "site-publish"
  project_inputs = ["directory"]
}
`)
	replace(t, enroll, `pipeline = "public-site"`, `pipeline = "alternate"`)
	checkCLI(t, 2, f.local("publish"), "plan does not match")
	if read(t, f.target+"/index.html") != "old page" {
		t.Fatal("published after the platform rebound this deployment")
	}
	f.plan = filepath.Join(f.root, "new-plan.json")
	checkCLI(t, 0, f.local("preview"))
	checkCLI(t, 0, f.local("publish"), "2 file(s) changed")
}
