package bucketengine

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// AdoptionReview records a state-only handoff rehearsal. It confers no live
// ownership. The inputs are owner-controlled state and OpenTofu show output.
type AdoptionReview struct {
	Bucket          string            `json:"bucket"`
	SourceSHA256    string            `json:"source_state_sha256"`
	AdoptedSHA256   string            `json:"adopted_native_plan_json_sha256"`
	RemainingSHA256 string            `json:"remaining_native_plan_json_sha256"`
	Moves           map[string]string `json:"moves"`
	Remaining       []string          `json:"remaining_addresses"`
}

type adoptionAttributes map[string]json.RawMessage

func (a adoptionAttributes) text(key string) string {
	var value string
	_ = json.Unmarshal(a[key], &value)
	return value
}

type sourceAdoptionState struct {
	Version   int
	Serial    int
	Lineage   string
	Resources []struct {
		Module, Mode, Type, Name, Provider string
		Instances                          []struct {
			IndexKey   json.RawMessage `json:"index_key"`
			Deposed    string
			Attributes adoptionAttributes
		}
	}
}

type moveExpectation struct {
	from       string
	attributes adoptionAttributes
}

// ReviewAdoption compares both halves of a local state split. It requires six
// existing bucket resources in Core's root layout and checks that all other
// resources stay at their original addresses. No backend or AWS calls are made.
func ReviewAdoption(bucketName, stateSHA string, state, adopted, remaining []byte) (AdoptionReview, error) {
	var result AdoptionReview
	if !name.MatchString(bucketName) || fingerprint(state) != stateSHA {
		return result, errors.New("invalid adoption target or source state digest")
	}
	var original sourceAdoptionState
	if err := json.Unmarshal(state, &original); err != nil {
		return result, fmt.Errorf("decode source state: %w", err)
	}
	if original.Version != 4 || original.Serial < 0 || original.Lineage == "" {
		return result, errors.New("unknown OpenTofu source state")
	}

	move := make(map[string]moveExpectation, len(addresses))
	stay := make(map[string]moveExpectation)
	originalBindings, err := stateExpectations(original)
	if err != nil {
		return result, err
	}
	for addr, expectation := range originalBindings {
		if expectation.attributes.text("bucket") == bucketName {
			resourceType, _, _ := strings.Cut(addr, ".")
			target := resourceType + ".private"
			if !slices.Contains(addresses, target) || strings.Contains(addr, "[") ||
				expectation.attributes.text("id") != bucketName || move[target].from != "" {
				return result, fmt.Errorf("unsupported or ambiguous bucket resource at %s", addr)
			}
			move[target] = expectation
			continue
		}
		stay[addr] = expectation
	}
	if len(move) != len(addresses) || move["aws_s3_bucket_policy.private"].attributes.text("policy") == "" {
		return result, errors.New("source state must contain the bucket and all five companion resources")
	}
	if err := unchangedAdoptionPlan(adopted, move); err != nil {
		return result, fmt.Errorf("adopted bucket plan: %w", err)
	}
	if err := unchangedAdoptionPlan(remaining, stay); err != nil {
		return result, fmt.Errorf("remaining stack plan: %w", err)
	}

	moves := make(map[string]string, len(move))
	for address, expectation := range move {
		moves[expectation.from] = address
	}
	return AdoptionReview{
		Bucket: bucketName, SourceSHA256: stateSHA, AdoptedSHA256: fingerprint(adopted),
		RemainingSHA256: fingerprint(remaining), Moves: moves, Remaining: slices.Sorted(maps.Keys(stay)),
	}, nil
}

func fingerprint(data []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func unchangedAdoptionPlan(data []byte, expected map[string]moveExpectation) error {
	var plan struct {
		FormatVersion string `json:"format_version"`
		TofuVersion   string `json:"terraform_version"`
		Errored       bool
		Complete      *bool
		Drift         []json.RawMessage `json:"resource_drift"`
		Deferred      []json.RawMessage `json:"deferred_changes"`
		Resources     []struct {
			Address      string
			Mode         string
			ProviderName string `json:"provider_name"`
			Previous     string `json:"previous_address"`
			Change       struct {
				Actions      []string
				Before       adoptionAttributes
				After        adoptionAttributes
				Importing    json.RawMessage
				AfterUnknown map[string]json.RawMessage `json:"after_unknown"`
			}
		} `json:"resource_changes"`
	}
	if err := json.Unmarshal(data, &plan); err != nil {
		return err
	}
	if !strings.HasPrefix(plan.FormatVersion, "1.") || plan.TofuVersion != Version || plan.Errored ||
		(plan.Complete != nil && !*plan.Complete) || len(plan.Drift) != 0 || len(plan.Deferred) != 0 ||
		len(plan.Resources) != len(expected) {
		return errors.New("incomplete, changed or drifted native plan")
	}
	seen := make(map[string]bool, len(expected))
	for _, resource := range plan.Resources {
		change := resource.Change
		expectation, ok := expected[resource.Address]
		if !ok || seen[resource.Address] || resource.Mode != "managed" || resource.Previous != "" ||
			resource.ProviderName != "registry.opentofu.org/hashicorp/aws" ||
			!slices.Equal(change.Actions, []string{"no-op"}) || len(change.AfterUnknown) != 0 ||
			(len(change.Importing) != 0 && string(change.Importing) != "null") {
			return fmt.Errorf("resource is not an unchanged expected binding: %s", resource.Address)
		}
		for _, a := range []adoptionAttributes{change.Before, change.After} {
			if field := changedAttribute(expectation.attributes, a); field != "" {
				return fmt.Errorf("%s changed at %s", field, resource.Address)
			}
		}
		seen[resource.Address] = true
	}
	return nil
}

func changedAttribute(expected, observed adoptionAttributes) string {
	fields := maps.Clone(expected)
	maps.Copy(fields, observed)
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		left, right := expected[key], observed[key]
		if bytes.Equal(left, right) {
			continue
		}
		if key == "policy" {
			if checkPolicy(expected.text(key), observed.text(key)) == nil {
				continue
			}
			return key
		}
		if key == "tags" || key == "tags_all" {
			var a, b map[string]string
			if unmarshalAttribute(left, &a) == nil && unmarshalAttribute(right, &b) == nil && maps.Equal(a, b) {
				continue
			}
			return key
		}
		var a, b any
		if unmarshalAttribute(left, &a) != nil || unmarshalAttribute(right, &b) != nil || !reflect.DeepEqual(a, b) {
			return key
		}
	}
	return ""
}

func unmarshalAttribute(raw json.RawMessage, out any) error {
	if len(raw) == 0 {
		raw = json.RawMessage("null")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	return decoder.Decode(out)
}

// CheckAdoptionPayloads confirms that the staged state writes match the two
// reviewed plans and preserve both the source lineage and distinct new state.
func CheckAdoptionPayloads(review AdoptionReview, source, remaining, adopted, adoptedPlan, remainingPlan []byte) error {
	var before, old, next sourceAdoptionState
	for _, candidate := range []struct {
		raw   []byte
		state *sourceAdoptionState
	}{{source, &before}, {remaining, &old}, {adopted, &next}} {
		if err := json.Unmarshal(candidate.raw, candidate.state); err != nil {
			return err
		}
		if candidate.state.Version != 4 || candidate.state.Lineage == "" {
			return errors.New("unrecognized adoption state format")
		}
	}
	if old.Lineage != before.Lineage || old.Serial <= before.Serial || next.Lineage == old.Lineage || next.Serial < 0 {
		return errors.New("adoption requires a newer original lineage and a separate target lineage")
	}
	original, err := stateExpectations(before)
	if err != nil {
		return err
	}
	for _, candidate := range []struct {
		state sourceAdoptionState
		plan  []byte
		moves map[string]string
	}{{old, remainingPlan, nil}, {next, adoptedPlan, review.Moves}} {
		current, err := stateExpectations(candidate.state)
		if err != nil {
			return err
		}
		if candidate.moves == nil && len(current) != len(review.Remaining) ||
			candidate.moves != nil && len(current) != len(candidate.moves) {
			return errors.New("state payload does not contain exactly the reviewed resources")
		}
		if candidate.moves != nil {
			for from, to := range candidate.moves {
				if current[to].attributes.text("id") == "" || current[to].attributes.text("id") != original[from].attributes.text("id") {
					return fmt.Errorf("adopted state identity differs at %s", to)
				}
			}
		} else {
			for _, addr := range review.Remaining {
				if current[addr].attributes.text("id") == "" || current[addr].attributes.text("id") != original[addr].attributes.text("id") {
					return fmt.Errorf("remaining state identity differs at %s", addr)
				}
			}
		}
		if err := unchangedAdoptionPlan(candidate.plan, current); err != nil {
			return err
		}
	}
	if len(original) != len(review.Moves)+len(review.Remaining) {
		return errors.New("source inventory differs from the reviewed partition")
	}
	return nil
}

func stateExpectations(state sourceAdoptionState) (map[string]moveExpectation, error) {
	expected := make(map[string]moveExpectation)
	for _, resource := range state.Resources {
		if resource.Module != "" || resource.Mode != "managed" ||
			!strings.HasPrefix(resource.Provider, `provider["registry.opentofu.org/hashicorp/aws"]`) {
			return nil, errors.New("unexpected resource provider in adoption state")
		}
		for _, instance := range resource.Instances {
			addr := resource.Type + "." + resource.Name
			if len(instance.IndexKey) != 0 {
				addr += "[" + string(instance.IndexKey) + "]"
			}
			if expected[addr].from != "" || instance.Deposed != "" || instance.Attributes.text("id") == "" {
				return nil, fmt.Errorf("invalid state instance at %s", addr)
			}
			expected[addr] = moveExpectation{from: addr, attributes: instance.Attributes}
		}
	}
	return expected, nil
}
