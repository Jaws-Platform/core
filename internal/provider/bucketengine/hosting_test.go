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
			writes, err := checkHostingPlan(raw, tracked, tc.publish, tc.zero)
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
