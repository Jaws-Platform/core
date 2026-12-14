package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The bodies in testdata/releases are answers of Beacon's own code.
const (
	sampleRelease = "10000000-0000-4000-8000-000000000001"
	samplePath    = "/v1/projects/weather/operations/" + sampleRelease
)

type answer struct {
	status int
	body   string
}

// fakeBeacon answers each "METHOD PATH" in turn, and repeats the last answer.
type fakeBeacon struct {
	answers  map[string][]answer
	requests []string
}

func newBeacon(t *testing.T, answers map[string][]answer) *fakeBeacon {
	t.Helper()
	b := &fakeBeacon{answers: answers}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		route := r.Method + " " + r.URL.Path
		b.requests = append(b.requests, strings.TrimSpace(route+" "+string(raw)))
		left := b.answers[route]
		if len(left) == 0 {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		if len(left) > 1 {
			b.answers[route] = left[1:]
		}
		w.WriteHeader(left[0].status)
		_, _ = io.WriteString(w, left[0].body)
	}))
	t.Cleanup(server.Close)
	t.Setenv("JAWS_BEACON_URL", server.URL)
	t.Setenv("JAWS_BEACON_TOKEN", "local")
	return b
}

func sample(t *testing.T, name string) string {
	t.Helper()
	return read(t, filepath.Join("testdata", "releases", name+".json"))
}

func beaconCLI(t *testing.T, code int, args ...string) (string, string) {
	t.Helper()
	var out, stderr bytes.Buffer
	if got := runBeacon(args, &out, &stderr, nil); got != code {
		t.Fatalf("exit %d, want %d: %s%s", got, code, &out, &stderr)
	}
	return out.String(), stderr.String()
}

func TestReleaseStatusShowsStagesAndSteps(t *testing.T) {
	image := "image sha256:" + strings.Repeat("b", 64) + "\n\n"
	head := "weather release " + sampleRelease + ": "
	for name, want := range map[string]string{
		"waiting": head + "waiting\n" + image + `STAGE  STATE    STEPS
dev    passed   deploy, check image
prod   waiting  [approval platform-owner], deploy, healthy for 5m

prod needs an approval. Use jaws beacon approve.
`,
		"healthy": head + "running\n" + image + `STAGE  STATE    STEPS
dev    passed   deploy, check image
prod   running  approval platform-owner, deploy, [healthy for 5m, 79 s so far]
`,
		"restoring": head + "running\n" + image + `STAGE  STATE    STEPS
dev    passed   deploy, check image
prod   running  approval platform-owner, deploy, healthy for 5m, [restore]

The new container stopped in prod. The stage goes back to what it ran before.
`,
		"target-down": head + "held\n" + image + `STAGE  STATE    STEPS
dev    held     deploy, check image, [restore]
prod   pending  approval platform-owner, deploy, healthy for 5m

Nothing runs in dev. Retry restores the image it ran before. Cancel leaves it as it is.
The host of dev last answered: stopped, image sha256:` + strings.Repeat("a", 64) + `, outcome failed.
`,
		"check-failed": head + "failed\n" + image + `STAGE  STATE    STEPS
dev    failed   deploy, check image, [restore]
prod   pending  approval platform-owner, deploy, healthy for 5m

The image's check failed in dev. The stage runs what it ran before.
`,
		"completed": head + "completed\n" + image + `STAGE  STATE   STEPS
dev    passed  deploy, check image
prod   passed  approval platform-owner, deploy, healthy for 5m
`,
	} {
		newBeacon(t, map[string][]answer{"GET " + samplePath: {{200, sample(t, name)}}})
		got, _ := beaconCLI(t, 0, "status", "--project", "weather", "--operation-id", sampleRelease)
		if got != want {
			t.Errorf("%s:\n%s\nwant:\n%s", name, got, want)
		}
	}
}

func TestReleaseStatusAsJSON(t *testing.T) {
	newBeacon(t, map[string][]answer{"GET " + samplePath: {{200, sample(t, "waiting")}}})
	got, _ := beaconCLI(t, 0, "status", "--project", "weather", "--operation-id", sampleRelease, "--json")
	var a, b any
	must(t, json.Unmarshal([]byte(got), &a))
	must(t, json.Unmarshal([]byte(sample(t, "waiting")), &b))
	if !reflect.DeepEqual(a, b) {
		t.Fatal(got)
	}
	// What is not a release prints as it always has.
	operation := `{"project":"weather","operation_id":"` + sampleRelease + `","digest":"sha256:` + strings.Repeat("b", 64) + `","status":"admitted"}`
	newBeacon(t, map[string][]answer{"GET " + samplePath: {{200, operation}}})
	if got, _ := beaconCLI(t, 0, "status", "--project", "weather", "--operation-id", sampleRelease); !strings.Contains(got, `"status": "admitted"`) {
		t.Fatal(got)
	}
}

func TestReleaseAnswersThatAreNotTheRelease(t *testing.T) {
	for name, change := range map[string][2]string{
		"another project": {`"project": "weather",
    "operation_id"`, `"project": "climate",
    "operation_id"`},
		"another release": {sampleRelease, strings.Replace(sampleRelease, "1", "2", 1)},
		"control characters": {`"deployment": "release",
    "reason"`, `"deployment": "release\u001b[2J",
    "reason"`},
		"a new status": {`"status": "waiting"`, `"status": "resting"`},
		"a missing stage": {`"name": "prod",
            "state"`, `"name": "qa",
            "state"`},
		"a step it lacks": {`"stage": "prod"`, `"stage": "qa"`},
	} {
		body := sample(t, "waiting")
		if !strings.Contains(body, change[0]) {
			t.Fatalf("%s: no %s", name, change[0])
		}
		newBeacon(t, map[string][]answer{"GET " + samplePath: {{200, strings.Replace(body, change[0], change[1], 1)}}})
		if out, stderr := beaconCLI(t, 2, "status", "--project", "weather", "--operation-id", sampleRelease); out != "" || !strings.Contains(stderr, "Beacon") {
			t.Errorf("%s: %s%s", name, out, stderr)
		}
	}
}

const samplePipeline = `{"pipeline":"p","stage":[{"name":"dev","check":"image"},{"name":"prod","approval":"platform-owner","healthy_for":"5m"}]}`

func submitArgs(t *testing.T, pipeline string) []string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "pipeline.json")
	write(t, file, pipeline)
	return []string{"submit", "--project", "weather", "--request-id", "ci-1", "--digest", "sha256:" + strings.Repeat("b", 64), "--pipeline", file,
		"--source-repository", "222222222222.dkr.ecr.us-east-1.amazonaws.com/weather", "--deployment", "release", "--policy-revision", "r1",
		"--evidence-digest", "sha256:" + strings.Repeat("f", 64)}
}

func TestSubmitSendsThePipeline(t *testing.T) {
	const route = "POST /v1/projects/weather/operations"
	beacon := newBeacon(t, map[string][]answer{route: {{201, sample(t, "waiting")}}})
	out, _ := beaconCLI(t, 0, submitArgs(t, samplePipeline+"\n")...)
	if !strings.Contains(out, `"operation_id": "`+sampleRelease+`"`) {
		t.Fatal(out)
	}
	var sent struct {
		Pipeline json.RawMessage `json:"pipeline"`
	}
	must(t, json.Unmarshal([]byte(strings.TrimPrefix(beacon.requests[0], route)), &sent))
	if string(sent.Pipeline) != samplePipeline {
		t.Fatalf("sent %s", sent.Pipeline)
	}

	// Refused here, before anything is sent.
	beacon.requests = nil
	for _, broken := range []string{"", "[]", `{"pipeline":"p","stage":[{"name":"dev","chek":"image"}]}`} {
		if _, stderr := beaconCLI(t, 2, submitArgs(t, broken)...); !strings.Contains(stderr, "pipeline.json") {
			t.Error(stderr)
		}
	}
	if _, stderr := beaconCLI(t, 2, submitArgs(t, samplePipeline)[:9]...); !strings.Contains(stderr, "--pipeline needs --source-repository") {
		t.Error(stderr)
	}
	if len(beacon.requests) != 0 {
		t.Errorf("sent %q", beacon.requests)
	}

	// Beacon must have admitted this pipeline and this image.
	for _, other := range []string{strings.Replace(samplePipeline, "5m", "6m", 1), strings.Replace(samplePipeline, `"p"`, `"q"`, 1)} {
		if _, stderr := beaconCLI(t, 2, submitArgs(t, other)...); !strings.Contains(stderr, "acknowledged a different pipeline") {
			t.Error(stderr)
		}
	}
}

func TestRefusalsSayWhatToDo(t *testing.T) {
	const route = "POST /v1/projects/weather/operations"
	for _, tc := range []struct {
		status int
		body   string
		want   []string
	}{
		{409, `{"error":"release_open","operation_id":"` + sampleRelease + `","status":"held","step":"deploy"}`,
			[]string{"HTTP 409 (release_open)", "release " + sampleRelease + " is held at its deploy step. Finish or cancel it first"}},
		{400, `{"error":"pipeline_does_not_fit","problems":[{"field":"stage.prod.healthy_for","message":"\"2m\" is below the template's range, 5m to 30m"},{"field":"stage.dev","message":"missing \"check\""}]}`,
			[]string{"HTTP 400 (pipeline_does_not_fit)", "\n  stage.prod.healthy_for: \"2m\" is below the template's range, 5m to 30m", "\n  stage.dev: missing \"check\""}},
		{409, `{"error":"approval_mismatch","field":"attempt"}`, []string{"HTTP 409 (approval_mismatch)", "the approval's attempt is not the release's"}},
		{409, `{"error":"release_open","operation_id":"x","status":"\u001b[2J","step":"deploy"}`, []string{"HTTP 409 (release_open)"}},
		{503, `no`, []string{"HTTP 503"}},
	} {
		newBeacon(t, map[string][]answer{route: {{tc.status, tc.body}}})
		_, stderr := beaconCLI(t, 2, submitArgs(t, samplePipeline)...)
		for _, want := range tc.want {
			if !strings.Contains(stderr, want) {
				t.Errorf("%q is not in %q", want, stderr)
			}
		}
		if strings.Contains(stderr, "\u001b") {
			t.Errorf("printed a control character: %q", stderr)
		}
	}
}

func TestRetryAndCancelShowTheReleaseAfterwards(t *testing.T) {
	beacon := newBeacon(t, map[string][]answer{
		"POST " + samplePath + "/retry":  {{200, sample(t, "restoring")}},
		"POST " + samplePath + "/cancel": {{200, sample(t, "restoring")}},
	})
	for _, command := range []string{"retry", "cancel"} {
		out, _ := beaconCLI(t, 0, command, "--project", "weather", "--operation-id", sampleRelease)
		if !strings.Contains(out, "prod   running  approval platform-owner, deploy, healthy for 5m, [restore]") {
			t.Errorf("%s: %s", command, out)
		}
	}
	if want := []string{"POST " + samplePath + "/retry {}", "POST " + samplePath + "/cancel {}"}; !reflect.DeepEqual(beacon.requests, want) {
		t.Errorf("sent %q", beacon.requests)
	}
	newBeacon(t, map[string][]answer{"POST " + samplePath + "/retry": {{409, `{"error":"not_held"}`}}})
	if _, stderr := beaconCLI(t, 2, "retry", "--project", "weather", "--operation-id", sampleRelease); !strings.Contains(stderr, "not_held") {
		t.Error(stderr)
	}
}

func waitFor(t *testing.T, code int, answers []answer, more ...string) (out, stderr string, asked int) {
	t.Helper()
	poll, patience := releasePoll, releasePatience
	releasePoll, releasePatience = time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { releasePoll, releasePatience = poll, patience })
	beacon := newBeacon(t, map[string][]answer{"GET " + samplePath: answers})
	out, stderr = beaconCLI(t, code, append([]string{"status", "--project", "weather", "--operation-id", sampleRelease, "--wait"}, more...)...)
	return out, stderr, len(beacon.requests)
}

func TestWaitEndsWhenTheReleaseDoes(t *testing.T) {
	healthy, down := answer{200, sample(t, "healthy")}, answer{503, "no"}
	for _, tc := range []struct {
		last  string
		code  int
		words string
	}{
		{"completed", 0, ": completed\n"}, {"waiting", 0, "prod needs an approval."}, {"check-failed", 1, "The image's check failed in dev."}, {"target-down", 1, "Nothing runs in dev."},
	} {
		out, stderr, asked := waitFor(t, tc.code, []answer{healthy, healthy, down, down, down, down, healthy, {200, sample(t, tc.last)}})
		if asked != 8 || stderr != "" || !strings.Contains(out, tc.words) || strings.Count(out, "prod: healthy\n") != 1 || strings.Count(out, "STAGE") != 1 {
			t.Errorf("%s: asked %d times\n%s%s", tc.last, asked, out, stderr)
		}
	}
	for _, status := range []string{"cancelled", "superseded"} {
		body := strings.Replace(strings.Replace(sample(t, "check-failed"), `"status": "failed"`, `"status": "`+status+`"`, 1), `"check_failed"`, `"cancelled"`, 1)
		if out, _, _ := waitFor(t, 1, []answer{{200, body}}); !strings.Contains(out, ": "+status+"\n") {
			t.Error(out)
		}
	}
}

func TestWaitGivesUp(t *testing.T) {
	healthy := answer{200, sample(t, "healthy")}
	// A refusal will not go away. A Beacon that restarts will come back.
	refused := answer{403, `{"error":"forbidden"}`}
	if _, stderr, asked := waitFor(t, 2, []answer{refused}); asked != 3 || !strings.Contains(stderr, "HTTP 403") {
		t.Errorf("asked %d times: %s", asked, stderr)
	}
	file := filepath.Join(t.TempDir(), "summary.md")
	out, stderr, asked := waitFor(t, 2, []answer{healthy, {503, "no"}}, "--summary", file)
	if asked < 5 || !strings.Contains(stderr, "HTTP 503") || !strings.Contains(stderr, "no answer") {
		t.Errorf("asked %d times: %s%s", asked, out, stderr)
	}
	// What was known last, so that the job's page still names the release.
	if got := read(t, file); !strings.Contains(got, "release `"+sampleRelease+"`") || !strings.Contains(got, "Beacon stopped answering") {
		t.Error(got)
	}
}

// The time that CI spends on a release says nothing about the release.
func TestWaitThatRunsOutIsNoFailure(t *testing.T) {
	out, _, asked := waitFor(t, 0, []answer{{200, sample(t, "healthy")}}, "--wait-for", "30ms")
	if asked < 2 || !strings.Contains(out, "Still running after 30ms. Follow it with jaws beacon status.") {
		t.Errorf("asked %d times\n%s", asked, out)
	}
}

func TestWaitWritesASummary(t *testing.T) {
	file := filepath.Join(t.TempDir(), "summary.md")
	write(t, file, "before\n")
	waitFor(t, 1, []answer{{200, sample(t, "check-failed")}}, "--summary", file)
	want := "before\n### Release of weather: failed\n\n| Stage | State | Steps |\n| --- | --- | --- |\n" +
		"| dev | failed | deploy, check image, **restore** |\n| prod | pending | approval platform-owner, deploy, healthy for 5m |\n\n" +
		"The image's check failed in dev. The stage runs what it ran before.\n\nImage `sha256:" + strings.Repeat("b", 64) + "`, release `" + sampleRelease + "`.\n"
	if got := read(t, file); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestWaitArguments(t *testing.T) {
	newBeacon(t, map[string][]answer{"GET " + samplePath: {{200, `{"project":"weather","operation_id":"` + sampleRelease + `","digest":"sha256:` + strings.Repeat("b", 64) + `","status":"admitted"}`}}})
	ids := []string{"status", "--project", "weather", "--operation-id", sampleRelease}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{append(ids, "--wait"), "not a release"},
		{append(ids, "--summary", "x"), "--wait-for and --summary need --wait"},
		{append(ids, "--wait", "--json"), "--json"},
		{append(ids, "--wait", "--wait-for", "0s"), "--wait-for"},
	} {
		if _, stderr := beaconCLI(t, 2, tc.args...); !strings.Contains(stderr, tc.want) {
			t.Errorf("%q is not in %q", tc.want, stderr)
		}
	}
}
