package workforce

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/Jaws-Platform/core/internal/config"
)

type Report struct {
	ReadOnly          bool                         `json:"read_only"`
	PolicyRevision    string                       `json:"policy_revision"`
	Observation       string                       `json:"observation_sha256"`
	OrganizationID    string                       `json:"organization_id"`
	ManagementID      string                       `json:"management_account_id"`
	InstanceARN       string                       `json:"instance_arn"`
	StoreID           string                       `json:"identity_store_id"`
	PermissionSets    map[string]PermissionBinding `json:"verified_permission_sets"`
	Accounts          []AccountReview              `json:"registered_accounts"`
	MembershipChanges []MembershipChange           `json:"membership_changes"`
	AssignmentChanges []AssignmentReview           `json:"account_assignment_changes"`
	Retained          []AssignmentReview           `json:"retained_account_assignments"`
	OutsideOwnership  []RecordedAssignment         `json:"out_of_scope_assignment_ownership"`
	ManagedGroups     []GroupReview                `json:"managed_groups"`
	Coverage          string                       `json:"coverage"`
	People            []PersonReview               `json:"affected_people"`
}

type AccountReview struct {
	Alias    string   `json:"alias"`
	ID       string   `json:"account_id"`
	State    string   `json:"state"`
	Eligible bool     `json:"eligible"`
	OU       []string `json:"ou_path"`
}

type MembershipChange struct {
	Action       string `json:"action"`
	Group        string `json:"group"`
	GroupID      string `json:"group_id"`
	Username     string `json:"username"`
	UserID       string `json:"user_id"`
	MembershipID string `json:"observed_membership_id,omitempty"`
}

type AssignmentReview struct {
	AssignmentKey
	Action          string   `json:"action"`
	AccountAlias    string   `json:"account_alias,omitempty"`
	PermissionLabel string   `json:"permission_label,omitempty"`
	Principal       string   `json:"principal"`
	Owner           string   `json:"owner"`
	Sources         []Source `json:"sources,omitempty"`
}

type GroupReview struct {
	Alias        string             `json:"alias"`
	Name         string             `json:"display_name"`
	ID           string             `json:"group_id"`
	Outside      []AssignmentReview `json:"outside_account_assignments"`
	Applications []string           `json:"outside_application_arns"`
	Uncertainty  []string           `json:"uncertainty"`
	RosterHold   bool               `json:"roster_hold"`
}

func Preview(policy config.WorkforcePolicy, revision string, binding Binding, actual Snapshot, expected string) (*Report, error) {
	if err := binding.Validate(); err != nil {
		return nil, err
	}
	e, err := expand(policy, binding, actual)
	if err != nil {
		return nil, err
	}
	actual.Assignments = slices.Clone(actual.Assignments)
	slices.SortFunc(actual.Assignments, compareKey)
	digest, err := json.Marshal(actual)
	if err != nil {
		return nil, err
	}
	observation := fmt.Sprintf("%x", sha256.Sum256(digest))
	if expected != "" && observation != expected {
		return nil, fmt.Errorf("AWS observation changed since review; run a fresh preview")
	}
	report := &Report{
		ReadOnly: true, PolicyRevision: revision, Observation: observation, OrganizationID: actual.OrganizationID,
		ManagementID: actual.ManagementID, InstanceARN: actual.InstanceARN, StoreID: actual.StoreID,
		PermissionSets: actual.PermissionSets, Accounts: []AccountReview{}, MembershipChanges: []MembershipChange{},
		AssignmentChanges: []AssignmentReview{}, Retained: []AssignmentReview{}, OutsideOwnership: []RecordedAssignment{},
		ManagedGroups: []GroupReview{}, People: []PersonReview{},
		Coverage: "Identity Center assignments on eligible registered accounts and visible outside uses of managed groups. Other access paths and existing sessions require separate review.",
	}
	for _, alias := range slices.Sorted(maps.Keys(policy.Accounts)) {
		id := policy.Accounts[alias].ID
		account := actual.Accounts[id]
		path := []string{}
		for _, node := range account.Ancestors {
			if ou, ok := actual.OUs[node]; ok {
				path = append(path, ou.Name)
			}
		}
		report.Accounts = append(report.Accounts, AccountReview{alias, id, account.State, e.active[id], path})
	}
	before, after, err := e.assignments(report)
	if err != nil {
		return nil, err
	}
	rosters, err := e.memberships(policy, report, before)
	if err != nil {
		return nil, err
	}
	report.People, err = e.explain(report, before, after, rosters)
	if err != nil {
		return nil, err
	}
	return report, nil
}

func compareKey(a, b AssignmentKey) int {
	return cmp.Or(cmp.Compare(a.AccountID, b.AccountID), cmp.Compare(a.PermissionARN, b.PermissionARN),
		cmp.Compare(a.Type, b.Type), cmp.Compare(a.ID, b.ID))
}

func (e *expansion) assignments(report *Report) (before, after map[AssignmentKey]AssignmentReview, err error) {
	ownership := map[AssignmentKey]RecordedAssignment{}
	for _, assignment := range e.binding.Assignments {
		ownership[assignment.AssignmentKey] = assignment
		if !e.active[assignment.AccountID] {
			report.OutsideOwnership = append(report.OutsideOwnership, assignment)
		}
	}
	slices.SortFunc(report.OutsideOwnership, func(a, b RecordedAssignment) int { return compareKey(a.AssignmentKey, b.AssignmentKey) })
	before = map[AssignmentKey]AssignmentReview{}
	after = map[AssignmentKey]AssignmentReview{}
	for _, key := range e.actual.Assignments {
		if !e.binding.containsPermission(key.PermissionARN) || !accountID.MatchString(key.AccountID) ||
			(key.Type != UserPrincipal && key.Type != GroupPrincipal) || key.ID == "" {
			return nil, nil, fmt.Errorf("invalid assignment observed in the bound instance")
		}
		record := ownership[key]
		if record.Owner == "" {
			record.Owner = ExternalOwner
		}
		before[key] = e.assignment(key, "observed", record.Owner, record.Sources)
		if e.active[key.AccountID] && e.desired[key] == nil && record.Owner == JawsOwner {
			if before[key].PermissionLabel == "" {
				return nil, nil, fmt.Errorf("verify the permission set before proposing removal of the owned assignment %+v", key)
			}
			report.AssignmentChanges = append(report.AssignmentChanges, e.assignment(key, "remove", record.Owner, record.Sources))
			continue
		}
		sources := e.desired[key]
		if !e.active[key.AccountID] {
			sources = record.Sources
		}
		after[key] = e.assignment(key, "retain", record.Owner, sources)
	}
	for key, sources := range e.desired {
		if _, exists := before[key]; exists {
			continue
		}
		if recorded := ownership[key].Owner; recorded != "" && recorded != JawsOwner {
			return nil, nil, fmt.Errorf("assignment %+v is absent but its recorded owner is %q", key, recorded)
		}
		proposed := e.assignment(key, "add", JawsOwner, sources)
		report.AssignmentChanges = append(report.AssignmentChanges, proposed)
		after[key] = proposed
	}
	for key, assignment := range after {
		if e.active[key.AccountID] && assignment.Action == "retain" {
			report.Retained = append(report.Retained, assignment)
		}
	}
	for _, entries := range [][]AssignmentReview{report.AssignmentChanges, report.Retained} {
		slices.SortFunc(entries, func(a, b AssignmentReview) int { return compareKey(a.AssignmentKey, b.AssignmentKey) })
	}
	return before, after, nil
}

func (e *expansion) assignment(key AssignmentKey, action, owner string, sources []Source) AssignmentReview {
	var label string
	for name, permission := range e.actual.PermissionSets {
		if permission.ARN == key.PermissionARN {
			label = name
		}
	}
	principal := e.actual.Users[key.ID].Username
	if key.Type == GroupPrincipal {
		principal = e.actual.Groups[key.ID].DisplayName
	}
	return AssignmentReview{key, action, e.aliases[key.AccountID], label, principal, owner, sources}
}

func (e *expansion) memberships(policy config.WorkforcePolicy, report *Report, before map[AssignmentKey]AssignmentReview) (map[string]map[string]string, error) {
	rosters := map[string]map[string]string{}
	owners := map[string]string{}
	for alias, id := range e.binding.ManagedGroups {
		owners[id] = alias
	}
	for _, alias := range slices.Sorted(maps.Keys(policy.ManagedGroups)) {
		managed := policy.ManagedGroups[alias]
		p, err := e.resolve(GroupPrincipal, managed.DisplayName)
		if err != nil {
			return nil, fmt.Errorf("managed group %q requires verified creation or explicit adoption: %w", alias, err)
		}
		g := e.actual.Groups[p.ID]
		if owners[p.ID] != alias || g.External {
			return nil, fmt.Errorf("managed group %q requires an explicit native ownership binding to its stable group ID", alias)
		}
		if g.Members == nil {
			return nil, fmt.Errorf("cannot verify the observed roster for managed group %q", alias)
		}
		desired := map[string]string{}
		for _, name := range managed.Members {
			p, err := e.resolve(UserPrincipal, name)
			if err != nil {
				return nil, err
			}
			desired[p.ID] = g.Members[p.ID]
		}
		changeCount := len(report.MembershipChanges)
		for _, id := range slices.Sorted(maps.Keys(desired)) {
			if _, present := g.Members[id]; !present {
				report.MembershipChanges = append(report.MembershipChanges, MembershipChange{"add", managed.DisplayName, p.ID, e.actual.Users[id].Username, id, ""})
			}
		}
		for _, id := range slices.Sorted(maps.Keys(g.Members)) {
			if _, keep := desired[id]; !keep {
				user, known := e.actual.Users[id]
				if !known {
					return nil, fmt.Errorf("cannot verify stable identity of group %q member %q", alias, id)
				}
				report.MembershipChanges = append(report.MembershipChanges, MembershipChange{"remove", managed.DisplayName, p.ID, user.Username, id, g.Members[id]})
			}
		}
		rosters[p.ID] = desired
		review := GroupReview{Alias: alias, Name: managed.DisplayName, ID: p.ID, Outside: []AssignmentReview{},
			Applications: append([]string{}, e.actual.Applications[p.ID]...), Uncertainty: append([]string{}, e.actual.Uncertainty[p.ID]...)}
		for key, item := range before {
			outside := !e.active[key.AccountID] || (e.desired[key] == nil && item.Owner != JawsOwner)
			if key.PrincipalKey == p && outside {
				review.Outside = append(review.Outside, item)
			}
		}
		slices.SortFunc(review.Outside, func(a, b AssignmentReview) int { return compareKey(a.AssignmentKey, b.AssignmentKey) })
		review.RosterHold = len(report.MembershipChanges) != changeCount &&
			(len(review.Outside) > 0 || len(review.Applications) > 0 || len(review.Uncertainty) > 0)
		report.ManagedGroups = append(report.ManagedGroups, review)
	}
	return rosters, nil
}
