package releasetooling

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestPublishedModuleRequiresExactSourceVersionAndTree(t *testing.T) {
	root := t.TempDir()
	moduleDir := filepath.Join(root, installedModulePath)
	if err := os.MkdirAll(moduleDir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	main := filepath.Join(moduleDir, "main.tf")
	write(main, []byte("# released module\n"))
	pin := stateBackendRelease
	var err error
	pin.Digest, err = ModuleDigest(moduleDir)
	if err != nil {
		t.Fatal(err)
	}
	rootEntry := map[string]string{"Key": "", "Source": "", "Dir": "."}
	entry := map[string]string{"Key": "published", "Source": pin.Source, "Version": pin.Version, "Dir": installedModulePath}
	putManifest := func(entries ...map[string]string) {
		t.Helper()
		body, err := json.Marshal(map[string]any{"Modules": entries})
		if err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(root, ".terraform/modules/modules.json"), body)
	}
	putManifest(rootEntry, entry)
	got, err := verifyPublishedModule(root, pin)
	if err != nil || got.Registry == nil || *got.Registry != pin {
		t.Fatalf("failed to accept the exact reviewed Registry release: %#v, %v", got, err)
	}
	for key, wrong := range map[string]string{"Source": releaseToolingRelease.Source, "Version": "0.1.1", "Dir": "../published"} {
		original := entry[key]
		entry[key] = wrong
		putManifest(rootEntry, entry)
		if _, err := verifyPublishedModule(root, pin); err == nil {
			t.Errorf("accepted substituted Registry module %s", key)
		}
		entry[key] = original
	}
	putManifest(rootEntry, entry, map[string]string{"Key": "published.extra"})
	if _, err := verifyPublishedModule(root, pin); err == nil {
		t.Error("accepted unexpected child module")
	}
	putManifest(rootEntry, entry)
	write(main, []byte("# changed release bytes\n"))
	if _, err := verifyPublishedModule(root, pin); err == nil {
		t.Error("accepted mismatched release tree")
	}
}
