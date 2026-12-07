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
		{name: "missing origin grant", old: "      infrastructure       = [\"site-bucket\"]", new: "      infrastructure       = [\"private-bucket\"]", denial: "s3-bucket"},
		{name: "origin label", old: `allowed_names        = ["web"]`, new: `allowed_names        = ["elsewhere"]`, denial: "allowed_names"},
		{name: "owner environment mismatch", old: `environment    = "prod"`, new: `environment    = "dev"`, denial: "owner hosting binding"},
		{name: "direct origin bypass", projectOld: `uses        = "public-static-site"`, projectNew: `uses        = "site-bucket"`, denial: "standalone S3 bucket"},
		{name: "owner fields stay protected", projectOld: `environment = "prod"`, projectNew: "environment = \"prod\"\n  distribution_id = \"ABC\"", denial: "distribution_id"},
		{name: "mixed versions", projectOld: "0.12.0", projectNew: "0.11.0", denial: "same Contract version"},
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
