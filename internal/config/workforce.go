package config

import (
	"maps"
	"slices"
)

// WorkforcePolicy is owner intent from the validated platform and its registries.
type WorkforcePolicy struct {
	Accounts      map[string]WorkforceAccount `json:"account"`
	Organizations map[string]WorkforceScope   `json:"organization"`
	ManagedGroups map[string]ManagedGroup     `json:"managed_group"`
}

type WorkforceAccount struct {
	Kind        string                 `json:"-"`
	ID          string                 `json:"aws_account_id"`
	Environment string                 `json:"environment"`
	Access      map[string]AccessGrant `json:"access"`
}

type WorkforceScope struct {
	Accounts     []string
	Applications []string
	Access       map[string]AccessGrant
	OUs          map[string]WorkforceScope `json:"ou"`
}

type AccessGrant struct {
	Groups []string
	Users  []string
}

type ManagedGroup struct {
	DisplayName string `json:"display_name"`
	Members     []string
}

func (p *Platform) checkWorkforce() error {
	placements := map[string]string{}
	var checkScope func(string, *WorkforceScope) error
	checkScope = func(field string, scope *WorkforceScope) error {
		for _, name := range scope.Applications {
			app, ok := p.Applications[name]
			if !ok {
				return p.problem(field+".applications", "unknown application %q", name)
			}
			for _, alias := range app.Environments {
				scope.Accounts = append(scope.Accounts, alias)
			}
		}
		slices.Sort(scope.Accounts)
		scope.Accounts = slices.Compact(scope.Accounts)
		for _, alias := range scope.Accounts {
			account, ok := p.Accounts[alias]
			if !ok {
				return p.problem(field+".accounts", "unknown account %q", alias)
			}
			if previous, ok := placements[account.ID]; ok {
				return p.problem(field, "account %q is already placed at %s", alias, previous)
			}
			placements[account.ID] = field
		}
		for _, name := range slices.Sorted(maps.Keys(scope.OUs)) {
			child := scope.OUs[name]
			if err := checkScope(field+".ou."+name, &child); err != nil {
				return err
			}
			scope.OUs[name] = child
		}
		return nil
	}
	for alias, scope := range p.Organizations {
		if err := checkScope("organization."+alias, &scope); err != nil {
			return err
		}
		p.Organizations[alias] = scope
	}
	names := map[string]string{}
	for _, alias := range slices.Sorted(maps.Keys(p.ManagedGroups)) {
		name := p.ManagedGroups[alias].DisplayName
		if previous, ok := names[name]; ok {
			return p.problem("managed_group."+alias+".display_name", "%q is already declared by %q", name, previous)
		}
		names[name] = alias
	}
	return nil
}
