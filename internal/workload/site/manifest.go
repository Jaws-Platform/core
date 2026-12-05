package site

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	"github.com/Jaws-Platform/core/internal/artifact"
	"github.com/Jaws-Platform/core/internal/record"
)

// OwnershipTarget binds an inventory to the destination that was verified.
type OwnershipTarget struct {
	Local *Destination   `json:"local,omitempty"`
	S3    *S3Destination `json:"s3,omitempty"`
}

type ownershipManifest struct {
	Format     string             `json:"format"`
	Repository string             `json:"repository"`
	Deployment string             `json:"deployment"`
	Site       string             `json:"site"`
	Target     OwnershipTarget    `json:"target"`
	Files      artifact.Inventory `json:"files"`
}

const ownershipFormat = "jaws-site-ownership/v1"

func ReadOwnershipManifest(path string, req Request, target OwnershipTarget) (artifact.Inventory, error) {
	if path == "" {
		return nil, nil
	}
	var saved ownershipManifest
	if err := record.Read(path, &saved); err != nil {
		return nil, fmt.Errorf("read previous ownership manifest: %w", err)
	}
	if saved.Format != ownershipFormat || saved.Repository != req.Repository ||
		saved.Deployment != req.Deployment || saved.Site != req.Binding.Site {
		return nil, fmt.Errorf("previous ownership manifest does not match this site, repository or deployment")
	}
	if (saved.Target.Local == nil) == (saved.Target.S3 == nil) {
		return nil, fmt.Errorf("previous ownership manifest must identify one destination")
	}
	// An offline inventory preview has no physical destination and cannot produce a plan.
	if (target != OwnershipTarget{}) && !reflect.DeepEqual(saved.Target, target) {
		return nil, fmt.Errorf("previous ownership manifest belongs to a different destination")
	}
	if err := saved.Files.Validate(); err != nil {
		return nil, fmt.Errorf("invalid previous ownership manifest: %w", err)
	}
	if len(saved.Files) == 0 {
		return nil, nil
	}
	return saved.Files, nil
}

// WriteOwnershipManifest records verified content at a new path. A recovered
// publish may find the same record already written by its previous attempt.
func WriteOwnershipManifest(path string, req Request, target OwnershipTarget, files artifact.Inventory) error {
	if path == "" {
		return nil
	}
	next := ownershipManifest{
		Format: ownershipFormat, Repository: req.Repository, Deployment: req.Deployment,
		Site: req.Binding.Site, Target: target, Files: files,
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".jaws-ownership-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	if err := errors.Join(enc.Encode(next), f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Link(f.Name(), path); errors.Is(err, os.ErrExist) {
		var existing ownershipManifest
		if record.Read(path, &existing) == nil && reflect.DeepEqual(existing, next) {
			return nil
		}
		return fmt.Errorf("ownership manifest already exists with different contents at %q", path)
	} else {
		return err
	}
}
