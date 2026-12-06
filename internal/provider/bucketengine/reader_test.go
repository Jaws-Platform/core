package bucketengine

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestReaderEngineAdmission(t *testing.T) {
	e := Engine{cfg: Config{ToolingAccount: "444455556666"}}
	target := testIntent()
	target.ReaderRole = "arn:aws:iam::111122223333:role/workload/reader"
	for _, digest := range []string{"", LegacyRegistryDigest, RegistryDigest} {
		selected, err := e.WithBackend("example-state", "us-west-2", "", digest)
		if err != nil {
			t.Fatal(err)
		}
		if err = selected.validate(target); (err == nil) != (digest == RegistryDigest) {
			t.Fatalf("reader admission for digest %q: %v", digest, err)
		}
		noReader := target
		noReader.ReaderRole = ""
		if err = selected.validate(noReader); err != nil {
			t.Fatal(err)
		}
		if digest != RegistryDigest {
			continue
		}
		for _, bad := range []string{target.ProvisionRole, target.DataRole, target.RecoveryRole, "arn:aws:iam::444455556666:role/reader", "arn:aws:iam::111122223333:role/*"} {
			invalid := target
			invalid.ReaderRole = bad
			if selected.validate(invalid) == nil {
				t.Errorf("accepted invalid reader %s", bad)
			}
		}
	}
	if _, err := e.WithBackend("example-state", "us-west-2", "", strings.Repeat("0", 64)); err == nil {
		t.Fatal("accepted unknown module")
	}
	if !strings.Contains(string(legacyRegistryRoot), `version = "`+LegacyRegistryVersion+`"`) || strings.Contains(string(legacyRegistryRoot), "reader_role") {
		t.Fatal("legacy root changed its module selection or arguments")
	}
}

func TestReaderPlanRequiresExactPolicy(t *testing.T) {
	i := testIntent()
	old := policy(i)
	i.ReaderRole = "arn:aws:iam::111122223333:role/read-only"
	expected := policy(i)
	if strings.Count(expected, i.ReaderRole) != 4 {
		t.Fatal("missing reader or its restrictions")
	}
	plan := func(p string) []byte {
		raw, err := json.Marshal(map[string]any{"resource_changes": []any{map[string]any{
			"address": childLayout.address("aws_s3_bucket_policy.private"),
			"change":  map[string]any{"after": map[string]any{"policy": p}},
		}}})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if err := checkPlannedPolicy(plan(expected), i); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", old,
		strings.ReplaceAll(expected, i.ReaderRole, i.DataRole),
		strings.Replace(expected, `"NotAction":"s3:GetObject"`, `"NotAction":["s3:GetObject","s3:PutObject"]`, 1),
		strings.Replace(expected, `"Action":"s3:GetObject"`, `"Action":"s3:GetObjectVersion"`, 1),
		strings.Replace(expected, `"NotResource":"arn:aws:s3:::`+i.PhysicalName+"/"+i.Prefix, `"NotResource":"arn:aws:s3:::`+i.PhysicalName+"/", 1),
	} {
		if checkPlannedPolicy(plan(bad), i) == nil || checkPolicy(bad, expected) == nil {
			t.Error("accepted missing or widened reader permissions")
		}
	}
	if checkPlannedPolicy([]byte("{}"), i) == nil {
		t.Fatal("missing policy accepted")
	}
}
