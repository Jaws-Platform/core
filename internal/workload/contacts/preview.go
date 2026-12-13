// Package contacts compares owner intent with AWS and controls member updates.
package contacts

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/workload/awsorganization"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
)

type Binding struct {
	Operation         *Authority                               `json:"contact_operation,omitempty"`
	Pending           string                                   `json:"pending_plan_sha256,omitempty"`
	LastApplied       string                                   `json:"last_applied_sha256,omitempty"`
	OrganizationAlias string                                   `json:"organization_alias,omitempty"`
	OrganizationID    string                                   `json:"organization_id"`
	ManagementID      string                                   `json:"management_account_id"`
	Region            string                                   `json:"region"`
	ReaderRoleARN     string                                   `json:"reader_role_arn"`
	Accounts          map[string]string                        `json:"accounts"`
	Ownership         map[string]map[config.ContactRole]string `json:"contact_ownership,omitempty"`
}

var accountID = regexp.MustCompile(`^[0-9]{12}$`)
var organizationID = regexp.MustCompile(`^o-[a-z0-9]{10,32}$`)

func (b Binding) Validate() error {
	role, err := arn.Parse(b.ReaderRoleARN)
	if err != nil || role.Partition == "" || role.Service != "iam" || role.Region != "" ||
		role.AccountID != b.ManagementID || !strings.HasPrefix(role.Resource, "role/") ||
		strings.HasSuffix(role.Resource, "/") || !accountID.MatchString(b.ManagementID) ||
		!organizationID.MatchString(b.OrganizationID) || b.Region == "" || len(b.Accounts) == 0 {
		return fmt.Errorf("bind the organization, management account, owner read-only role, AWS region and registered account IDs")
	}
	seen := map[string]bool{}
	for alias, id := range b.Accounts {
		if alias == "" || !accountID.MatchString(id) || seen[id] {
			return fmt.Errorf("invalid or duplicate account in protected binding")
		}
		seen[id] = true
	}
	roles := config.ContactRoles()
	for id, ownership := range b.Ownership {
		if !seen[id] {
			return fmt.Errorf("contact ownership refers to an unbound account")
		}
		for role, owner := range ownership {
			if !slices.Contains(roles[:], role) || (owner != "jaws" && owner != "v1" && owner != "external") {
				return fmt.Errorf("invalid contact ownership entry")
			}
		}
	}
	return nil
}

func (b Binding) ValidatePolicy(policy config.WorkforcePolicy) error {
	if len(policy.Accounts) != len(b.Accounts) {
		return fmt.Errorf("platform account registry does not match the protected binding")
	}
	for alias, account := range policy.Accounts {
		if b.Accounts[alias] != account.ID {
			return fmt.Errorf("platform account registry does not match the protected binding")
		}
	}
	for alias := range policy.Organizations {
		if alias != b.OrganizationAlias {
			return fmt.Errorf("platform organization does not match the protected binding")
		}
	}
	return nil
}

// VerifyTargets confirms every account's active membership and declared placement.
func VerifyTargets(policy config.WorkforcePolicy, b Binding, actual awsorganization.Snapshot) (map[string]string, error) {
	if actual.OrganizationID != b.OrganizationID || actual.ManagementID != b.ManagementID || actual.RootID == "" ||
		actual.Accounts[b.ManagementID].State != "ACTIVE" {
		return nil, fmt.Errorf("AWS did not verify the bound organization and active management account")
	}
	if err := policy.CheckManagement(actual.ManagementID); err != nil {
		return nil, err
	}
	paths := map[string]string{}
	for _, alias := range slices.Sorted(maps.Keys(b.Accounts)) {
		id := b.Accounts[alias]
		account := actual.Accounts[id]
		if account.State != "ACTIVE" || awsorganization.VerifyAncestors(actual.RootID, actual.OUs, account.Ancestors) != nil {
			return nil, fmt.Errorf("account %q lacks verified active membership or ancestry", alias)
		}
		if id == b.ManagementID && len(account.Ancestors) != 1 {
			return nil, fmt.Errorf("management account must be immediately below the verified root")
		}
	}
	var walk func(config.WorkforceScope, string, string) error
	walk = func(scope config.WorkforceScope, path, node string) error {
		paths[node] = path
		for _, alias := range scope.Accounts {
			ancestors := actual.Accounts[b.Accounts[alias]].Ancestors
			if len(ancestors) == 0 || ancestors[len(ancestors)-1] != node {
				return fmt.Errorf("account %q disagrees with declared placement %s", alias, path)
			}
		}
		for _, name := range slices.Sorted(maps.Keys(scope.OUs)) {
			var child string
			for id, ou := range actual.OUs {
				if ou.ParentID == node && ou.Name == name {
					if child != "" {
						return fmt.Errorf("AWS returned an ambiguous OU under %s", path)
					}
					child = id
				}
			}
			if child == "" || child == actual.RootID || paths[child] != "" {
				return fmt.Errorf("cannot verify OU %q beneath %s", name, path)
			}
			if err := walk(scope.OUs[name], path+".ou."+name, child); err != nil {
				return err
			}
		}
		return nil
	}
	if scope, declared := policy.Organizations[b.OrganizationAlias]; declared {
		if err := walk(scope, "organization."+b.OrganizationAlias, actual.RootID); err != nil {
			return nil, err
		}
	}
	return paths, nil
}

// Observed records each of the four reads, with nil representing confirmed
// absence of an alternate contact and a missing map entry an incomplete read.
type Observed map[string]map[config.ContactRole]config.ContactFields

type Preview struct {
	PolicyRevision string           `json:"policy_revision"`
	OrganizationID string           `json:"organization_id"`
	Observation    string           `json:"observation_sha256"`
	Accounts       []AccountPreview `json:"accounts"`
}

type AccountPreview struct {
	Alias      string                     `json:"alias"`
	ID         string                     `json:"account_id"`
	Management bool                       `json:"management_account"`
	Ancestors  []Ancestor                 `json:"verified_ancestry"`
	Inherit    *config.ContactDeclaration `json:"explicit_inheritance,omitempty"`
	Contacts   []ContactPreview           `json:"contacts"`
}

type Ancestor struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

type ContactPreview struct {
	Role         config.ContactRole        `json:"role"`
	Declarations []config.ContactSelection `json:"applicable_declarations"`
	Selected     *config.ContactSelection  `json:"selected_declaration"`
	Effective    config.ContactFields      `json:"effective"`
	Current      config.ContactFields      `json:"current"`
	Owner        string                    `json:"prior_owner,omitempty"`
	Ownership    string                    `json:"ownership_outcome"`
	Write        string                    `json:"write_outcome"`
	Changes      []FieldChange             `json:"proposed_field_changes"`
}

type FieldChange struct {
	Field string  `json:"field"`
	Old   *string `json:"old"`
	New   *string `json:"new"`
}

func Build(p *config.Platform, b Binding, actual awsorganization.Snapshot, current Observed, expected string) (Preview, error) {
	if err := b.Validate(); err != nil {
		return Preview{}, err
	}
	if err := b.ValidatePolicy(p.WorkforcePolicy); err != nil {
		return Preview{}, err
	}
	paths, err := VerifyTargets(p.WorkforcePolicy, b, actual)
	if err != nil {
		return Preview{}, err
	}
	result := Preview{PolicyRevision: p.PolicyRevision, OrganizationID: b.OrganizationID}
	observedPaths := map[string][]Ancestor{}
	for _, alias := range slices.Sorted(maps.Keys(b.Accounts)) {
		id := b.Accounts[alias]
		account := AccountPreview{Alias: alias, ID: id, Management: id == b.ManagementID}
		accountPath := "account." + alias
		inherit, explicit := p.Contacts.Inherit[accountPath]
		if explicit {
			account.Inherit = &inherit
		}
		scopePaths := []string{accountPath}
		ancestors := actual.Accounts[id].Ancestors
		for _, node := range ancestors {
			account.Ancestors = append(account.Ancestors, Ancestor{ID: node, Name: actual.OUs[node].Name})
		}
		observedPaths[id] = account.Ancestors
		if !account.Management || explicit {
			for _, node := range slices.Backward(ancestors) {
				if path := paths[node]; path != "" {
					scopePaths = append(scopePaths, path)
				}
			}
		}
		for _, role := range config.ContactRoles() {
			fields, ok := current[id][role]
			if !ok || !complete(role, fields) {
				return Preview{}, fmt.Errorf("incomplete %s contact observation for %q", role, alias)
			}
			contact := compare(role, p.Contacts, scopePaths, fields, b.Ownership[id][role])
			account.Contacts = append(account.Contacts, contact)
		}
		result.Accounts = append(result.Accounts, account)
	}
	raw, err := json.Marshal([]any{b.OrganizationID, b.ManagementID, observedPaths, current})
	if err != nil {
		return Preview{}, err
	}
	result.Observation = fmt.Sprintf("%x", sha256.Sum256(raw))
	if expected != "" && expected != result.Observation {
		return Preview{}, fmt.Errorf("AWS contact or placement observation changed since the reviewed preview")
	}
	return result, nil
}

func complete(role config.ContactRole, fields config.ContactFields) bool {
	required := []string{"name", "title", "email", "phone"}
	if role == config.Primary {
		required = []string{"full_name", "phone", "address.line1", "address.city", "address.country_code", "address.postal_code"}
		switch fields["address.country_code"] {
		case "US", "CA", "GB", "DE", "JP", "IN", "BR":
			required = append(required, "address.state_or_region")
		}
	} else if fields == nil {
		return true
	}
	for _, key := range required {
		if strings.TrimSpace(fields[key]) == "" {
			return false
		}
	}
	return true
}

func compare(role config.ContactRole, p config.ContactPolicy, scopes []string, current config.ContactFields, owner string) ContactPreview {
	preview := ContactPreview{
		Role: role, Current: current, Effective: current, Owner: owner,
		Ownership: "unchanged", Write: "none", Declarations: []config.ContactSelection{}, Changes: []FieldChange{},
	}
	for _, path := range scopes {
		if selection, ok := p.Scopes[path][role]; ok {
			preview.Declarations = append(preview.Declarations, selection)
		}
	}
	if len(preview.Declarations) > 0 {
		preview.Selected = &preview.Declarations[0]
	}
	if preview.Selected == nil || preview.Selected.OptOut {
		if owner == "jaws" {
			preview.Ownership = "release"
		}
		return preview
	}
	desired := preview.Selected.Fields
	preview.Effective = desired
	preview.Changes = diff(current, desired)
	if len(preview.Changes) > 0 {
		preview.Write = "proposed"
	}
	switch owner {
	case "v1", "external":
		preview.Ownership = "handoff_required"
	case "":
		if len(preview.Changes) == 0 {
			preview.Ownership = "adopt"
		}
	}
	return preview
}

func diff(current, desired config.ContactFields) []FieldChange {
	fields := maps.Clone(desired)
	maps.Copy(fields, current)
	changes := []FieldChange{}
	for _, field := range slices.Sorted(maps.Keys(fields)) {
		old, hasOld := current[field]
		next, hasNew := desired[field]
		if hasOld == hasNew && old == next {
			continue
		}
		change := FieldChange{Field: field}
		if hasOld {
			change.Old = &old
		}
		if hasNew {
			change.New = &next
		}
		changes = append(changes, change)
	}
	return changes
}
