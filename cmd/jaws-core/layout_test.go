package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Jaws-Platform/core/internal/config"
)

func TestLayoutPreservesPolicyAndSitePlan(t *testing.T) {
	f := newFixture(t)
	owner := filepath.Dir(f.platform)
	original, err := config.LoadPlatform(f.platform)
	must(t, err)
	printed := checkCLI(t, 0, []string{"validate", "--platform", owner, "--print"})
	expected := checkCLI(t, 0, []string{"validate", "--platform", owner, "--project", f.root})
	preview := checkCLI(t, 0, f.local("preview"))
	plan := read(t, f.plan)
	must(t, os.Remove(f.plan))
	must(t, os.Mkdir(owner+"/.jaws", 0755))
	must(t, os.Rename(f.platform, owner+"/.jaws/platform.hcl"))
	must(t, os.Rename(owner+"/registries", owner+"/.jaws/registries"))
	must(t, os.Mkdir(f.root+"/.jaws", 0755))
	must(t, os.Rename(f.project, f.root+"/.jaws/project.hcl"))
	// A project must never supply administrative authority.
	write(t, f.root+"/.jaws/platform.hcl", "invalid")
	t.Chdir(f.root)
	checkCLI(t, 2, []string{"validate"}, "--platform")
	checkCLI(t, 2, []string{"validate", "--print"}, "--platform")
	checkCLI(t, 2, []string{"validate", "--platform", "missing"}, "missing")
	checkCLI(t, 2, []string{"validate", "--platform", "platform", "--project="}, "requires a path")
	checkCLI(t, 2, []string{"validate", "--platform", "platform", "--project", "missing.hcl"}, "missing.hcl")
	if got := checkCLI(t, 0, []string{"validate", "--platform=platform"}); got != expected {
		t.Fatal(got)
	}
	if got := checkCLI(t, 0, []string{"validate", "--platform", "platform", "--print"}); got != printed {
		t.Fatal("normalized policy changed")
	}
	moved, err := config.LoadPlatform(owner)
	must(t, err)
	if original.PolicyRevision != moved.PolicyRevision {
		t.Fatal("operational revision changed")
	}
	f.platform, f.project = owner, f.root
	args := f.local("preview")
	// Omit --project in an actual workload. Artifact and plan paths stay fixed.
	if got := checkCLI(t, 0, append(args[:3:3], args[5:]...)); got != preview || read(t, f.plan) != plan {
		t.Fatal("layout changed preview or plan bytes")
	}
	t.Chdir(f.artifact)
	checkCLI(t, 2, []string{"validate", "--platform", owner}, "project declaration in .")
	checkCLI(t, 0, []string{"validate", "--platform", owner, "--project", f.root}, "docs:")
	checkCLI(t, 0, []string{"validate", "--platform", owner + "/.jaws/platform.hcl", "--project", f.root + "/.jaws/project.hcl"}, "docs:")
}

func TestProjectCandidates(t *testing.T) {
	f := newFixture(t)
	source := read(t, f.project)
	dir := t.TempDir()
	must(t, os.Mkdir(dir+"/.jaws", 0755))
	args := []string{"validate", "--platform", f.platform, "--project", dir}
	checkCLI(t, 2, args, "expected one of")
	names := []string{".jaws/project.hcl", ".jaws/jaws.hcl", "project.hcl", "jaws.hcl"}
	for i, name := range names {
		first := filepath.Join(dir, name)
		write(t, first, source)
		checkCLI(t, 0, args, "docs:")
		for _, other := range names[i+1:] {
			second := filepath.Join(dir, other)
			write(t, second, source)
			checkCLI(t, 2, args, "ambiguous", name, other)
			checkCLI(t, 0, []string{"validate", "--platform", f.platform, "--project", first}, "docs:")
			must(t, os.Remove(second))
		}
		must(t, os.Remove(first))
	}
	hidden := dir + "/.jaws/project.hcl"
	write(t, hidden, "invalid!")
	checkCLI(t, 2, args, "project.hcl")
	write(t, dir+"/jaws.hcl", source)
	checkCLI(t, 2, args, "ambiguous")
	checkCLI(t, 2, []string{"validate", "--platform", f.platform, "--project", hidden}, "project.hcl")
	must(t, os.Remove(hidden))
	must(t, os.Symlink("missing", hidden))
	checkCLI(t, 2, args, "ambiguous")
	must(t, os.Remove(dir+"/jaws.hcl"))
	checkCLI(t, 2, args, "regular file")
	must(t, os.Remove(hidden))
	must(t, os.Symlink(f.project, hidden))
	checkCLI(t, 2, args, "regular file")
	checkCLI(t, 2, []string{"validate", "--platform", f.platform, "--project", hidden}, "regular file")
	must(t, os.Remove(hidden))
	must(t, os.Mkdir(hidden, 0755))
	checkCLI(t, 2, args, "regular file")
}

func TestOwnerLayoutContainment(t *testing.T) {
	f := newFixture(t)
	owner := filepath.Dir(f.platform)
	args := []string{"validate", "--platform", owner, "--print"}
	checkCLI(t, 2, []string{"validate", "--platform", owner + "/missing/../platform.hcl", "--print"}, "missing")
	write(t, owner+"/other.hcl", "invalid!")
	checkCLI(t, 2, []string{"validate", "--platform", owner + "/other.hcl", "--print"}, "other.hcl")
	checkCLI(t, 0, args)
	must(t, os.Symlink(f.root, owner+"/.jaws"))
	checkCLI(t, 2, args, "real directory")
	checkCLI(t, 2, []string{"validate", "--platform", owner + "/.jaws/platform.hcl", "--print"}, "real directory")
	must(t, os.Remove(owner+"/.jaws"))
	must(t, os.Mkdir(owner+"/.jaws", 0755))
	hidden := owner + "/.jaws/platform.hcl"
	write(t, hidden, read(t, f.platform))
	checkCLI(t, 2, args, "ambiguous")
	checkCLI(t, 0, []string{"validate", "--platform", f.platform, "--print"})
	must(t, os.Remove(f.platform))
	// Root registries cannot satisfy a moved entry, even through a link.
	checkCLI(t, 2, args, "registries")
	must(t, os.Symlink("../registries", owner+"/.jaws/registries"))
	checkCLI(t, 2, args, "registries")
	must(t, os.Remove(hidden))
	must(t, os.Symlink(f.project, hidden))
	checkCLI(t, 2, args, "regular file")
}

func TestRejectConfigurationInSiteBuild(t *testing.T) {
	f := newFixture(t)
	args := f.args("preview", "--inventory", f.inventory)
	for _, key := range []string{".jaws/project.hcl", "nested/.JAWS/platform.hcl"} {
		file := filepath.Join(f.artifact, "site", key)
		must(t, os.MkdirAll(filepath.Dir(file), 0755))
		write(t, file, "private")
		checkCLI(t, 2, args, "reserved .jaws")
		must(t, os.Remove(file))
	}
	write(t, f.project, strings.Replace(read(t, f.project), `directory = "site"`, `directory = ".jaws"`, 1))
	checkCLI(t, 2, args, "reserved .jaws")
}
