package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// unreliableBeacon handles the first requests with lost, in turn, and answers
// the rest with a release. It returns the requests that arrived.
func unreliableBeacon(t *testing.T, lost ...http.HandlerFunc) func() []string {
	t.Helper()
	release := sample(t, "waiting")
	var mu sync.Mutex
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		n := len(requests)
		requests = append(requests, r.Method+" "+r.URL.Path+" "+string(raw))
		mu.Unlock()
		if n < len(lost) {
			lost[n](w, r)
			return
		}
		_, _ = io.WriteString(w, release)
	}))
	t.Cleanup(server.Close)
	t.Setenv("JAWS_BEACON_URL", server.URL)
	t.Setenv("JAWS_BEACON_TOKEN", "local")
	limit, pause := beaconTimeout, submitPause
	beaconTimeout, submitPause = 500*time.Millisecond, time.Millisecond
	t.Cleanup(func() { beaconTimeout, submitPause = limit, pause })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), requests...)
	}
}

func answerWith(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// tooSlow answers only after the client has given up.
func tooSlow(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }

func hangUp(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }

func cutShort(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Length", "100")
	_, _ = io.WriteString(w, "{")
}

var originUnavailable = answerWith(http.StatusBadGateway, `{"error":"origin_unavailable"}`)

func TestBeaconRequestOutlastsTheProxy(t *testing.T) {
	// The proxy's own limit in terraform-aws-release-tooling. Its cold start is not part of it.
	if proxy := 12 * time.Second; beaconTimeout <= proxy {
		t.Fatalf("a request ends after %s, and the proxy may answer after %s", beaconTimeout, proxy)
	}
}

func TestSubmitRepeatsOnceWhenTheAnswerIsLost(t *testing.T) {
	for name, lost := range map[string]http.HandlerFunc{
		"slow": tooSlow, "hung up": hangUp, "cut short": cutShort, "proxy gave up": originUnavailable,
		"proxy timed out": answerWith(http.StatusGatewayTimeout, `{"message":"Endpoint request timed out"}`),
	} {
		t.Run(name, func(t *testing.T) {
			requests := unreliableBeacon(t, lost)
			out, stderr := beaconCLI(t, 0, submitArgs(t, samplePipeline)...)
			if !strings.HasPrefix(out, "{") || !strings.Contains(out, `"operation_id": "`+sampleRelease+`"`) {
				t.Error(out)
			}
			if !strings.Contains(stderr, "same request ID") {
				t.Errorf("the repeat was silent: %q", stderr)
			}
			if sent := requests(); len(sent) != 2 || sent[0] != sent[1] || !strings.Contains(sent[0], `"request_id":"ci-1"`) {
				t.Errorf("sent %q", sent)
			}
		})
	}
}

func TestSubmitGivesUpAfterOneRepeat(t *testing.T) {
	for name, lost := range map[string]http.HandlerFunc{"slow": tooSlow, "proxy gave up": originUnavailable} {
		t.Run(name, func(t *testing.T) {
			requests := unreliableBeacon(t, lost, lost)
			if out, _ := beaconCLI(t, 2, submitArgs(t, samplePipeline)...); out != "" {
				t.Error(out)
			}
			if sent := requests(); len(sent) != 2 {
				t.Errorf("sent %d requests", len(sent))
			}
		})
	}
}

func TestSubmitDoesNotRepeatAnAnswer(t *testing.T) {
	for _, status := range []int{400, 403, 409, 500} {
		requests := unreliableBeacon(t, answerWith(status, `{"error":"request_intent_conflict"}`))
		beaconCLI(t, 2, submitArgs(t, samplePipeline)...)
		if sent := requests(); len(sent) != 1 {
			t.Errorf("HTTP %d: sent %d requests", status, len(sent))
		}
	}
}

// A repeat of these could act on a release that has moved on since.
func TestOnlySubmitIsRepeated(t *testing.T) {
	for _, command := range []string{"status", "cancel", "retry"} {
		for name, lost := range map[string]http.HandlerFunc{"slow": tooSlow, "proxy gave up": originUnavailable} {
			requests := unreliableBeacon(t, lost)
			beaconCLI(t, 2, command, "--project", "weather", "--operation-id", sampleRelease)
			if sent := requests(); len(sent) != 1 {
				t.Errorf("%s, %s: sent %d requests", command, name, len(sent))
			}
		}
	}
}
