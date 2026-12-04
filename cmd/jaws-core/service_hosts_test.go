package main

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

type fixtureHostObserver struct {
	fail  string
	calls []string
}

func (o *fixtureHostObserver) Verify(_ context.Context, account, region, role, id string) (string, error) {
	o.calls = append(o.calls, account+"/"+id)
	if role != "arn:aws:iam::"+account+":role/service-host-inspection" || region != "us-east-1" {
		return "", errors.New("inspection binding mismatch")
	}
	if id == o.fail {
		return "", errors.New("SSM is offline")
	}
	return "arn:aws:ec2:" + region + ":" + account + ":instance/" + id, nil
}

func TestObserveServiceHostsAndRetry(t *testing.T) {
	f := ownerFixture(t)
	bindings := filepath.Join("..", "..", "examples", "release-tooling", "hosts.json")
	args := []string{"--platform", f.platform, "--bindings", bindings}
	target := &fixtureHostObserver{fail: "i-00000000000000002"}
	open := func(_ context.Context, account, region string) (hostObserver, error) {
		if account != "111111111111" || region != "us-east-1" {
			t.Fatal("expected the registered tooling identity")
		}
		return target, nil
	}
	var out bytes.Buffer
	err := inspectServiceHosts(t.Context(), args, &out, open)
	if err == nil || !strings.Contains(err.Error(), "333333333333/forecast-api: SSM is offline") ||
		strings.Count(out.String(), "Observed ") != 2 || strings.Contains(out.String(), "Verified ") {
		t.Fatalf("incomplete check: %v\n%s", err, &out)
	}
	first := strings.Join(target.calls, ",")
	target.fail = ""
	target.calls = nil
	out.Reset()
	must(t, inspectServiceHosts(t.Context(), args, &out, open))
	if strings.Join(target.calls, ",") != first || strings.Count(out.String(), "Observed ") != 3 ||
		!strings.Contains(out.String(), "Verified 3 service hosts for policy ") {
		t.Fatalf("retry did not re-observe all enrolled hosts: %v\n%s", target.calls, &out)
	}
}

func TestRejectHostBindingsBeforeAWSSession(t *testing.T) {
	f := ownerFixture(t)
	original := read(t, filepath.Join("..", "..", "examples", "release-tooling", "hosts.json"))
	bindings := filepath.Join(t.TempDir(), "hosts.json")
	args := []string{"service", "verify-hosts", "--platform", f.platform, "--bindings", bindings}
	for _, tc := range []struct{ name, from, to, message string }{
		{"short route selects protected host", "i-00000000000000003", "i-00000000000000002", "same dedicated host"},
		{"wrong inspection account", "arn:aws:iam::333333333333:", "arn:aws:iam::222222222222:", "expected workload account"},
		{"uncovered service", "forecast-status", "old-status", "exactly the services"},
		{"extra account", `"targets": {`, `"targets": {"444444444444": {},`, "exactly the enrolled workload accounts"},
		{"stale stage account", `"222222222222":`, `"444444444444":`, "exactly the enrolled workload accounts"},
		{"injected status", `"instance_id":`, `"online": "true", "instance_id":`, "requires region, inspect_role and instance_id"},
		{"case ambiguity", `"instance_id":`, `"INSTANCE_ID": "i-00000000", "instance_id":`, "requires region, inspect_role and instance_id"},
		{"duplicate key", `"region":`, `"region": "us-east-1", "region":`, "duplicate field"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(original, tc.from) {
				t.Fatal("invalid fixture transformation")
			}
			write(t, bindings, strings.Replace(original, tc.from, tc.to, 1))
			// Invalid input cannot reach credential discovery.
			err := inspectServiceHosts(t.Context(), args[2:], &bytes.Buffer{}, func(context.Context, string, string) (hostObserver, error) {
				t.Fatal("opened an AWS session for invalid bindings")
				return nil, nil
			})
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("expected %q, got %v", tc.message, err)
			}
		})
	}
}

func TestVerifyHostsDispatch(t *testing.T) {
	checkCLI(t, 2, []string{"service", "verify-hosts"}, verifyHostsUsage)
}
