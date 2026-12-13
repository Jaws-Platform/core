package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInputsPrintsTheContainerBuild(t *testing.T) {
	dir := t.TempDir()
	project := filepath.Join(dir, "project.hcl")
	write(t, project, `contract_version = "0.18.0"
project          = "catalog-api"

deployment "release" {
  inputs = {
    dockerfile      = "Dockerfile"
    smoke_test      = "tests/smoke.sh"
    acceptance_test = "tests/acceptance.py"
  }
}
`)
	want := `{"acceptance_test":"tests/acceptance.py","dockerfile":"Dockerfile","smoke_test":"tests/smoke.sh"}` + "\n"
	if got := checkCLI(t, 0, []string{"inputs", "--project", project, "--deployment", "release"}); got != want {
		t.Fatalf("unexpected inputs: %s", got)
	}
	repo := t.TempDir()
	must(t, os.Mkdir(filepath.Join(repo, ".jaws"), 0o755))
	write(t, filepath.Join(repo, ".jaws", "project.hcl"), read(t, project))
	if got := checkCLI(t, 0, []string{"inputs", "--project", repo, "--deployment", "release"}); got != want {
		t.Fatalf("unexpected discovered inputs: %s", got)
	}
	checkCLI(t, 2, []string{"inputs", "--project", project, "--deployment", "publish"}, `no deployment "publish"`)
	checkCLI(t, 2, []string{"inputs", "--project", project}, "usage: jaws-core inputs")

	write(t, project, `contract_version = "0.18.0"
project          = "catalog-api"

deployment "release" {
  inputs = { dockerfile = "../Dockerfile", smoke_test = "tests/smoke.sh" }
}
`)
	checkCLI(t, 2, []string{"inputs", "--project", project, "--deployment", "release"}, "deployment.release.inputs.dockerfile")

	write(t, project, `contract_version = "0.18.0"
project          = "catalog-api"

deployment "release" {
  inputs = { acceptance_test = "tests/acceptance.py" }
}
`)
	checkCLI(t, 2, []string{"inputs", "--project", project, "--deployment", "release"}, "expected dockerfile and smoke_test")
}
