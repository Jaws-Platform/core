package s3

import (
	"path/filepath"
	"testing"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/record"
	"github.com/Jaws-Platform/core/internal/workload/hosting"
)

func TestManagedAndLegacyPublishBindings(t *testing.T) {
	b := hosting.PublishBinding{Site: "docs", URL: "https://docs.example.com", Bucket: "origin-docs", Prefix: "site/",
		Owner: "111111111111", Region: "us-west-2", Distribution: "E123", Managed: "01010101010101010101010101010101",
		Ownership: hosting.Ownership{Bucket: "origin-docs", Key: "jaws-state/ownership.json", Region: "us-west-2", Owner: "111111111111"}}
	for _, tc := range []struct {
		name, account, id string
		valid             bool
	}{
		{"generated", b.Owner, b.Managed, true},
		{"old operator binding still works", "", "", true},
		{"managed publisher requires readiness marker", b.Owner, "", false},
		{"managed account cannot change", "222222222222", b.Managed, false},
		{"managed record cannot target a legacy declaration", "", b.Managed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "binding.json")
			next := b
			next.Managed = tc.id
			if err := record.WriteNew(path, next); err != nil {
				t.Fatal(err)
			}
			got, err := ReadBinding(path, config.SiteBinding{Site: b.Site, URL: b.URL, ManagedAccount: tc.account, Paths: []string{"**"}})
			if (err == nil) != tc.valid {
				t.Fatalf("ReadBinding: %v", err)
			}
			if err == nil && (got.Destination.DistributionID != b.Distribution || got.Ownership == nil || got.Ownership.Key != b.Ownership.Key) {
				t.Fatalf("changed destination: %+v", got)
			}
		})
	}
}
