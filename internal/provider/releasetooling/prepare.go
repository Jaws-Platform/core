// Package releasetooling prepares the pinned OpenTofu release-tooling module locally.
package releasetooling

import (
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
)

//go:embed module/main.tf module/variables.tf module/.terraform.lock.hcl
var moduleFiles embed.FS

// Prepare writes one complete bundle into a new directory. The caller resolves
// and validates the enrollment before supplying its variables and review.
func Prepare(dir string, variables, review any) error {
	return prepare(dir, variables, review, func(bundle *os.Root) error {
		_, err := copyModule(bundle, moduleFiles, "module")
		return err
	})
}

func prepare(dir string, variables, review any, writeConfig func(*os.Root) error) error {
	dir = filepath.Clean(dir)
	parent, err := os.OpenRoot(filepath.Dir(dir))
	if err != nil {
		return err
	}
	defer parent.Close()

	name := filepath.Base(dir)
	if _, err := parent.Lstat(name); err == nil {
		return &os.PathError{Op: "prepare", Path: dir, Err: os.ErrExist}
	} else if !os.IsNotExist(err) {
		return err
	}
	// Stage beside the destination so the final rename stays on one filesystem.
	staged := ".jaws-prepare-" + rand.Text()
	if err := parent.Mkdir(staged, 0700); err != nil {
		return err
	}
	published := false
	defer func() {
		if !published {
			parent.RemoveAll(staged)
		}
	}()
	bundle, err := parent.OpenRoot(staged)
	if err != nil {
		return err
	}
	defer bundle.Close()
	if err := writeConfig(bundle); err != nil {
		return err
	}
	for _, document := range []struct {
		name  string
		value any
	}{{"tooling.auto.tfvars.json", variables}, {"enrollment-review.json", review}} {
		data, err := json.MarshalIndent(document.value, "", "  ")
		if err != nil {
			return fmt.Errorf("%s: %w", document.name, err)
		}
		if err := bundle.WriteFile(document.name, append(data, '\n'), 0600); err != nil {
			return err
		}
	}
	// Use the same open parent even if an ancestor was renamed. A competing
	// writer may have published a bundle or created an empty directory by now.
	fd, err := parent.Open(".")
	if err != nil {
		return err
	}
	defer fd.Close()
	if err := renameExclusive(int(fd.Fd()), staged, name); err != nil {
		return &os.PathError{Op: "prepare", Path: dir, Err: err}
	}
	published = true
	return nil
}

// copyModule hashes the sorted names and exact bytes as it snapshots the module.
func copyModule(bundle *os.Root, source fs.FS, directory string) (string, error) {
	files, err := fs.ReadDir(source, directory)
	if err != nil {
		return "", err
	}
	tree := sha256.New()
	for _, file := range files {
		name := file.Name()
		data, err := fs.ReadFile(source, path.Join(directory, name))
		if err != nil {
			return "", err
		}
		if err := bundle.WriteFile(name, data, 0600); err != nil {
			return "", err
		}
		fmt.Fprintf(tree, "%x  %s\n", sha256.Sum256(data), name)
	}
	return fmt.Sprintf("%x", tree.Sum(nil)), nil
}
