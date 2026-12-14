package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	templates "github.com/Jaws-Platform/contract/pipeline"
)

var approverKey = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{9}, ed25519.SeedSize))

func pemKey(t *testing.T, key any) string {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	must(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func keyFile(t *testing.T, text string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "approver.pem")
	must(t, os.WriteFile(file, []byte(text), 0o600))
	return file
}

// approve runs the command with an answer typed at its question.
func approve(t *testing.T, code int, typed string, more ...string) (out, stderr string) {
	t.Helper()
	var stdout, problems bytes.Buffer
	args := append([]string{"--project", "weather", "--operation-id", sampleRelease}, more...)
	if got := runBeaconApprove(args, strings.NewReader(typed), &stdout, &problems); got != code {
		t.Fatalf("exit %d, want %d: %s%s", got, code, &stdout, &problems)
	}
	return stdout.String(), problems.String()
}

func waitingBeacon(t *testing.T, body string) *fakeBeacon {
	t.Helper()
	return newBeacon(t, map[string][]answer{"GET " + samplePath: {{200, body}, {200, sample(t, "healthy")}},
		"POST " + samplePath + "/approval": {{202, `{"status":"awaiting_verification"}`}}})
}

func TestApproveShowsAndSigns(t *testing.T) {
	beacon := waitingBeacon(t, sample(t, "waiting"))
	before := time.Now().Unix()
	out, _ := approve(t, 0, "y\n", "--key-file", keyFile(t, pemKey(t, approverKey)))
	old, image := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	for _, want := range []string{
		"dev    passed   deploy, check image\n",
		"prod: " + old + "\n   -> " + image + "\n",
		"approval by platform-owner, then deploy, healthy for 5m\n",
		"Approve this release for prod? [y/N] ",
		"Signed with " + templates.FormatPublicKey(approverKey.Public().(ed25519.PublicKey)),
		"prod   running  approval platform-owner, deploy, [healthy for 5m, 79 s so far]",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("%q is not in\n%s", want, out)
		}
	}
	if strings.Contains(out, "Nothing runs") || strings.Contains(out, "jaws beacon approve") {
		t.Error(out)
	}
	if len(beacon.requests) != 3 {
		t.Fatalf("sent %q", beacon.requests)
	}
	var envelope templates.Envelope
	must(t, json.Unmarshal([]byte(strings.TrimPrefix(beacon.requests[1], "POST "+samplePath+"/approval ")), &envelope))
	a, err := templates.Verify(envelope, approverKey.Public().(ed25519.PublicKey))
	must(t, err)
	if a.ApprovedAt < before || a.ApprovedAt > time.Now().Unix() || a.ExpiresAt-a.ApprovedAt != 86400 {
		t.Errorf("valid from %d to %d", a.ApprovedAt, a.ExpiresAt)
	}
	release, err := decodeRelease([]byte(sample(t, "waiting")), "weather")
	must(t, err)
	a.ApprovedAt, a.ExpiresAt = 0, 0
	if want := (templates.Approval{Schema: templates.ApprovalSchema, Project: "weather", Deployment: "release", Release: sampleRelease, Stage: "prod",
		Attempt: release.Stages[1].Attempt, Approver: "platform-owner", Image: image, Pipeline: release.PipelineDigest, Enrollment: release.Enrollment,
		ReplacesImage: old, ReplacesRevision: release.Stages[1].ReplacesRevision}); a != want {
		t.Errorf("signed %+v\nwant   %+v", a, want)
	}
}

// An approval that Beacon has must never look like one that it has not.
func TestAnAcceptedApprovalIsNoFailure(t *testing.T) {
	for name, then := range map[string]answer{"Beacon goes away": {502, `{"error":"origin_unavailable"}`}, "it answers something else": {200, "{}"}} {
		newBeacon(t, map[string][]answer{"GET " + samplePath: {{200, sample(t, "waiting")}, then},
			"POST " + samplePath + "/approval": {{202, `{"status":"awaiting_verification"}`}}})
		out, stderr := approve(t, 0, "y\n", "--key-file", keyFile(t, pemKey(t, approverKey)))
		if !strings.Contains(out, "Beacon has the approval.") || !strings.Contains(out, "jaws beacon status") || stderr != "" {
			t.Errorf("%s: %s%s", name, out, stderr)
		}
	}
	for name, refused := range map[string]answer{"refused": {409, `{"error":"approval_mismatch","field":"attempt"}`}, "unknown": {202, `{"status":"lost"}`}} {
		newBeacon(t, map[string][]answer{"GET " + samplePath: {{200, sample(t, "waiting")}}, "POST " + samplePath + "/approval": {refused}})
		if out, stderr := approve(t, 2, "y\n", "--key-file", keyFile(t, pemKey(t, approverKey))); strings.Contains(out, "Beacon has the approval") || !strings.Contains(stderr, "approve failed") {
			t.Errorf("%s: %s%s", name, out, stderr)
		}
	}
}

func TestApproveSaysWhenTheStageIsStopped(t *testing.T) {
	body := sample(t, "waiting")
	dev, prod, _ := strings.Cut(body, `"name": "prod",
            "state"`)
	waitingBeacon(t, dev+`"name": "prod",
            "state"`+strings.Replace(prod, `"was_stopped": false`, `"was_stopped": true`, 1))
	if out, _ := approve(t, 1, "n\n", "--key-file", "missing"); !strings.Contains(out, "Nothing runs in prod now. Approving starts it.") {
		t.Error(out)
	}
}

func TestAnythingButYesSignsNothing(t *testing.T) {
	for _, typed := range []string{"n\n", "\n", "", "yep\n", "no\n", "approve\n"} {
		beacon := waitingBeacon(t, sample(t, "waiting"))
		// The key is not read, so it does not matter that it is not there.
		out, stderr := approve(t, 1, typed, "--key-file", filepath.Join(t.TempDir(), "missing"))
		if len(beacon.requests) != 1 || !strings.Contains(out, "Not approved. Nothing was signed.") || strings.Contains(stderr, "missing") {
			t.Errorf("%q: %q %s%s", typed, beacon.requests, out, stderr)
		}
	}
	for _, typed := range []string{"yes\n", "Y\n", "y"} {
		beacon := waitingBeacon(t, sample(t, "waiting"))
		if approve(t, 0, typed, "--key-file", keyFile(t, pemKey(t, approverKey))); len(beacon.requests) != 3 {
			t.Errorf("%q was not taken as yes", typed)
		}
	}
}

func TestApproveRefusesWhatItCannotVouchFor(t *testing.T) {
	waiting := sample(t, "waiting")
	for name, tc := range map[string]struct{ from, to, want string }{
		"a pipeline with another digest": {`"healthy_for": "5m"`, `"healthy_for": "1s"`, "the release's pipeline is not the one that its digest names"},
		"a digest of another pipeline":   {`"pipeline_digest": "sha256:0`, `"pipeline_digest": "sha256:1`, "the release's pipeline is not the one that its digest names"},
		"a release that does not wait":   {`"status": "waiting"`, `"status": "held"`, "the release does not wait for an approval"},
		"no attempt":                     {`"attempt": "30000000-0000-4000-8000-000000000005"`, `"attempt": null`, "approval"},
	} {
		body := waiting
		if name == "no attempt" {
			release, err := decodeRelease([]byte(waiting), "weather")
			must(t, err)
			tc.from = `"attempt": "` + release.Stages[1].Attempt + `"`
			at := strings.LastIndex(body, tc.from)
			body = body[:at] + tc.to + body[at+len(tc.from):]
		} else {
			if !strings.Contains(body, tc.from) {
				t.Fatalf("%s: no %s", name, tc.from)
			}
			body = strings.Replace(body, tc.from, tc.to, 1)
		}
		beacon := waitingBeacon(t, body)
		out, stderr := approve(t, 2, "y\n", "--key-file", keyFile(t, pemKey(t, approverKey)))
		if !strings.Contains(stderr, tc.want) || len(beacon.requests) != 1 {
			t.Errorf("%s: %s%s %q", name, out, stderr, beacon.requests)
		}
	}
	// Approving one project's release must not show another's pipeline.
	release, err := decodeRelease([]byte(waiting), "weather")
	must(t, err)
	release.Pipeline.Project = "climate"
	release.PipelineDigest = templates.Digest(release.Pipeline)
	if _, err := release.approval(time.Now(), time.Hour); err == nil || !strings.Contains(err.Error(), "another") {
		t.Error(err)
	}
}

func TestApproveArguments(t *testing.T) {
	beacon := waitingBeacon(t, sample(t, "waiting"))
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "use --key-file or --keychain"},
		{[]string{"--key-file", "a", "--keychain", "b"}, "use --key-file or --keychain"},
		{[]string{"--key-file", "a", "--expires-in", "4m"}, "--expires-in must be from 5m to 168h"},
		{[]string{"--key-file", "a", "--expires-in", "169h"}, "--expires-in must be from 5m to 168h"},
	} {
		if _, stderr := approve(t, 2, "y\n", tc.args...); !strings.Contains(stderr, tc.want) {
			t.Error(stderr)
		}
	}
	if len(beacon.requests) != 0 {
		t.Errorf("sent %q", beacon.requests)
	}
}

func TestSigningKeys(t *testing.T) {
	seed := base64.StdEncoding.EncodeToString(approverKey.Seed())
	for name, text := range map[string]string{
		"PEM": pemKey(t, approverKey), "base64": seed + "\n",
		// macOS prints a secret of several lines as hexadecimal.
		"PEM as the keychain prints it": hex.EncodeToString([]byte(pemKey(t, approverKey))) + "\n",
	} {
		if key, err := parseSigningKey([]byte(text)); err != nil || !key.Equal(approverKey) {
			t.Errorf("%s: %v", name, err)
		}
	}
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	must(t, err)
	public, err := x509.MarshalPKIXPublicKey(approverKey.Public())
	must(t, err)
	for name, text := range map[string]string{
		"empty": "", "RSA": pemKey(t, rsaKey), "words": "correct horse battery staple", "short": seed[:20],
		"a public key":          string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public})),
		"a declared public key": templates.FormatPublicKey(approverKey.Public().(ed25519.PublicKey)),
		"two keys":              pemKey(t, approverKey) + pemKey(t, approverKey),
	} {
		_, err := parseSigningKey([]byte(text))
		if err == nil || text != "" && strings.Contains(err.Error(), text[:8]) {
			t.Errorf("%s: %v", name, err)
		}
	}

	file := keyFile(t, pemKey(t, approverKey))
	if _, err := readSigningKey(file, ""); err != nil {
		t.Error(err)
	}
	link := filepath.Join(filepath.Dir(file), "link")
	must(t, os.Symlink(file, link))
	if _, err := readSigningKey(link, ""); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Error(err)
	}
	must(t, os.Chmod(file, 0o640))
	if _, err := readSigningKey(file, ""); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Error(err)
	}
}
