package bucketengine

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	RegistrySource        = "registry.opentofu.org/jaws-platform/private-bucket/aws"
	RegistryVersion       = "0.2.0"
	RegistryCommit        = "374dbb7a6ab7225b238d8fef2fdb6b55e99d89d6"
	RegistryDigest        = "4cb8b5693f966baeaded98c2633dac15261b4c7be6c21cf0df5f20ebd6038896"
	LegacyRegistryVersion = "0.1.0"
	LegacyRegistryCommit  = "6a0cea71390a78f634f25cd407538621d25de87f"
	LegacyRegistryDigest  = "d4cbcb75403ee9b8810fdad0eedea95b622478808f05b9c7fc1d369a0c5fecd4"
	childName             = "module.private_bucket"
	moduleDir             = ".terraform/modules/private_bucket"
)

// Hash the complete installed release tree, including dotfiles. Use only regular
// files below the module root. Git transport metadata is outside the release.
func treeDigest(dir string) (string, error) {
	var paths []string
	err := fs.WalkDir(os.DirFS(dir), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || strings.ContainsAny(path, "\r\n") {
			return fmt.Errorf("invalid module file %q", path)
		}
		paths = append(paths, path)
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(paths)
	tree := sha256.New()
	for _, path := range paths {
		f, err := os.Open(filepath.Join(dir, filepath.FromSlash(path)))
		if err != nil {
			return "", err
		}
		sum := sha256.New()
		_, err = io.Copy(sum, f)
		if err := errors.Join(err, f.Close()); err != nil {
			return "", err
		}
		fmt.Fprintf(tree, "%x  %s\n", sum.Sum(nil), path)
	}
	return fmt.Sprintf("%x", tree.Sum(nil)), nil
}

func verifyRegistry(dir, digest string) error {
	version := RegistryVersion
	if digest == LegacyRegistryDigest {
		version = LegacyRegistryVersion
	}
	data, err := os.ReadFile(filepath.Join(dir, ".terraform/modules/modules.json"))
	if err != nil {
		return err
	}
	var manifest struct {
		Modules []struct{ Key, Source, Version, Dir string }
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return err
	}
	root, found := false, false
	for _, m := range manifest.Modules {
		switch m.Key {
		case "":
			if root || m.Dir != "." || m.Source != "" || m.Version != "" {
				return errors.New("unexpected OpenTofu root module")
			}
			root = true
		case "private_bucket":
			if found || m.Source != RegistrySource || m.Version != version || m.Dir != moduleDir {
				return errors.New("private-bucket installation differs from the reviewed source, version or path")
			}
			found = true
		default:
			return errors.New("unexpected installed OpenTofu module")
		}
	}
	if !root || !found {
		return errors.New("missing private-bucket registry installation")
	}
	installed := filepath.Join(dir, moduleDir)
	actual, err := filepath.EvalSymlinks(installed)
	if err != nil {
		return err
	}
	workspace, err := filepath.EvalSymlinks(dir)
	if err != nil || actual != filepath.Join(workspace, moduleDir) {
		return errors.New("redirected private-bucket module directory")
	}
	got, err := treeDigest(installed)
	if err != nil {
		return err
	}
	if got != digest {
		return errors.New("installed private-bucket module checksum mismatch")
	}
	return nil
}
