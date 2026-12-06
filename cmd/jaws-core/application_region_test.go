package main

import (
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/workload/bucket"
)

func TestApplicationBucketRegion(t *testing.T) {
	f := newBucketFixture(t)
	projects := filepath.Join(f.root, "platform/registries/projects.hcl")
	replace(t, projects, `environments = { dev = "development", stage = "staging", prod = "production" }`,
		"application = \"analytics\"\n  targets = [\"dev\", \"prod\"]")
	write(t, f.platform, read(t, f.platform)+`
application "analytics" {
  region = "us-west-2"
  environments = { dev = "development", prod = "production" }
}
`)
	checkCLI(t, 0, []string{"validate", "--platform", f.platform, "--project", f.project},
		"application analytics", "application region us-west-2", "prod -> production")
	path, plan := f.preview(t, "results")
	if plan.Binding.Region != "us-west-2" || plan.StateRegion != "us-east-1" {
		t.Fatal("workload and tooling locations must resolve independently")
	}
	sig := f.sign(t, plan)
	f.engine.probes = nil
	replace(t, f.platform, "us-west-2", "eu-west-1")
	for _, command := range []string{"bootstrap", "preview"} {
		if _, err := f.call(command, "results", ""); err == nil || !strings.Contains(err.Error(), "application region") {
			t.Fatalf("%s accepted a conflicting workload region: %v", command, err)
		}
	}
	f.requireApprovalHold(t, path, sig, "application region")
	if len(f.engine.probes) > 0 {
		t.Fatal("region mismatch reached an S3 name probe")
	}

	replace(t, f.platform, "eu-west-1", "us-west-2")
	_, err := f.call("apply", "results", path, "--signature", sig)
	must(t, err)
	// Even a coordinated HCL and operator change cannot relocate a recorded bucket.
	replace(t, f.platform, "us-west-2", "eu-west-1")
	write(t, f.operator, strings.ReplaceAll(read(t, f.operator), "us-west-2", "eu-west-1"))
	if _, err := f.call("preview", "results", ""); err == nil || !strings.Contains(err.Error(), "owner reconciliation") {
		t.Fatalf("accepted a relocation of a recorded bucket: %v", err)
	}
}

func TestAdoptionRequiresApplicationRegion(t *testing.T) {
	grant := config.BucketGrant{Project: "reports", Environment: "prod", Region: "eu-west-1"}
	op := bucketOperator{Targets: map[string]map[string]bucketTarget{"reports": {"prod": {Region: "us-west-2"}}}}
	err := checkAdoptionEnrollment(bucket.AdoptionPlan{}, grant, op, reportsRepository)
	if err == nil || !strings.Contains(err.Error(), "application region") {
		t.Fatalf("adoption failed to check the workload region: %v", err)
	}
}

func TestApplicationRegionProtectsHostAndSite(t *testing.T) {
	f := ownerFixture(t)
	write(t, f.platform, read(t, f.platform)+`
application "regional" {
  region = "us-west-2"
  environments = { dev = "development", prod = "production" }
}
`)
	projects := filepath.Join(f.root, "platform/registries/projects.hcl")
	replace(t, projects, `environments  = { dev = "development", prod = "production" }`,
		"application = \"regional\"\n  targets = [\"dev\", \"prod\"]")
	replace(t, projects, `project "docs" {`, `project "docs" {
  application = "regional"
  targets = ["prod"]`)
	err := inspectServiceHosts(t.Context(), []string{"--platform", f.platform,
		"--bindings", "../../examples/release-tooling/hosts.json"}, io.Discard,
		func(context.Context, string, string) (hostObserver, error) {
			t.Fatal("region mismatch reached the host observer")
			return nil, nil
		})
	if err == nil || !strings.Contains(err.Error(), "application region") {
		t.Fatalf("expected application region mismatch for host: %v", err)
	}
	site := filepath.Join(f.root, "s3-binding.json")
	write(t, site, strings.Replace(read(t, "../../examples/docs-site/s3-binding.json"), "123456789012", "333333333333", 1))
	checkCLI(t, 2, f.args("preview", "--s3-binding", site, "--plan", f.plan), "application region")
	replace(t, site, "us-east-1", "us-west-2")
	replace(t, site, "333333333333", "222222222222")
	checkCLI(t, 2, f.args("publish", "--s3-binding", site, "--plan", f.plan), "account")
}

func TestApplicationMirrorPlacement(t *testing.T) {
	f := newFixture(t)
	write(t, f.platform, read(t, f.platform)+`
application "regional" {
  region = "us-west-2"
  environments = { dev = "development", prod = "production" }
}
`)
	pipelines := filepath.Join(f.root, "platform/registries/pipelines.hcl")
	write(t, pipelines, read(t, pipelines)+`
pipeline "archive" {
  workload = "private-mirror"
  project_inputs = ["paths"]
  allowed_paths = ["docs/"]
  writes = ["archive"]
}
`)
	projects := filepath.Join(f.root, "platform/registries/projects.hcl")
	replace(t, projects, `project "docs" {`, `project "docs" {
  application = "regional"
  targets = ["prod"]
  jobs = { mirror = { pipeline = "archive" } }`)
	write(t, f.project, read(t, f.project)+`
job "mirror" {
  inputs = { paths = ["docs/"] }
}
`)
	binding := filepath.Join(f.root, "mirror.json")
	write(t, binding, `{"destination":"archive","bucket":"example-archive","region":"us-east-1","expected_bucket_owner":"333333333333"}`)
	args := []string{"mirror", "preview", "--platform", f.platform, "--project", f.project, "--repository", docsRepository,
		"--job", "mirror", "--source", f.artifact, "--commit", strings.Repeat("a", 40), "--s3-binding", binding, "--plan", f.plan}
	checkCLI(t, 2, args, "application region")
	replace(t, binding, "us-east-1", "us-west-2")
	replace(t, binding, "333333333333", "222222222222")
	checkCLI(t, 2, args, "account")
}
