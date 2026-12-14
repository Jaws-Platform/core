package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestTemplateWritesThePublishedCopy(t *testing.T) {
	shared := filepath.Join(newFixture(t).root, "shared")
	args := []string{"template", "--platform", filepath.Join(shared, "platform.hcl"), "--project", "catalog-api"}
	if got, want := checkCLI(t, 0, args), read(t, filepath.Join(shared, "requests", "catalog-api.pipeline.hcl")); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}

	pipelines := filepath.Join(shared, "registries", "pipelines.hcl")
	replace(t, pipelines, "{ any = true }", `{ one_of = ["b/Dockerfile", "a/Dockerfile"] }`)
	checkCLI(t, 0, args, `dockerfile = { one_of = ["b/Dockerfile", "a/Dockerfile"] }`)

	args[4] = "search-api" // its template has no build block
	if got := checkCLI(t, 0, args, "pipeline \"development-only\" {\n  workload = \"container-service\"\n\n  stage \"dev\" {\n"); strings.Contains(got, "build") {
		t.Fatal(got)
	}
}

func TestTemplateWritesEveryPipelineOnce(t *testing.T) {
	shared := filepath.Join(newFixture(t).root, "shared")
	args := []string{"template", "--platform", filepath.Join(shared, "platform.hcl"), "--project", "catalog-api"}
	one := checkCLI(t, 0, args)
	release := `release = { pipeline = "service-release", service = "catalog-api" }`
	replace(t, filepath.Join(shared, "registries", "applications.hcl"), release,
		release+`, again = { pipeline = "service-release", service = "catalog-again" }, nightly = { pipeline = "development-only", service = "catalog-nightly" }`)
	header, block, _ := strings.Cut(one, "pipeline \"service-release\"")
	want := header + "pipeline \"development-only\" {\n  workload = \"container-service\"\n\n  stage \"dev\" {\n    check = \"image\"\n  }\n}\n\npipeline \"service-release\"" + block
	if got := checkCLI(t, 0, args); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestTemplateRefusals(t *testing.T) {
	root := newFixture(t).root
	for _, tc := range []struct{ suite, project, want string }{
		{"shared", "nobody", `no project "nobody"`},
		{"placements", "docs", `no deployment of "docs" has a service pipeline written as a template`},
	} {
		checkCLI(t, 2, []string{"template", "--platform", filepath.Join(root, tc.suite, "platform.hcl"), "--project", tc.project}, "template rejected: ", tc.want)
	}
	checkCLI(t, 2, []string{"template", "--project", "docs"}, "usage: jaws-core template")
	// One copy serves the whole project, so there is no way to ask for a part.
	checkCLI(t, 2, []string{"template", "--platform", filepath.Join(root, "shared", "platform.hcl"), "--project", "catalog-api", "--deployment", "release"}, "usage: jaws-core template")
}

func TestValidatePrintsThePipeline(t *testing.T) {
	shared := filepath.Join(newFixture(t).root, "shared")
	project := filepath.Join(shared, "requests", "catalog-api.hcl")
	args := []string{"validate", "--platform", filepath.Join(shared, "platform.hcl"), "--project", project}
	checkCLI(t, 0, args, "catalog-api: deployment release -> service-release (service catalog-api, route dev -> prod)", `
  release runs service-release:
    build: dockerfile "Dockerfile" (any path), check image
    dev: deploy, check image
    prod: approval platform-owner, deploy, healthy for 5m (5m to 30m)
`)
	replace(t, filepath.Join(shared, "registries", "pipelines.hcl"), "{ any = true }", `{ one_of = ["Dockerfile", "a/Dockerfile"] }`)
	checkCLI(t, 0, args, `dockerfile "Dockerfile" (one of "Dockerfile", "a/Dockerfile")`)
}
