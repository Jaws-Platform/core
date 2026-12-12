package config

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Jaws-Platform/contract/examples"
)

func TestManagedHostingGrants(t *testing.T) {
	fixture := func(name string) string {
		t.Helper()
		raw, err := fs.ReadFile(examples.Files(), "managed-static-site/"+name+".hcl")
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	platform, project := fixture("platform"), fixture("project")
	const repo = "https://github.com/example-org/product-docs"
	for _, tc := range []struct {
		name, old, new, projectOld, projectNew, denial string
	}{
		{name: "approved"},
		{name: "private site", old: "  hosting = {", new: "  audience = [\"staff\"]\n  hosting = {", denial: "site.product-docs"},
		{name: "unapproved origin", old: `"s3-bucket" = {`, new: `"static-other" = {`, denial: "must be one of"},
		{name: "missing origin grant", old: `dependencies         = { "public-static-site" = ["site-bucket"] }`, new: `dependencies         = { "public-static-site" = ["private-bucket"] }`, denial: "s3-bucket"},
		{name: "origin label", old: `allowed_names        = ["web"]`, new: `allowed_names        = ["elsewhere"]`, denial: "allowed_names"},
		{name: "owner environment mismatch", old: `    environment    = "prod"`, new: `    environment    = "dev"`, denial: "owner hosting binding"},
		{name: "direct origin bypass", projectOld: `uses        = "public-static-site"`, projectNew: `uses        = "site-bucket"`, denial: ".infrastructure does not grant"},
		{name: "owner fields stay protected", projectOld: `environment = "prod"`, projectNew: "environment = \"prod\"\n  distribution_id = \"ABC\"", denial: "distribution_id"},
		{name: "mixed versions", projectOld: "0.14.0", projectNew: "0.13.0", denial: "same Contract version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			hubPath, projectPath := filepath.Join(dir, "platform.hcl"), filepath.Join(dir, "project.hcl")
			for path, data := range map[string]string{
				hubPath: strings.Replace(platform, tc.old, tc.new, 1), projectPath: strings.Replace(project, tc.projectOld, tc.projectNew, 1),
			} {
				if err := os.WriteFile(path, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			hub, err := LoadPlatform(hubPath)
			if err == nil {
				var p *Project
				p, err = hub.LoadProject(projectPath, repo)
				if err == nil {
					g, err := hub.ResolveHosting(p, "web")
					if err != nil || g.Hosting.AccountID != "333333333333" || g.Origin.Environment != "prod" ||
						g.Origin.MaxPerProject != 2 || g.Hosting.MaxPerProject != 1 || !g.Origin.ApprovalRequired ||
						g.Hostname != "docs.example.com" {
						t.Fatalf("unexpected paired grant: %+v, %v", g, err)
					}
				}
			}
			if tc.denial == "" && err != nil || tc.denial != "" && (err == nil || !strings.Contains(err.Error(), tc.denial)) {
				t.Fatalf("want denial containing %q, got %v", tc.denial, err)
			}
		})
	}
}

func TestComposedOriginAuthorization(t *testing.T) {
	fixture := func(name string) string {
		t.Helper()
		raw, err := fs.ReadFile(examples.Files(), "managed-static-site/"+name+".hcl")
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	owner, project := fixture("composed-platform"), fixture("composed-project")
	const expression = "resource.content.origin"
	for _, tc := range []struct {
		name, platform, project, wantError string
	}{
		{"typed traversal", owner, project, ""},
		{"missing resource", owner, strings.Replace(project, expression, "resource.unknown.origin", 1), "declared S3 bucket"},
		{"self reference", owner, strings.Replace(project, expression, "resource.web.origin", 1), "cannot reference"},
		{"quoted reference", owner, strings.Replace(project, expression, `"resource.content.origin"`, 1), "unquoted"},
		{"interpolation", owner, strings.Replace(project, expression, `"${resource.content.origin}"`, 1), "unquoted"},
		{"wrong capability", owner, strings.Replace(project, expression, "resource.content.arn", 1), "unquoted"},
		{"index reference", owner, strings.Replace(project, expression, `resource["content"].origin`, 1), "unquoted"},
		{"foreign environment", owner, strings.Replace(project, `environment = "prod"`, `environment = "dev"`, 1), "environment"},
		{"dependency right only", fixture("platform"), project, ".infrastructure does not grant"},
		{"direct right only", strings.Replace(owner, `dependencies         = { "public-static-site" = ["site-bucket"] }`, "", 1), project, ".dependencies.public-static-site does not grant"},
		{"bucket as consumer", owner, strings.Replace(project, `uses        = "site-bucket"`, "uses = \"site-bucket\"\n  origin = resource.web.origin", 1), "only a static-site"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			hubPath, projectPath := filepath.Join(dir, "platform.hcl"), filepath.Join(dir, "project.hcl")
			if err := os.WriteFile(hubPath, []byte(tc.platform), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(projectPath, []byte(tc.project), 0600); err != nil {
				t.Fatal(err)
			}
			hub, err := LoadPlatform(hubPath)
			if err != nil {
				t.Fatal(err)
			}
			p, err := hub.LoadProject(projectPath, "https://github.com/example-org/product-docs")
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("want %q, got %v", tc.wantError, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := hub.ResolveHosting(p, "web")
			if err != nil || !got.ExplicitOrigin || got.Origin.Name != "content" || got.Origin.AccountID != got.Hosting.AccountID ||
				*p.Resource["web"].Origin != (OriginReference{Resource: "content", Capability: "origin"}) {
				t.Fatalf("invalid resolved origin: %+v, %v", got, err)
			}
		})
	}
}
