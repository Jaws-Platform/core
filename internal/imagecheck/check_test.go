package imagecheck

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Jaws-Platform/contract/examples"
)

func TestLabelVectors(t *testing.T) {
	raw, err := fs.ReadFile(examples.Files(), "image-check/labels.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		Accept []struct {
			Name, Label string
			Argv        []string
			ArgvSHA256  string `json:"argv_sha256"`
		}
		Reject []struct{ Name, Label string }
	}
	if err := json.Unmarshal(raw, &vectors); err != nil || len(vectors.Accept) == 0 || len(vectors.Reject) == 0 {
		t.Fatalf("unexpected vectors: %v", err)
	}
	for _, tc := range vectors.Accept {
		if argv, err := ParseLabel(tc.Label); err != nil || !slices.Equal(argv, tc.Argv) || *digest([]byte(tc.Label)) != tc.ArgvSHA256 {
			t.Errorf("%s: %q, %v", tc.Name, argv, err)
		}
	}
	for _, tc := range vectors.Reject {
		if argv, err := ParseLabel(tc.Label); err == nil {
			t.Errorf("accepted %s: %q", tc.Name, argv)
		}
	}
	if _, err := ParseLabel(`["/app/check",null]`); err == nil {
		t.Error("accepted a null element")
	}
}

// fake stands in for docker and records every command.
type fake struct {
	label          *string
	stdout, stderr string
	exit           int
	startError     string
	hang, oom      bool
	calls          [][]string
}

func (f *fake) run(ctx context.Context, stdout, stderr io.Writer, args ...string) error {
	f.calls = append(f.calls, args)
	switch strings.Join(args[:2], " ") {
	case "image inspect":
		labels := map[string]string{}
		if f.label != nil {
			labels[Label] = *f.label
		}
		return json.NewEncoder(stdout).Encode([]any{map[string]any{"Id": "sha256:local", "Config": map[string]any{"Labels": labels}}})
	case "start --attach":
		io.WriteString(stdout, f.stdout)
		io.WriteString(stderr, f.stderr)
		if f.hang {
			<-ctx.Done()
			return ctx.Err()
		}
		if f.exit != 0 || f.startError != "" {
			return errors.New("exit status")
		}
	case "container inspect":
		status := "exited"
		if f.startError != "" {
			status = "created"
		}
		return json.NewEncoder(stdout).Encode([]any{map[string]any{"State": map[string]any{
			"Status": status, "ExitCode": f.exit, "OOMKilled": f.oom, "Error": f.startError}}})
	}
	return nil
}

func (f *fake) check(t *testing.T) *Report {
	t.Helper()
	budget := Budget
	if f.hang {
		budget = 20 * time.Millisecond
	}
	r, err := run(context.Background(), f.run, "candidate", "sha256:published", budget)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func named(value string) *string { return &value }

func TestCheckVerdicts(t *testing.T) {
	const check = `["/app/check","--offline"]`
	for _, tc := range []struct {
		name   string
		docker fake
		reason string
		exit   any
	}{
		{"pass", fake{label: named(check)}, "", 0},
		{"nonzero exit", fake{label: named(check), exit: 3}, ExitNonzero, 3},
		{"cannot start", fake{label: named(check), exit: 127, startError: "no such file"}, ExitNonzero, 127},
		{"timeout", fake{label: named(check), hang: true, stdout: `{"a":1}`}, Timeout, nil},
		{"missing label", fake{}, MissingLabel, nil},
		{"malformed label", fake{label: named("/app/check")}, MalformedLabel, nil},
		{"empty label", fake{label: named("")}, MalformedLabel, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.docker.check(t)
			record, err := r.Encode()
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err := json.Unmarshal(record, &got); err != nil || len(got) != 12 {
				t.Fatalf("record %s, %v", record, err)
			}
			outcome, reason := "passed", any(nil)
			if tc.reason != "" {
				outcome, reason = "failed", tc.reason
			}
			if got["outcome"] != outcome || got["reason"] != reason || fmt.Sprint(got["exit_code"]) != fmt.Sprint(tc.exit) ||
				got["image_digest"] != "sha256:published" || got["schema"] != "jaws.check-result/1" || got["context"] != "build" {
				t.Fatalf("unexpected record %s", record)
			}
			labelProblem := tc.reason == MissingLabel || tc.reason == MalformedLabel
			if labelProblem != (got["duration_ms"] == nil) || labelProblem != (got["details_sha256"] == nil) ||
				(tc.reason == MissingLabel) != (got["argv_sha256"] == nil) {
				t.Fatalf("unexpected nulls in %s", record)
			}
			removed := slices.ContainsFunc(tc.docker.calls, func(args []string) bool { return args[0] == "rm" })
			if removed == labelProblem {
				t.Fatalf("container removal = %v: %q", removed, tc.docker.calls)
			}
		})
	}
}

func TestCheckIsIsolated(t *testing.T) {
	f := fake{label: named(`["/app/check","--network","host"]`)}
	f.check(t)
	i := slices.IndexFunc(f.calls, func(args []string) bool { return args[0] == "create" })
	args := f.calls[i]
	end := slices.Index(args, "--")
	if got := args[end+1:]; !slices.Equal(got, []string{"sha256:local", "--network", "host"}) {
		t.Fatalf("project text reached docker's options: %q", args)
	}
	flags := strings.Join(args[:end], " ")
	for _, want := range []string{"--pull never", "--network none", "--cap-drop ALL", "--security-opt no-new-privileges",
		"--tmpfs /tmp:rw,mode=1777,size=64m", "--memory 2g", "--memory-swap 2g", "--pids-limit 256",
		"--env JAWS_CHECK=build", "--entrypoint=/app/check"} {
		if !strings.Contains(flags, want) {
			t.Errorf("missing %q in %q", want, flags)
		}
	}
	for _, banned := range []string{"--volume", "--mount", "--privileged", "--user", "docker.sock"} {
		if strings.Contains(flags, banned) {
			t.Errorf("unexpected %q in %q", banned, flags)
		}
	}
}

func TestOutputNeverChangesTheVerdict(t *testing.T) {
	for _, tc := range []struct {
		name, output string
		kept         bool
	}{
		{"object", `{"engine": "v1", "moves": 7}` + "\n", true},
		{"markup", `{"a":"<b>&"}`, true},
		{"empty", "", false},
		{"text", "ok\n", false},
		{"array", "[1]", false},
		{"two objects", "{} {}", false},
		{"NaN", `{"a":NaN}`, false},
		{"exponents", `{"a":[` + strings.Repeat("1e5,", 1400) + `1]}`, true},
		{"non-ASCII", `{"a":"` + strings.Repeat("é", 3000) + `"}`, true},
		{"invalid UTF-8", "{\"a\":\"\xff\"}", false},
		{"deep nesting", `{"a":` + strings.Repeat("[", 3000) + strings.Repeat("]", 3000) + "}", true},
		{"too long", `{"a":"` + strings.Repeat("x", outputLimit) + `"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fake{label: named(`["/app/check"]`), stdout: tc.output}
			r := f.check(t)
			record, err := r.Encode()
			if err != nil || !r.Passed() || !json.Valid(record) || len(record) > resultLimit {
				t.Fatalf("passed=%v, %d bytes, %v", r.Passed(), len(record), err)
			}
			if kept := r.Details != nil; kept != tc.kept {
				t.Fatalf("details kept = %v", kept)
			}
			if want := digest([]byte(tc.output[:min(len(tc.output), outputLimit)])); *r.DetailsSHA256 != *want {
				t.Fatalf("details_sha256 %s, want %s", *r.DetailsSHA256, *want)
			}
		})
	}
}

func TestProjectTextCannotCommandTheRunner(t *testing.T) {
	const hostile = "::add-mask::x\n  ::stop-commands::y\n##[error]z\n\x1b[2J```\n````\r::error::w\nlast line\n"
	f := fake{label: named("[\n\"/app/##[error]\"\n]"), exit: 1, stderr: strings.Repeat("early\n", 2000) + hostile}
	r := f.check(t)
	for line := range strings.SplitSeq(r.Log(), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "::") || strings.Contains(line, "##[") || strings.ContainsAny(line, "\x1b\r") {
			t.Errorf("command reached the log: %q", line)
		}
	}
	if !strings.Contains(r.Log(), "last line") || strings.Count(r.Log(), "early") > tailLimit/5 {
		t.Errorf("log lost the end or kept too much:\n%s", r.Log())
	}
	if !strings.Contains(r.Summary(), "\n`````text\n") {
		t.Errorf("output can close its fence:\n%s", r.Summary())
	}
	if record, _ := r.Encode(); bytes.Contains(record, []byte("last line")) {
		t.Error("standard error reached the record")
	}
	bad := fake{label: named("::error::x\n::error::y")}
	if log := bad.check(t).Log(); strings.Contains(log, "\n::") {
		t.Errorf("malformed label reached the log raw: %q", log)
	}
}

func TestInterruptRemovesTheContainer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := fake{label: named(`["/app/check"]`), hang: true}
	docker := func(c context.Context, stdout, stderr io.Writer, args ...string) error {
		if args[0] == "start" {
			cancel()
		}
		if args[0] == "rm" && c.Err() != nil {
			t.Error("removal used a cancelled context")
		}
		return f.run(c, stdout, stderr, args...)
	}
	if _, err := Run(ctx, docker, "candidate", ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if last := f.calls[len(f.calls)-1]; last[0] != "rm" {
		t.Fatalf("last command %q", last)
	}
}

// The fake cannot show that docker honors the flags. CI sets JAWS_TEST_IMAGE to
// an image with a shell.
func TestDocker(t *testing.T) {
	base := os.Getenv("JAWS_TEST_IMAGE")
	if base == "" {
		t.Skip("JAWS_TEST_IMAGE is not set")
	}
	for _, tc := range []struct{ name, script, reason string }{
		{"isolated", `test "$JAWS_CHECK" = build && touch /tmp/ok && test ! -e /sys/class/net/eth0 && grep -q '^CapEff:.0*$' /proc/self/status && echo '{"ok":true}'`, ""},
		{"fails", `echo broken >&2; exit 4`, ExitNonzero},
		{"hangs", `trap "" TERM; sleep 60`, Timeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			argv, _ := json.Marshal([]string{"sh", "-c", tc.script})
			tag := "jaws-check-test:" + tc.name
			change := "LABEL " + Label + "='" + strings.ReplaceAll(string(argv), "'", `\u0027`) + "'"
			name := "jaws-check-fixture-" + tc.name
			for _, args := range [][]string{{"create", "--name", name, base}, {"commit", "--change", change, name, tag}, {"rm", name}} {
				var diag bytes.Buffer
				if err := CLI(ctx, io.Discard, &diag, args...); err != nil {
					t.Fatalf("docker %s: %v: %s", args[0], err, diag.String())
				}
			}
			t.Cleanup(func() { _ = CLI(ctx, io.Discard, io.Discard, "image", "rm", tag) })
			budget := Budget
			if tc.reason == Timeout {
				budget = 2 * time.Second
			}
			r, err := run(ctx, CLI, tag, "sha256:published", budget)
			if err != nil {
				t.Fatal(err)
			}
			if got := r.Reason; tc.reason == "" && got != nil || tc.reason != "" && (got == nil || *got != tc.reason) {
				t.Fatalf("unexpected verdict:\n%s", r.Log())
			}
			if tc.reason == "" && string(r.Details) != `{"ok":true}` {
				t.Fatalf("details %s", r.Details)
			}
			var left bytes.Buffer
			if err := CLI(ctx, &left, io.Discard, "ps", "--all", "--quiet", "--filter", "name=jaws-check-"); err != nil || left.Len() != 0 {
				t.Fatalf("container left behind: %s, %v", left.String(), err)
			}
		})
	}
}
