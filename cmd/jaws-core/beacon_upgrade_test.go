package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws/arn"

	"github.com/Jaws-Platform/core/internal/workload/beaconupgrade"
)

// upgradeWriter is a healthy writer that never changes.
type upgradeWriter struct {
	beaconupgrade.Runtime
	images map[string]string
}

func (w upgradeWriter) Service(context.Context) (beaconupgrade.Service, error) {
	return beaconupgrade.Service{Definition: "tooling:1", Desired: 1, Running: 1}, nil
}
func (w upgradeWriter) Images(context.Context, string) (map[string]string, error) {
	return w.images, nil
}
func (w upgradeWriter) Tasks(context.Context) ([]beaconupgrade.Task, error) {
	containers := map[string]beaconupgrade.Container{}
	for name, image := range w.images {
		containers[name] = beaconupgrade.Container{Health: "HEALTHY", ImageDigest: image[strings.Index(image, "@")+1:]}
	}
	return []beaconupgrade.Task{{ARN: "task-1", Definition: "tooling:1", Status: "RUNNING", Health: "HEALTHY", Containers: containers}}, nil
}
func (w upgradeWriter) Grant(context.Context) (*beaconupgrade.Grant, error) {
	return &beaconupgrade.Grant{Task: "task-1", Version: "v1", ETag: "e1"}, nil
}

func TestBeaconUpgradePreviewPrintsTheApply(t *testing.T) {
	const service = "arn:aws:ecs:us-east-1:111122223333:service/tooling/tooling"
	const repo = "111122223333.dkr.ecr.us-east-1.amazonaws.com/tooling/"
	old, next := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	account := "111122223333"
	providers := beaconUpgradeProviders{
		resolve: func(_ context.Context, tag string) (beaconupgrade.Release, error) {
			if tag != "" {
				t.Fatalf("tag = %q", tag)
			}
			return beaconupgrade.Release{Tag: "v9.9.9", Archives: map[string]beaconupgrade.Archive{"beacon": {Manifest: next}, "postgres": {Manifest: next}}}, nil
		},
		open: func(_ context.Context, parsed arn.ARN, _ func(string, ...any)) (beaconInstallation, error) {
			if parsed.String() != service {
				t.Fatalf("service = %s", parsed)
			}
			writer := upgradeWriter{images: map[string]string{"beacon": repo + "beacon@" + old, "postgres": repo + "postgres@" + old}}
			return beaconInstallation{account: account, region: "us-east-1", name: "tooling", runtime: writer}, nil
		},
	}
	plan := filepath.Join(t.TempDir(), "upgrade.json")
	var out, stderr bytes.Buffer
	if err := beaconUpgrade(context.Background(), []string{"preview", "--service-arn", service, "--plan", plan}, &out, &stderr, providers); err != nil {
		t.Fatal(err)
	}
	command := regexp.MustCompile(`jaws beacon upgrade apply --plan (\S+) --plan-sha256 ([0-9a-f]{64})`).FindStringSubmatch(out.String())
	if command == nil || command[1] != plan || !strings.Contains(out.String(), repo+"postgres@"+next) || !strings.Contains(out.String(), "v9.9.9 for installation tooling") {
		t.Fatalf("preview output:\n%s", &out)
	}
	if _, err := beaconupgrade.Read(plan, command[2]); err != nil {
		t.Fatal(err)
	}
	// A saved plan is never overwritten, and an apply needs the same installation.
	if err := beaconUpgrade(context.Background(), []string{"preview", "--service-arn", service, "--plan", plan}, &out, &stderr, providers); !os.IsExist(err) {
		t.Fatalf("err = %v", err)
	}
	account = "444455556666"
	err := beaconUpgrade(context.Background(), []string{"apply", "--plan", plan, "--plan-sha256", command[2]}, &out, &stderr, providers)
	if err == nil || !strings.Contains(err.Error(), "different installation") {
		t.Fatalf("err = %v", err)
	}
	for _, args := range [][]string{
		nil, {"status"}, {"preview", "--plan", plan}, {"preview", "--service-arn", "arn:aws:ecs:us-east-1:111122223333:service/tooling", "--plan", plan},
		{"apply", "--plan", plan}, {"apply", "--plan", plan, "--plan-sha256", command[2], "extra"},
	} {
		if err := beaconUpgrade(context.Background(), args, &out, &stderr, beaconUpgradeProviders{}); err == nil || !strings.Contains(err.Error(), "usage: jaws beacon upgrade") {
			t.Fatalf("%v: err = %v", args, err)
		}
	}
}
