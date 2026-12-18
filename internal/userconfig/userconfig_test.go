package userconfig

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const two = `# mine
profile "default" {
  beacon_url  = "https://abc123.execute-api.us-east-1.amazonaws.com/prod"
  aws_profile = "tooling"
}

profile "customer-b" {
  beacon_url = "http://127.0.0.1:8080"
}
`

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path, data string) {
	t.Helper()
	must(t, os.WriteFile(path, []byte(data), 0600))
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	must(t, err)
	return string(data)
}

func TestLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.hcl")
	write(t, path, two)
	f, err := Load(path)
	want := []Profile{{"default", "https://abc123.execute-api.us-east-1.amazonaws.com/prod", "tooling"}, {"customer-b", "http://127.0.0.1:8080", ""}}
	if err != nil || f.Path != path || !slices.Equal(f.Profiles, want) {
		t.Fatal(f, err)
	}
	if p, ok := f.Profile("customer-b"); !ok || p != want[1] {
		t.Error(p, ok)
	}
	if p, ok := f.Profile("customer-c"); ok {
		t.Error(p)
	}
	if _, err := Load(path + ".missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestLoadNamesTheLineOfAMistake(t *testing.T) {
	for source, want := range map[string]string{
		"profile \"a\" {\n  beacon_ulr = \"x\"\n}\n":                        ":2: ",
		"profile \"a\" {}\nregion = \"x\"\n":                                ":2: ",
		"profile \"a\" {}\nprofile \"a\" {}\n":                              ":2: ",
		"profile \"-a\" {}\n":                                               ":1: ",
		"profile {}\n":                                                      ":1: ",
		"profile \"a\" {\n  aws_profile = \"\"\n}\n":                        ":2: ",
		"profile \"a\" {\n  aws_profile = \"x\\ny\"\n}\n":                   ":2: ",
		"profile \"a\" {\n  aws_profile = null\n}\n":                        ":2: ",
		"profile \"a\" {\n  aws_profile = 7\n}\n":                           ":2: ",
		"profile \"a\" {\n  aws_profile = other\n}\n":                       ":2: ",
		"profile \"a\" {\n  beacon_url = \"https://me:hunter2@x.com\"\n}\n": ":2: ",
		"profile \"a\" {\n":                                                 ":",
	} {
		path := filepath.Join(t.TempDir(), "config.hcl")
		write(t, path, source)
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), path+want) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v", source, err)
		}
	}
}

func TestPath(t *testing.T) {
	t.Setenv("HOME", "/home/ann")
	t.Setenv("JAWS_CONFIG_FILE", "")
	if p, explicit, err := Path(); p != "/home/ann/.jaws/config.hcl" || explicit || err != nil {
		t.Fatal(p, explicit, err)
	}
	t.Setenv("JAWS_CONFIG_FILE", "/tmp/other.hcl")
	if p, explicit, err := Path(); p != "/tmp/other.hcl" || !explicit || err != nil {
		t.Fatal(p, explicit, err)
	}
}

func TestParseAddress(t *testing.T) {
	for _, address := range []string{
		"", "http://example.invalid:8080", "http://127.0.0.1", "http://localhost:8080",
		"https://127.0.0.1:8080", "http://127.0.0.1:8080/v1", "http://127.0.0.1:8080?x=y",
		"http://user:password@127.0.0.1:8080", "http://127.0.0.1:65536",
		"https://abc.execute-api.us-east-1.amazonaws.com", "https://abc.execute-api.us-east-1.amazonaws.com/prod?x=y",
		"https://user:password@abc.execute-api.us-east-1.amazonaws.com/prod", "https://beacon.example.com/prod",
	} {
		if _, _, err := ParseAddress(address); err == nil || !strings.HasPrefix(err.Error(), "must be ") || address != "" && strings.Contains(err.Error(), address) {
			t.Errorf("address %q was accepted or echoed: %v", address, err)
		}
	}
	for address, want := range map[string][2]string{
		"https://abc.execute-api.us-east-1.amazonaws.com/prod":  {"https://abc.execute-api.us-east-1.amazonaws.com/prod", "us-east-1"},
		"https://abc.execute-api.eu-west-3.amazonaws.com/prod/": {"https://abc.execute-api.eu-west-3.amazonaws.com/prod", "eu-west-3"},
		"http://127.0.0.1:8080/":                                {"http://127.0.0.1:8080", ""},
	} {
		if origin, region, err := ParseAddress(address); origin != want[0] || region != want[1] || err != nil {
			t.Errorf("%s: %q, %q, %v", address, origin, region, err)
		}
	}
	if origin, err := ParseLoopback("https://abc.execute-api.us-east-1.amazonaws.com/prod"); err == nil {
		t.Errorf("a gateway passed as loopback: %s", origin)
	}
}
