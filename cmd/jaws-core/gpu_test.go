package main

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestManagedGPURefusesPreviewAndOverrides(t *testing.T) {
	file := filepath.Join(t.TempDir(), "preview")
	if err := os.WriteFile(file, []byte(`{"kind":"gpu-offline-review","dispatchable":false}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JAWS_BEACON_URL", "https://example.execute-api.us-west-2.amazonaws.com/prod")
	if _, err := gpuHTTP("fern", "/context", nil); err == nil {
		t.Fatal("GPU transport reached a private gateway")
	}
	args := []string{"submit", "--project", "fern", "--request-id", "run", "--plan", file, "--plan-sha256", "example"}
	for _, extra := range [][]string{nil, {"--profile", "other"}, {"--config", "other"}, {"--gpu-time", "90s"}, {"--project", "other"}} {
		if runGPU(append(args, extra...), io.Discard, io.Discard) == nil {
			t.Fatal("accepted preview or override")
		}
	}
}
