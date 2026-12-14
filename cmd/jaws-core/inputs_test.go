package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInputsPrintsTheContainerBuild(t *testing.T) {
	dir := t.TempDir()
	project := filepath.Join(dir, "project.hcl")
	write(t, project, `contract_version = "0.19.0"
project          = "catalog-api"

deployment "release" {
  inputs = { dockerfile = "build/Dockerfile" }
}
`)
	want := `{"project":"catalog-api","deployment":"release","dockerfile":"build/Dockerfile"}` + "\n"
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

	write(t, project, `contract_version = "0.19.0"
project          = "catalog-api"

deployment "release" {
  inputs = { dockerfile = "../Dockerfile" }
}
`)
	checkCLI(t, 2, []string{"inputs", "--project", project, "--deployment", "release"}, "deployment.release.inputs.dockerfile")

	write(t, project, `contract_version = "0.19.0"
project          = "catalog-api"

deployment "release" {}
`)
	checkCLI(t, 2, []string{"inputs", "--project", project, "--deployment", "release"}, "expected a dockerfile input")
}

// copiedProject returns a directory with the shared example's project and the
// template copy that `template` writes for it.
func copiedProject(t *testing.T, dir string) (project, template string) {
	t.Helper()
	shared := filepath.Join(newFixture(t).root, "shared")
	project, template = filepath.Join(dir, "project.hcl"), filepath.Join(dir, "pipeline.hcl")
	write(t, project, read(t, filepath.Join(shared, "requests", "catalog-api.hcl")))
	write(t, template, checkCLI(t, 0, []string{"template", "--platform", filepath.Join(shared, "platform.hcl"), "--project", "catalog-api"}))
	return project, template
}

func TestInputsPrintsTheWrittenPipeline(t *testing.T) {
	repo := t.TempDir()
	must(t, os.Mkdir(filepath.Join(repo, ".jaws"), 0o755))
	project, _ := copiedProject(t, filepath.Join(repo, ".jaws"))
	want := `{"project":"catalog-api","deployment":"release","dockerfile":"Dockerfile","pipeline":{"pipeline":"service-release","build":{"dockerfile":"Dockerfile","check":"image"},"stage":[{"name":"dev","check":"image"},{"name":"prod","approval":"platform-owner","healthy_for":"5m"}]}}` + "\n"
	for _, path := range []string{repo, project} {
		if got := checkCLI(t, 0, []string{"inputs", "--project", path, "--deployment", "release"}); got != want {
			t.Fatalf("got %s", got)
		}
	}
}

func TestInputsChecksTheCopy(t *testing.T) {
	const ask = "ask your platform owner for "
	for _, tc := range []struct {
		name, file, from, to string
		want                 []string
		not                  string
	}{
		{"value outside the range", "project", `"5m" `, `"2m" `, []string{`project.hcl:18: deployment.release.stage.prod.healthy_for: "2m" is below the template's range, 5m to 30m`}, ""},
		{"another pipeline", "project", `pipeline = "service-release"`, `pipeline = "other"`, []string{`project.hcl:5: deployment.release.pipeline: "other" is not in `, `pipeline.hcl, which has "service-release"; ask your platform owner for a new copy`}, "bound to this deployment"},
		{"old copy", "pipeline", "0.22.0", "0.20.0", []string{"pipeline.hcl:2: contract_version: the project uses 0.22.0; " + ask + "a new copy"}, ""},
		{"another block", "pipeline", "\npipeline ", "\naccount \"a\" {}\npipeline ", []string{"pipeline.hcl:4: account: "}, ""},
		{"another field", "pipeline", "\npipeline ", "\ntooling_account = \"a\"\npipeline ", []string{"pipeline.hcl:4: tooling_account: unexpected field"}, ""},
		{"unusable second pipeline", "pipeline", "\npipeline ", "\npipeline \"b\" {}\npipeline ", []string{"pipeline.hcl:4: pipeline.b.workload: ", ask + "a new copy"}, ""},
		{"old inputs", "pipeline", `workload = "container-service"`, "workload = \"container-service\"\n  project_inputs = []", []string{"pipeline.hcl:6: pipeline.service-release.project_inputs: unexpected field"}, ""},
		{"another workload", "pipeline", `"container-service"`, `"site-publish"`, []string{"pipeline.hcl:5: pipeline.service-release.workload: "}, ""},
		{"unusable template", "pipeline", `min = "5m"`, `min = "45m"`, []string{`pipeline.service-release.stage.prod.healthy_for: min "45m" is above max "30m"`}, "project.hcl"},
		{"newer copy", "pipeline", "\"0.22.0\"\n", "\"0.23.0\"\nnotify \"a\" {}\n", []string{"pipeline.hcl:2: contract_version: the project uses 0.22.0; " + ask + "a new copy"}, "notify"},
		{"broken copy", "pipeline", "pipeline \"service-release\" {", "pipeline \"service-release\" {{", []string{"pipeline.hcl", ask + "a new copy"}, ""},
		{"misspelled step", "pipeline", "approval ", "aproval ", []string{"pipeline.hcl:17: pipeline.service-release.stage.prod.aproval: unexpected field", ask + "a new copy"}, ""},
		{"half a range", "pipeline", `, max = "30m"`, "", []string{"pipeline.hcl:18: pipeline.service-release.stage.prod.healthy_for: expected a value, min and max", ask + "a new copy"}, ""},
		{"expression", "pipeline", `"platform-owner"`, "local.who", []string{"pipeline.hcl:17: pipeline.service-release.stage.prod.approval: expected a literal value"}, ""},
		{"inputs in place of a pipeline", "project", "deployment \"release\" {", "deployment \"release\" {\n  inputs = { dockerfile = \"Dockerfile\" }\n}\ndeployment \"other\" {", []string{"project.hcl:4: deployment.release: from Contract 0.22.0 a service writes out its pipeline in place of inputs"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			project, template := copiedProject(t, dir)
			file := project
			if tc.file == "pipeline" {
				file = template
			}
			replace(t, file, tc.from, tc.to)
			if got := checkCLI(t, 2, []string{"inputs", "--project", project, "--deployment", "release"}, tc.want...); tc.not != "" && strings.Contains(got, tc.not) {
				t.Fatal(got)
			}
		})
	}
}

func TestInputsChecksEachDeploymentAgainstItsOwnPipeline(t *testing.T) {
	dir := t.TempDir()
	project, template := copiedProject(t, dir)
	write(t, template, read(t, template)+`
pipeline "quick" {
  workload = "container-service"

  build {
    dockerfile = "quick/Dockerfile"
    check      = "image"
  }

  stage "dev" {
    healthy_for = { min = "1m", max = "2m" }
  }
}
`)
	write(t, project, read(t, project)+`
deployment "preview" {
  pipeline = "quick"

  build {
    dockerfile = "quick/Dockerfile"
    check      = "image"
  }

  stage "dev" {
    healthy_for = "2m"
  }
}
`)
	checkCLI(t, 0, []string{"inputs", "--project", project, "--deployment", "release"}, `"dockerfile":"Dockerfile"`, `"healthy_for":"5m"`)
	checkCLI(t, 0, []string{"inputs", "--project", project, "--deployment", "preview"}, `"dockerfile":"quick/Dockerfile"`, `"healthy_for":"2m"`)
	replace(t, project, `"2m"`, `"5m"`) // allowed in the other pipeline
	checkCLI(t, 2, []string{"inputs", "--project", project, "--deployment", "preview"}, `deployment.preview.stage.dev.healthy_for: "5m" is above the template's range, 1m to 2m`)
	checkCLI(t, 0, []string{"inputs", "--project", project, "--deployment", "release"})
	replace(t, project, `pipeline = "quick"`, `pipeline = "slow"`)
	checkCLI(t, 2, []string{"inputs", "--project", project, "--deployment", "preview"}, `"slow" is not in `, `which has "quick", "service-release"; ask your platform owner`)
}

func TestInputsNeedsARealCopy(t *testing.T) {
	dir := t.TempDir()
	project, template := copiedProject(t, dir)
	args := []string{"inputs", "--project", project, "--deployment", "release"}
	whole := read(t, template)
	write(t, template, "contract_version = \"0.22.0\"\npipeline \"service-release\" {\n  workload = \"container-service\"\n}\n")
	checkCLI(t, 2, args, "pipeline.hcl:2: pipeline.service-release.stage: a service pipeline needs at least one stage")
	write(t, template, whole)
	must(t, os.Rename(template, filepath.Join(dir, "elsewhere.hcl")))
	checkCLI(t, 2, args, "pipeline.hcl: missing; ask your platform owner for the output of jaws core template")
	must(t, os.Symlink("elsewhere.hcl", template))
	checkCLI(t, 2, args, "expected a regular file")
}

func TestInputsNeedsABuildBlock(t *testing.T) {
	dir := t.TempDir()
	project, template := copiedProject(t, dir)
	build := "  build {\n    dockerfile = "
	replace(t, template, build+"{ any = true }\n    check      = \"image\"\n  }\n", "")
	replace(t, project, build+"\"Dockerfile\"\n    check      = \"image\" # the command named in the image's label\n  }\n", "")
	checkCLI(t, 2, []string{"inputs", "--project", project, "--deployment", "release"}, "deployment.release: this pipeline has no build block, so there is no image to build")
}
