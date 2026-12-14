package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Jaws-Platform/contract/gpu"
)

func TestManagedGPUHelp(t *testing.T) {
	t.Setenv("JAWS_BEACON_URL", "")
	for _, tc := range []struct {
		args string
		want []string
	}{
		{"core job --help", []string{"preview", "cannot be submitted", "plan", "enrollment", "loopback"}},
		{"core job enrollment --help", []string{"bindings", "installed", "optional"}},
		{"beacon gpu --help", []string{"approve", "submit", "lookup", "status", "events", "resume", "cancel", "fetch", "loopback", "plan-sha256"}},
	} {
		var output bytes.Buffer
		if code := runJAWS(strings.Fields(tc.args), &output, &output); code != 0 {
			t.Fatalf("%s exited %d: %s", tc.args, code, output.String())
		}
		for _, want := range tc.want {
			if !strings.Contains(output.String(), want) {
				t.Errorf("%s omitted %q", tc.args, want)
			}
		}
	}
}

func TestManagedGPURefusesPreviewAndOverrides(t *testing.T) {
	t.Setenv("JAWS_BEACON_TOKEN", "fixture-user")
	t.Setenv("JAWS_BEACON_URL", "https://example.execute-api.us-west-2.amazonaws.com/prod")
	if _, err := gpuHTTP("rook", "/context", nil); err == nil || !strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("expected a loopback restriction, got %v", err)
	}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "unexpected request", http.StatusBadRequest)
	}))
	defer server.Close()
	t.Setenv("JAWS_BEACON_URL", server.URL)
	root, preview := gpuFixture(t)
	file := filepath.Join(root, "preview.json")
	must(t, runJob(append(preview, "--job", "qualify", "--plan", file), io.Discard, io.Discard))
	args := []string{"submit", "--project", "rook", "--request-id", "run", "--plan", file, "--plan-sha256", "example"}
	if runGPU(args, io.Discard, io.Discard) == nil {
		t.Fatal("submitted a preview")
	}
	plan := gpu.Plan{Binding: gpu.Binding{Project: "rook"}}
	must(t, os.WriteFile(file, gpu.Bytes(plan), 0600))
	if runGPU(args, io.Discard, io.Discard) == nil {
		t.Fatal("accepted the wrong plan digest")
	}
	args[len(args)-1] = gpu.Hash(plan)
	for _, extra := range [][]string{{"--profile", "other"}, {"--config", "other"}, {"--gpu-time", "90s"}, {"--project", "other"}} {
		if runGPU(append(args, extra...), io.Discard, io.Discard) == nil {
			t.Fatalf("accepted override %v", extra)
		}
	}
	if requests.Load() != 0 {
		t.Fatal("invalid input reached Beacon")
	}
}

func TestManagedGPULookupChecksReceipt(t *testing.T) {
	// Exercise the client with a consistent reply, then replay another request's
	// internally consistent receipt. Only Beacon verifies the signed grant here.
	plan := gpu.Plan{Binding: gpu.Binding{Project: "rook", Window: 60}, Choice: gpu.Selection{Job: "train"}, Wall: 90}
	s := gpu.Submission{Request: "exp-42", Plan: plan}
	receipt := gpu.Receipt{
		ID: "c118ca10-4f82-466a-8574-1ff5a8700291", Request: s.Request, Submitter: "ci",
		Plan: plan, Digest: gpu.Hash(plan), QueuePosition: 1, SlotLimit: 1, Order: 1, Accepted: 100, Deadline: 190,
		Grant: gpu.Grant{Decision: s.Decision("decision-42", "reviewer", 99, true), Until: 190},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer fixture-ci" || r.Header.Get("Accept") != gpu.Media {
			t.Error("incorrect lookup transport")
		}
		switch r.URL.Path {
		case "/v1/projects/rook/operations/requests/by-key/exp-42", "/v1/projects/rook/operations/requests/by-key/exp-43":
			w.Write(gpu.Bytes(gpu.Status{Receipt: receipt, State: "queued"}))
		default:
			t.Errorf("unexpected lookup path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	t.Setenv("JAWS_BEACON_URL", server.URL)
	t.Setenv("JAWS_BEACON_TOKEN", "fixture-ci")
	for _, key := range []string{"exp-42", "exp-43"} {
		var out, stderr bytes.Buffer
		code := runJAWS([]string{"beacon", "gpu", "lookup", "--project", "rook", "--request-id", key}, &out, &stderr)
		if key == s.Request {
			var status gpu.Status
			if code != 0 || gpu.Decode(out.Bytes(), &status) != nil || status.Receipt.ID != receipt.ID {
				t.Fatalf("lookup failed with %d: %s", code, stderr.String())
			}
		} else if code == 0 || out.Len() != 0 || !strings.Contains(stderr.String(), "invalid operation response") {
			t.Fatal("accepted a receipt from another request")
		}
	}
}
