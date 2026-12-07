package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Jaws-Platform/contract/examples"
)

func TestReleasedBucketDeclarations(t *testing.T) {
	root := t.TempDir()
	if err := os.CopyFS(root, examples.Files()); err != nil {
		t.Fatal(err)
	}
	platform, err := LoadPlatform(filepath.Join(root, "platform/platform.hcl"))
	if err != nil {
		t.Fatal(err)
	}
	project, err := platform.LoadProject(filepath.Join(root, "projects/reports.hcl"), "https://git.example.org/teams/reports")
	if err != nil {
		t.Fatal(err)
	}
	grant, err := platform.ResolveBucket(project, "results")
	if err != nil {
		t.Fatal(err)
	}
	if grant.Project != "reports" || grant.Offering != "private-bucket" || grant.Kind != "s3-bucket" ||
		grant.AccountID != "333333333333" || grant.ToolingAccountID != "111111111111" ||
		!grant.ApprovalRequired || grant.MaxPerProject != 2 || len(grant.PolicyRevision) != 64 {
		t.Fatalf("unexpected grant: %+v", grant)
	}
	for fixture, field := range map[string]string{
		"absent-grant": "infrastructure_grants", "environment": "environments", "name": "allowed_names", "versioning": "versioning",
	} {
		t.Run(fixture, func(t *testing.T) {
			_, err := platform.LoadProject(filepath.Join(root, "rejected/bucket-"+fixture+".hcl"), "")
			if err == nil || !strings.Contains(err.Error(), field) {
				t.Fatalf("expected rejection identifying %s, got %v", field, err)
			}
		})
	}
}

func TestProjectNamePrefixAcrossEnvironments(t *testing.T) {
	root := t.TempDir()
	if err := os.CopyFS(root, examples.Files()); err != nil {
		t.Fatal(err)
	}
	platform, err := LoadPlatform(filepath.Join(root, "platform/platform.hcl"))
	if err != nil {
		t.Fatal(err)
	}
	for project, prefix := range map[string]string{"reports": "", "cost-reports": "finance"} {
		path := filepath.Join(root, "projects", project+".hcl")
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for env, account := range map[string]string{"dev": "222222222222", "prod": "333333333333"} {
			t.Run(project+"/"+env, func(t *testing.T) {
				if err := os.WriteFile(path, []byte(strings.ReplaceAll(string(source), `"prod"`, `"`+env+`"`)), 0600); err != nil {
					t.Fatal(err)
				}
				proj, err := platform.LoadProject(path, platform.Projects[project].Repository)
				if err != nil {
					t.Fatal(err)
				}
				g, err := platform.ResolveBucket(proj, "results")
				if err != nil || g.NamePrefix != prefix || g.AccountID != account || g.Name != "results" {
					t.Fatalf("unexpected grant %+v, error %v", g, err)
				}
			})
		}
	}
}

func TestBucketPolicyRevisionAndOfferingGrant(t *testing.T) {
	root := t.TempDir()
	if err := os.CopyFS(root, examples.Files()); err != nil {
		t.Fatal(err)
	}
	hub := filepath.Join(root, "platform/platform.hcl")
	load := func() *Platform {
		t.Helper()
		p, err := LoadPlatform(hub)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	old := load()
	types := filepath.Join(root, "platform/registries/infrastructure.hcl")
	data, err := os.ReadFile(types)
	if err != nil {
		t.Fatal(err)
	}
	aliases := string(data) + "\n" + strings.Replace(string(data), "private-bucket", "other-bucket", 1)
	if err := os.WriteFile(types, []byte(aliases), 0600); err != nil {
		t.Fatal(err)
	}
	current := load()
	if current.PolicyRevision == old.PolicyRevision || current.PolicyRevision != load().PolicyRevision {
		t.Fatal("policy revision must change with the loaded offering registry and remain reproducible")
	}
	request := filepath.Join(root, "projects/reports.hcl")
	data, err = os.ReadFile(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(request, []byte(strings.Replace(string(data), "private-bucket", "other-bucket", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := current.LoadProject(request, ""); err == nil || !strings.Contains(err.Error(), "infrastructure") {
		t.Fatalf("expected rejection of registered but ungranted alias, got %v", err)
	}
}
