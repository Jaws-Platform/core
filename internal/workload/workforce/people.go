package workforce

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
)

type PersonReview struct {
	UserID   string         `json:"user_id"`
	Username string         `json:"username"`
	Gains    []PersonAccess `json:"gains"`
	Losses   []PersonAccess `json:"losses"`
	Retained []PersonAccess `json:"retained"`
}

type PersonAccess struct {
	AccountID       string             `json:"account_id"`
	AccountAlias    string             `json:"account_alias,omitempty"`
	PermissionARN   string             `json:"permission_set_arn"`
	PermissionLabel string             `json:"permission_label,omitempty"`
	OutsideScope    bool               `json:"outside_preview_scope,omitempty"`
	Before          []AssignmentReview `json:"before,omitempty"`
	After           []AssignmentReview `json:"after,omitempty"`
}

type accessKey struct {
	account, permission string
}

func (e *expansion) explain(report *Report, before, after map[AssignmentKey]AssignmentReview, rosters map[string]map[string]string) ([]PersonReview, error) {
	affected := map[string]bool{}
	for _, change := range report.MembershipChanges {
		affected[change.UserID] = true
	}
	for _, change := range report.AssignmentChanges {
		if change.Type == UserPrincipal {
			affected[change.ID] = true
			continue
		}
		group := e.actual.Groups[change.ID]
		if group.Members == nil {
			return nil, fmt.Errorf("cannot verify roster for group assignment %q", change.ID)
		}
		for id := range group.Members {
			affected[id] = true
		}
		for id := range rosters[change.ID] {
			affected[id] = true
		}
	}
	baseline, err := e.peopleAccess(affected, before, nil)
	if err != nil {
		return nil, err
	}
	proposed, err := e.peopleAccess(affected, after, rosters)
	if err != nil {
		return nil, err
	}
	people := []PersonReview{}
	for _, id := range slices.Sorted(maps.Keys(affected)) {
		user, known := e.actual.Users[id]
		if !known {
			return nil, fmt.Errorf("cannot verify affected identity %q", id)
		}
		p := PersonReview{UserID: id, Username: user.Username, Gains: []PersonAccess{}, Losses: []PersonAccess{}, Retained: []PersonAccess{}}
		for key, entries := range baseline[id] {
			next := proposed[id][key]
			access := e.personAccess(entries, next)
			if len(next) == 0 {
				p.Losses = append(p.Losses, access)
			} else {
				p.Retained = append(p.Retained, access)
			}
		}
		for key, entries := range proposed[id] {
			if len(baseline[id][key]) == 0 {
				p.Gains = append(p.Gains, e.personAccess(nil, entries))
			}
		}
		for _, entries := range [][]PersonAccess{p.Gains, p.Losses, p.Retained} {
			slices.SortFunc(entries, func(a, b PersonAccess) int {
				return cmp.Or(cmp.Compare(a.AccountID, b.AccountID), cmp.Compare(a.PermissionARN, b.PermissionARN))
			})
		}
		people = append(people, p)
	}
	return people, nil
}

func (e *expansion) peopleAccess(affected map[string]bool, assignments map[AssignmentKey]AssignmentReview, rosters map[string]map[string]string) (map[string]map[accessKey][]AssignmentReview, error) {
	result := map[string]map[accessKey][]AssignmentReview{}
	if len(affected) == 0 {
		return result, nil
	}
	for _, a := range assignments {
		record := func(id string) {
			if !affected[id] {
				return
			}
			if result[id] == nil {
				result[id] = map[accessKey][]AssignmentReview{}
			}
			key := accessKey{a.AccountID, a.PermissionARN}
			result[id][key] = append(result[id][key], a)
		}
		if a.Type == UserPrincipal {
			record(a.ID)
			continue
		}
		members := e.actual.Groups[a.ID].Members
		if members == nil {
			return nil, fmt.Errorf("cannot explain effective access without the observed roster of group %q", a.ID)
		}
		if desired, ok := rosters[a.ID]; ok {
			members = desired
		}
		for id := range members {
			record(id)
		}
	}
	return result, nil
}

func (e *expansion) personAccess(before, after []AssignmentReview) PersonAccess {
	var assignment AssignmentReview
	for _, entries := range [][]AssignmentReview{before, after} {
		if len(entries) > 0 {
			assignment = entries[0]
		}
		slices.SortFunc(entries, func(a, b AssignmentReview) int { return compareKey(a.AssignmentKey, b.AssignmentKey) })
	}
	return PersonAccess{AccountID: assignment.AccountID, AccountAlias: assignment.AccountAlias,
		PermissionARN: assignment.PermissionARN, PermissionLabel: assignment.PermissionLabel,
		OutsideScope: !e.active[assignment.AccountID], Before: before, After: after}
}
