// Package bucketengine runs the Core-owned OpenTofu root module against a
// customer-owned S3 backend. The caller must have already evaluated admission.
package bucketengine

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
)

const (
	Version         = "1.13.11"
	ProviderVersion = "6.73.0"
	ModuleDigest    = "5e0bcc218719557f7bb9e8e6712076367ed5f3278b32adadbb5681bef0a8a31f"
)

// Archives from the upstream release's tofu_1.13.11_SHA256SUMS.
var archives = map[string]string{
	"darwin/amd64": "52cb9745f7d2c0c60429afa2f775c5462345baed6888168c1df42b8ac32d873e",
	"darwin/arm64": "4566b9368d342ea4761705f2b617a05af78fac37970aa9e7b572bd5027c50449",
	"linux/amd64":  "3bbd03884e96daa05e11c94ae3d785ba4506d945993c636868eb9b847e3298ba",
	"linux/arm64":  "9ac9aba534832edfa9d667a818841374ec04c3355dd22d746fc3ca66a50f4c6a",
}

//go:embed module/main.tf
var module []byte

//go:embed module/policy.json.tftpl
var policyTemplate []byte

//go:embed module/.terraform.lock.hcl
var providerLock []byte

func pinnedArchive(path string) ([]byte, error) {
	want := archives[runtime.GOOS+"/"+runtime.GOARCH]
	if want == "" {
		return nil, fmt.Errorf("no pinned OpenTofu archive for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 128<<20))
	if err != nil {
		return nil, err
	}
	if fmt.Sprintf("%x", sha256.Sum256(b)) != want {
		return nil, fmt.Errorf("OpenTofu %s archive checksum mismatch", Version)
	}
	return b, nil
}

func moduleChecksum() string {
	return fmt.Sprintf("%x", sha256.Sum256(bytes.Join([][]byte{module, policyTemplate}, []byte{0})))
}

//go:embed registry/main.tf
var registryRoot []byte

//go:embed registry/legacy/main.tf
var legacyRegistryRoot []byte

func install(dir string, archive []byte, digest string) error {
	if moduleChecksum() != ModuleDigest {
		return fmt.Errorf("embedded private-bucket module checksum mismatch")
	}
	files := map[string][]byte{"main.tf": registryRoot, ".terraform.lock.hcl": providerLock}
	switch digest {
	case RegistryDigest:
	case LegacyRegistryDigest:
		files["main.tf"] = legacyRegistryRoot
	case "":
		files["main.tf"], files["policy.json.tftpl"] = module, policyTemplate
	default:
		return fmt.Errorf("unreviewed private-bucket module digest")
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0600); err != nil {
			return err
		}
	}
	z, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return err
	}
	r, err := z.Open("tofu")
	if err != nil {
		return err
	}
	defer r.Close()
	f, err := os.OpenFile(filepath.Join(dir, "tofu"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}
