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
	ID     string                 `json:"aws_account_id"`
	Access map[string]AccessGrant `json:"access"`
}

type WorkforceScope struct {
	Accounts []string
	Access   map[string]AccessGrant
	OUs      map[string]WorkforceScope `json:"ou"`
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
	var checkScope func(string, WorkforceScope) error
	checkScope = func(field string, scope WorkforceScope) error {
		for _, alias := range scope.Accounts {
			if _, ok := p.Accounts[alias]; !ok {
				return p.problem(field+".accounts", "unknown account %q", alias)
			}
			if previous, ok := placements[alias]; ok {
				return p.problem(field+".accounts", "%q is already placed at %s", alias, previous)
			}
			placements[alias] = field
		}
		for _, name := range slices.Sorted(maps.Keys(scope.OUs)) {
			if err := checkScope(field+".ou."+name, scope.OUs[name]); err != nil {
				return err
			}
		}
		return nil
	}
	for alias, scope := range p.Organizations {
		if err := checkScope("organization."+alias, scope); err != nil {
			return err
		}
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
