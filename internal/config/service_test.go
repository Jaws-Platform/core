package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// readFiles writes files into a new directory and returns it.
func readFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func stageNames(t *testing.T, value any) []string {
	t.Helper()
	list, ok := value.([]any)
	if !ok {
		t.Fatalf("stage is %T, not a list", value)
	}
	var names []string
	for _, item := range list {
		names = append(names, item.(map[string]any)["name"].(string))
	}
	return names
}

func TestServiceBlocksKeepTheirOrder(t *testing.T) {
	dir := readFiles(t, map[string]string{"project.hcl": `contract_version = "0.22.0"
project = "catalog-api"
deployment "release" {
  pipeline = "service-release"
  stage "prod" { healthy_for = "5m" }
  build {
    dockerfile = "Dockerfile"
    check      = "image"
  }
  stage "dev" { check = "image" }
}
`})
	d, err := readDeclaration(dir, "project")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.validate("project"); err != nil {
		t.Fatal(err)
	}
	release := d.data["deployment"].(map[string]any)["release"].(map[string]any)
	if got := stageNames(t, release["stage"]); !slices.Equal(got, []string{"prod", "dev"}) {
		t.Fatal(got)
	}
	if build, ok := release["build"].(map[string]any); !ok || build["dockerfile"] != "Dockerfile" {
		t.Fatalf("build is %v", release["build"])
	}
}

func TestDynamicStagesKeepTheirOrder(t *testing.T) {
	dir := readFiles(t, map[string]string{"platform.hcl": `contract_version = "0.22.0"
pipeline "service-release" {
  workload = "container-service"
  dynamic "stage" {
    for_each = ["prod", "dev"]
    labels   = [stage.value]
    content { healthy_for = "5m" }
  }
}
`})
	d, err := readDeclaration(dir, "platform")
	if err != nil {
		t.Fatal(err)
	}
	pipe := d.data["pipeline"].(map[string]any)["service-release"].(map[string]any)
	if got := stageNames(t, pipe["stage"]); !slices.Equal(got, []string{"prod", "dev"}) {
		t.Fatal(got)
	}
}

func TestServiceBlockProblems(t *testing.T) {
	const named = "pipeline = \"p\"\n"
	for _, tc := range []struct{ name, body, want, not string }{
		{"labeled build", named + `build "x" {}`, "project.hcl:5: deployment.release.build: expected one build block without a label", ""},
		{"two builds", named + "build {}\nbuild {}", "project.hcl:6: deployment.release.build: expected one build block without a label", ""},
		{"no label", named + `stage {}`, "deployment.release.stage: expected a supported block with one quoted label", ""},
		{"repeated stage", named + "stage \"dev\" {}\nstage \"dev\" {}", "project.hcl:6: deployment.release.stage.dev: duplicate block label, first declared at", ""},
		{"attribute", named + `stage = []`, "deployment.release.stage: expected a labeled block", ""},
		{"written name", named + `stage "dev" { name = "qa" }`, "deployment.release.stage.dev.name: unexpected field", ""},
		{"bad duration", named + "stage \"a\" {}\nstage \"dev\" { healthy_for = \"5 minutes\" }", "project.hcl:6: deployment.release.stage.dev.healthy_for: ", "dditional"},
		{"no pipeline", `stage "dev" {}`, "project.hcl:3: deployment.release: ", "dditional"},
		{"dynamic build", named + `dynamic "build" {}`, "accept only literal values", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := readFiles(t, map[string]string{"project.hcl": "contract_version = \"0.22.0\"\nproject = \"a\"\ndeployment \"release\" {\n" + tc.body + "\n}\n"})
			d, err := readDeclaration(dir, "project")
			if err == nil {
				err = d.validate("project")
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || tc.not != "" && strings.Contains(err.Error(), tc.not) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
			if tc.name == "no pipeline" && !strings.Contains(err.Error(), "'pipeline'") {
				t.Fatal(err)
			}
		})
	}
}
