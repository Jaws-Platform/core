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
	Previous   artifact.Inventory `json:"previous_ownership,omitempty"`
}

type Request struct {
	Repository string             `json:"repository"`
	Deployment string             `json:"deployment"`
	Binding    config.SiteBinding `json:"binding"`
	Previous   artifact.Inventory `json:"previous_ownership,omitempty"`
}

func (r Request) context(target Target) planContext {
	return planContext{Version: 2, Target: target.Identity(), Repository: r.Repository, Deployment: r.Deployment, Binding: r.Binding, Previous: r.Previous}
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

func previewBuild(req Request, build Build) (artifact.Inventory, ownership, error) {
	hashes, err := build.Snapshot()
	if err != nil {
		return nil, ownership{}, err
	}
	scope, err := req.ownership(hashes)
	return hashes, scope, err
}

func previewChanges(build, before artifact.Inventory, scope ownership) Preview {
	result := Preview{Changes: compare(build, before, scope)}
	for _, c := range result.Changes {
		result.Blocked = result.Blocked || c.Action == "conflict"
		result.Removals = result.Removals || c.Action == "remove"
	}
	return result
}

func PreviewTarget(req Request, build Build, target Target, planPath string) (Preview, error) {
	hashes, scope, err := previewBuild(req, build)
	if err != nil {
		return Preview{}, err
	}
	before, err := target.Snapshot()
	if err != nil {
		return Preview{}, err
	}
	result := previewChanges(hashes, before, scope)
	if !result.Blocked {
		err = writePlan(planPath, plan{req.context(target), before, hashes})
	}
	return result, err
}

func PreviewInventory(req Request, build Build, path string) (Preview, error) {
	var source struct {
		Destination string             `json:"destination"`
		Files       artifact.Inventory `json:"files"`
	}
	if err := jsonrecord.Read(path, &source); err != nil {
		return Preview{}, err
	}
	if source.Destination != req.Binding.Site {
		return Preview{}, fmt.Errorf("inventory.destination must match %q", req.Binding.Site)
	}
	if err := source.Files.Validate(); err != nil {
		return Preview{}, err
	}
	hashes, scope, err := previewBuild(req, build)
	if err != nil {
		return Preview{}, err
	}
	return previewChanges(hashes, source.Files, scope), nil
}

type Change struct{ Action, Key string }

func compare(build, before artifact.Inventory, scope ownership) []Change {
	allowed := map[string]bool{}
	for _, key := range scope.keys {
		allowed[key] = true
	}
	var changes []Change
	for _, key := range artifact.Keys(build, before) {
		desired, current := build[key], before[key]
		previous, guarded := scope.globBefore[key]
		action := "overwrite"
		switch {
		case !allowed[key]:
			action = "retain"
			if desired != "" {
				action = "conflict"
			}
		case guarded && current != "" && current != previous:
			action = "conflict"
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

func PreviewObservation(req Request, build Build, observe func([]string) (Observation, error)) (Preview, error) {
	hashes, scope, err := previewBuild(req, build)
	if err != nil {
		return Preview{}, err
	}
	observed, err := observe(scope.keys)
	if err != nil {
		return Preview{}, err
	}
	result := previewChanges(hashes, observed.Owned, scope)
	appendRetained(&result, hashes, observed.Other)
	return result, nil
}

func appendRetained(result *Preview, hashes artifact.Inventory, other []string) {
	for _, key := range other {
		// A build key outside the publish scope already has a conflict row.
		if _, ok := hashes[key]; !ok {
			result.Changes = append(result.Changes, Change{"retain", key})
		}
	}
	slices.SortFunc(result.Changes, func(a, b Change) int { return strings.Compare(a.Key, b.Key) })
}
