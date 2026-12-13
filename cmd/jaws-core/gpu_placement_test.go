package main

import (
	"testing"

	"github.com/Jaws-Platform/contract/gpu"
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
			if err := compatiblePlacements([]gpu.Policy{current, p}); (err == nil) != tc.ok {
				t.Fatalf("result %v", err)
			}
		})
	}
}
