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
	return strings.NewReplacer(
		"${name}", i.PhysicalName, "${prefix}", i.Prefix,
		"${provision_role}", i.ProvisionRole, "${recovery_role}", i.RecoveryRole,
		"${data_role}", i.DataRole,
	).Replace(string(policyTemplate))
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
