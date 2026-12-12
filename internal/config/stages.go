package config

import (
	"errors"
	"fmt"
	"maps"
	"slices"
)

type stageBinding struct {
	kind, name string
	stage      string
	alias      string
}

// Account isolation covers every binding, including environments that have no
// current service pipeline. Key by the resolved ID, even for duplicate aliases.
func (p *Platform) stageAccountConflicts() error {
	byID := make(map[string][]stageBinding)
	collect := func(kind, name string, envs map[string]string) {
		for _, stage := range slices.Sorted(maps.Keys(envs)) {
			alias := envs[stage]
			if account, ok := p.Accounts[alias]; ok {
				byID[account.ID] = append(byID[account.ID], stageBinding{kind, name, stage, alias})
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Applications)) {
		collect("application", name, p.Applications[name].Environments)
	}
	kind := "project"
	if p.legacyOperations() {
		kind = "onboarding"
	}
	for _, name := range slices.Sorted(maps.Keys(p.Projects)) {
		collect(kind, name, p.Projects[name].Environments)
	}

	var findings []error
	for _, id := range slices.Sorted(maps.Keys(byID)) {
		bindings := byID[id]
		if !slices.ContainsFunc(bindings, func(b stageBinding) bool { return b.stage != bindings[0].stage }) {
			continue
		}
		findings = append(findings, fmt.Errorf("AWS account %s is bound to multiple stages", id))
		for _, b := range bindings {
			field := fmt.Sprintf("%s.%s.environments.%s", b.kind, b.name, b.stage)
			label := b.kind
			if label == "onboarding" {
				label = "project"
			}
			findings = append(findings, p.problem(field, "%s %q, stage %q, account alias %q", label, b.name, b.stage, b.alias))
		}
	}
	return errors.Join(findings...)
}

// From Contract 0.14.0, each account declares the one environment it serves.
// Every binding, including unselected application environments, must use it.
func (p *Platform) accountEnvironmentMismatches() error {
	if version, _ := p.data["contract_version"].(string); slices.Contains([]string{"0.11.0", "0.12.0", "0.13.0"}, version) {
		return nil
	}
	var findings []error
	check := func(kind, name string, envs map[string]string) {
		for _, stage := range slices.Sorted(maps.Keys(envs)) {
			alias := envs[stage]
			account, ok := p.Accounts[alias]
			if !ok || account.Environment == stage {
				continue
			}
			field := fmt.Sprintf("%s.%s.environments.%s", kind, name, stage)
			if account.Environment == "" {
				findings = append(findings, p.problem(field, "account %q declares no environment; set environment = %q on the account to bind it", alias, stage))
			} else {
				findings = append(findings, p.problem(field, "account %q serves environment %q, not %q", alias, account.Environment, stage))
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Applications)) {
		check("application", name, p.Applications[name].Environments)
	}
	for _, name := range slices.Sorted(maps.Keys(p.Projects)) {
		if p.Projects[name].Application == "" {
			check("project", name, p.Projects[name].Environments)
		}
	}
	return errors.Join(findings...)
}

// A legacy review can run with a schema that accepts arbitrary route
// labels. Preview the upgrade there; the new schema enforces the actual route.
func (p *Platform) legacyStageFindings() error {
	findings := []error{p.stageAccountConflicts()}
	for _, name := range slices.Sorted(maps.Keys(p.Pipelines)) {
		pipe := p.Pipelines[name]
		if pipe.Workload != "container-service" {
			continue
		}
		field := "pipeline." + name + ".stages"
		previous := -1
		for i, stage := range pipe.Stages {
			rank := slices.Index([]string{"dev", "stage", "prod"}, stage.Target)
			if rank <= previous || (stage.Target == "stage" && i == len(pipe.Stages)-1) {
				findings = append(findings, p.problem(fmt.Sprintf("%s.%d.target", field, i),
					"target %q: use dev, stage and prod in forward order, with stage followed by prod", stage.Target))
				break
			}
			previous = rank
		}
	}
	return errors.Join(findings...)
}

func (p *Platform) checkRoute(field string, entry projectBinding, pipe pipeline) error {
	if !p.typed {
		return nil
	}
	if len(pipe.Stages) == 0 {
		return p.problem(field, "empty service route")
	}
	last := -1
	for _, step := range pipe.Stages {
		alias, ok := entry.Environments[step.Target]
		if !ok {
			return p.problem(field, "project permission denied for %q, selected %v", step.Target, entry.Targets)
		}
		rank := slices.Index(p.Applications[entry.Application].Order, step.Target)
		if rank <= last {
			return p.problem(field, "step %q violates forward application order", step.Target)
		}
		last = rank
		if err := p.CheckDestination(p.Accounts[alias].ID, ""); err != nil {
			return err
		}
	}
	return nil
}
