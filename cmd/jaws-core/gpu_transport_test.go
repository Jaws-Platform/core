package main

import (
	"strings"
	"testing"
)

func TestPrivateGPURejectsDowngradeAndMixedCredentials(t *testing.T) {
	t.Setenv("JAWS_GPU_CA", "/missing-ca")
	t.Setenv("JAWS_BEACON_TOKEN", "")
	for _, origin := range []string{"http://127.0.0.1:8080", "https://user@beacon", "https://beacon/path", "https://beacon?x", "https://beacon#x", "https://beacon/", "https://"} {
		t.Setenv("JAWS_BEACON_URL", origin)
		if _, _, err := gpuEndpoint(); err == nil || !strings.Contains(err.Error(), "HTTPS origin") {
			t.Fatal(origin, err)
		}
	}
	t.Setenv("JAWS_BEACON_URL", "https://beacon")
	if _, _, err := gpuEndpoint(); err == nil || !strings.Contains(err.Error(), "CA") {
		t.Fatal(err)
	}
	t.Setenv("JAWS_BEACON_TOKEN", "local")
	if _, _, err := gpuEndpoint(); err == nil || !strings.Contains(err.Error(), "bearer") {
		t.Fatal(err)
	}
}
