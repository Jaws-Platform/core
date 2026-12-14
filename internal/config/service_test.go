package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Jaws-Platform/contract/examples"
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

// sharedExample copies the contract's shared example and applies edits given
// as file, old text and new text.
func sharedExample(t *testing.T, edits ...string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, examples.Files()); err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(dir, "shared")
	for i := 0; i < len(edits); i += 3 {
		path := filepath.Join(dir, edits[i])
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), edits[i+1]) {
			t.Fatalf("%s has no %q", edits[i], edits[i+1])
		}
		if err := os.WriteFile(path, []byte(strings.Replace(string(raw), edits[i+1], edits[i+2], 1)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestTemplateProblems(t *testing.T) {
	const pipelines, identities = "registries/pipelines.hcl", "registries/identities.hcl"
	for _, tc := range []struct{ name, file, from, to, want string }{
		{"empty range", pipelines, `min = "5m"`, `min = "45m"`, `pipelines.hcl:15: pipeline.service-release.stage.prod.healthy_for: min "45m" is above max "30m"`},
		{"unknown approver", pipelines, `"platform-owner"`, `"nobody"`, `pipelines.hcl:14: pipeline.service-release.stage.prod.approval: undeclared approver "nobody"`},
		{"unknown choice", pipelines, `"platform-owner"`, `{ one_of = ["platform-owner", "nobody"] }`, `pipeline.service-release.stage.prod.approval: undeclared approver "nobody"`},
		{"weak key", identities, "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=", strings.Repeat("A", 43) + "=", "identities.hcl:3: approver.platform-owner.public_key: this public key is weak"},
		{"unknown environment", pipelines, `stage "prod"`, `stage "qa"`, `pipelines.hcl:13: pipeline.service-release.stage.qa: undeclared environment "qa"`},
		{"computed value", pipelines, `"platform-owner"`, "local.who\n  }\n}\nlocals {\n  who = \"a b\"\n}\npipeline \"other\" {\n  workload = \"container-service\"\n  stage \"dev\" {", `pipeline.service-release.stage.prod.approval: `},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadPlatform(filepath.Join(sharedExample(t, tc.file, tc.from, tc.to), "platform.hcl"))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
			if tc.name == "computed value" && !strings.Contains(err.Error(), `(evaluated to "a b")`) {
				t.Fatal(err)
			}
		})
	}
}

func TestTemplateReportsEveryProblem(t *testing.T) {
	_, err := LoadPlatform(filepath.Join(sharedExample(t,
		"registries/pipelines.hcl", `min = "5m"`, `min = "45m"`,
		"registries/pipelines.hcl", `"platform-owner"`, `"nobody"`), "platform.hcl"))
	if err == nil || !strings.Contains(err.Error(), "is above max") || !strings.Contains(err.Error(), "undeclared approver") {
		t.Fatal(err)
	}
}

// Sorting would name a different template by digest.
func TestTemplateKeepsOneOfOrder(t *testing.T) {
	load := func(choices string) *Platform {
		t.Helper()
		p, err := LoadPlatform(filepath.Join(sharedExample(t, "registries/pipelines.hcl", "{ any = true }", "{ one_of = "+choices+" }"), "platform.hcl"))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := load(`["b/Dockerfile", "a/Dockerfile"]`)
	if got := p.Pipelines["service-release"].Template.Build.Dockerfile.OneOf; !slices.Equal(got, []string{"b/Dockerfile", "a/Dockerfile"}) {
		t.Fatal(got)
	}
	if p.PolicyRevision == load(`["a/Dockerfile", "b/Dockerfile"]`).PolicyRevision {
		t.Fatal("two templates with different digests share a policy revision")
	}
}

func TestToolingShowsTemplateSteps(t *testing.T) {
	p, err := LoadPlatform(filepath.Join(sharedExample(t), "platform.hcl"))
	if err != nil {
		t.Fatal(err)
	}
	review, err := p.ToolingEnrollment()
	if err != nil {
		t.Fatal(err)
	}
	stages := review.Projects["catalog-api"].Deployments["release"].Stages
	raw, err := json.Marshal(stages)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"check":"image"`, `"approval":"platform-owner"`, `"healthy_for":{"min":"5m","max":"30m"}`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("missing %s in %s", want, raw)
		}
	}
	if len(stages) != 2 || stages[0].Target != "dev" || stages[1].Target != "prod" || stages[0].Approval != nil {
		t.Fatalf("%s", raw)
	}
}
