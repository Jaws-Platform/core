package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/Jaws-Platform/core/internal/userconfig"
)

func configure(t *testing.T, code int, input string, args ...string) (string, string) {
	t.Helper()
	var out, stderr bytes.Buffer
	if got := runConfigure(args, strings.NewReader(input), &out, &stderr); got != code {
		t.Fatalf("%v: exit %d, want %d: %s%s", args, got, code, &out, &stderr)
	}
	return out.String(), stderr.String()
}

func saved(t *testing.T, path, name string) userconfig.Profile {
	t.Helper()
	f, err := userconfig.Load(path)
	must(t, err)
	p, ok := f.Profile(name)
	if !ok {
		t.Fatalf("no profile %q in %+v", name, f)
	}
	return p
}

func absent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s exists: %v", path, err)
	}
}

func TestConfigureAsksForBothValues(t *testing.T) {
	path := beaconHome(t, "")
	configure(t, 0, gw("a")+"\naws-a\n")
	if got := saved(t, path, "default"); got != (userconfig.Profile{Name: "default", BeaconURL: gw("a"), AWSProfile: "aws-a"}) {
		t.Fatal(got)
	}
	out, _ := configure(t, 0, "\n-\n")
	if got := saved(t, path, "default"); got.BeaconURL != gw("a") || got.AWSProfile != "" {
		t.Fatal(got)
	}
	for _, want := range []string{`"default"`, path, gw("a"), "aws-a"} {
		if !strings.Contains(out, want) {
			t.Errorf("the questions do not show %s: %s", want, out)
		}
	}
}

func TestConfigureUsesTheSelectedProfile(t *testing.T) {
	path := beaconHome(t, "")
	configure(t, 0, gw("b")+"\naws-b\n", "--profile", "b")
	t.Setenv("JAWS_PROFILE", "c")
	configure(t, 0, gw("c")+"\naws-c\n")
	if b, c := saved(t, path, "b"), saved(t, path, "c"); b.AWSProfile != "aws-b" || c.AWSProfile != "aws-c" {
		t.Fatal(b, c)
	}
}

func TestConfigureWritesNothingOnAnEarlyEnd(t *testing.T) {
	path := beaconHome(t, "")
	for _, input := range []string{"", gw("a") + "\n"} {
		if _, stderr := configure(t, 2, input); !strings.Contains(stderr, "Nothing was saved") {
			t.Error(stderr)
		}
		absent(t, path)
	}
	// A last line without a line break is an answer.
	configure(t, 0, gw("a")+"\naws-a")
	if got := saved(t, path, "default"); got.AWSProfile != "aws-a" {
		t.Error(got)
	}
}

func TestConfigureRefusesABadAnswer(t *testing.T) {
	path := beaconHome(t, "")
	out, stderr := configure(t, 2, "https://me:hunter2@example.com\naws-a\n")
	if strings.Contains(out+stderr, "hunter2") || !strings.Contains(stderr, "beacon_url must be") {
		t.Error(out, stderr)
	}
	absent(t, path)
}

func TestConfigureSetAndUnset(t *testing.T) {
	path := beaconHome(t, "")
	configure(t, 0, "", "set", "beacon_url", gw("b"), "--profile", "b")
	configure(t, 0, "", "set", "--profile", "b", "aws_profile", "aws-b")
	if got := saved(t, path, "b"); got != (userconfig.Profile{Name: "b", BeaconURL: gw("b"), AWSProfile: "aws-b"}) {
		t.Fatal(got)
	}
	configure(t, 0, "", "unset", "beacon_url", "--profile", "b")
	configure(t, 0, "", "unset", "aws_profile", "--profile", "b")
	if got := saved(t, path, "b"); got != (userconfig.Profile{Name: "b"}) {
		t.Fatal(got)
	}
	before := read(t, path)
	for _, args := range [][]string{
		{"set", "region", "x"}, {"set", "aws_profile", ""}, {"set", "aws_profile"}, {"set", "aws_profile", "x", "y"},
		{"set", "aws_profile", "x", "--profile", ""}, {"set", "aws_profile", "x", "--profile", "a b"},
		{"unset", "aws_profile", "--profile", "missing"}, {"unset", "region", "--profile", "b"}, {"unset"}, {"bogus"}, {"list", "extra"}, {"profiles", "extra"},
	} {
		if _, stderr := configure(t, 2, "", args...); !strings.HasPrefix(stderr, "configure failed: ") && !strings.Contains(stderr, "\nconfigure failed: ") {
			t.Errorf("%v: %s", args, stderr)
		}
	}
	if got := read(t, path); got != before {
		t.Error(got)
	}
}

func TestConfigureCreatesTheFileThatTheVariableNames(t *testing.T) {
	path := beaconHome(t, "")
	other := path + ".d/mine.hcl"
	t.Setenv("JAWS_CONFIG_FILE", other)
	for _, args := range [][]string{{"list"}, {"profiles"}, {"unset", "aws_profile"}} {
		if _, stderr := configure(t, 2, "", args...); !strings.Contains(stderr, other+", which does not exist") {
			t.Errorf("%v: %s", args, stderr)
		}
	}
	configure(t, 0, "", "set", "aws_profile", "x")
	if got := saved(t, other, "default"); got.AWSProfile != "x" {
		t.Error(got)
	}
	absent(t, path)
}

func TestConfigureProfiles(t *testing.T) {
	beaconHome(t, "")
	if out, stderr := configure(t, 0, "", "profiles"); out != "" || !strings.Contains(stderr, "jaws configure") {
		t.Error(out, stderr)
	}
	beaconHome(t, fourProfiles)
	if out, stderr := configure(t, 0, "", "profiles"); out != "default\nb\nno-url\nno-aws\n" || stderr != "" {
		t.Error(out, stderr)
	}
}

func TestConfigureListShowsSources(t *testing.T) {
	path := beaconHome(t, fourProfiles)
	rows := func(args ...string) string {
		out, _ := configure(t, 0, "", append([]string{"list"}, args...)...)
		var got []string
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			got = append(got, strings.Join(strings.Fields(line), " "))
		}
		return strings.Join(got, "\n")
	}
	if got := rows(); got != "SETTING VALUE SOURCE\nprofile default default\nbeacon_url "+gw("a")+" "+path+"\naws_profile aws-a "+path {
		t.Error(got)
	}
	if got := rows("--profile", "no-url"); got != "SETTING VALUE SOURCE\nprofile no-url --profile\nbeacon_url - not set\naws_profile aws-c "+path {
		t.Error(got)
	}
	t.Setenv("JAWS_PROFILE", "b")
	t.Setenv("JAWS_BEACON_URL", gw("x"))
	t.Setenv("AWS_PROFILE", "mine")
	if got := rows(); got != "SETTING VALUE SOURCE\nprofile b JAWS_PROFILE\nbeacon_url "+gw("x")+" JAWS_BEACON_URL\naws_profile mine AWS_PROFILE" {
		t.Error(got)
	}
}

func TestConfigureListPrintsNoSecret(t *testing.T) {
	beaconHome(t, fourProfiles)
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIASECRET")
	out, stderr := configure(t, 0, "", "list")
	if strings.Contains(out+stderr, "AKIASECRET") || !strings.Contains(out, "AWS_ACCESS_KEY_ID") {
		t.Error(out, stderr)
	}
	t.Setenv("JAWS_BEACON_URL", "https://me:hunter2@example.com")
	if out, stderr = configure(t, 2, "", "list"); strings.Contains(out+stderr, "hunter2") {
		t.Error(out, stderr)
	}
}

func TestConfigureHelp(t *testing.T) {
	path := beaconHome(t, "")
	for _, args := range [][]string{{"configure", "--help"}, {"configure", "help"}, {"configure", "set", "--help"}} {
		var out, stderr bytes.Buffer
		if code := runJAWS(args, &out, &stderr); code != 0 || !strings.HasPrefix(out.String(), "Usage: jaws configure") || stderr.Len() != 0 {
			t.Errorf("%v: exit %d, %s%s", args, code, &out, &stderr)
		}
	}
	absent(t, path)
}

// The AWS SDK decides who signs. list has to name the same identity.
func TestConfigureListNamesTheIdentityThatSigns(t *testing.T) {
	keys := map[string]string{"AWS_ACCESS_KEY_ID": "AKIASECRET", "AWS_SECRET_ACCESS_KEY": "s"}
	for name, tc := range map[string]struct {
		env  map[string]string
		want string
	}{
		"keys beat a profile":          {map[string]string{"AWS_PROFILE": "mine"}, "aws_profile - AWS_ACCESS_KEY_ID"},
		"a web identity loses to keys": {map[string]string{"AWS_WEB_IDENTITY_TOKEN_FILE": "/token"}, "aws_profile - AWS_ACCESS_KEY_ID"},
	} {
		beaconHome(t, fourProfiles)
		for _, env := range []map[string]string{keys, tc.env} {
			for key, value := range env {
				t.Setenv(key, value)
			}
		}
		for _, args := range [][]string{{"list"}, {"list", "--profile", "no-aws"}} {
			out, _ := configure(t, 0, "", args...)
			if got := strings.Join(strings.Fields(out[strings.Index(out, "aws_profile"):]), " "); got != tc.want {
				t.Errorf("%s, %v: %s", name, args, got)
			}
		}
	}
	for want, env := range map[string]map[string]string{
		// A key without its secret is no identity to the SDK.
		"aws_profile mine AWS_PROFILE":              {"AWS_PROFILE": "mine", "AWS_ACCESS_KEY_ID": "AKIASECRET", "AWS_SECRET_ACCESS_KEY": ""},
		"aws_profile old AWS_DEFAULT_PROFILE":       {"AWS_DEFAULT_PROFILE": "old", "AWS_SECRET_ACCESS_KEY": ""},
		"aws_profile - AWS_WEB_IDENTITY_TOKEN_FILE": {"AWS_PROFILE": "mine", "AWS_WEB_IDENTITY_TOKEN_FILE": "/token", "AWS_SECRET_ACCESS_KEY": ""},
	} {
		beaconHome(t, fourProfiles)
		for key, value := range env {
			t.Setenv(key, value)
		}
		out, _ := configure(t, 0, "", "list")
		if got := strings.Join(strings.Fields(out[strings.Index(out, "aws_profile"):]), " "); got != want {
			t.Errorf("want %s, got %s", want, got)
		}
	}
}
