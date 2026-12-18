package userconfig

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpdateKeepsTheRestOfTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.hcl")
	write(t, path, two)
	must(t, Update(path, "customer-b", map[string]string{"aws_profile": "b-release"}))
	want := strings.Replace(two, "  beacon_url = \"http://127.0.0.1:8080\"\n",
		"  beacon_url  = \"http://127.0.0.1:8080\"\n  aws_profile = \"b-release\"\n", 1)
	if got := read(t, path); got != want {
		t.Fatal(got)
	}
}

func TestUpdateAddsAProfile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.hcl")
	write(t, path, two)
	must(t, Update(path, "c", map[string]string{"beacon_url": "http://127.0.0.1:9090", "aws_profile": "${c}"}))
	f, err := Load(path)
	if p, _ := f.Profile("c"); err != nil || len(f.Profiles) != 3 || p != (Profile{"c", "http://127.0.0.1:9090", "${c}"}) || !strings.HasPrefix(read(t, path), two) {
		t.Fatal(f, err, read(t, path))
	}
}

func TestUpdateRemovesValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.hcl")
	write(t, path, two)
	must(t, Update(path, "customer-b", map[string]string{"beacon_url": "", "aws_profile": ""}))
	f, err := Load(path)
	if p, ok := f.Profile("customer-b"); err != nil || !ok || p != (Profile{Name: "customer-b"}) {
		t.Fatal(p, ok, err)
	}
}

func TestUpdateCreatesAPrivateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".jaws", "config.hcl")
	must(t, Update(path, "default", map[string]string{"aws_profile": "tooling"}))
	if got := read(t, path); got != "profile \"default\" {\n  aws_profile = \"tooling\"\n}\n" {
		t.Error(got)
	}
	for name, want := range map[string]fs.FileMode{path: 0600, filepath.Dir(path): 0700} {
		if info, err := os.Stat(name); err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: %v %v", name, info, err)
		}
	}
}

func TestUpdateRefusesAndLeavesTheFile(t *testing.T) {
	for name, tc := range map[string]struct{ source, profile, key, value string }{
		"broken file": {"profile \"a\" {\n", "a", "aws_profile", "x"},
		"bad address": {two, "default", "beacon_url", "https://example.com"},
		"bad name":    {two, "a b", "aws_profile", "x"},
		"unknown key": {two, "default", "region", "x"},
	} {
		path := filepath.Join(t.TempDir(), "config.hcl")
		write(t, path, tc.source)
		if err := Update(path, tc.profile, map[string]string{tc.key: tc.value}); err == nil || read(t, path) != tc.source {
			t.Errorf("%s: %v", name, err)
		}
		if left, _ := os.ReadDir(filepath.Dir(path)); len(left) != 1 {
			t.Errorf("%s left %v", name, left)
		}
	}
}

// The file may live in a dotfiles repository.
func TestUpdateFollowsASymlink(t *testing.T) {
	dir := t.TempDir()
	target, link := filepath.Join(dir, "dotfiles.hcl"), filepath.Join(dir, "config.hcl")
	write(t, target, two)
	must(t, os.Symlink(target, link))
	must(t, Update(link, "default", map[string]string{"aws_profile": "other"}))
	if info, err := os.Lstat(link); err != nil || info.Mode()&fs.ModeSymlink == 0 || !strings.Contains(read(t, target), `"other"`) {
		t.Fatal(info, err, read(t, target))
	}
}

func TestUpdateLeavesOtherProfilesAsWritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.hcl")
	mine := "profile \"a\" {\n  aws_profile=\"x\" # mine\n  beacon_url    = \"http://127.0.0.1:8080\"\n}\n"
	write(t, path, mine+"profile \"b\" {}")
	must(t, Update(path, "b", map[string]string{"aws_profile": "y"}))
	if got := read(t, path); !strings.HasPrefix(got, mine) || !strings.Contains(got, "  aws_profile = \"y\"\n}") {
		t.Fatal(got)
	}
}

func TestUpdateRefusesABrokenLink(t *testing.T) {
	link := filepath.Join(t.TempDir(), "config.hcl")
	must(t, os.Symlink("missing.hcl", link))
	if err := Update(link, "default", map[string]string{"aws_profile": "x"}); err == nil {
		t.Fatal("replaced a link whose target is missing")
	}
	if _, err := os.Readlink(link); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateOpensUpAOneLineProfile(t *testing.T) {
	opened := "profile \"b\" {\n  beacon_url  = \"http://127.0.0.1:8080\"\n  aws_profile = \"x\"\n}"
	for _, around := range [][2]string{{"", "\n"}, {"# mine\n", "\n"}, {"", " # mine\n"}} {
		path := filepath.Join(t.TempDir(), "config.hcl")
		write(t, path, around[0]+"profile \"b\" { aws_profile = \"x\" }"+around[1])
		must(t, Update(path, "b", map[string]string{"beacon_url": "http://127.0.0.1:8080"}))
		if got := read(t, path); got != around[0]+opened+around[1] {
			t.Error(got)
		}
	}
}
