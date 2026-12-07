package bucketengine

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/Jaws-Platform/core/internal/workload/bucket"
	"github.com/Jaws-Platform/core/internal/workload/hosting"
)

func TestHostingPlanCreateRetryAndZeroChange(t *testing.T) {
	all := map[string]string{}
	for _, addr := range siteAddresses {
		all[addr] = "tracked"
	}
	all[publisherAddr] = "tracked"
	for _, tc := range []struct {
		name                         string
		tracked                      map[string]string
		publish, zero                bool
		overrideAddr, overrideAction string
		write, denied                bool
	}{
		{name: "fresh origin and edge", write: true},
		{name: "retry recovers partial state", tracked: map[string]string{originAddr: "tracked", oacAddr: "tracked"}, write: true},
		{name: "adoption is zero change", tracked: all, publish: true, zero: true},
		{name: "adoption rejects changes", tracked: all, publish: true, zero: true, overrideAddr: distAddr, overrideAction: "update", denied: true},
		{name: "ordinary apply rejects existing resource replacement", tracked: all, publish: true, overrideAddr: originAddr, overrideAction: "delete", denied: true},
		{name: "lost adoption state rejects create", tracked: map[string]string{originAddr: "tracked"}, publish: true, zero: true, denied: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tracked := maps.Clone(tc.tracked)
			var changes []map[string]any
			for addr := range all {
				if addr == publisherAddr && !tc.publish {
					continue
				}
				action := "create"
				if tracked[addr] != "" {
					action = "no-op"
				}
				if addr == tc.overrideAddr {
					action = tc.overrideAction
				}
				changes = append(changes, map[string]any{"mode": "managed", "address": addr, "change": map[string]any{"actions": []string{action}}})
			}
			raw, _ := json.Marshal(map[string]any{"format_version": "1.2", "resource_changes": changes})
			writes, err := checkHostingPlan(raw, tracked, hostingPlanMode{Publish: tc.publish, Zero: tc.zero})
			if (err != nil) != tc.denied || writes != tc.write {
				t.Fatalf("writes=%t error=%v", writes, err)
			}
		})
	}
}

func TestRetiredHostingStateVersionAndOwnership(t *testing.T) {
	for _, tc := range []struct {
		actual, body string
		valid        bool
	}{
		{"new", `{"version":4,"resources":[]}`, true},
		{"old", `{"version":4,"resources":[]}`, false},
		{"new", `{"version":4,"resources":[{"type":"aws_cloudfront_distribution"}]}`, false},
		{"new", `{"version":4}`, false},
	} {
		if err := checkRetiredState(strings.NewReader(tc.body), tc.actual, "new"); (err == nil) != tc.valid {
			t.Fatalf("state %s: %v", tc.body, err)
		}
	}
}

func TestHostingBindingKeepsExistingDestinationAndHistory(t *testing.T) {
	p := hosting.Plan{Pair: hosting.Pair{Site: bucket.Binding{ID: "new"}}}
	p.Spec.Previous = hosting.PublishBinding{Bucket: "existing-origin", Region: "us-west-2", Owner: "111111111111", Distribution: "E123",
		Ownership: hosting.Ownership{Bucket: "existing-state", Key: "ownership.json", Owner: "222222222222", Region: "us-west-2"}}
	want := p.Spec.Previous
	want.Managed = "new"
	if got := hostingDestination(p, "unrelated"); got != want {
		t.Fatalf("adopted binding changed: %+v", got)
	}
}

func TestAttachmentPlanMovesOnlyExistingBucketResources(t *testing.T) {
	old := map[string]string{}
	for _, address := range siteAddresses {
		if strings.HasPrefix(address, "aws_s3_") {
			old[address] = "origin"
		}
	}
	render := func(overrideAddress, overrideAction, overridePrevious string) []byte {
		var changes []map[string]any
		for _, address := range siteAddresses {
			action, previous := "create", ""
			if old[address] != "" {
				action, previous = "no-op", standaloneAddress(address)
			}
			if address == "aws_s3_bucket_policy.origin" {
				action = "update"
			}
			if address == overrideAddress {
				action, previous = overrideAction, overridePrevious
			}
			changes = append(changes, map[string]any{"mode": "managed", "address": address, "previous_address": previous,
				"change": map[string]any{"actions": []string{action}}})
		}
		raw, err := json.Marshal(map[string]any{"format_version": "1.2", "resource_changes": changes})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	mode := hostingPlanMode{MoveOrigin: true, ReplaceOriginPolicy: true}
	if writes, err := checkHostingPlan(render("", "", ""), old, mode); err != nil || !writes {
		t.Fatalf("safe attachment: writes=%v error=%v", writes, err)
	}
	if _, err := checkHostingPlan(render("", "", ""), old, hostingPlanMode{MoveOrigin: true}); err == nil {
		t.Fatal("allowed policy replacement without proof of the original baseline")
	}
	for _, test := range []struct{ address, action, previous string }{
		{originAddr, "create", "aws_s3_bucket.private"},
		{originAddr, "update", "aws_s3_bucket.private"},
		{originAddr, "no-op", "aws_s3_bucket.foreign"},
		{"aws_s3_bucket_public_access_block.origin", "update", "aws_s3_bucket_public_access_block.private"},
	} {
		if _, err := checkHostingPlan(render(test.address, test.action, test.previous), old, mode); err == nil {
			t.Fatalf("accepted foreign, insecure or duplicate origin change: %+v", test)
		}
	}
}

func TestStandaloneAttachmentStateRejectsMixedOwners(t *testing.T) {
	id := "existing-origin-id"
	p := hosting.Plan{Pair: hosting.Pair{Site: bucket.Binding{ID: "site-id", ReusedOrigin: true},
		Origin: bucket.Binding{PhysicalName: "old-site-content", ID: id}}}
	render := func(physical string, duplicateEdge bool) []byte {
		resources := []map[string]any{}
		for _, addr := range addresses {
			resources = append(resources, map[string]any{"address": addr, "mode": "managed",
				"values": map[string]any{"bucket": physical, "id": physical, "tags": map[string]string{"JAWSBinding": id}}})
		}
		if duplicateEdge {
			resources = append(resources, map[string]any{"address": distAddr, "mode": "managed",
				"values": map[string]any{"id": "distribution", "tags": map[string]string{"JAWSBinding": "site-id"}}})
		}
		raw, _ := json.Marshal(map[string]any{"format_version": "1.0", "values": map[string]any{
			"root_module": map[string]any{"resources": resources},
		}})
		return raw
	}
	state, err := inspectHostingState(render("old-site-content", false), p)
	if err != nil || !state.Moving || state.Addresses[originAddr] != "old-site-content" {
		t.Fatalf("owned standalone origin: %+v %v", state, err)
	}
	for _, data := range [][]byte{render("different", false), render("old-site-content", true)} {
		if _, err := inspectHostingState(data, p); err == nil {
			t.Fatal("accepted mismatched or mixed origin state")
		}
	}
}
