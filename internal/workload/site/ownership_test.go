package site

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Jaws-Platform/core/internal/artifact"
	"github.com/Jaws-Platform/core/internal/config"
)

func TestSiteGlobMatching(t *testing.T) {
	for _, tc := range []struct {
		pattern, key string
		match        bool
	}{
		{"**", "index.html", true},
		{"**", "blog/intro/index.html", true},
		{"*.html", "index.html", true},
		{"*.html", "blog/index.html", false},
		{"assets/**", "assets/theme/fonts/app.woff2", true},
		{"assets/**", "assets-backup/app.woff2", false},
		{"images/*/small-*.jpg", "images/en/small-harbor.jpg", true},
		{"images/*/small-*.jpg", "images/en/uk/small-harbor.jpg", false},
		{"**/index.html", "index.html", true},
		{"**/index.html", "blog/intro/index.html", true},
		{"assets/**/index.html", "assets/index.html", true},
		{"assets/**/index.html", "assets/index.HTML", false},
	} {
		if got := matchGlob(tc.pattern, tc.key); got != tc.match {
			t.Errorf("match %q against %q = %t, want %t", tc.pattern, tc.key, got, tc.match)
		}
	}
}

func TestSiteOwnershipCombinesExactFilesAndCurrentGlobs(t *testing.T) {
	request := Request{
		Binding: config.SiteBinding{Owned: []string{"index.html"}, Globs: []string{"assets/**"}},
		Previous: artifact.Inventory{
			"assets/old.css":  digest("old stylesheet"),
			"docs/index.html": digest("former scope"),
			"index.html":      digest("old index"),
		},
	}
	build, err := (memoryBuild{"index.html": "new index", "assets/theme/new.css": "new stylesheet"}).Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	scope, err := request.ownership(build)
	if err != nil {
		t.Fatal(err)
	}
	current := artifact.Inventory{
		"assets/old.css":  digest("old stylesheet"),
		"docs/index.html": digest("former scope"),
		"index.html":      digest("literal ownership permits replacement"),
	}
	got := compare(build, current, scope)
	want := []Change{{"remove", "assets/old.css"}, {"add", "assets/theme/new.css"},
		{"retain", "docs/index.html"}, {"overwrite", "index.html"}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func wildcardS3(t *testing.T) fixture {
	t.Helper()
	f := newFixture(t)
	f.req.Binding.Owned = nil
	f.req.Binding.Globs = []string{"**"}
	f.req.Previous = f.remote.snapshot.digests()
	f.remote.snapshot.Owned["human/notes.txt"] = version("operator-only", "manual")
	return f
}

func TestS3WildcardUsesPreviousVerifiedKeys(t *testing.T) {
	f := wildcardS3(t)
	plan := f.plan(t)
	for _, change := range []Change{{"add", "z.css"}, {"overwrite", "index.html"}, {"remove", "old"}, {"retain", "human/notes.txt"}} {
		if plan.Blocked || !slices.Contains(plan.Changes, change) {
			t.Fatalf("missing %v in %+v", change, plan)
		}
	}
	f.remote.failOn = "z.css"
	if result, err := f.apply(t, false); err == nil || result.Files != nil {
		t.Fatalf("interrupted release reported ownership: %+v %v", result, err)
	}
	f.remote.failOn = ""
	recovered, err := f.apply(t, true)
	if err != nil || len(recovered.Files) != 3 || recovered.Files["z.css"] != digest("new bytes") || recovered.RefreshID == "" {
		t.Fatalf("resume: %+v %v", recovered, err)
	}
	if !slices.Equal(f.remote.requests, []string{"put z.css", "put index.html", "remove old"}) {
		t.Fatal(f.remote.requests)
	}
	if f.remote.snapshot.Owned["human/notes.txt"].VersionID != "manual" {
		t.Fatal("publication changed a matching unrecorded file")
	}

	f.req.Previous = recovered.Files
	f.path = filepath.Join(t.TempDir(), "next.json")
	f.plan(t)
	if result, err := f.apply(t, false); err != nil || result.Changed != 0 || result.RefreshID != "" {
		t.Fatalf("repeating with the next manifest: %+v %v", result, err)
	}
}

func TestS3WildcardBlocksCollisionsAndChangedOwnership(t *testing.T) {
	for _, tc := range []struct {
		name, key string
		value     ObjectVersion
	}{
		{"same bytes with no ownership record", "z.css", version("new bytes", "unrecorded")},
		{"replacement outside Core", "old", version("external owner", "manual")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := wildcardS3(t)
			f.remote.snapshot.Owned[tc.key] = tc.value
			plan := f.plan(t)
			if !plan.Blocked || !slices.Contains(plan.Changes, Change{"conflict", tc.key}) {
				t.Fatalf("unsafe plan: %+v", plan)
			}
			if _, err := os.Stat(f.path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("blocked preview wrote a plan: %v", err)
			}
		})
	}
	f := wildcardS3(t)
	f.plan(t)
	f.req.Previous = artifact.Inventory{"index.html": digest("prior page")}
	if _, err := f.apply(t, false); err == nil || len(f.remote.requests) != 0 {
		t.Fatalf("changed ownership reached publish: %v, %v", err, f.remote.requests)
	}
}
