// Package site owns the public-site workload, including ownership, preview and recovery.
package site

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/Jaws-Platform/core/internal/artifact"
	"github.com/Jaws-Platform/core/internal/config"
	jsonrecord "github.com/Jaws-Platform/core/internal/record"
)

type Destination struct {
	Location string `json:"location"`
	ID       string `json:"id"`
}

type planContext struct {
	Version    int                `json:"version"`
	Target     Destination        `json:"target"`
	Repository string             `json:"repository"`
	Deployment string             `json:"deployment"`
	Binding    config.SiteBinding `json:"binding"`
}

type Request struct {
	Repository string             `json:"repository"`
	Deployment string             `json:"deployment"`
	Binding    config.SiteBinding `json:"binding"`
}

func (r Request) context(target Target) planContext {
	return planContext{Version: 2, Target: target.Identity(), Repository: r.Repository, Deployment: r.Deployment, Binding: r.Binding}
}

type Build interface {
	Snapshot() (artifact.Inventory, error)
	Open(key string) (io.ReadCloser, error)
}

// The target is locked for the operation. Mutations check the prior digest;
// Put also verifies the source digest before committing the replacement.
type Target interface {
	Snapshot() (artifact.Inventory, error)
	Identity() Destination
	Put(key, previous, digest string, source io.Reader) error
	Remove(key, previous string) error
	Close() error
}

type Preview struct {
	Changes           []Change
	Blocked, Removals bool
}

func previewChanges(binding config.SiteBinding, build Build, before artifact.Inventory) (Preview, artifact.Inventory, error) {
	hashes, err := build.Snapshot()
	if err != nil {
		return Preview{}, nil, err
	}
	result := Preview{Changes: compare(hashes, before, binding.Owned)}
	for _, c := range result.Changes {
		result.Blocked = result.Blocked || c.Action == "conflict"
		result.Removals = result.Removals || c.Action == "remove"
	}
	return result, hashes, nil
}

func PreviewTarget(req Request, build Build, target Target, planPath string) (Preview, error) {
	before, err := target.Snapshot()
	if err != nil {
		return Preview{}, err
	}
	result, hashes, err := previewChanges(req.Binding, build, before)
	if err == nil && !result.Blocked {
		err = writePlan(planPath, plan{req.context(target), before, hashes})
	}
	return result, err
}

func PreviewInventory(binding config.SiteBinding, build Build, path string) (Preview, error) {
	var source struct {
		Destination string             `json:"destination"`
		Files       artifact.Inventory `json:"files"`
	}
	if err := jsonrecord.Read(path, &source); err != nil {
		return Preview{}, err
	}
	if source.Destination != binding.Site {
		return Preview{}, fmt.Errorf("inventory.destination must match %q", binding.Site)
	}
	if err := source.Files.Validate(); err != nil {
		return Preview{}, err
	}
	result, _, err := previewChanges(binding, build, source.Files)
	return result, err
}

type Change struct{ Action, Key string }

func compare(build, before artifact.Inventory, owned []string) []Change {
	allowed := map[string]bool{}
	for _, key := range owned {
		allowed[key] = true
	}
	var changes []Change
	for _, key := range artifact.Keys(build, before) {
		desired, current := build[key], before[key]
		action := "overwrite"
		switch {
		case !allowed[key]:
			action = "retain"
			if desired != "" {
				action = "conflict"
			}
		case desired == "":
			action = "remove"
		case current == "":
			action = "add"
		case desired == current:
			action = "unchanged"
		}
		changes = append(changes, Change{action, key})
	}
	return changes
}

// Observation records the bytes of owned objects and only the names of other
// objects. A read-only preview can protect those objects without opening them.
type Observation struct {
	Owned artifact.Inventory
	Other []string
}

func PreviewObservation(binding config.SiteBinding, build Build, observed Observation) (Preview, error) {
	result, hashes, err := previewChanges(binding, build, observed.Owned)
	if err != nil {
		return Preview{}, err
	}
	appendRetained(&result, hashes, observed.Other)
	return result, nil
}

func appendRetained(result *Preview, hashes artifact.Inventory, other []string) {
	for _, key := range other {
		// An unowned artifact key already has a conflict row from the planner.
		if _, ok := hashes[key]; !ok {
			result.Changes = append(result.Changes, Change{"retain", key})
		}
	}
	slices.SortFunc(result.Changes, func(a, b Change) int { return strings.Compare(a.Key, b.Key) })
}
