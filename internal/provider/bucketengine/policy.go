package bucketengine

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// validate rejects wildcard or template metacharacters in the role, name and
// prefix inputs. OpenTofu renders the same reviewed template in its module.
func policy(i Intent) string {
	base := strings.NewReplacer(
		"${name}", i.PhysicalName, "${prefix}", i.Prefix,
		"${provision_role}", i.ProvisionRole, "${recovery_role}", i.RecoveryRole,
		"${data_role}", i.DataRole,
	).Replace(string(policyTemplate))
	if i.ReaderRole == "" {
		return base
	}

	// Build the expected grants independently of the downloaded module.
	// Retain the original three principals and all of their restrictions.
	var doc struct {
		Version   string
		Statement []map[string]any
	}
	if json.Unmarshal([]byte(base), &doc) != nil {
		return ""
	}
	for _, s := range doc.Statement {
		if s["Sid"] == "PrivateRoles" {
			s["Condition"] = map[string]any{"ArnNotEquals": map[string]any{
				"aws:PrincipalArn": []string{i.ProvisionRole, i.RecoveryRole, i.DataRole, i.ReaderRole},
			}}
		}
	}
	principal := map[string]string{"AWS": i.ReaderRole}
	bucket := "arn:aws:s3:::" + i.PhysicalName
	objects := bucket + "/" + i.Prefix + "*"
	doc.Statement = append(doc.Statement,
		map[string]any{"Sid": "Reader", "Effect": "Allow", "Principal": principal, "Action": "s3:GetObject", "Resource": objects},
		map[string]any{"Sid": "ReaderActions", "Effect": "Deny", "Principal": principal, "NotAction": "s3:GetObject", "Resource": []string{bucket, bucket + "/*"}},
		map[string]any{"Sid": "ReaderPrefixBoundary", "Effect": "Deny", "Principal": principal, "Action": "s3:GetObject", "NotResource": objects},
	)
	data, err := json.Marshal(doc)
	if err != nil {
		return ""
	}
	return string(data)
}

// IAM may reorder statements, keys and list members, and collapse singleton
// lists to scalar values when it returns a policy document.
func canonical(v any) any {
	switch x := v.(type) {
	case []any:
		for k, item := range x {
			x[k] = canonical(item)
		}
		if len(x) == 1 {
			return x[0]
		}
		slices.SortFunc(x, func(a, b any) int { aa, _ := json.Marshal(a); bb, _ := json.Marshal(b); return slices.Compare(aa, bb) })
	case map[string]any:
		for k, item := range x {
			x[k] = canonical(item)
		}
	}
	return v
}

func checkPolicy(actual, expected string) error {
	var a, b any
	if json.Unmarshal([]byte(actual), &a) != nil || json.Unmarshal([]byte(expected), &b) != nil || !reflect.DeepEqual(canonical(a), canonical(b)) {
		return fmt.Errorf("observed bucket policy differs from reviewed data-prefix and recovery grants")
	}
	return nil
}

// Check the actual saved plan before applying a reader-capable module. An
// unknown policy is insufficient evidence, even if the resource addresses match.
func checkPlannedPolicy(data []byte, i Intent) error {
	var plan struct {
		Changes []struct {
			Address string
			Change  struct{ After struct{ Policy string } }
		} `json:"resource_changes"`
	}
	if err := json.Unmarshal(data, &plan); err != nil {
		return err
	}
	for _, r := range plan.Changes {
		if r.Address == childLayout.address("aws_s3_bucket_policy.private") {
			if err := checkPolicy(r.Change.After.Policy, policy(i)); err != nil {
				return fmt.Errorf("planned bucket policy does not match the reviewed roles and prefix: %w", err)
			}
			return nil
		}
	}
	return fmt.Errorf("missing planned bucket policy")
}
