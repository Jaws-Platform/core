package gpuinstall

import (
	api "github.com/Jaws-Platform/contract/gpu"
	"os"
	"testing"
)

func TestPrivateFiles(t *testing.T) {
	d := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(d+"/seed", []byte("private"), 0600))
	if raw, err := read(d, "seed", 7); err != nil || string(raw) != "private" {
		t.Fatal(err)
	}
	deny := func(name string, n int64) {
		t.Helper()
		if _, err := read(d, name, n); err == nil {
			t.Error(name, "accepted")
		}
	}
	deny("seed", 6)
	must(os.Chmod(d+"/seed", 0640))
	deny("seed", 7)
	must(os.Chmod(d+"/seed", 0400))
	must(os.Symlink("seed", d+"/link"))
	deny("link", 7)
	must(os.Link(d+"/seed", d+"/second"))
	deny("second", 7)
	deny("missing", 7)
}

func TestProfileLimits(t *testing.T) {
	count := int64(1)
	a := api.Profile{Name: "train", Revision: "v1", Instance: "g5.xlarge", Definition: "train:1", CPU: 4, MemoryMiB: 4096, Wall: 3600, Compute: 3600, Market: "spot", Retries: &count}
	price := api.Price{Currency: "USD", Source: "fixture", Exclusions: "storage", At: 1, Until: 100, Hourly: 50, Conservative: 100, Hosts: 2, Allowance: 200}
	if !trainingLimits(a, price, 99) {
		t.Fatal("valid limits refused")
	}
	for _, change := range []func(*api.Price){func(p *api.Price) { p.Allowance-- },
		func(p *api.Price) { p.Hosts = 11 },
		func(p *api.Price) { p.Until = 99 },
		func(p *api.Price) { p.Drain++ },
		func(p *api.Price) { p.Currency = "" },
		func(p *api.Price) { p.Conservative = 49 }} {
		p := price
		change(&p)
		if trainingLimits(a, p, 99) {
			t.Fatal("invalid price accepted")
		}
	}
	a.Market = "on-demand"
	if trainingLimits(a, price, 99) {
		t.Fatal("accepted automatic recovery")
	}
	a.Retries = nil
	if !trainingLimits(a, price, 99) {
		t.Fatal("on-demand refused")
	}
}
