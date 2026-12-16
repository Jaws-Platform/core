package main

import (
	"testing"

	"github.com/Jaws-Platform/contract/gpu"
	"github.com/Jaws-Platform/core/internal/provider/gpuinstall"
)

func TestPhysicalPlacements(t *testing.T) {
	makePolicy := func(name, account string) gpu.Policy {
		return gpu.Policy{
			Binding:     gpu.Binding{Project: name, AccountID: account, Region: "example", Bucket: "bucket", Scratch: name + "/test", Checkpoints: name + "/state", Output: name + "/out"},
			TestProfile: gpu.Profile{Queue: "regular", Definition: "verify:1", Role: "test", Image: "pin", Market: "on-demand"},
			Profiles:    map[string]gpu.Profile{"train": {Queue: "spot", Definition: "fit:1", Role: "train", Image: "pin", Market: "spot"}},
		}
	}
	current := makePolicy("one", "first")
	for _, tc := range []struct {
		name string
		edit func(*gpu.Policy)
		ok   bool
	}{
		{"separate accounts", func(p *gpu.Policy) { p.TestProfile.Image = "different" }, true},
		{"numbered definition", func(p *gpu.Policy) { p.Binding.AccountID = "first"; p.TestProfile.Image = "other" }, false},
		{"shared role", func(p *gpu.Policy) { p.Binding.AccountID = "first" }, false},
		{"capacity", func(p *gpu.Policy) { p.TestProfile.Queue = "spot" }, false},
		{"nested namespace", func(p *gpu.Policy) { p.Binding.Output = "one/state/new" }, false},
		{"sibling namespace", func(p *gpu.Policy) { p.Binding.Output = "one/state2" }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := makePolicy("two", "second")
			tc.edit(&p)
			if err := gpuinstall.CompatiblePlacements([]gpu.Policy{current, p}); (err == nil) != tc.ok {
				t.Fatalf("result %v", err)
			}
		})
	}
}

func TestRetainedGPUAccess(t *testing.T) {
	existing := gpu.Policy{
		Binding:     gpu.Binding{Project: "project", Repository: "original", AccountID: "first", Region: "west", Bucket: "data", Output: "models", Checkpoints: "state", Scratch: "scratch"},
		Dataset:     gpu.Snapshot{Dataset: "inputs"},
		TestProfile: gpu.Profile{Queue: "restore", Role: "restore", Definition: "restore:1"},
		Profiles:    map[string]gpu.Profile{"train": {Queue: "fit", Role: "train", Definition: "fit:1"}},
	}
	for _, tc := range []struct {
		name string
		edit func(*gpu.Policy)
		ok   bool
	}{
		{"same placement", func(*gpu.Policy) {}, true},
		{"write into prior dataset", func(p *gpu.Policy) { p.Binding.Output = "inputs/subset" }, false},
		{"read earlier results", func(p *gpu.Policy) { p.Dataset.Dataset = "models/old" }, false},
		{"test into prior training", func(p *gpu.Policy) { p.Binding.Checkpoints = "state-2"; p.Binding.Scratch = "state" }, false},
		{"recycled project name", func(p *gpu.Policy) { p.Binding.Repository = "other" }, false},
		{"shared immutable dataset", func(p *gpu.Policy) {
			p.Binding = gpu.Binding{Project: "second", Repository: "foreign", AccountID: "second", Bucket: "data", Output: "other/out", Checkpoints: "other/state", Scratch: "other/temp"}
		}, true},
		{"different project output over data", func(p *gpu.Policy) {
			p.Binding = gpu.Binding{Project: "second", Repository: "foreign", AccountID: "second", Bucket: "data", Output: "inputs/subset", Checkpoints: "other/state", Scratch: "other/temp"}
			p.Dataset.Dataset = "other/data"
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := existing
			tc.edit(&candidate)
			if err := gpuinstall.CompatiblePlacements([]gpu.Policy{candidate, existing}); (err == nil) != tc.ok {
				t.Fatalf("unexpected result %v", err)
			}
		})
	}
}
