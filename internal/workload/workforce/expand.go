package workforce

import (
	"fmt"
	"maps"
	"slices"

	"github.com/Jaws-Platform/core/internal/config"
)

type expansion struct {
	binding Binding
	actual  Snapshot
	desired map[AssignmentKey][]Source
	aliases map[string]string
	active  map[string]bool
	groups  map[string]string
	users   map[string]string
}

func expand(policy config.WorkforcePolicy, binding Binding, actual Snapshot) (*expansion, error) {
	if actual.OrganizationID != binding.OrganizationID || actual.ManagementID != binding.ManagementID ||
		actual.InstanceARN != binding.InstanceARN || actual.StoreID != binding.StoreID || actual.RootID == "" {
		return nil, fmt.Errorf("AWS observation does not match the bound organization, root or Identity Center")
	}
	for _, label := range slices.Sorted(maps.Keys(binding.PermissionSets)) {
		if actual.PermissionSets[label] != binding.PermissionSets[label] {
			return nil, fmt.Errorf("permission set %q requires a verified ARN, policy, session duration and ownership binding", label)
		}
	}
	e := &expansion{
		binding: binding, actual: actual, desired: map[AssignmentKey][]Source{}, aliases: map[string]string{},
		active: map[string]bool{}, groups: map[string]string{}, users: map[string]string{},
	}
	for id, user := range actual.Users {
		indexName(e.users, user.Username, id)
	}
	for id, group := range actual.Groups {
		indexName(e.groups, group.DisplayName, id)
	}
	for _, alias := range slices.Sorted(maps.Keys(policy.Accounts)) {
		account := policy.Accounts[alias]
		observed, ok := actual.Accounts[account.ID]
		if !ok {
			return nil, fmt.Errorf("registered account %q is absent from the bound organization", alias)
		}
		e.aliases[account.ID] = alias
		if account.ID == binding.ManagementID {
			if len(account.Access) > 0 {
				return nil, fmt.Errorf("direct workforce grants to management account %q are excluded", alias)
			}
			continue
		}
		if observed.State == "ACTIVE" {
			if err := verifyAncestors(actual, observed.Ancestors); err != nil {
				return nil, fmt.Errorf("account %q: %w", alias, err)
			}
			e.active[account.ID] = true
		} else if len(account.Access) > 0 {
			return nil, fmt.Errorf("direct workforce grants require an active member account: %q is %s", alias, observed.State)
		}
		if err := e.add([]string{account.ID}, Source{Scope: "account", Alias: alias}, account.Access); err != nil {
			return nil, err
		}
	}

	for alias, org := range policy.Organizations {
		if alias != binding.OrganizationAlias {
			return nil, fmt.Errorf("organization %q does not match the protected organization alias", alias)
		}
		if err := e.scope(policy, org, actual.RootID, Source{Scope: "organization", Alias: alias}); err != nil {
			return nil, err
		}
	}
	return e, nil
}

func indexName(index map[string]string, name, id string) {
	if _, exists := index[name]; exists {
		index[name] = "" // An exact name must be unique.
	} else {
		index[name] = id
	}
}

func verifyAncestors(snapshot Snapshot, path []string) error {
	if len(path) == 0 || path[0] != snapshot.RootID {
		return fmt.Errorf("account placement does not reach the verified organization root")
	}
	seen := map[string]bool{snapshot.RootID: true}
	for i, id := range path[1:] {
		ou, found := snapshot.OUs[id]
		if seen[id] || !found || ou.Name == "" || ou.ParentID != path[i] {
			return fmt.Errorf("account placement has unverifiable OU parentage")
		}
		seen[id] = true
	}
	return nil
}

func (e *expansion) scope(policy config.WorkforcePolicy, scope config.WorkforceScope, node string, source Source) error {
	for _, alias := range scope.Accounts {
		path := e.actual.Accounts[policy.Accounts[alias].ID].Ancestors
		if len(path) == 0 || path[len(path)-1] != node || verifyAncestors(e.actual, path) != nil {
			return fmt.Errorf("account %q does not match declared placement at %q %q", alias, source.Alias, source.OU)
		}
	}
	var eligible []string
	for _, id := range slices.Sorted(maps.Keys(e.active)) {
		if slices.Contains(e.actual.Accounts[id].Ancestors, node) {
			eligible = append(eligible, id)
		}
	}
	if err := e.add(eligible, source, scope.Access); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(scope.OUs)) {
		var child string
		for id, ou := range e.actual.OUs {
			if ou.ParentID == node && ou.Name == name {
				if child != "" {
					return fmt.Errorf("ambiguous OU %q beneath %q", name, source.OU)
				}
				child = id
			}
		}
		if child == "" {
			return fmt.Errorf("cannot verify OU %q beneath %q", name, source.OU)
		}
		next := Source{Scope: "ou", Alias: source.Alias, OU: append(slices.Clone(source.OU), name)}
		if err := e.scope(policy, scope.OUs[name], child, next); err != nil {
			return err
		}
	}
	return nil
}

func (e *expansion) resolve(kind, name string) (PrincipalKey, error) {
	index, previous := e.users, e.binding.Users
	if kind == GroupPrincipal {
		index, previous = e.groups, e.binding.Groups
	}
	id := index[name]
	if id == "" {
		return PrincipalKey{}, fmt.Errorf("%s %q is missing or ambiguous in the bound identity store", kind, name)
	}
	if expected := previous[name]; expected != "" && expected != id {
		return PrincipalKey{}, fmt.Errorf("%s %q resolved to a different stable ID", kind, name)
	}
	return PrincipalKey{Type: kind, ID: id}, nil
}

func (e *expansion) add(accounts []string, source Source, access map[string]config.AccessGrant) error {
	for _, label := range slices.Sorted(maps.Keys(access)) {
		grant := access[label]
		expected, bound := e.binding.PermissionSets[label]
		if !bound {
			return fmt.Errorf("permission set %q requires a verified ARN, policy, session duration and ownership binding", label)
		}
		for _, entry := range []struct {
			kind  string
			names []string
		}{{GroupPrincipal, grant.Groups}, {UserPrincipal, grant.Users}} {
			for _, name := range entry.names {
				principal, err := e.resolve(entry.kind, name)
				if err != nil {
					return err
				}
				for _, id := range accounts {
					key := AssignmentKey{AccountID: id, PermissionARN: expected.ARN, PrincipalKey: principal}
					e.desired[key] = append(e.desired[key], source)
				}
			}
		}
	}
	return nil
}
