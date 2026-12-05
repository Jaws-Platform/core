package bucketengine

import (
	"encoding/json"
	"testing"
)

func TestReviewAdoption(t *testing.T) {
	const bucket = "example-existing-dataset"
	provider := "registry.opentofu.org/hashicorp/aws"
	type object = map[string]any

	change := func(address string, attributes object) object {
		return object{
			"address": address, "mode": "managed", "provider_name": provider,
			"change": object{"actions": []string{"no-op"}, "before": attributes, "after": attributes},
		}
	}
	stateResource := func(resourceType, name string, attributes object) object {
		return object{
			"mode": "managed", "type": resourceType, "name": name, "provider": "provider[\"" + provider + "\"]",
			"instances": []object{{"attributes": attributes}},
		}
	}
	nativePlan := func(resources []object) object {
		return object{"format_version": "1.2", "terraform_version": Version, "resource_changes": resources}
	}
	encode := func(value object) []byte {
		b, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	fixture := func() (object, object, object) {
		var state, adopted []object
		for _, address := range addresses {
			resourceType := address[:len(address)-len(".private")]
			attributes := object{"id": bucket, "bucket": bucket}
			if resourceType == "aws_s3_bucket_policy" {
				attributes["policy"] = `{"Version":"2012-10-17","Statement":[{"Sid":"KeepVersions","Effect":"Deny","Action":"s3:DeleteObjectVersion","Resource":"*","Principal":"*"}]}`
			}
			state = append(state, stateResource(resourceType, "existing", attributes))
			adopted = append(adopted, change(address, attributes))
		}
		ancillary := object{"id": "existing-writer-policy"}
		state = append(state, stateResource("aws_iam_role_policy", "writer", ancillary))
		return object{"version": 4, "serial": 2, "lineage": "source-ledger", "resources": state},
			nativePlan(adopted), nativePlan([]object{change("aws_iam_role_policy.writer", ancillary)})
	}

	t.Run("six unchanged settings and retained role", func(t *testing.T) {
		state, adopted, remaining := fixture()
		stateBytes := encode(state)
		got, err := ReviewAdoption(bucket, fingerprint(stateBytes), stateBytes, encode(adopted), encode(remaining))
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Moves) != 6 || len(got.Remaining) != 1 || got.Moves["aws_s3_bucket_policy.existing"] != "aws_s3_bucket_policy.private" {
			t.Fatalf("unexpected review: %#v", got)
		}
	})

	tests := map[string]func(adopted, remaining object){
		"bucket recreation": func(a, _ object) {
			a["resource_changes"].([]object)[0]["change"].(object)["actions"] = []string{"delete", "create"}
		},
		"policy substitution": func(a, _ object) {
			a["resource_changes"].([]object)[2]["change"].(object)["after"] = object{
				"id": bucket, "bucket": bucket, "policy": `{"Version":"2012-10-17","Statement":[]}`,
			}
		},
		"weakened versioning": func(a, _ object) {
			a["resource_changes"].([]object)[5]["change"].(object)["after"] = object{
				"id": bucket, "bucket": bucket, "versioning_configuration": []object{{"status": "Suspended"}},
			}
		},
		"lost writer": func(_, r object) {
			r["resource_changes"] = []object{}
		},
		"drift": func(a, _ object) {
			a["resource_drift"] = []object{{"address": "aws_s3_bucket.private"}}
		},
		"unexpected import": func(a, _ object) {
			a["resource_changes"].([]object)[0]["change"].(object)["importing"] = object{"id": bucket}
		},
	}
	for name, alter := range tests {
		t.Run(name, func(t *testing.T) {
			state, adopted, remaining := fixture()
			alter(adopted, remaining)
			stateBytes := encode(state)
			if _, err := ReviewAdoption(bucket, fingerprint(stateBytes), stateBytes, encode(adopted), encode(remaining)); err == nil {
				t.Fatal("unsafe adoption was accepted")
			}
		})
	}
	t.Run("stale state digest", func(t *testing.T) {
		state, adopted, remaining := fixture()
		if _, err := ReviewAdoption(bucket, fingerprint(nil), encode(state), encode(adopted), encode(remaining)); err == nil {
			t.Fatal("state did not match the pinned digest")
		}
	})
}
