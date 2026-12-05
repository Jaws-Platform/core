package site

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
		Binding: config.SiteBinding{Owned: []string{"index.html"}, Paths: []string{"assets/**", "feed.xml"}},
	}
	previous := artifact.Inventory{
		"assets/old.css":  digest("old stylesheet"),
		"docs/index.html": digest("former scope"),
		"index.html":      digest("old index"),
	}
	build, err := (memoryBuild{"index.html": "new index", "assets/theme/new.css": "new stylesheet", "feed.xml": "feed"}).Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	scope, err := request.ownership(build, previous)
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
		{"retain", "docs/index.html"}, {"add", "feed.xml"}, {"overwrite", "index.html"}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

type memoryOwnership struct {
	data         []byte
	revision     string
	writes       int
	loseResponse bool
}

func (s *memoryOwnership) Location() string { return "protected-store" }
func (s *memoryOwnership) Read(context.Context) ([]byte, string, error) {
	return slices.Clone(s.data), s.revision, nil
}
func (s *memoryOwnership) Write(_ context.Context, data []byte, previous string) (string, error) {
	if previous != s.revision {
		return "", errors.New("precondition failed")
	}
	s.writes++
	s.revision = fmt.Sprint(s.writes)
	s.data = slices.Clone(data)
	if s.loseResponse {
		return "", errors.New("lost response")
	}
	return s.revision, nil
}

func wildcardS3(t *testing.T) fixture {
	t.Helper()
	f := newFixture(t)
	f.req.Binding.Owned = nil
	f.req.Binding.Paths = []string{"**"}
	store := &memoryOwnership{}
	f.tracked = &Ownership{Store: store, Target: OwnershipTarget{S3: &f.dest}}
	saved, revision, err := f.tracked.load(t.Context(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	saved.Files = f.remote.snapshot.digests()
	raw, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Write(t.Context(), raw, revision); err != nil {
		t.Fatal(err)
	}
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
	other := f
	other.path = filepath.Join(t.TempDir(), "other.json")
	other.plan(t)
	old, _, err := f.tracked.load(t.Context(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	f.remote.failOn = "z.css"
	if result, err := f.apply(t, false); err == nil || result.ownership != nil {
		t.Fatalf("interrupted release reported ownership: %+v %v", result, err)
	}
	if _, err := f.tracked.review(t.Context(), f.req); err == nil || !strings.Contains(err.Error(), "unfinished") {
		t.Fatalf("preview accepted a pending publication: %v", err)
	}
	if _, err := other.apply(t, true); err == nil || !strings.Contains(err.Error(), "unfinished") {
		t.Fatalf("a different release acquired the claim: %v", err)
	}
	f.remote.failOn = ""
	recovered, err := f.apply(t, true)
	if err != nil || recovered.RefreshID == "" {
		t.Fatalf("resume: %+v %v", recovered, err)
	}
	pending, _, err := f.tracked.load(t.Context(), f.req)
	if err != nil || pending.Pending == nil || len(pending.Files) != len(old.Files) || pending.Files["z.css"] != "" {
		t.Fatalf("ownership advanced before cache confirmation: %+v %v", pending, err)
	}
	store := f.tracked.Store.(*memoryOwnership)
	store.loseResponse = true
	if err := recovered.RecordOwnership(t.Context()); err == nil {
		t.Fatal("expected lost response after recording ownership")
	}
	store.loseResponse = false
	settled, err := f.apply(t, true)
	if err != nil || settled.Changed != 0 || settled.RefreshID != "" {
		t.Fatalf("resume after a committed ownership record: %+v %v", settled, err)
	}
	saved, _, err := f.tracked.load(t.Context(), f.req)
	if err != nil || saved.Pending != nil || len(saved.Files) != 3 || saved.Files["z.css"] != digest("new bytes") {
		t.Fatalf("unexpected completed ownership: %+v %v", saved, err)
	}
	if !slices.Equal(f.remote.requests, []string{"put z.css", "put index.html", "remove old"}) {
		t.Fatal(f.remote.requests)
	}
	if f.remote.snapshot.Owned["human/notes.txt"].VersionID != "manual" {
		t.Fatal("publication changed a matching unrecorded file")
	}

	f.path = filepath.Join(t.TempDir(), "next.json")
	f.plan(t)
	if result, err := f.apply(t, false); err != nil || result.Changed != 0 || result.RefreshID != "" {
		t.Fatalf("repeating with the saved record: %+v %v", result, err)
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
	saved, revision, err := f.tracked.load(t.Context(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.tracked.Store.Write(t.Context(), raw, revision); err != nil {
		t.Fatal(err)
	}
	if _, err := f.apply(t, false); err == nil || !strings.Contains(err.Error(), "changed since preview") || len(f.remote.requests) != 0 {
		t.Fatalf("changed ownership reached publish: %v, %v", err, f.remote.requests)
	}
}

func TestOwnershipClaimChecksRevisionAtWrite(t *testing.T) {
	f := wildcardS3(t)
	ctx := t.Context()
	review, err := f.tracked.review(ctx, f.req)
	if err != nil {
		t.Fatal(err)
	}
	first, err := f.tracked.prepare(ctx, f.req, review, "first plan", review.Files, false)
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.tracked.prepare(ctx, f.req, review, "second plan", review.Files, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.claim(ctx); err != nil {
		t.Fatal(err)
	}
	if err := second.claim(ctx); err == nil || !strings.Contains(err.Error(), "precondition failed") {
		t.Fatalf("a stale plan claimed the same state revision: %v", err)
	}
	saved, _, err := f.tracked.load(ctx, f.req)
	if err != nil || saved.Pending == nil || saved.Pending.Plan != first.plan {
		t.Fatalf("first claim was lost: %+v, %v", saved, err)
	}
}
