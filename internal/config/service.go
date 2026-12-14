package config

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"

	templates "github.com/Jaws-Platform/contract/pipeline"
)

type approver struct {
	PublicKey string `json:"public_key"`
}

// stageTarget is one stage of a service route. Contract 0.22.0 describes the
// steps around it in the pipeline's template instead.
type stageTarget struct {
	Target string
	Before []gate `json:"before_deploy"`
	After  []gate `json:"after_deploy"`
}

// readTemplates reads each service pipeline written as a template and reports
// everything that makes one unusable. The contract's package holds the rules.
func (p *Platform) readTemplates() error {
	var findings []error
	for _, name := range slices.Sorted(maps.Keys(p.Approvers)) {
		if _, err := templates.ParsePublicKey(p.Approvers[name].PublicKey); err != nil {
			findings = append(findings, p.problem("approver."+name+".public_key", "%v", err))
		}
	}
	written, _ := p.data["pipeline"].(map[string]any)
	for _, name := range slices.Sorted(maps.Keys(p.Pipelines)) {
		fields, _ := written[name].(map[string]any)
		if fields["stage"] == nil {
			continue
		}
		field := "pipeline." + name
		t, err := decodeTemplate(fields)
		if err != nil {
			findings = append(findings, p.problem(field, "%v", err))
			continue
		}
		for _, problem := range t.Problems() {
			findings = append(findings, p.problem(fieldPath(field, problem.Field), "%s", problem.Message))
		}
		pipe := p.Pipelines[name]
		pipe.Template = &t
		pipe.Stages = nil
		for _, stage := range t.Stages {
			pipe.Stages = append(pipe.Stages, stageTarget{Target: stage.Name})
			for _, who := range approverNames(stage.Approval) {
				if _, ok := p.Approvers[who]; !ok {
					findings = append(findings, p.problem(field+".stage."+stage.Name+".approval", "undeclared approver %q", who))
				}
			}
		}
		p.Pipelines[name] = pipe
	}
	return errors.Join(findings...)
}

// decodeTemplate reads the template in one normalized pipeline block.
func decodeTemplate(fields map[string]any) (templates.Template, error) {
	only := map[string]any{}
	for _, key := range []string{"build", "stage"} {
		if value, ok := fields[key]; ok {
			only[key] = value
		}
	}
	raw, err := json.Marshal(only)
	if err != nil {
		return templates.Template{}, err
	}
	return templates.DecodeTemplate(raw)
}

func approverNames(rule *templates.Rule) []string {
	switch {
	case rule == nil:
		return nil
	case len(rule.OneOf) > 0:
		return rule.OneOf
	}
	return []string{rule.Value}
}

// serviceProject returns the pipeline a deployment writes out, or nil for a
// deployment that has inputs.
func (d *declaration) serviceProject(deployment string) (*templates.Project, error) {
	entries, _ := d.data["deployment"].(map[string]any)
	fields, _ := entries[deployment].(map[string]any)
	if fields["stage"] == nil {
		return nil, nil
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	project, err := templates.DecodeProject(raw)
	if err != nil {
		return nil, d.problem("deployment."+deployment, "%v", err)
	}
	return &project, nil
}

// fit reports every difference between a written pipeline and the template
// called name, each at its own line.
func (d *declaration) fit(deployment, name string, t templates.Template, p templates.Project) error {
	var findings []error
	for _, problem := range templates.Fit(name, t, p) {
		findings = append(findings, d.problem(fieldPath("deployment."+deployment, problem.Field), "%s", problem.Message))
	}
	return errors.Join(findings...)
}
