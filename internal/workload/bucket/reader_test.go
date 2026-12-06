package bucket

import (
	"encoding/json"
	"testing"
)

func TestReaderPreservesExistingLedgerAndApproval(t *testing.T) {
	// Captured before the reader field was added. Ledger conditions compare
	// the serialized binding, and production signatures cover the plan digest.
	const row = `{"id":"original","project":"reports","kind":"s3-bucket","name":"results","offering":"","environment":"","account":"","bucket":"","region":"","provision_role":"","data_role":"data","recovery_role":"recovery","prefix":"uploads/"}`
	const digest = "b1f6460fb57e29162f5de3be5b2ae64585fc8db96c6199b3a9ae2d24318e776f"
	p := Plan{Format: "jaws.private-bucket.v1", Action: "ensure", NeedsApproval: true,
		Module: "d4cbcb75403ee9b8810fdad0eedea95b622478808f05b9c7fc1d369a0c5fecd4", ModuleVersion: "0.1.0"}
	if err := json.Unmarshal([]byte(row), &p.Binding); err != nil {
		t.Fatal(err)
	}
	if data, err := json.Marshal(p.Binding); err != nil || string(data) != row || p.Digest() != digest {
		t.Fatalf("legacy binding or approval changed: %s %s %v", data, p.Digest(), err)
	}
	p.Binding.ReaderRole = "reader"
	if p.Digest() == digest {
		t.Fatal("adding a reader preserved the previous approval")
	}
}
