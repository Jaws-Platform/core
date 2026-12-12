package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/Jaws-Platform/contract/examples"
	"github.com/Jaws-Platform/core/internal/provider/local"
	"github.com/Jaws-Platform/core/internal/workload/site"
)

const docsRepository = "https://github.com/example-org/product-docs"

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	must(t, err)
	return string(data)
}

func write(t *testing.T, path, data string) {
	t.Helper()
	must(t, os.WriteFile(path, []byte(data), 0644))
}

func replace(t *testing.T, path, old, new string) {
	t.Helper()
	s := read(t, path)
	if !strings.Contains(s, old) {
		t.Fatalf("missing fixture string %q", old)
	}
	write(t, path, strings.Replace(s, old, new, 1))
}

type fixture struct{ root, platform, project, artifact, inventory, target, plan string }

func namedOperationsFixture(t *testing.T, platform string) bool {
	t.Helper()
	enrollments := filepath.Join(filepath.Dir(platform), "registries", "projects.hcl")
	return strings.Contains(read(t, enrollments), `deployments =`)
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	r := t.TempDir()
	f := fixture{r, r + "/platform/platform.hcl", r + "/project.hcl", r + "/artifact", r + "/inventory.json", r + "/served", r + "/plan.json"}
	must(t, os.CopyFS(r, examples.Files()))
	write(t, f.project, read(t, r+"/projects/docs.hcl"))
	must(t, os.CopyFS(f.artifact, os.DirFS("../../examples/docs-site/artifact")))
	write(t, f.inventory, read(t, "../../examples/docs-site/inventory.json"))
	must(t, os.Mkdir(f.target, 0755))
	write(t, f.target+"/index.html", "old page")
	write(t, f.target+"/notes.txt", "operator\x00notes\n")
	return f
}

func (f fixture) args(command string, extra ...string) []string {
	args := []string{command, "--platform", f.platform, "--project", f.project, "--repository", docsRepository, "--deployment", "publish", "--artifact", f.artifact}
	return append(args, extra...)
}

func (f fixture) local(command string, extra ...string) []string {
	args := f.args(command, "--target", f.target, "--plan", f.plan)
	return append(args, extra...)
}

func checkCLI(t *testing.T, code int, args []string, want ...string) string {
	t.Helper()
	var out, stderr bytes.Buffer
	got := run(args, &out, &stderr, local.OpenTarget)
	if got != code {
		t.Fatalf("exit %d, want %d: %s%s", got, code, &out, &stderr)
	}
	text := out.String() + stderr.String()
	for _, s := range want {
		if !strings.Contains(text, s) {
			t.Errorf("missing %q in %q", s, text)
		}
	}
	return text
}

func TestValidateProjects(t *testing.T) {
	f := newFixture(t)
	args := []string{"validate", "--platform", f.platform, "--project"}
	files, err := filepath.Glob(f.root + "/projects/*.hcl")
	must(t, err)
	checkCLI(t, 0, append(args, files...), "forecast: deployment release -> api-release", "job train -> model-training", "docs: deployment publish -> public-site", "handbook:", "reports: resource results -> private-bucket")
	declaration, _, _ := strings.Cut(read(t, f.project), "deployment ")
	write(t, f.project, declaration)
	checkCLI(t, 0, append(args, f.project), "no delegated operations")
	checkCLI(t, 2, append(args, f.project, f.project), "duplicate project")
	checkCLI(t, 2, append(args, f.root+"/rejected/retarget.hcl"), "deployment.publish.inputs.site")
}

func TestValidatePrintsTheEvaluatedPlatform(t *testing.T) {
	f := newFixture(t)
	platform := f.root + "/expressions/platform.hcl"
	if got := checkCLI(t, 0, []string{"validate", "--platform", platform, "--print"}); got != read(t, f.root+"/expressions/expected.json") {
		t.Fatalf("unexpected normalized platform:\n%s", got)
	}
	checkCLI(t, 2, []string{"validate", "--platform", f.root + "/expressions/rejected/local-cycle.hcl", "--print"}, "local-cycle.hcl:5: local.a: cycle local.a -> local.b -> local.a")
	checkCLI(t, 2, []string{"validate", "--platform", platform, "--print", "--project", f.project}, "usage: jaws-core validate")
	checkCLI(t, 2, []string{"validate", "--platform", platform, "--print=yes"}, "--print takes no value")
	checkCLI(t, 2, []string{"validate", "--platform", platform}, "usage: jaws-core validate")
}

func TestProjectValidation(t *testing.T) {
	cases := []struct{ test, project, old, new, want string }{
		{"wrong version", "docs", "contract_version =", "contract_version = \"0.4.0\" #", "contract_version"},
		{"duplicate attribute", "docs", "contract_version =", "project = \"docs\"\ncontract_version =", "redefined"},
		{"duplicate block", "docs", "deployment \"publish\" {", "deployment \"publish\" {}\ndeployment \"publish\" {", "duplicate block"},
		{"undelegated site", "docs", "directory = \"site\"", "directory = \"site\", site = \"other\"", "deployment.publish.inputs.site"},
		{"duplicate object key", "docs", "directory = \"site\"", "directory = \"site\", directory = \"other\"", "duplicate field"},
		{"template", "docs", "directory = \"site\"", "directory = \"${path}\"", "templates"},
		{"expression", "docs", "directory = \"site\"", "directory = var.directory", "literal"},
		{"directory traversal", "docs", "directory = \"site\"", "directory = \"../site\"", "relative file key"},
		{"unapproved GPU", "forecast", "gpu-small", "unapproved", "outside platform"},
		{"unapproved output", "forecast", "forecast/models", "unapproved/output", "outside platform"},
		{"job as deployment", "forecast", "job \"train\"", "deployment \"train\"", "deployment.train"},
		{"deployment as job", "forecast", "deployment \"release\"", "job \"release\"", "job.release"},
	}
	for _, c := range cases {
		t.Run(c.test, func(t *testing.T) {
			f := newFixture(t)
			write(t, f.project, read(t, f.root+"/projects/"+c.project+".hcl"))
			replace(t, f.project, c.old, c.new)
			checkCLI(t, 2, []string{"validate", "--platform", f.platform, "--project", f.project}, c.want)
		})
	}
}

func TestPlatformValidation(t *testing.T) {
	cases := []struct{ registry, old, new, want string }{
		{"projects", "\"staff-site\"", "\"public-site\"", "audience"},
		{"projects", "\"staff-handbook\"", "\"missing\"", "unknown site"},
		{"projects", "dev = \"development\"", "dev = \"missing\"", "environments.dev: unknown account"},
		{"accounts", "222222222222", "111111111111", "account ID already registered"},
		{"sites", "site \"staff-handbook\"", "site \"product-docs\"", "duplicate block label"},
		{"profiles", "profile \"gpu-small\"", "site \"gpu-small\"", "only profile blocks"},
		{"projects", "[\"private-bucket\"]", "[\"unknown\"]", "infrastructure"},
		{"projects", "[\"dev\", \"prod\"]", "[\"dev\", \"absent\"]", "must map to a registered account"},
		{"projects", "approval_required_in = [\"prod\"]", "approval_required_in = [\"stage\"]", "approval_required_in"},
		{"infrastructure", "on_removal =", "versioning = false\n  on_removal =", "versioning"},
	}
	for _, c := range cases {
		t.Run(c.want, func(t *testing.T) {
			f := newFixture(t)
			path := filepath.Join(filepath.Dir(f.platform), "registries", c.registry+".hcl")
			replace(t, path, c.old, c.new)
			checkCLI(t, 2, []string{"validate", "--platform", f.platform, "--project", f.project}, path+":", c.want)
		})
	}
}

func TestRegistrySource(t *testing.T) {
	f := newFixture(t)
	args := []string{"validate", "--platform", f.platform, "--project", f.project}
	original := read(t, f.platform)
	write(t, f.platform, original+"\nsite \"other\" {}\n")
	checkCLI(t, 2, args, "sites.hcl")
	write(t, f.platform, original)
	replace(t, f.platform, "\"sites\"", "\"../sites\"")
	checkCLI(t, 2, args, "registries")
	write(t, f.platform, original)
	p := filepath.Dir(f.platform) + "/registries/sites.hcl"
	must(t, os.Rename(p, f.root+"/outside"))
	checkCLI(t, 2, args, "regular file")
	must(t, os.Symlink(f.root+"/outside", p))
	checkCLI(t, 2, args, "regular file")
}

func TestInventoryPreview(t *testing.T) {
	f := newFixture(t)
	args := f.args("preview", "--inventory", f.inventory)
	rows := "add\tassets/site.css\noverwrite\tindex.html\nretain\tretained/notes.txt\n"
	original := read(t, f.inventory)
	out := checkCLI(t, 0, args, rows)
	if checkCLI(t, 0, args) != out || read(t, f.inventory) != original {
		t.Fatal("preview changed inputs or output")
	}
	write(t, f.inventory, `{"destination":"another-site","files":{}}`)
	checkCLI(t, 2, args, "destination")
	write(t, f.inventory, `{"destination":"product-docs","files":{"index.html":"unknown"}}`)
	checkCLI(t, 2, args, "index.html")
	write(t, f.inventory, `{"destination":"other","destination":"product-docs","files":{}}`)
	checkCLI(t, 2, args, "duplicate field")
	write(t, f.inventory, original)
	registry := filepath.Dir(f.platform) + "/registries/projects.hcl"
	if !namedOperationsFixture(t, f.platform) {
		replace(t, registry, `["public-site"]`, "[]")
	} else {
		replace(t, registry, `publish = { pipeline = "public-site" }`, "")
	}
	checkCLI(t, 2, args, "deployment.publish")
}

func TestRepositoryURLMatching(t *testing.T) {
	f := newFixture(t)
	registry := filepath.Join(filepath.Dir(f.platform), "registries", "projects.hcl")
	const enrolled = "https://git.example.com/engineering/platform/docs"
	replace(t, registry, docsRepository, enrolled)
	args := f.args("preview", "--inventory", f.inventory)
	i := slices.Index(args, "--repository") + 1
	args[i] = enrolled
	checkCLI(t, 0, args, "product-docs")
	for _, other := range []string{
		"https://gitlab.com/engineering/platform/docs",
		"https://git.example.com/engineering/Platform/docs",
		"engineering/platform/docs",
		"example-org/product-docs",
	} {
		args[i] = other
		checkCLI(t, 2, args, "repository URL must match", enrolled)
	}
}

func TestPrivateSitePreview(t *testing.T) {
	f := newFixture(t)
	f.project = f.root + "/projects/handbook.hcl"
	args := f.args("preview", "--inventory", f.inventory)
	args[slices.Index(args, "--repository")+1] = "https://gitlab.com/example-org/staff-handbook"
	checkCLI(t, 2, args, "private-site requires an operator-owned --s3-binding and --plan")
}

func TestPublishAndRemoval(t *testing.T) {
	f := newFixture(t)
	checkCLI(t, 0, f.local("preview"), "overwrite\tindex.html")
	must(t, os.Chmod(f.target+"/index.html", 0600))
	checkCLI(t, 0, f.local("publish"), "2 file(s) changed")
	info, err := os.Stat(f.target + "/index.html")
	must(t, err)
	if info.Mode().Perm() != 0600 {
		t.Fatal("lost file mode")
	}
	for _, key := range []string{"assets/site.css", "index.html"} {
		if read(t, f.target+"/"+key) != read(t, f.artifact+"/site/"+key) {
			t.Fatal(key)
		}
	}
	f.plan = f.root + "/next.json"
	checkCLI(t, 0, f.local("preview"), "unchanged\tassets/site.css\nunchanged\tindex.html\nretain\tnotes.txt")
	must(t, os.Remove(f.artifact+"/site/index.html"))
	f.plan = f.root + "/removal.json"
	checkCLI(t, 0, f.local("preview"), "remove\tindex.html")
	checkCLI(t, 0, f.local("publish"))
	if _, err := os.Stat(f.target + "/index.html"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("index still present")
	}
	if read(t, f.target+"/notes.txt") != "operator\x00notes\n" {
		t.Fatal("changed retained file")
	}
}

func TestStalePreview(t *testing.T) {
	f := newFixture(t)
	checkCLI(t, 0, f.local("preview"))
	write(t, f.target+"/index.html", "unexpected edit")
	for _, flags := range [][]string{nil, {"--resume"}} {
		checkCLI(t, 2, f.local("publish", flags...), "target changed at", "index.html")
	}
	if _, err := os.Stat(f.target + "/assets"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("wrote before stale check")
	}
	if read(t, f.target+"/index.html") != "unexpected edit" || read(t, f.target+"/notes.txt") != "operator\x00notes\n" {
		t.Fatal("changed stale target")
	}
}

func TestPlanIdentityAndInputs(t *testing.T) {
	f := newFixture(t)
	checkCLI(t, 0, f.local("preview"))
	target := f.target
	f.target = f.root + "/copy"
	must(t, os.CopyFS(f.target, os.DirFS(target)))
	checkCLI(t, 2, f.local("publish"), "plan does not match")
	f.target = target
	write(t, f.artifact+"/site/index.html", "changed build")
	checkCLI(t, 2, f.local("publish"), "artifact changed at", "index.html")
	must(t, os.Remove(f.target+"/index.html"))
	must(t, os.Symlink(f.target+"/notes.txt", f.target+"/index.html"))
	f.plan = f.root + "/again"
	checkCLI(t, 2, f.local("preview"), "index.html")
}

func TestOwnershipConflict(t *testing.T) {
	for _, key := range []string{"notes.txt", "new.txt"} {
		t.Run(key, func(t *testing.T) {
			f := newFixture(t)
			write(t, f.artifact+"/site/"+key, "unowned")
			checkCLI(t, 1, f.local("preview"), "conflict\t"+key)
			if _, err := os.Stat(f.plan); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("wrote a blocked plan")
			}
			if read(t, f.target+"/notes.txt") != "operator\x00notes\n" {
				t.Fatal("overwrote operator file")
			}
		})
	}
}

func TestArtifactSymlink(t *testing.T) {
	f := newFixture(t)
	must(t, os.Symlink(f.inventory, f.artifact+"/site/link.txt"))
	checkCLI(t, 2, f.local("preview"), "link.txt")
}

// The child runs the same CLI and real filesystem operations. Only the test
// executable injects SIGKILL after the first completed replacement.
type killAfterPut struct{ site.Target }

func (t killAfterPut) Put(key, previous, digest string, source io.Reader) error {
	if err := t.Target.Put(key, previous, digest, source); err != nil {
		return err
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
		return err
	}
	// Delivery can follow the syscall's return. Keep the child at this write
	// boundary until the kernel terminates it.
	select {}
}

func TestKilledPublisher(t *testing.T) {
	if os.Getenv("JAWS_TEST_CHILD") == "1" {
		args := os.Args[slices.Index(os.Args, "--")+1:]
		open := func(target, artifact, plan string, publish bool) (site.Target, error) {
			dst, err := local.OpenTarget(target, artifact, plan, publish)
			return killAfterPut{dst}, err
		}
		os.Exit(run(args, os.Stdout, os.Stderr, open))
	}
	f := newFixture(t)
	checkCLI(t, 0, f.local("preview"))
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestKilledPublisher$", "--"}, f.local("publish")...)...)
	cmd.Env = append(os.Environ(), "JAWS_TEST_CHILD=1")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("expected SIGKILL, got %v: %s", err, out)
	}
	css := f.target + "/assets/site.css"
	info, err := os.Stat(css)
	must(t, err)
	if read(t, css) != read(t, f.artifact+"/site/assets/site.css") || read(t, f.target+"/index.html") != "old page" {
		t.Fatal("unexpected partial state")
	}
	checkCLI(t, 2, f.local("publish"), "target changed")
	checkCLI(t, 0, f.local("publish", "--resume"), "1 file(s) changed")
	after, err := os.Stat(css)
	must(t, err)
	if !os.SameFile(info, after) {
		t.Fatal("rewrote completed file")
	}
	checkCLI(t, 0, f.local("publish", "--resume"), "0 file(s) changed")
	if read(t, f.target+"/index.html") != read(t, f.artifact+"/site/index.html") || read(t, f.target+"/notes.txt") != "operator\x00notes\n" {
		t.Fatal("unexpected recovered contents")
	}
}

func TestSavedPlanRequiresCurrentPlatformBinding(t *testing.T) {
	f := newFixture(t)
	checkCLI(t, 0, f.local("preview"))
	replace(t, filepath.Dir(f.platform)+"/registries/sites.hcl", "docs.example.com", "other.example.com")
	checkCLI(t, 2, f.local("publish", "--resume"), "plan does not match")
	if read(t, f.target+"/index.html") != "old page" {
		t.Fatal("applied an obsolete binding")
	}
}

func TestPlanPlacementAndExclusiveCreation(t *testing.T) {
	f := newFixture(t)
	for _, path := range []string{f.target + "/plan", f.artifact + "/plan"} {
		f.plan = path
		checkCLI(t, 2, f.local("preview"), "outside the target and artifact")
	}
	f.plan = f.root + "/plan"
	checkCLI(t, 0, f.local("preview"))
	old := read(t, f.plan)
	checkCLI(t, 2, f.local("preview"))
	if read(t, f.plan) != old {
		t.Fatal("replaced existing plan")
	}
}

func TestResumeRejectsModifiedRetainedFile(t *testing.T) {
	f := newFixture(t)
	checkCLI(t, 0, f.local("preview"))
	write(t, f.target+"/notes.txt", "retained edit")
	checkCLI(t, 2, f.local("publish", "--resume"), "target changed at", "notes.txt")
	if read(t, f.target+"/index.html") != "old page" {
		t.Fatal("wrote despite retained-file drift")
	}
}
