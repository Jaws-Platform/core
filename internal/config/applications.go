package config

import (
	"maps"
	"slices"
)

// ProjectRegion is empty for standalone projects with operator-selected placement.
func (p *Platform) ProjectRegion(project string) string {
	return p.Applications[p.Projects[project].Application].Region
}

// CheckProjectTarget checks an owner-bound workload destination that carries
// a physical account and region instead of a named deployment stage.
func (p *Platform) CheckProjectTarget(project, account, region string) error {
	entry, ok := p.Projects[project]
	if !ok {
		return p.problem("project", "unknown project %q", project)
	}
	if err := p.CheckDestination(account, ""); err != nil {
		return err
	}
	if entry.Application == "" || p.Applications[entry.Application].Placement == "operator" {
		return nil
	}
	if expected := p.ProjectRegion(project); expected != region {
		return p.problem("application."+entry.Application+".region", "protected target region %q differs from application region %q", region, expected)
	}
	for _, alias := range entry.Environments {
		if p.Accounts[alias].ID == account {
			return nil
		}
	}
	field := "project." + project + ".targets"
	if p.typed {
		field = p.projectPath(project) + ".environments"
	}
	return p.problem(field, "protected target account %q is outside the selected application targets", account)
}

// Resolve the explicit target subset once, before evaluating grants or service
// routes. Adding an application environment never expands a project's authority.
func (p *Platform) resolveApplications() error {
	for _, name := range slices.Sorted(maps.Keys(p.Applications)) {
		app := p.Applications[name]
		for _, stage := range slices.Sorted(maps.Keys(app.Environments)) {
			alias := app.Environments[stage]
			if _, ok := p.Accounts[alias]; !ok {
				return p.problem("application."+name+".environments."+stage, "unknown account %q", alias)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Projects)) {
		entry := p.Projects[name]
		if entry.Application == "" {
			continue
		}
		app, ok := p.Applications[entry.Application]
		if !ok {
			return p.problem("project."+name+".application", "unknown application %q", entry.Application)
		}
		entry.Environments = make(map[string]string, len(entry.Targets))
		for _, target := range entry.Targets {
			alias, ok := app.Environments[target]
			if !ok {
				return p.problem("project."+name+".targets", "application %q has no environment %q", entry.Application, target)
			}
			entry.Environments[target] = alias
		}
		p.Projects[name] = entry
	}
	return nil
}
