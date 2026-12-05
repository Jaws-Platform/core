package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSitePublicationManagesOwnershipAutomatically(t *testing.T) {
	f := newFixture(t)
	registry := filepath.Join(filepath.Dir(f.platform), "registries", "sites.hcl")
	const exact = `owned_files = ["index.html", "assets/site.css"]`
	const paths = `owned_paths = ["**"]`
	priorRegistry := read(t, registry)
	replace(t, registry, "  "+exact+"\n", "")
	defaultRegistry := read(t, registry)

	checkCLI(t, 1, f.local("preview"), "conflict\tindex.html", "retain\tnotes.txt")
	if _, err := os.Stat(f.plan); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected plan after a conflict: %v", err)
	}

	// The old exact grant can seed the protected state before the owner switches.
	write(t, registry, strings.Replace(priorRegistry, exact, exact+"\n  "+paths, 1))
	checkCLI(t, 0, f.local("preview"))
	stateFiles, err := filepath.Glob(filepath.Join(f.root, ".jaws-ownership-*.json"))
	must(t, err)
	if len(stateFiles) != 0 {
		t.Fatal("preview wrote an ownership record")
	}
	checkCLI(t, 0, f.local("publish"), "2 file(s) changed")
	write(t, registry, defaultRegistry)

	nested := "assets/generated/site.abc123.css"
	must(t, os.Remove(filepath.Join(f.artifact, "site/assets/site.css")))
	must(t, os.MkdirAll(filepath.Dir(filepath.Join(f.artifact, "site", nested)), 0755))
	write(t, filepath.Join(f.artifact, "site", nested), "new stylesheet")
	write(t, filepath.Join(f.artifact, "site/index.html"), "new page")
	f.plan = filepath.Join(f.root, "second-plan.json")
	other := f
	other.plan = filepath.Join(f.root, "other-plan.json")
	checkCLI(t, 0, f.local("preview"),
		"add\t"+nested, "remove\tassets/site.css", "overwrite\tindex.html", "retain\tnotes.txt")
	checkCLI(t, 0, other.local("preview"))
	checkCLI(t, 0, f.local("publish"), "3 file(s) changed")
	checkCLI(t, 2, other.local("publish"), "ownership record changed since preview")
	checkCLI(t, 0, f.local("publish", "--resume"), "0 file(s) changed")

	if read(t, filepath.Join(f.target, nested)) != "new stylesheet" ||
		read(t, filepath.Join(f.target, "notes.txt")) != "operator\x00notes\n" {
		t.Fatal("published content or retained operator file changed unexpectedly")
	}
	if _, err := os.Stat(filepath.Join(f.target, "assets/site.css")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("obsolete stylesheet was not removed: %v", err)
	}
	stateFiles, err = filepath.Glob(filepath.Join(f.root, ".jaws-ownership-*.json"))
	must(t, err)
	if len(stateFiles) != 1 {
		t.Fatalf("expected one protected local ownership record, got %v", stateFiles)
	}
	var saved struct{ Files map[string]string }
	must(t, json.Unmarshal([]byte(read(t, stateFiles[0])), &saved))
	if len(saved.Files) != 2 || saved.Files[nested] == "" || saved.Files["index.html"] == "" {
		t.Fatalf("unexpected ownership record: %+v", saved.Files)
	}

	write(t, filepath.Join(f.target, nested), "externally replaced")
	checkCLI(t, 2, f.local("publish", "--resume"), nested)
	f.plan = filepath.Join(f.root, "drift-plan.json")
	checkCLI(t, 1, f.local("preview"), "conflict\t"+nested)
}

func TestDefaultSiteOwnershipRejectsAnEmptyBuild(t *testing.T) {
	f := newFixture(t)
	registry := filepath.Join(filepath.Dir(f.platform), "registries", "sites.hcl")
	replace(t, registry, "  "+`owned_files = ["index.html", "assets/site.css"]`+"\n", "")
	must(t, os.Remove(filepath.Join(f.artifact, "site/index.html")))
	must(t, os.Remove(filepath.Join(f.artifact, "site/assets/site.css")))
	checkCLI(t, 2, f.local("preview"), "site ownership record requires a nonempty artifact")
}

func TestExplicitSiteOwnershipKeepsItsScope(t *testing.T) {
	for _, tc := range []struct {
		name, grant, index string
	}{
		{"narrow paths", `owned_paths = ["index.html"]`, "add"},
		{"empty exact grant", `owned_files = []`, "conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			registry := filepath.Join(filepath.Dir(f.platform), "registries", "sites.hcl")
			replace(t, registry, `owned_files = ["index.html", "assets/site.css"]`, tc.grant)
			must(t, os.Remove(filepath.Join(f.target, "index.html")))
			checkCLI(t, 1, f.local("preview"), tc.index+"\tindex.html", "conflict\tassets/site.css")
			if _, err := os.Stat(f.plan); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("out-of-scope build wrote a plan: %v", err)
			}
		})
	}
}

func TestSiteCommandsKeepManifestOptionsInternal(t *testing.T) {
	for _, command := range []string{"preview", "publish"} {
		help := checkCLI(t, 0, []string{command, "--help"}, "-plan")
		for _, flag := range []string{"previous-manifest", "write-manifest"} {
			if strings.Contains(help, flag) {
				t.Errorf("%s exposes a manifest flag %q", command, flag)
			}
		}
	}
}
