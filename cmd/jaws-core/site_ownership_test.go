package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestWildcardSitePublication(t *testing.T) {
	f := newFixture(t)
	registry := filepath.Join(filepath.Dir(f.platform), "registries", "sites.hcl")
	first := filepath.Join(f.root, "first-ownership.json")
	checkCLI(t, 0, f.local("preview"))
	checkCLI(t, 0, f.local("publish", "--write-manifest", first), "2 file(s) changed")

	replace(t, registry, `owned_files = ["index.html", "assets/site.css"]`, `owned_globs = ["**"]`)
	nested := "assets/generated/site.abc123.css"
	must(t, os.Remove(filepath.Join(f.artifact, "site/assets/site.css")))
	must(t, os.MkdirAll(filepath.Dir(filepath.Join(f.artifact, "site", nested)), 0755))
	write(t, filepath.Join(f.artifact, "site", nested), "new stylesheet")
	write(t, filepath.Join(f.artifact, "site/index.html"), "new page")
	f.plan = filepath.Join(f.root, "second-plan.json")
	next := filepath.Join(f.root, "second-ownership.json")
	checkCLI(t, 1, f.local("preview"), "conflict\tindex.html", "retain\tnotes.txt")
	_, err := os.Stat(f.plan)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected plan after a conflict: %v", err)
	}
	checkCLI(t, 0, f.local("preview", "--previous-manifest", first),
		"add\t"+nested, "remove\tassets/site.css", "overwrite\tindex.html", "retain\tnotes.txt")
	checkCLI(t, 2, f.local("publish", "--previous-manifest", first), "supply --write-manifest")
	checkCLI(t, 2, f.local("publish", "--previous-manifest", first, "--write-manifest", first), "separate file")
	checkCLI(t, 2, f.local("publish", "--write-manifest", next), "previous ownership")
	checkCLI(t, 0, f.local("publish", "--previous-manifest", first, "--write-manifest", next), "3 file(s) changed")
	checkCLI(t, 0, f.local("publish", "--previous-manifest", first, "--write-manifest", next, "--resume"), "0 file(s) changed")

	if read(t, filepath.Join(f.target, nested)) != "new stylesheet" ||
		read(t, filepath.Join(f.target, "notes.txt")) != "operator\x00notes\n" {
		t.Fatal("published content or retained operator file changed unexpectedly")
	}
	if _, err := os.Stat(filepath.Join(f.target, "assets/site.css")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("obsolete stylesheet was not removed: %v", err)
	}
	var manifest struct{ Files map[string]string }
	must(t, json.Unmarshal([]byte(read(t, next)), &manifest))
	if len(manifest.Files) != 2 || manifest.Files[nested] == "" || manifest.Files["index.html"] == "" {
		t.Fatalf("unexpected ownership manifest: %+v", manifest.Files)
	}
	other := filepath.Join(f.root, "other-site")
	must(t, os.Mkdir(other, 0755))
	checkCLI(t, 2, f.args("preview", "--target", other, "--plan", f.root+"/other.json", "--previous-manifest", next), "different destination")

	f.plan = filepath.Join(f.root, "drift-plan.json")
	write(t, filepath.Join(f.target, nested), "externally replaced")
	checkCLI(t, 1, f.local("preview", "--previous-manifest", next), "conflict\t"+nested)
	_, err = os.Stat(f.plan)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected plan after drift: %v", err)
	}
}

func TestWildcardSiteRejectsAnEmptyBuild(t *testing.T) {
	f := newFixture(t)
	registry := filepath.Join(filepath.Dir(f.platform), "registries", "sites.hcl")
	replace(t, registry, `owned_files = ["index.html", "assets/site.css"]`, `owned_globs = ["**"]`)
	must(t, os.Remove(filepath.Join(f.artifact, "site/index.html")))
	must(t, os.Remove(filepath.Join(f.artifact, "site/assets/site.css")))
	checkCLI(t, 2, f.local("preview"), "wildcard ownership requires a nonempty artifact")
}
