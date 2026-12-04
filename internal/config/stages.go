package config

import (
	"errors"
	"fmt"
	"maps"
	"slices"
)

type stageBinding struct {
	project string
	stage   string
	alias   string
}

// Account isolation covers every binding, including environments that have no
// current service pipeline. Key by the resolved ID, even for duplicate aliases.
func (p *Platform) stageAccountConflicts() error {
	byID := make(map[string][]stageBinding)
	for _, project := range slices.Sorted(maps.Keys(p.Onboarding)) {
		envs := p.Onboarding[project].Environments
		for _, stage := range slices.Sorted(maps.Keys(envs)) {
			alias := envs[stage]
			if account, ok := p.Accounts[alias]; ok {
				byID[account.ID] = append(byID[account.ID], stageBinding{project, stage, alias})
			}
		}
	}

	var findings []error
	for _, id := range slices.Sorted(maps.Keys(byID)) {
		bindings := byID[id]
		if !slices.ContainsFunc(bindings, func(b stageBinding) bool { return b.stage != bindings[0].stage }) {
			continue
		}
		findings = append(findings, fmt.Errorf("AWS account %s is bound to multiple stages", id))
		for _, b := range bindings {
			field := fmt.Sprintf("onboarding.%s.environments.%s", b.project, b.stage)
			findings = append(findings, p.problem(field, "project %q, stage %q, account alias %q", b.project, b.stage, b.alias))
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
