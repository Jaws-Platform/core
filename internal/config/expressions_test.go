package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Jaws-Platform/contract/examples"
)

func expressionFixtures(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.CopyFS(root, examples.Files()); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(root, "expressions")
}

// The contract fixes the normalized bytes. A dependency upgrade that changes
// how any supported expression evaluates fails here before it changes a revision.
func TestExpressionsNormalizeToTheContractFixture(t *testing.T) {
	root := expressionFixtures(t)
	platform, err := LoadPlatform(filepath.Join(root, "platform.hcl"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := platform.Normalized()
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join(root, "expected.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("normalized platform differs from expected.json:\n%s", got)
	}
}

func TestRejectedExpressions(t *testing.T) {
	root := expressionFixtures(t)
	raw, err := os.ReadFile(filepath.Join(root, "rejected", "errors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var denials map[string]struct{ Declaration, Error string }
	if err := json.Unmarshal(raw, &denials); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(root, "rejected", "*.hcl"))
	if err != nil || len(files) != len(denials) {
		t.Fatalf("errors.json lists %d of %d rejected files: %v", len(denials), len(files), err)
	}
	for name, denial := range denials {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(root, "rejected", name)
			var err error
			if denial.Declaration == "project" {
				var platform *Platform
				if platform, err = LoadPlatform(filepath.Join(root, "platform.hcl")); err != nil {
					t.Fatal(err)
				}
				_, err = platform.LoadProject(path, "https://github.com/example-org/product-docs")
			} else {
				_, err = LoadPlatform(path)
			}
			if err == nil || !strings.Contains(err.Error(), denial.Error) || !strings.Contains(err.Error(), name+":") {
				t.Fatalf("expected %q at a line of %s, got %v", denial.Error, name, err)
			}
		})
	}
}

func writePlatform(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, source := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(root, "platform.hcl")
}

const literalPlatform = `contract_version = "0.15.0"
tooling_account  = "tooling"
registries       = ["accounts", "projects", "sites", "pipelines"]
`

var literalRegistries = map[string]string{
	"platform.hcl": literalPlatform,
	"registries/accounts.hcl": `account "tooling" {
  aws_account_id = "111111111111"
}
`,
	"registries/sites.hcl": `site "docs" {
  url         = "https://docs.example.com/"
  owned_files = ["index.html"]
}
`,
	"registries/pipelines.hcl": `pipeline "public-site" {
  workload       = "site-publish"
  project_inputs = ["directory"]
}
`,
	"registries/projects.hcl": `project "docs" {
  repository  = "https://github.com/example-org/docs"
  deployments = { publish = { pipeline = "public-site" } }
  site        = "docs"
}
`,
}

func with(files map[string]string, name, source string) map[string]string {
	out := map[string]string{}
	for k, v := range files {
		out[k] = v
	}
	out[name] = source
	return out
}

// A refactor that evaluates to the same values keeps the policy revision, and
// the order of locals blocks and files does not matter.
func TestEquivalentExpressionsKeepTheRevision(t *testing.T) {
	literal, err := LoadPlatform(writePlatform(t, literalRegistries))
	if err != nil {
		t.Fatal(err)
	}
	refactored := with(literalRegistries, "registries/projects.hcl", `project "docs" {
  repository  = local.repository
  deployments = { publish = { pipeline = local.pipelines[0] } }
  site        = local.site
}

locals {
  repository = "https://github.com/${local.org}/${local.site}"
  pipelines  = [for workload in ["site"] : "public-${workload}"]
}
`)
	refactored["registries/sites.hcl"] = `locals {
  site = "docs"
  org  = "example-org"
}

site "docs" {
  url         = "https://${local.site}.example.com/"
  owned_files = true ? ["index.html"] : []
  audience    = null
}
`
	computed, err := LoadPlatform(writePlatform(t, refactored))
	if err != nil {
		t.Fatal(err)
	}
	if literal.revision == "" || literal.revision != computed.revision {
		t.Fatalf("revision changed: %s != %s", literal.revision, computed.revision)
	}
	changed := with(refactored, "registries/sites.hcl", strings.Replace(refactored["registries/sites.hcl"], `"index.html"`, `"home.html"`, 1))
	other, err := LoadPlatform(writePlatform(t, changed))
	if err != nil {
		t.Fatal(err)
	}
	if other.revision == literal.revision {
		t.Fatal("a changed computed value kept the revision")
	}
}

func TestExpressionDenials(t *testing.T) {
	cases := []struct{ name, file, source, want string }{
		{"schema error shows the evaluated value", "registries/accounts.hcl",
			"locals {\n  id = \"12345\"\n}\naccount \"tooling\" {\n  aws_account_id = local.id\n}\n",
			`accounts.hcl:5: account.tooling.aws_account_id:`},
		{"evaluated value", "registries/accounts.hcl",
			"locals {\n  id = \"12345\"\n}\naccount \"tooling\" {\n  aws_account_id = local.id\n}\n", `(evaluated to "12345")`},
		{"policy error points at the expression", "registries/projects.hcl",
			"locals {\n  site = \"missing\"\n}\nproject \"docs\" {\n  repository  = \"https://github.com/example-org/docs\"\n  deployments = { publish = { pipeline = \"public-site\" } }\n  site        = local.site\n}\n",
			"projects.hcl:7: project.docs.site: unknown site"},
		{"labels stay literal", "registries/accounts.hcl", "account \"${local.x}\" {\n  aws_account_id = \"111111111111\"\n}\n", "Template sequences are not allowed"},
		{"registries stay literal", "platform.hcl", strings.Replace(literalPlatform, `["accounts", "projects", "sites", "pipelines"]`, "local.registries", 1) + "locals {\n  registries = [\"accounts\"]\n}\n", "registries: expected a literal value"},
		{"labeled locals", "platform.hcl", literalPlatform + "locals \"x\" {\n}\n", "expected an unlabeled block"},
		{"nested locals", "registries/accounts.hcl", "account \"tooling\" {\n  aws_account_id = \"111111111111\"\n  locals {\n  }\n}\n", "expected a supported block"},
		{"function in a local", "platform.hcl", literalPlatform + "locals {\n  x = upper(\"a\")\n}\n", "platform.hcl:5: local.x: functions are not supported"},
		{"self reference", "platform.hcl", literalPlatform + "locals {\n  x = local.x\n}\n", "cycle local.x -> local.x"},
		{"bare local", "platform.hcl", strings.Replace(literalPlatform, `"tooling"`, "local", 1), "expected local.<name>"},
		{"type error", "platform.hcl", strings.Replace(literalPlatform, `"tooling"`, `1 + "a"`, 1), "platform.hcl:2: tooling_account:"},
		{"duplicate computed key", "registries/projects.hcl", strings.Replace(literalRegistries["registries/projects.hcl"], `{ pipeline = "public-site" }`, `{ pipeline = "public-site", pipeline = "x" }`, 1), "duplicate field"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := LoadPlatform(writePlatform(t, with(literalRegistries, c.file, c.source)))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("expected %q, got %v", c.want, err)
			}
		})
	}
}

// Generated blocks are the same declaration as the blocks they replace.
func TestDynamicBlocksMatchWrittenBlocks(t *testing.T) {
	written := with(literalRegistries, "registries/accounts.hcl", `account "tooling" {
  aws_account_id = "111111111111"
}

account "production" {
  aws_account_id = "333333333333"
  environment    = "prod"

  access "read_only" {
    users = ["reviewer@example.org"]
  }
}
`)
	generated := with(literalRegistries, "registries/accounts.hcl", `locals {
  accounts = [
    { name = "tooling", id = "111111111111", environment = null, access = {} },
    { name = "production", id = "333333333333", environment = "prod", access = { read_only = ["reviewer@example.org"] } },
  ]
}

dynamic "account" {
  for_each = local.accounts
  iterator = each
  labels   = [each.value.name]

  content {
    aws_account_id = each.value.id
    environment    = each.value.environment

    dynamic "access" {
      for_each = each.value.access
      labels   = [access.key]

      content {
        users = access.value
      }
    }
  }
}
`)
	a, err := LoadPlatform(writePlatform(t, written))
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadPlatform(writePlatform(t, generated))
	if err != nil {
		t.Fatal(err)
	}
	if a.revision == "" || a.revision != b.revision {
		x, _ := a.Normalized()
		y, _ := b.Normalized()
		t.Fatalf("generated blocks differ from written blocks:\n%s\n%s", x, y)
	}
}

func TestDynamicBlockDenials(t *testing.T) {
	block := func(body string) string {
		return "dynamic \"account\" {\n" + body + "\n}\n"
	}
	const content = "  content {\n    aws_account_id = account.value\n  }"
	const each = "  for_each = { tooling = \"111111111111\" }\n"
	cases := []struct{ name, source, want string }{
		{"missing labels", block(each + content), "for_each and labels are required"},
		{"missing content", block(each + "  labels = [account.key]"), "expected exactly one content block"},
		{"unexpected attribute", block(each + "  labels = [account.key]\n  count = 1\n" + content), "unexpected count"},
		{"null for_each", block("  for_each = null\n  labels = [account.key]\n" + content), "for_each must be a list, set, map or object"},
		{"non-string label", block(each + "  labels = [1]\n" + content), "labels must be a list of one string"},
		{"iterator expression", block(each + "  iterator = \"x\"\n  labels = [account.key]\n" + content), "iterator must be a single name"},
		{"iterator named local", block(each + "  iterator = local\n  labels = [local.key]\n" + content), "iterator local is already in use"},
		{"iterator out of scope", block(each+"  labels = [account.key]\n"+content) + "account \"other\" {\n  aws_account_id = account.value\n}\n", "only local values can be referenced; found account"},
		{"nested iterator reuse", block(each + "  labels = [account.key]\n  content {\n    aws_account_id = account.value\n    dynamic \"access\" {\n      for_each = [\"read_only\"]\n      iterator = account\n      labels = [account.value]\n      content {}\n    }\n  }"), "iterator account is already in use"},
		{"schema error in a generated block", block("  for_each = { tooling = \"123\" }\n  labels = [account.key]\n" + content), `accounts.hcl:5: account.tooling.aws_account_id:`},
		{"generated label is checked", block("  for_each = { \"bad label\" = \"111111111111\" }\n  labels = [account.key]\n" + content), "'not' failed"},
		{"wrong registry", "dynamic \"site\" {\n  for_each = [\"docs2\"]\n  labels = [site.value]\n  content {\n    url = \"https://docs2.example.com/\"\n  }\n}\n", "accounts accepts only account blocks"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := LoadPlatform(writePlatform(t, with(literalRegistries, "registries/accounts.hcl", c.source)))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("expected %q, got %v", c.want, err)
			}
		})
	}
}

func TestExpressionsRequireTheirContractVersion(t *testing.T) {
	for version, allowed := range map[string]bool{"0.11.0": false, "0.14.0": false, "0.15.0": true, "0.16.0": true, "1.0.0": true, "": false, "0.15": false} {
		if expressionsAllowed(version) != allowed {
			t.Errorf("expressionsAllowed(%q) = %v", version, !allowed)
		}
	}
}
