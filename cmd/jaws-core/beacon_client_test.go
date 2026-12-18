package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// beaconHome gives the test its own home folder, holding a config file when
// source is not empty, and an environment that names no Beacon and no identity.
func beaconHome(t *testing.T, source string) (path string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, name := range append([]string{"JAWS_PROFILE", "JAWS_BEACON_URL", "JAWS_CONFIG_FILE", "AWS_SECRET_ACCESS_KEY", "AWS_SECRET_KEY"}, awsIdentityVariables...) {
		t.Setenv(name, "")
	}
	path = filepath.Join(home, ".jaws", "config.hcl")
	if source != "" {
		must(t, os.Mkdir(filepath.Dir(path), 0700))
		write(t, path, source)
	}
	return path
}

func gw(id string) string { return "https://" + id + ".execute-api.us-east-1.amazonaws.com/prod" }

var fourProfiles = `profile "default" {
  beacon_url  = "` + gw("a") + `"
  aws_profile = "aws-a"
}
profile "b" {
  beacon_url  = "` + gw("b") + `"
  aws_profile = "aws-b"
}
profile "no-url" {
  aws_profile = "aws-c"
}
profile "no-aws" {
  beacon_url = "` + gw("d") + `"
}
`

func TestWhichBeaconAndIdentityWin(t *testing.T) {
	for name, tc := range map[string]struct {
		flags              beaconFlags
		env                map[string]string
		origin, awsProfile string // an empty awsProfile means the SDK's usual order
	}{
		"file only":                       {beaconFlags{}, nil, gw("a"), "aws-a"},
		"variable picks the profile":      {beaconFlags{}, map[string]string{"JAWS_PROFILE": "b"}, gw("b"), "aws-b"},
		"flag beats the variable":         {beaconFlags{profile: "default"}, map[string]string{"JAWS_PROFILE": "b"}, gw("a"), "aws-a"},
		"exported address beats the file": {beaconFlags{}, map[string]string{"JAWS_BEACON_URL": gw("x")}, gw("x"), "aws-a"},
		"and a profile from a variable":   {beaconFlags{}, map[string]string{"JAWS_PROFILE": "b", "JAWS_BEACON_URL": gw("x")}, gw("x"), "aws-b"},
		"--profile beats exported values": {beaconFlags{profile: "b"}, map[string]string{"JAWS_BEACON_URL": gw("x"), "AWS_PROFILE": "x", "AWS_ACCESS_KEY_ID": "x"}, gw("b"), "aws-b"},
		"--beacon-url beats --profile":    {beaconFlags{profile: "b", url: gw("y")}, nil, gw("y"), "aws-b"},
		"--beacon-url beats the variable": {beaconFlags{url: gw("y")}, map[string]string{"JAWS_BEACON_URL": gw("x")}, gw("y"), "aws-a"},
		"profile without an identity":     {beaconFlags{profile: "no-aws"}, map[string]string{"AWS_PROFILE": "x"}, gw("d"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			beaconHome(t, fourProfiles)
			for key, value := range tc.env {
				t.Setenv(key, value)
			}
			c, err := tc.flags.connect()
			if err != nil || c.origin != tc.origin || c.region != "us-east-1" || c.awsProfile != tc.awsProfile {
				t.Fatalf("%+v %v", c, err)
			}
		})
	}
}

func TestAnIdentityInTheEnvironmentIsKept(t *testing.T) {
	for _, name := range []string{"AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_ACCESS_KEY_ID", "AWS_ACCESS_KEY", "AWS_WEB_IDENTITY_TOKEN_FILE",
		"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "AWS_CONTAINER_CREDENTIALS_FULL_URI"} {
		t.Run(name, func(t *testing.T) {
			beaconHome(t, fourProfiles)
			t.Setenv(name, "x")
			if c, err := (beaconFlags{}).connect(); err != nil || c.origin != gw("a") || c.awsProfile != "" {
				t.Fatalf("%+v %v", c, err)
			}
		})
	}
}

func TestBeaconSettingsRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		source string
		flags  beaconFlags
		env    map[string]string
		want   string
	}{
		"nothing set":          {"", beaconFlags{}, nil, "No Beacon address. Run jaws configure, or set JAWS_BEACON_URL."},
		"unknown profile":      {fourProfiles, beaconFlags{profile: "c"}, nil, "default, b, no-url, no-aws"},
		"unknown, by variable": {fourProfiles, beaconFlags{}, map[string]string{"JAWS_PROFILE": "c", "JAWS_BEACON_URL": gw("x")}, "default, b, no-url, no-aws"},
		"profile and no file":  {"", beaconFlags{profile: "c"}, nil, "jaws configure --profile c"},
		// It must not fall back to another installation's address.
		"--profile without an address": {fourProfiles, beaconFlags{profile: "no-url"}, map[string]string{"JAWS_BEACON_URL": gw("x")}, `"no-url" has no beacon_url`},
		"broken file":                  {"profile {", beaconFlags{}, nil, "config.hcl:1"},
		"mistyped file path":           {"", beaconFlags{}, map[string]string{"JAWS_CONFIG_FILE": "/nowhere.hcl"}, "/nowhere.hcl"},
		"bad flag address":             {"", beaconFlags{url: "https://example.com"}, nil, "--beacon-url must be"},
		"bad exported address":         {"", beaconFlags{}, map[string]string{"JAWS_BEACON_URL": "https://example.com"}, "JAWS_BEACON_URL must be"},
	} {
		t.Run(name, func(t *testing.T) {
			beaconHome(t, tc.source)
			for key, value := range tc.env {
				t.Setenv(key, value)
			}
			if c, err := tc.flags.connect(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%+v %v", c, err)
			}
		})
	}
}

// A broken file must not stop a command that has all it needs.
func TestCINeverOpensTheFile(t *testing.T) {
	for _, env := range []map[string]string{
		{"JAWS_BEACON_URL": gw("x"), "AWS_ACCESS_KEY_ID": "x"},
		{"JAWS_BEACON_URL": "http://127.0.0.1:8080"}, // not signed, so it needs no identity
	} {
		beaconHome(t, "profile {")
		for key, value := range env {
			t.Setenv(key, value)
		}
		if c, err := (beaconFlags{}).connect(); err != nil || c.origin != env["JAWS_BEACON_URL"] || c.awsProfile != "" {
			t.Errorf("%v: %+v %v", env, c, err)
		}
	}
}

func TestNoHomeFolder(t *testing.T) {
	beaconHome(t, "")
	t.Setenv("HOME", "")
	t.Setenv("JAWS_BEACON_URL", gw("x"))
	if c, err := (beaconFlags{}).connect(); err != nil || c.origin != gw("x") || c.awsProfile != "" {
		t.Fatalf("%+v %v", c, err)
	}
}

// An empty shell variable must not select the default profile's Beacon.
func TestEmptyProfileFlagIsRefused(t *testing.T) {
	beacon := newBeacon(t, map[string][]answer{"GET " + samplePath: {{200, sample(t, "waiting")}}})
	for _, command := range []string{"status", "cancel", "approve"} {
		for _, flag := range []string{"--profile", "--beacon-url"} {
			_, stderr := beaconCLI(t, 2, command, "--project", "weather", "--operation-id", sampleRelease, flag, "")
			if !strings.Contains(stderr, flag+" needs a value") {
				t.Errorf("%s %s: %s", command, flag, stderr)
			}
		}
	}
	if len(beacon.requests) != 0 {
		t.Error(beacon.requests)
	}
}

func TestProfileSignsWithItsOwnCredentials(t *testing.T) {
	beaconHome(t, "")
	dir := t.TempDir()
	write(t, filepath.Join(dir, "config"), "[profile aws-b]\nregion = us-east-1\n")
	write(t, filepath.Join(dir, "credentials"), "[aws-b]\naws_access_key_id = FROMPROFILE\naws_secret_access_key = s\n")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(dir, "config"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "credentials"))
	t.Setenv("AWS_ACCESS_KEY_ID", "EXPORTED")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "s")
	for awsProfile, want := range map[string]string{"aws-b": "FROMPROFILE", "": "EXPORTED"} {
		got, err := beaconClient{region: "us-east-1", awsProfile: awsProfile}.credentials(t.Context())
		if err != nil || got.AccessKeyID != want {
			t.Errorf("%q: %s %v", awsProfile, got.AccessKeyID, err)
		}
	}
}

func TestRefusalNamesTheProfiles(t *testing.T) {
	c := beaconClient{profile: "b", awsProfile: "aws-b"}
	denied := &beaconRefusal{403, "Beacon returned HTTP 403"}
	err := c.explain(denied)
	var refusal *beaconRefusal
	if !errors.As(err, &refusal) || refusal.status != 403 || !strings.HasPrefix(err.Error(), denied.text) ||
		!strings.Contains(err.Error(), `"b"`) || !strings.Contains(err.Error(), `"aws-b"`) {
		t.Error(err)
	}
	missing := &beaconRefusal{404, "Beacon returned HTTP 404"}
	if got := c.explain(missing); got != error(missing) {
		t.Error(got)
	}
	if got := (beaconClient{profile: "b"}).explain(denied); got != error(denied) {
		t.Error(got)
	}
	if got := c.explain(nil); got != nil {
		t.Error(got)
	}
}

func TestEveryReleaseCommandTakesAProfile(t *testing.T) {
	completed := sample(t, "completed")
	beacon := newBeacon(t, map[string][]answer{
		"POST /v1/projects/weather/operations": {{201, sample(t, "waiting")}},
		"GET " + samplePath:                    {{200, sample(t, "waiting")}},
		"POST " + samplePath + "/cancel":       {{200, completed}},
		"POST " + samplePath + "/retry":        {{200, completed}},
	})
	address := os.Getenv("JAWS_BEACON_URL")
	beaconHome(t, "profile \"b\" {\n  beacon_url = \""+address+"\"\n}\n")
	release := []string{"--project", "weather", "--operation-id", sampleRelease, "--profile", "b"}
	for _, args := range [][]string{
		append(submitArgs(t, samplePipeline), "--profile", "b"),
		append([]string{"status"}, release...),
		append([]string{"status", "--wait"}, release...),
		append([]string{"cancel"}, release...),
		append([]string{"retry"}, release...),
	} {
		beacon.requests = nil
		if _, stderr := beaconCLI(t, 0, args...); stderr != "" || len(beacon.requests) != 1 {
			t.Errorf("%v: %s%v", args[:2], stderr, beacon.requests)
		}
	}
	beacon.requests = nil
	var out, stderr bytes.Buffer
	args := append(release, "--key-file", "unused.pem")
	if code := runBeaconApprove(args, strings.NewReader("n\n"), &out, &stderr); code != 1 || len(beacon.requests) != 1 {
		t.Errorf("approve: exit %d, %s%v", code, &stderr, beacon.requests)
	}
}

// A container may run as a user who cannot reach HOME.
func TestUnreachableHomeFolder(t *testing.T) {
	beaconHome(t, "")
	t.Setenv("JAWS_BEACON_URL", gw("x"))
	locked := filepath.Join(t.TempDir(), "locked")
	must(t, os.Mkdir(locked, 0))
	for _, home := range []string{"/dev/null", locked} {
		t.Setenv("HOME", home)
		if c, err := (beaconFlags{}).connect(); err != nil || c.origin != gw("x") {
			t.Errorf("%s: %+v %v", home, c, err)
		}
		if _, err := (beaconFlags{profile: "b"}).connect(); err == nil {
			t.Errorf("%s: found profile b", home)
		}
	}
}

func TestExpiredLoginNamesTheProfiles(t *testing.T) {
	beaconHome(t, "")
	dir := t.TempDir()
	write(t, filepath.Join(dir, "config"), "[profile aws-b]\nsso_session = s\nsso_account_id = 111111111111\nsso_role_name = r\n"+
		"[sso-session s]\nsso_region = us-east-1\nsso_start_url = https://example.invalid/start\n")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(dir, "config"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "none"))
	_, err := beaconClient{region: "us-east-1", profile: "b", awsProfile: "aws-b"}.credentials(t.Context())
	if err == nil || !strings.Contains(err.Error(), `AWS profile "aws-b" from JAWS profile "b"`) {
		t.Fatal(err)
	}
}

// gateway answers for every execute-api address, and records who signed.
func gateway(t *testing.T, answer func(r *http.Request) (int, string)) *[]string {
	t.Helper()
	var signed []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		signed = append(signed, r.Host+" "+r.Header.Get("Authorization"))
		status, body := answer(r)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	before := http.DefaultTransport
	fake := server.Client().Transport.(*http.Transport).Clone()
	fake.TLSClientConfig.InsecureSkipVerify = true // the test server has no execute-api certificate
	fake.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	http.DefaultTransport = fake
	t.Cleanup(func() { http.DefaultTransport = before })
	return &signed
}

func TestProfileSignsForItsOwnBeacon(t *testing.T) {
	west := "https://west.execute-api.eu-west-3.amazonaws.com/prod"
	beaconHome(t, fourProfiles+"profile \"west\" {\n  beacon_url  = \""+west+"\"\n  aws_profile = \"aws-west\"\n}\n")
	dir := t.TempDir()
	write(t, filepath.Join(dir, "credentials"), "[aws-west]\naws_access_key_id = WESTKEY\naws_secret_access_key = s\n")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(dir, "none"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "credentials"))
	t.Setenv("JAWS_BEACON_URL", gw("leftover"))
	t.Setenv("AWS_ACCESS_KEY_ID", "LEFTOVER")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "s")

	allowed := true
	signed := gateway(t, func(r *http.Request) (int, string) {
		if !allowed || r.Method == http.MethodPost {
			return 403, `{"message":"Forbidden"}`
		}
		return 200, sample(t, "waiting")
	})
	release := []string{"--project", "weather", "--operation-id", sampleRelease, "--profile", "west"}
	beaconCLI(t, 0, append([]string{"status"}, release...)...)
	if len(*signed) != 1 || !strings.HasPrefix((*signed)[0], "west.execute-api.eu-west-3.amazonaws.com ") ||
		!strings.Contains((*signed)[0], "Credential=WESTKEY/") || !strings.Contains((*signed)[0], "/eu-west-3/execute-api/aws4_request") {
		t.Fatal(*signed)
	}

	// Each way to be refused names the profiles.
	const hint = `Signed with AWS profile "aws-west" from JAWS profile "west"`
	var out, stderr bytes.Buffer
	if code := runBeaconApprove(append(release, "--key-file", keyFile(t, pemKey(t, approverKey))), strings.NewReader("y\n"), &out, &stderr); code != 2 || !strings.Contains(stderr.String(), hint) {
		t.Errorf("approve: exit %d, %s", code, &stderr)
	}
	allowed = false
	poll := releasePoll
	releasePoll = time.Millisecond
	t.Cleanup(func() { releasePoll = poll })
	for _, command := range [][]string{{"status"}, {"status", "--wait"}, {"cancel"}, {"retry"}} {
		if _, stderr := beaconCLI(t, 2, append(command, release...)...); !strings.Contains(stderr, hint) {
			t.Errorf("%v: %s", command, stderr)
		}
	}
}

// A loopback request carries a token, so no profile signed it.
func TestLocalBeaconIsNotSigned(t *testing.T) {
	beaconHome(t, "profile \"default\" {\n  beacon_url  = \"http://127.0.0.1:8080\"\n  aws_profile = \"aws-a\"\n}\n")
	if c, err := (beaconFlags{}).connect(); err != nil || c.awsProfile != "" {
		t.Fatalf("%+v %v", c, err)
	}
}
