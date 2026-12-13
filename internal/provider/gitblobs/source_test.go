package gitblobs

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSourceReadsOriginalCommittedFiles(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(key, value string) {
		t.Helper()
		name := filepath.Join(dir, key)
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("docs/a.txt", "reviewed bytes")
	write("docs-other/a.txt", "excluded similarity")
	write(".jaws/jaws.hcl", "project declaration")
	write(".gitattributes", "docs/a.txt export-ignore\n")
	git("add", ".")
	git("-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "reviewed")
	commit := git("rev-parse", "HEAD")
	write("docs/a.txt", "different checkout bytes")
	write("docs/local.txt", "untracked file")
	if _, err := Open(t.Context(), dir, commit, []string{".jaws/"}); err == nil || !strings.Contains(err.Error(), "reserved .jaws") {
		t.Fatalf("unexpected mirror result for .jaws: %v", err)
	}
	source, err := Open(t.Context(), dir, commit, []string{"docs/"})
	if err != nil {
		t.Fatal(err)
	}
	inventory, err := source.Inventory()
	if err != nil || len(inventory) != 1 {
		t.Fatalf("inventory = %v, %v", inventory, err)
	}
	file, err := source.Open("docs/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if data, err := io.ReadAll(file); err != nil || string(data) != "reviewed bytes" {
		t.Fatalf("read %q: %v", data, err)
	}
	if _, err := Open(t.Context(), dir, "HEAD", []string{"docs/"}); err == nil {
		t.Fatal("accepted a mutable ref")
	}
	if err := os.Symlink("docs/a.txt", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	git("add", "link")
	git("-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "symlink")
	if _, err := Open(t.Context(), dir, git("rev-parse", "HEAD"), []string{"link/subdir/"}); err == nil {
		t.Fatal("accepted a symlink as a source directory ancestor")
	}
}
