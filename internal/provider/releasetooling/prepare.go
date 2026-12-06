// Package releasetooling prepares the pinned OpenTofu release-tooling module locally.
package releasetooling

import (
	"crypto/rand"
	"embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

//go:embed module/main.tf module/variables.tf module/.terraform.lock.hcl
var moduleFiles embed.FS

// Prepare writes one complete bundle into a new directory. The caller resolves
// and validates the enrollment before supplying its variables and review.
func Prepare(dir string, variables, review any) error {
	return writeBundle(dir, func(bundle *os.Root) error {
		files, err := moduleFiles.ReadDir("module")
		if err != nil {
			return err
		}
		for _, file := range files {
			data, err := moduleFiles.ReadFile("module/" + file.Name())
			if err != nil {
				return err
			}
			if err := bundle.WriteFile(file.Name(), data, 0600); err != nil {
				return err
			}
		}

		if err := writeJSON(bundle, "tooling.auto.tfvars.json", variables); err != nil {
			return err
		}
		return writeJSON(bundle, "enrollment-review.json", review)
	})
}

func writeBundle(dir string, write func(*os.Root) error) error {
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
	if err := write(bundle); err != nil {
		return err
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

func writeJSON(bundle *os.Root, name string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return bundle.WriteFile(name, append(data, '\n'), 0600)
}
