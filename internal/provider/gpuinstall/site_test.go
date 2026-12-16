package gpuinstall

import (
	"encoding/pem"
	"os"
	"testing"

	api "github.com/Jaws-Platform/contract/gpu"
)

func TestPrivateFiles(t *testing.T) {
	d := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Chmod(d, 0700))
	dir, err := privateDir(d)
	must(err)
	defer dir.Close()
	must(os.WriteFile(d+"/seed", []byte("private"), 0600))
	if raw, err := read(dir, "seed", 7); err != nil || string(raw) != "private" {
		t.Fatal(err)
	}
	deny := func(name string, n int64) {
		t.Helper()
		if _, err := read(dir, name, n); err == nil {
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

func TestRejectMixedKeyFiles(t *testing.T) {
	block := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("synthetic")})
	if !rolePEM(block, true, false) {
		t.Fatal("expected one PEM key")
	}
	for _, bad := range [][]byte{nil, append(block, block...), append(block, 'x'), append([]byte("extra"), block...)} {
		if rolePEM(bad, true, false) {
			t.Fatal("additional key data allowed")
		}
	}
}

func TestPublishOnceInVerifiedDirectory(t *testing.T) {
	root := t.TempDir()
	path := root + "/protected"
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Mkdir(path, 0700))
	d, err := privateDir(path)
	must(err)
	defer d.Close()
	must(os.Rename(path, path+"-original"))
	must(os.Mkdir(path, 0700))
	results := make(chan error, 8)
	for range cap(results) {
		go func() {
			results <- publish(d, "guard", map[string][]byte{"guard.json": []byte("config"), "enrollment": []byte("test")})
		}()
	}
	winners := 0
	for range cap(results) {
		if <-results == nil {
			winners++
		}
	}
	if winners != 1 {
		t.Fatal("publish winners", winners)
	}
	for _, dir := range []string{path, path + "-original"} {
		files, err := os.ReadDir(dir)
		must(err)
		if dir == path && len(files) != 0 || dir != path && (len(files) != 1 || files[0].Name() != "guard") {
			t.Fatal("stale staging or redirected output", files)
		}
	}
	info, err := os.Stat(path + "-original/guard/guard.json")
	must(err)
	if info.Mode() != 0400 {
		t.Fatal(info.Mode())
	}
}

func TestRootAndSnapshot(t *testing.T) {
	path := t.TempDir() + "/root"
	if err := os.WriteFile(path, make([]byte, 32), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRoot(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, path+".link"); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRoot(path + ".link"); err == nil {
		t.Fatal("followed redirected root")
	}
	if err := os.Chmod(path, 0660); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRoot(path); err == nil {
		t.Fatal("shared writable trust root")
	}

	d := api.Snapshot{Dataset: "games", ID: "snap", Split: "train", Producer: "fixture", Rows: 1, Audit: api.Hash("audit"), Members: []api.Object{{Role: "data", Version: "v", Key: "games/data", Bytes: 1, SHA256: api.Hash("part")}}}
	p := api.Policy{Dataset: d, Manifest: api.Object{Role: "data-manifest", Version: "v", Key: "games/manifest", SHA256: api.Hash(d), Bytes: int64(len(api.Bytes(d)))}}
	p.Binding.Trainer.Inputs = map[string]int{"data": 1}
	if !validSnapshot(p) {
		t.Fatal("valid snapshot denied")
	}
	p.Manifest.Bytes++
	if validSnapshot(p) {
		t.Fatal("manifest length drift")
	}
	p.Manifest.Bytes--
	p.Dataset.Split = "test"
	p.Manifest.SHA256 = api.Hash(p.Dataset)
	p.Manifest.Bytes = int64(len(api.Bytes(p.Dataset)))
	if validSnapshot(p) {
		t.Fatal("test data accepted")
	}
}
