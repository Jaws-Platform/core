package main

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestCLIBranding(t *testing.T) {
	version := strings.TrimSpace(read(t, "../../version.txt"))
	if strings.TrimSpace(banner) == "" || strings.IndexFunc(banner, func(r rune) bool {
		return r != '\n' && (r < ' ' || r > '~')
	}) >= 0 {
		t.Fatal("the banner must contain printable ASCII art")
	}

	for _, entry := range []struct {
		name  string
		run   func([]string, io.Writer, io.Writer) int
		usage string
	}{
		{"jaws", runJAWS, "Usage: jaws "},
		{"jaws core", func(args []string, out, stderr io.Writer) int {
			return runJAWS(append([]string{"core"}, args...), out, stderr)
		}, "usage: jaws-core "},
		{"jaws-core", func(args []string, out, stderr io.Writer) int {
			return run(args, out, stderr, nil)
		}, "usage: jaws-core "},
	} {
		t.Run(entry.name, func(t *testing.T) {
			output := func(arg string) string {
				t.Helper()
				var out, stderr bytes.Buffer
				code := entry.run(strings.Fields(arg), &out, &stderr)
				if code != 0 || stderr.Len() != 0 {
					t.Fatalf("%s: exit %d, stderr %q", arg, code, stderr.String())
				}
				return out.String()
			}
			for _, arg := range []string{"--help", "-h", "help"} {
				got := output(arg)
				if !strings.HasPrefix(got, banner+"\n\n"+entry.usage) || strings.Count(got, banner) != 1 || !strings.Contains(got, "--version") {
					t.Errorf("%s: unexpected help %q", arg, got)
				}
			}
			for _, arg := range []string{"version", "--version"} {
				if got := output(arg); got != banner+"\n\nJAWS Core v"+version+"\n" {
					t.Errorf("%s: unexpected version %q", arg, got)
				}
				if got := output(arg + " --short"); got != version+"\n" {
					t.Errorf("%s --short: expected only the version number, got %q", arg, got)
				}
			}
		})
	}
}

func TestBannerExcludedFromErrorsAndSubcommandHelp(t *testing.T) {
	for _, args := range [][]string{nil, {"--version", "extra"}, {"core", "version", "--short", "extra"}, {"core", "unknown"}} {
		var out, stderr bytes.Buffer
		if code := runJAWS(args, &out, &stderr); code != 2 || out.Len() != 0 || stderr.Len() == 0 || strings.Contains(stderr.String(), banner) {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out.String(), stderr.String())
		}
	}
	if got := checkCLI(t, 0, []string{"validate", "--help"}); got != validateUsage+"\n" {
		t.Errorf("unexpected validate help %q", got)
	}
}
