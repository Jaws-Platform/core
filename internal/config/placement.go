package config

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"

	"github.com/hashicorp/hcl/v2"
)

func (p *Platform) decodePlatform(warn func(error)) error {
	d := p.declaration
	if d.typed {
		if err := d.validate("platform"); err != nil {
			return err
		}
		for _, raw := range d.data["environment"].(map[string]any) {
			fields := raw.(map[string]any)
			if fields["kind"] == nil {
				fields["kind"] = "workload"
			}
		}
		for _, raw := range d.data["application"].(map[string]any) {
			fields := raw.(map[string]any)
			if fields["placement"] == nil {
				fields["placement"] = "application"
			}
		}
		return p.readApplications()
	}
	// Legacy operation grants may be inspected before schema rejection only
	// to produce upgrade diagnostics. No operation may bypass validation.
	legacy := d.legacyOperations()
	if legacy {
		d.data["project"] = d.data["onboarding"]
	}
	decodeErr := d.decode(p)
	if legacy && warn != nil && decodeErr == nil {
		if findings := p.legacyStageFindings(); findings != nil {
			warn(findings)
		}
	}
	if err := d.validate("platform"); err != nil {
		return err
	}
	if decodeErr != nil || legacy {
		return decodeErr
	}
	if err := p.stageAccountConflicts(); err != nil {
		return err
	}
	if err := p.accountEnvironmentMismatches(); err != nil {
		return err
	}
	return p.resolveApplications()
}

func (p *Platform) projectPath(id string) string {
	if p.typed {
		return "application." + p.Projects[id].Application + ".projects." + id
	}
	return "project." + id
}

type Environment struct {
	Name        string
	Kind        string
	DisplayName string `json:"display_name"`
	Description string
	Source      hcl.Range
}

// The application-centric input has arrays where older effective bindings
// have maps. Decode it separately without rewriting the authored declaration.
type applicationInput struct {
	Region, Placement string
	Supported         []string `json:"supported_environments"`
	Environments      []string
	Projects          map[string]struct {
		projectBinding
		Selection []string `json:"environments"`
	}
}

func (p *Platform) readApplications() error {
	type common Platform
	input := struct {
		*common
		Applications map[string]applicationInput `json:"application"`
	}{common: (*common)(p)}
	raw, err := json.Marshal(p.data)
	if err != nil {
		return err
	}
	if err = json.Unmarshal(raw, &input); err != nil {
		return err
	}
	policy, err := json.Marshal(canonical(policyFields(p.data)))
	if err != nil {
		return err
	}
	p.revision = fmt.Sprintf("%x", sha256.Sum256(policy))
	if err := p.readTemplates(); err != nil {
		return err
	}
	p.AccountByID = map[string]string{}
	p.ApplicationsByAccount = map[string][]string{}
	p.ProjectIDsByApplication = map[string][]string{}
	p.Applications = map[string]application{}
	p.Projects = map[string]projectBinding{}
	for name, env := range p.Environments {
		env.Name = name
		env.Source = p.positions["environment."+name]
		p.Environments[name] = env
	}
	for _, alias := range slices.Sorted(maps.Keys(p.Accounts)) {
		a := p.Accounts[alias]
		field := "account." + alias
		e, ok := p.Environments[a.Environment]
		if !ok {
			return p.problem(field+".environment", "undeclared environment %q", a.Environment)
		}
		if prev, ok := p.AccountByID[a.ID]; ok {
			return p.problem(field+".aws_account_id", "account ID already registered under %q at %s", prev, p.positions["account."+prev])
		}
		p.AccountByID[a.ID] = alias
		a.Kind = e.Kind
		p.Accounts[alias] = a
	}
	if err := p.checkTooling(); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(input.Applications)) {
		src := input.Applications[name]
		base := "application." + name
		app := application{Placement: src.Placement, Region: src.Region, Supported: src.Supported, Environments: map[string]string{}}
		for i, target := range src.Supported {
			if err := p.workload(fmt.Sprintf("%s.supported_environments.%d", base, i), target); err != nil {
				return err
			}
		}
		for i, alias := range src.Environments {
			field := fmt.Sprintf("%s.environments.%d", base, i)
			a, ok := p.Accounts[alias]
			if !ok {
				return p.problem(field, "unknown account %q", alias)
			}
			env := a.Environment
			if a.Kind != "workload" {
				return p.problem(field, "account %q serves %q of forbidden kind %q", alias, env, a.Kind)
			}
			if !slices.Contains(src.Supported, env) {
				return p.problem(field, "account %q serves unsupported environment %q", alias, env)
			}
			if prev, exists := app.Environments[env]; exists {
				return p.problem(field, "account %q conflicts with %q for %q at %s", alias, prev, env, p.positions[fmt.Sprintf("%s.environments.%d", base, slices.Index(app.Order, env))])
			}
			app.Environments[env] = alias
			app.Order = append(app.Order, env)
			p.ApplicationsByAccount[alias] = append(p.ApplicationsByAccount[alias], name)
		}
		p.Applications[name] = app
	}
	for _, name := range slices.Sorted(maps.Keys(input.Applications)) {
		app := p.Applications[name]
		projects := input.Applications[name].Projects
		for _, id := range slices.Sorted(maps.Keys(projects)) {
			field := "application." + name + ".projects." + id
			if prev, ok := p.Projects[id]; ok {
				return p.problem(field, "duplicate project %q in %q at %s", id, prev.Application, p.positions["application."+prev.Application+".projects."+id])
			}
			src := projects[id]
			entry := src.projectBinding
			entry.Application = name
			entry.Environments = map[string]string{}
			for i, env := range src.Selection {
				at := fmt.Sprintf("%s.environments.%d", field, i)
				if err := p.workload(at, env); err != nil {
					return err
				}
				if !slices.Contains(app.Supported, env) {
					return p.problem(at, "unsupported environment %q, no active account, available %v", env, app.Order)
				}
				if _, ok := app.Environments[env]; !ok {
					return p.problem(at, "supported environment %q has no active account, available %v", env, app.Order)
				}
			}
			for _, env := range app.Order {
				if slices.Contains(src.Selection, env) {
					entry.Targets = append(entry.Targets, env)
					entry.Environments[env] = app.Environments[env]
				}
			}
			if h := p.Sites[entry.Site].Hosting; h != nil && entry.Environments[h.Environment] == "" {
				return p.problem(field+".site", "managed hosting requires a permitted workload environment %q", h.Environment)
			}
			p.Projects[id] = entry
			p.ProjectIDsByApplication[name] = append(p.ProjectIDsByApplication[name], id)
		}
	}
	for id, site := range p.Sites {
		if site.Hosting != nil {
			if err := p.workload("site."+id+".hosting.environment", site.Hosting.Environment); err != nil {
				return err
			}
		}
	}
	for name, pipe := range p.Pipelines {
		seen := map[string]string{}
		for i, step := range pipe.Stages {
			field := fmt.Sprintf("pipeline.%s.stages.%d.target", name, i)
			if pipe.Template != nil {
				field = "pipeline." + name + ".stage." + step.Target
			}
			if err := p.workload(field, step.Target); err != nil {
				return err
			}
			if prev, ok := seen[step.Target]; ok {
				return p.problem(field, "repeated step %q, first at %s", step.Target, p.positions[prev])
			}
			seen[step.Target] = field
		}
	}
	return nil
}

func (p *Platform) workload(field, env string) error {
	e, ok := p.Environments[env]
	if !ok {
		return p.problem(field, "undeclared environment %q", env)
	}
	if e.Kind != "workload" {
		return p.problem(field, "environment %q has forbidden kind %q", env, e.Kind)
	}
	return nil
}

// checkTooling keeps tooling in an account of kind tooling. An owner that
// registers no such account can run tooling in one of its workload accounts.
func (p *Platform) checkTooling() error {
	kind := p.Accounts[p.Tooling].Kind
	if p.Tooling == "" || kind == "tooling" {
		return nil
	}
	if kind != "workload" {
		return p.problem("tooling_account", "%q must select a registered account of kind tooling or workload", p.Tooling)
	}
	for _, alias := range slices.Sorted(maps.Keys(p.Accounts)) {
		if p.Accounts[alias].Kind == "tooling" {
			return p.problem("tooling_account", "%q is a workload account, but account %q is registered for tooling", p.Tooling, alias)
		}
	}
	return nil
}

// CheckDestination also covers protected operator bindings that bypass aliases.
// A registered tooling or management account is never a destination.
// A management ID is supplied only by an independently verified binding.
func (p *Platform) CheckDestination(id, management string) error {
	if !p.typed {
		return nil
	}
	if management == "" {
		management = p.managementID
	}
	if err := p.CheckManagement(management); err != nil {
		return err
	}
	alias := p.AccountByID[id]
	if !physicalID.MatchString(id) || id == management || id == p.managementID || alias != "" && p.Accounts[alias].Kind != "workload" {
		return p.problem("account."+alias, "protected AWS destination is ineligible for application workloads")
	}
	return nil
}

func (w WorkforcePolicy) CheckManagement(id string) error {
	for alias, a := range w.Accounts {
		if id != "" && a.ID == id && a.Kind != "" && a.Kind != "management" {
			return fmt.Errorf("verified management account %q must have management kind", alias)
		}
	}
	return nil
}

var physicalID = regexp.MustCompile("^[0-9]{12}$")

// BindManagement adds an exclusion from a trusted organization observation.
// This input cannot confer access or override a declared restriction.
func (p *Platform) BindManagement(id string) error {
	if id == "" || !p.typed {
		return nil
	}
	if !physicalID.MatchString(id) || p.managementID != "" && p.managementID != id {
		return fmt.Errorf("invalid or conflicting management account identity")
	}
	if err := p.CheckManagement(id); err != nil {
		return err
	}
	p.managementID = id
	return nil
}
