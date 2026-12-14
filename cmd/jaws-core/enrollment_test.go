package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

const releaseTargets = `{"catalog-api": {"release": {
  "dev": {"role": "role/catalog-release", "instance": "i-22222222222222222", "repository": "team/catalog-api", "deploy_seconds": 600,
    "observe": {"name": "catalog-observe", "version": "3", "sha256": "AAAA"},
    "apply": {"name": "catalog-apply", "version": "3", "sha256": "BBBB"},
    "check": {"name": "catalog-check", "version": "2", "sha256": "CCCC"}},
  "prod": {"role": "role/ops/catalog-release", "instance": "i-33333333333333333", "repository": "team/catalog-api", "deploy_seconds": 8100,
    "observe": {"name": "catalog-observe", "version": "3", "sha256": "AAAA"},
    "apply": {"name": "catalog-apply", "version": "3", "sha256": "BBBB"}}}}}
`

func enrollmentFixture(t *testing.T) (shared, targets string, args []string) {
	t.Helper()
	shared = filepath.Join(newFixture(t).root, "shared")
	targets = filepath.Join(t.TempDir(), "targets.json")
	write(t, targets, strings.NewReplacer("AAAA", strings.Repeat("a", 64), "BBBB", strings.Repeat("b", 64), "CCCC", strings.Repeat("c", 64)).Replace(releaseTargets))
	return shared, targets, []string{"enrollment", "--platform", filepath.Join(shared, "platform.hcl"), "--targets", targets}
}

func TestEnrollmentConfiguresBeaconAndTheWorker(t *testing.T) {
	_, _, args := enrollmentFixture(t)
	first := checkCLI(t, 0, args)
	if second := checkCLI(t, 0, args); second != first {
		t.Fatal("two runs differ")
	}
	var got map[string]map[string]struct {
		Beacon struct {
			Pipeline         string           `json:"pipeline"`
			Template         json.RawMessage  `json:"template"`
			EnrollmentDigest string           `json:"enrollment_digest"`
			DeploySeconds    map[string]int64 `json:"deploy_seconds"`
		} `json:"beacon"`
		Worker string `json:"worker_enrollment"`
	}
	must(t, json.Unmarshal([]byte(first), &got))
	if len(got) != 1 || len(got["catalog-api"]) != 1 {
		t.Fatalf("enrolled %v", got)
	}
	one := got["catalog-api"]["release"]
	document := func(name, version, digit string) string {
		return fmt.Sprintf(`{"name":"catalog-%s","version":"%s","sha256":"%s"}`, name, version, strings.Repeat(digit, 64))
	}
	want := `{"schema":"jaws.enrollment/1","project":"catalog-api","deployment":"release","region":"us-east-1","stages":[` +
		`{"name":"dev","account":"222222222222","role":"role/catalog-release","instance":"i-22222222222222222","repository":"222222222222.dkr.ecr.us-east-1.amazonaws.com/team/catalog-api",` +
		`"observe":` + document("observe", "3", "a") + `,"apply":` + document("apply", "3", "b") + `,"check":` + document("check", "2", "c") + `},` +
		`{"name":"prod","account":"333333333333","role":"role/ops/catalog-release","instance":"i-33333333333333333","repository":"333333333333.dkr.ecr.us-east-1.amazonaws.com/team/catalog-api",` +
		`"observe":` + document("observe", "3", "a") + `,"apply":` + document("apply", "3", "b") +
		`,"approver":{"name":"platform-owner","public_key":"ed25519:AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="}}]}`
	if one.Worker != want {
		t.Errorf("the Worker gets\n%s\nwant\n%s", one.Worker, want)
	}
	if digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(want))); one.Beacon.EnrollmentDigest != digest || one.Beacon.Pipeline != "service-release" {
		t.Errorf("Beacon gets %+v", one.Beacon)
	}
	if one.Beacon.DeploySeconds["dev"] != 600 || one.Beacon.DeploySeconds["prod"] != 8100 || len(one.Beacon.DeploySeconds) != 2 {
		t.Errorf("limits %v", one.Beacon.DeploySeconds)
	}
	var template strings.Builder
	must(t, json.NewEncoder(&template).Encode(one.Beacon.Template))
	if want := `{"build":{"dockerfile":{"any":true},"check":"image"},"stage":[{"name":"dev","check":"image"},{"name":"prod","approval":"platform-owner","healthy_for":{"min":"5m","max":"30m"}}]}` + "\n"; template.String() != want {
		t.Errorf("template %s", template.String())
	}
}

func TestEnrollmentRefusals(t *testing.T) {
	const at = "targets.json: catalog-api.release"
	for name, tc := range map[string]struct {
		platform bool
		from, to string
		want     string
	}{
		"unknown project":        {false, `"catalog-api": {`, `"nobody": {`, `targets.json: nobody: the platform has no such project`},
		"unknown deployment":     {false, `"release"`, `"publish"`, `targets.json: catalog-api.publish: the platform has no such deployment`},
		"missing stage":          {false, `"prod": {`, `"qa": {`, at + `.prod: missing`},
		"extra stage":            {false, `"prod": {`, `"qa": {`, at + `.qa: the template has no such stage`},
		"no check document":      {false, `"check"`, `"more"`, `unknown field "more"`},
		"repeated member":        {false, `"role": "role/catalog-release",`, `"role": "role/other", "role": "role/catalog-release",`, `"role"`},
		"unpinned document":      {false, `"version": "2"`, `"version": "$LATEST"`, at + `.dev.check: expected a document's name, numeric version and SHA-256`},
		"one document twice":     {false, `"catalog-check"`, `"catalog-apply"`, at + `.dev.check: another step uses this document`},
		"a whole role ARN":       {false, `"role/catalog-release"`, `"arn:aws:iam::222222222222:role/x"`, at + `.dev.role: expected "role/" and a name`},
		"instance":               {false, `i-22222222222222222`, `weather`, at + `.dev.instance: expected an EC2 instance ID`},
		"two stages on one host": {false, `i-33333333333333333`, `i-22222222222222222`, at + `.prod.instance: another stage has this host`},
		"a whole repository":     {false, `"team/catalog-api"`, `"222222222222.dkr.ecr.us-east-1.amazonaws.com/team/catalog-api"`, at + `.dev.repository: expected the repository's name, without its registry`},
		"no limit":               {false, `"deploy_seconds": 600,`, ``, at + `.dev.deploy_seconds: expected 1 to 86400`},
		"a limit over a day":     {false, `8100`, `86401`, at + `.prod.deploy_seconds: expected 1 to 86400`},
		"too long for Lambda":    {false, `"role/catalog-release"`, `"role/` + strings.Repeat("long/", 700) + `x"`, at + `: the Worker's configuration has `},
		"a choice of approvers": {true, `approval    = "platform-owner"`, `approval = { one_of = ["platform-owner", "second"] }`,
			at + `.prod: the template lets a project choose the approver, and the Worker holds one key for each stage`},
		"a check that the template lacks": {true, "  stage \"dev\" {\n    check = \"image\"\n  }\n\n  stage \"prod\"", "  stage \"dev\" {}\n\n  stage \"prod\"",
			at + `.dev.check: the template has no check in this stage`},
	} {
		t.Run(name, func(t *testing.T) {
			shared, file, args := enrollmentFixture(t)
			if tc.platform {
				file = filepath.Join(shared, "registries", "pipelines.hcl")
				identities := filepath.Join(shared, "registries", "identities.hcl")
				write(t, identities, read(t, identities)+strings.Replace(read(t, identities), `"platform-owner"`, `"second"`, 1))
			}
			replace(t, file, tc.from, tc.to)
			checkCLI(t, 2, args, "enrollment rejected: ", tc.want)
		})
	}
	_, targets, args := enrollmentFixture(t)
	whole := read(t, targets)
	before, rest, _ := strings.Cut(whole, `,
    "check"`)
	_, after, _ := strings.Cut(rest, "}")
	write(t, targets, before+after)
	checkCLI(t, 2, args, at+".dev.check: missing, and the template has a check in this stage")
	write(t, targets, "{}")
	checkCLI(t, 2, args, "targets.json: no deployment")
	checkCLI(t, 2, args[:3], "usage: jaws-core enrollment")
}
