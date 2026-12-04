package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/record"
)

func TestPrepareEnrolledWorkersFromCLI(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(t.TempDir(), "bundle")
	settings := filepath.Join("..", "..", "examples", "release-tooling", "operator.json")
	args := []string{"service", "prepare-tooling", "--platform", f.platform, "--operator", settings, "--out", dir}
	if !namedOperationsFixture(t, f.platform) {
		checkCLI(t, 2, args, "requires the named service deployments")
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("prepared legacy pipeline list: %v", err)
		}
		return
	}
	checkCLI(t, 0, args, "1 project worker(s)")
	original := read(t, filepath.Join(dir, "enrollment-review.json"))
	for _, required := range []string{"forecast-api", "forecast-status", "project.acceptance_test", "release-owner"} {
		if !strings.Contains(original, required) {
			t.Errorf("missing %s from prepared enrollment", required)
		}
	}
	checkCLI(t, 2, args, "exist")
	if read(t, filepath.Join(dir, "enrollment-review.json")) != original {
		t.Fatal("retry changed the prepared review")
	}
}

func TestReleaseToolingOperatorSettings(t *testing.T) {
	const base = `{
		"region":"us-east-1","subnet_ids":["subnet-01234567"],"security_group_ids":["sg-01234567"],
		"cluster_name":"shared","service_name":"scheduler","table_name":"releases",
		"task_execution_role_name":"pull-images","beacon_role_name":"coordinate",
		"beacon_image":"123456789012.dkr.ecr.us-west-2.amazonaws.com/platform/beacon@sha256:DIGEST",
		"worker_image":"123456789012.dkr.ecr.us-east-1.amazonaws.com/platform/worker@sha256:DIGEST",
		"projects":{"one":{"function_name":"worker-one","role_name":"operate-one"},"two":{"function_name":"worker-two","role_name":"operate-two"}}
	}`
	cases := []struct{ name, original, changed, problem string }{
		{"cross-account images and cross-region Beacon", "", "", ""},
		{"case mismatch", `"region":`, `"Region":`, "invalid tooling operator"},
		{"operator account override", `"projects":`, `"tooling_account":"123456789012","projects":`, "invalid tooling operator"},
		{"tag", `worker@sha256:DIGEST`, `worker:latest`, "invalid tooling operator"},
		{"wrong worker region", `.ecr.us-east-1.`, `.ecr.eu-west-1.`, "Lambda function's region"},
		{"partition mismatch", `.ecr.us-west-2.amazonaws.com/`, `.ecr.cn-north-1.amazonaws.com.cn/`, "invalid tooling operator"},
		{"duplicate subnet", `["subnet-01234567"]`, `["subnet-01234567","subnet-01234567"]`, "invalid tooling operator"},
		{"missing enrolled project", `"two":`, `"other":`, "exactly the enrolled"},
		{"worker role case collision", "operate-two", "Operate-One", "distinct worker role"},
		{"task role collision", "pull-images", "Coordinate", "distinct role"},
		{"worker and Beacon role collision", "operate-one", "coordinate", "distinct worker role"},
		{"function collision", "worker-two", "worker-one", "distinct worker role"},
		{"unknown worker key", `"function_name":"worker-two"`, `"function_name":"worker-two","account":"123456789012"`, "invalid tooling operator"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := base
			if tc.original != "" {
				input = strings.Replace(input, tc.original, tc.changed, 1)
			}
			input = strings.ReplaceAll(input, "DIGEST", strings.Repeat("a", 64))
			var vars map[string]any
			must(t, json.Unmarshal([]byte(input), &vars))
			err := validateServiceOperator(vars, map[string]config.ReleaseProject{"one": {}, "two": {}})
			if tc.problem == "" {
				must(t, err)
			} else if err == nil || !strings.Contains(err.Error(), tc.problem) {
				t.Fatalf("expected %q, got %v", tc.problem, err)
			}
		})
	}
}

func TestExampleReleaseToolingOperator(t *testing.T) {
	var variables map[string]any
	must(t, record.Read("../../examples/release-tooling/operator.json", &variables))
	must(t, validateServiceOperator(variables, map[string]config.ReleaseProject{"forecast": {}}))
	longName := strings.Repeat("x", 2049)
	projects := variables["projects"].(map[string]any)
	projects[longName] = projects["forecast"]
	delete(projects, "forecast")
	if err := validateServiceOperator(variables, map[string]config.ReleaseProject{longName: {}}); err == nil || !strings.Contains(err.Error(), "2048-byte") {
		t.Fatalf("expected DynamoDB key length denial, got %v", err)
	}
}

func TestPreparePrefixedWorkerNames(t *testing.T) {
	f := ownerFixture(t)
	enrollment := filepath.Join(f.root, "platform", "registries", "onboarding.hcl")
	replace(t, enrollment, `onboarding "forecast" {`, "onboarding \"forecast\" {\n  name_prefix = \"science\"")
	dir := filepath.Join(t.TempDir(), "bundle")
	settings := filepath.Join(t.TempDir(), "operator.json")
	operator := read(t, "../../examples/release-tooling/operator.json")
	write(t, settings, operator)
	args := []string{"service", "prepare-tooling", "--platform", f.platform, "--operator", settings, "--out", dir}
	checkCLI(t, 2, args, "projects.forecast.function_name", "science-")
	replace(t, settings, "forecast-release-worker", "science-release")
	checkCLI(t, 2, args, "projects.forecast.role_name", "science-")
	replace(t, settings, "forecast-release-reader", "science-reader")
	checkCLI(t, 0, args)
	var vars map[string]any
	must(t, record.Read(filepath.Join(dir, "tooling.auto.tfvars.json"), &vars))
	worker := vars["projects"].(map[string]any)["forecast"].(map[string]any)
	if worker["function_name"] != "science-release" || worker["role_name"] != "science-reader" ||
		vars["beacon_role_name"] != "release-coordinator" || vars["service_name"] != "release-scheduler" {
		t.Fatal("preparation changed the operator-reviewed names")
	}
	if !strings.Contains(read(t, filepath.Join(dir, "enrollment-review.json")), `"name_prefix": "science"`) {
		t.Fatal("prepared review omitted the enrolled prefix")
	}
}
