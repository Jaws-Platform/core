package contacts

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/workload/awsorganization"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
)

// Authority comes exclusively from the protected inventory. Evidence identifies
// the owner's external single-writer and independent recovery checks.
type Authority struct {
	AccountID          string             `json:"member_account_id"`
	Role               config.ContactRole `json:"role"`
	WriterRoleARN      string             `json:"writer_role_arn"`
	PreviousOwner      string             `json:"previous_owner"`
	ExclusiveWriter    string             `json:"exclusive_writer_sha256"`
	Recovery           string             `json:"recovery_sha256"`
	ClearQualification string             `json:"clear_qualification_sha256,omitempty"`
}

func digest(s string) bool {
	return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == ""
}

func (b Binding) ValidateAuthority() error {
	if err := b.Validate(); err != nil {
		return err
	}
	a := b.Operation
	roles := config.ContactRoles()
	if a == nil || !slices.Contains(roles[:], a.Role) || a.AccountID == b.ManagementID || !slices.Contains(slices.Collect(maps.Values(b.Accounts)), a.AccountID) {
		return errors.New("bind one registered member and contact role")
	}
	reader, _ := arn.Parse(b.ReaderRoleARN)
	writer, err := arn.Parse(a.WriterRoleARN)
	if err != nil || writer.Partition != reader.Partition || writer.AccountID != b.ManagementID || writer.Service != "iam" || writer.Region != "" ||
		!strings.HasPrefix(writer.Resource, "role/") || strings.HasSuffix(writer.Resource, "/") ||
		strings.EqualFold(path.Base(writer.Resource), path.Base(reader.Resource)) {
		return errors.New("bind a distinct management-account writer role")
	}
	prior := b.Ownership[a.AccountID][a.Role]
	if prior == "" {
		prior = "none"
	}
	if (prior != "none" && prior != "jaws") || prior != a.PreviousOwner || !digest(a.ExclusiveWriter) || !digest(a.Recovery) {
		return errors.New("require confirmed single-writer handoff, prior ownership and independent recovery evidence")
	}
	if a.ClearQualification != "" && (a.Role != config.Primary || !digest(a.ClearQualification)) {
		return errors.New("clear qualification applies only to primary contacts")
	}
	if (b.LastApplied != "" && !digest(b.LastApplied)) || (b.Pending != "" && !digest(b.Pending)) {
		return errors.New("invalid contact progress record")
	}
	return nil
}

type Plan struct {
	Format  string    `json:"format"`
	Created time.Time `json:"created_at"`
	Binding Binding   `json:"owner_binding_before"`
	Action  string    `json:"action"`
	Preview Preview   `json:"review"`
}

func (p Plan) target() (ContactPreview, error) {
	a := p.Binding.Operation
	if a == nil {
		return ContactPreview{}, errors.New("missing member authority")
	}
	for _, account := range p.Preview.Accounts {
		if account.ID == a.AccountID && !account.Management {
			for _, c := range account.Contacts {
				if c.Role == a.Role {
					return c, nil
				}
			}
		}
	}
	return ContactPreview{}, errors.New("missing member contact in review")
}

// Prepare includes the entire preview so changes to another role or placement
// invalidate approval, even when a single field is the only intended write.
func Prepare(policy *config.Platform, b Binding, actual awsorganization.Snapshot, observed Observed, now time.Time) (Plan, error) {
	if err := b.ValidateAuthority(); err != nil {
		return Plan{}, err
	}
	if b.Pending != "" || !actual.AllFeatures {
		return Plan{}, errors.New("resolve pending plan and verify Organizations all features before planning")
	}
	preview, err := Build(policy, b, actual, observed, "")
	if err != nil {
		return Plan{}, err
	}
	p := Plan{Format: "member-contact/v1", Created: now.UTC(), Binding: b, Preview: preview}
	c, err := p.target()
	if err != nil {
		return Plan{}, err
	}
	switch {
	case c.Ownership == "release":
		p.Action = "release"
	case c.Ownership == "adopt":
		p.Action = "adopt"
	case c.Write == "proposed":
		if c.Effective == nil || !complete(c.Role, c.Effective) {
			return Plan{}, errors.New("require complete contact replacement")
		}
		if c.Role == config.Primary {
			if c.Current["phone"] != c.Effective["phone"] {
				return Plan{}, errors.New("primary phone changes require a separate owner verification operation")
			}
			for _, change := range c.Changes {
				if change.New == nil && !digest(b.Operation.ClearQualification) {
					return Plan{}, errors.New("primary clears require separate omission and readback qualification")
				}
			}
		}
		p.Action = "put_and_own"
	default:
		return Plan{}, errors.New("no member contact or ownership change to apply")
	}
	return p, nil
}

func (p Plan) Bytes() ([]byte, error) {
	raw, err := json.MarshalIndent(p, "", "  ")
	return append(raw, '\n'), err
}

func (p Plan) Fresh(now time.Time) bool {
	return !now.Before(p.Created) && now.Before(p.Created.Add(time.Hour))
}

// Completed returns a new inventory, preserving every unrelated owner.
func (p Plan) Completed(hash string) Binding {
	b := p.Binding
	a := b.Operation
	b.Ownership = maps.Clone(b.Ownership)
	if b.Ownership == nil {
		b.Ownership = map[string]map[config.ContactRole]string{}
	}
	owners := maps.Clone(b.Ownership[a.AccountID])
	if owners == nil {
		owners = map[config.ContactRole]string{}
	}
	if p.Action == "release" {
		delete(owners, a.Role)
	} else {
		owners[a.Role] = "jaws"
	}
	b.Ownership[a.AccountID] = owners
	b.LastApplied = hash
	b.Operation = nil
	return b
}

// CheckInventory admits only the original state, this exact interrupted Put
// or this exact completed transaction. Replaying a receipt cannot re-arm a Put.
func (p Plan) CheckInventory(live Binding, hash string) error {
	if err := p.Binding.ValidateAuthority(); err != nil {
		return err
	}
	if p.Binding.Pending != "" || !digest(hash) {
		return errors.New("invalid initial plan state")
	}
	expected := p.Binding
	switch {
	case live.LastApplied == hash:
		expected = p.Completed(hash)
	case live.Pending == hash && p.Action == "put_and_own":
		expected.Pending = hash
	}
	before, _ := json.Marshal(expected)
	after, _ := json.Marshal(live)
	if !bytes.Equal(before, after) {
		return errors.New("contact authority, ownership or progress changed")
	}
	return nil
}

// Recheck reconstructs the exact approved bytes from trusted policy and live
// reads. Only a journalled attempt may already have reached its desired value.
// A nil result means the observed state can be committed without a Put.
func (p Plan) Recheck(raw []byte, policy *config.Platform, actual awsorganization.Snapshot, live Observed, attempted, requireResult bool) (config.ContactFields, error) {
	c, err := p.target()
	if err != nil {
		return nil, err
	}
	id := p.Binding.Operation.AccountID
	fields, found := live[id][c.Role]
	if !found {
		return nil, errors.New("missing live contact")
	}
	matched := (fields == nil) == (c.Effective == nil) && maps.Equal(fields, c.Effective)
	if requireResult && !matched {
		return nil, errors.New("contact readback did not match the approved result")
	}
	if attempted && matched {
		live = maps.Clone(live)
		live[id] = maps.Clone(live[id])
		live[id][c.Role] = c.Current
	}
	rebuilt, err := Prepare(policy, p.Binding, actual, live, p.Created)
	if err != nil {
		return nil, err
	}
	canonical, err := rebuilt.Bytes()
	if err != nil || !bytes.Equal(raw, canonical) {
		return nil, errors.New("member plan differs from current policy, placement or contacts")
	}
	if matched {
		return nil, nil
	}
	return maps.Clone(c.Effective), nil
}
