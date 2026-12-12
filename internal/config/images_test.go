package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Jaws-Platform/contract/examples"
)

func TestImageRepositoriesAndPublishers(t *testing.T) {
	root := t.TempDir()
	if err := os.CopyFS(root, examples.Files()); err != nil {
		t.Fatal(err)
	}
	platform, err := LoadPlatform(filepath.Join(root, "images/platform.hcl"))
	if err != nil {
		t.Fatal(err)
	}
	request := filepath.Join(root, "images/requests/gateway.hcl")
	project, err := platform.LoadProject(request, "https://github.com/example/gateway")
	if err != nil {
		t.Fatal(err)
	}
	public, err := platform.ResolveImageRepository(project, "gateway")
	if err != nil || !public.Public || public.KeepImages != 0 || public.AccountID != "444444444444" ||
		public.Region != "us-east-1" || public.Kind != ImageRepositoryKind || public.MaxPerProject != 2 {
		t.Fatalf("public grant %+v, %v", public, err)
	}
	private, err := platform.ResolveImageRepository(project, "gateway-builds")
	if err != nil || private.Public || private.KeepImages != 20 {
		t.Fatalf("private grant %+v, %v", private, err)
	}
	if _, err := platform.ResolveBucket(project, "gateway"); err == nil {
		t.Fatal("an image repository resolved as a bucket")
	}
	publishers, err := platform.ImagePublishers(project)
	if err != nil || len(publishers) != 1 {
		t.Fatalf("publishers %+v, %v", publishers, err)
	}
	if got := publishers[0]; got.Job != "publish" || got.Repository != "https://github.com/example/gateway" ||
		got.GithubEnvironment != "publish" || len(got.Targets) != 1 || got.Targets[0].Name != "gateway" {
		t.Fatalf("publisher %+v", got)
	}

	source, err := os.ReadFile(request)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ before, after, reason string }{
		"list of repositories":  {`repository = "gateway"`, `repository = ["gateway", "gateway-builds"]`, ""},
		"undeclared":            {`repository = "gateway"`, `repository = "other"`, "must be an image repository this project declares"},
		"public pruning":        {"environment = \"prod\"\n}\n\nresource \"gateway-builds\"", "environment = \"prod\"\n  keep_images = 5\n}\n\nresource \"gateway-builds\"", "keeps every image"},
		"ungranted name":        {`resource "gateway-builds"`, `resource "scratch"`, "allowed_names"},
		"ungranted environment": {"uses        = \"private-image\"\n  environment = \"prod\"", "uses        = \"private-image\"\n  environment = \"dev\"", "environment"},
		"unbound job":           {`job "publish"`, `job "push"`, "does not bind"},
	} {
		t.Run(name, func(t *testing.T) {
			changed := strings.Replace(string(source), tc.before, tc.after, 1)
			if changed == string(source) {
				t.Fatal("fixture did not change")
			}
			path := filepath.Join(t.TempDir(), "project.hcl")
			if err := os.WriteFile(path, []byte(changed), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := platform.LoadProject(path, "")
			if tc.reason == "" && err != nil || tc.reason != "" && (err == nil || !strings.Contains(err.Error(), tc.reason)) {
				t.Fatalf("want %q, got %v", tc.reason, err)
			}
		})
	}
}

func TestKeepImagesBelongsToImageRepositories(t *testing.T) {
	root := t.TempDir()
	if err := os.CopyFS(root, examples.Files()); err != nil {
		t.Fatal(err)
	}
	platform, err := LoadPlatform(filepath.Join(root, "placements/platform.hcl"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "placements/requests/gauges.hcl")
	source, _ := os.ReadFile(path)
	changed := strings.Replace(string(source), "environment = \"eu.live\"", "environment = \"eu.live\"\n  keep_images = 3", 1)
	if err := os.WriteFile(path, []byte(changed), 0o600); err != nil || changed == string(source) {
		t.Fatal("fixture did not change", err)
	}
	if _, err := platform.LoadProject(path, ""); err == nil || !strings.Contains(err.Error(), "only an image repository takes keep_images") {
		t.Fatalf("got %v", err)
	}
}
