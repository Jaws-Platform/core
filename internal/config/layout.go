package config

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// The caller selects the trust root. Only a directory opts into discovery.
// Keep the selected directory open through registry loading, including when
// the entry is supplied explicitly.
func openEntry(input, role string) (*os.Root, string, error) {
	if input == "" {
		return nil, "", fmt.Errorf("missing %s path", role)
	}
	explicit := filepath.Ext(input) == ".hcl"
	dir := input
	if explicit {
		// Keep the original parent for the open. Cleaning away a missing
		// component or a symlink before ".." could select a different file.
		dir, _ = filepath.Split(input)
		if dir == "" {
			dir = "."
		}
	}
	before, err := os.Lstat(filepath.Clean(dir))
	if err != nil {
		return nil, "", err
	}
	if !before.IsDir() {
		return nil, "", fmt.Errorf("%s: expected a real directory for %s HCL", dir, role)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, "", err
	}
	if opened, err := root.Stat("."); err != nil || !os.SameFile(before, opened) {
		root.Close()
		return nil, "", fmt.Errorf("%s: directory changed during lookup", dir)
	}
	if explicit {
		return root, filepath.Base(input), nil
	}

	names := []string{"platform.hcl"}
	if role == "project" {
		names = []string{"project.hcl", "jaws.hcl"}
	}
	path, err := discover(root, names)
	if err != nil {
		root.Close()
		return nil, "", fmt.Errorf("%s declaration in %s: %w", role, input, err)
	}
	if filepath.Dir(path) == ".jaws" {
		hidden, err := root.OpenRoot(".jaws")
		root.Close()
		if err != nil {
			return nil, "", err
		}
		return hidden, filepath.Base(path), nil
	}
	return root, path, nil
}

func discover(root *os.Root, names []string) (string, error) {
	var found, candidates []string
	info, err := root.Lstat(".jaws")
	if err == nil && !info.IsDir() {
		return "", errors.New(".jaws must be a real directory")
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	for _, dir := range []string{".jaws", "."} {
		for _, name := range names {
			path := filepath.Join(dir, name)
			candidates = append(candidates, path)
			_, err := root.Lstat(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return "", err
			}
			found = append(found, path)
		}
	}
	switch len(found) {
	case 0:
		return "", fmt.Errorf("expected one of %s", strings.Join(candidates, ", "))
	case 1:
		return found[0], nil
	default:
		return "", fmt.Errorf("ambiguous declarations: %s", strings.Join(found, ", "))
	}
}

// Reject links (including dangling links) and special files. Root confines
// opens even if a checkout is replaced between discovery and parsing.
func readHCL(root *os.Root, name string) ([]byte, error) {
	before, err := root.Lstat(name)
	if err != nil || !before.Mode().IsRegular() {
		return nil, fmt.Errorf("expected a regular file at %s", filepath.Join(root.Name(), name))
	}
	f, err := root.OpenFile(name, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(before, opened) {
		return nil, fmt.Errorf("%s: file changed during lookup", name)
	}
	return io.ReadAll(f)
}
