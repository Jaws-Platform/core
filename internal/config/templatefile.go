package config

import (
	"bytes"
	"fmt"
	"slices"
	"strings"

	templates "github.com/Jaws-Platform/contract/pipeline"
)

// TemplateFile writes the copy of one deployment's template that its project
// keeps beside its declaration. The copy shows limits and grants nothing.
func (p *Platform) TemplateFile(project, deployment string) ([]byte, error) {
	entry, ok := p.Projects[project]
	if !ok {
		return nil, p.problem("project", "no project %q", project)
	}
	field := p.projectPath(project) + ".deployments"
	binding, ok := entry.Deployments[deployment]
	if !ok {
		return nil, p.problem(field, "project %q has no deployment %q", project, deployment)
	}
	t := p.Pipelines[binding.Pipeline].Template
	if t == nil {
		return nil, p.problem(field+"."+deployment, "%q is not a service pipeline written as a template", binding.Pipeline)
	}
	// Every value has passed the template's forms, which leave no character
	// that HCL would read differently from a Go string.
	var out bytes.Buffer
	version, _ := p.data["contract_version"].(string)
	out.WriteString("# Generated from the platform owner's template. It shows the limits and grants nothing.\n")
	fmt.Fprintf(&out, "contract_version = %q\n\npipeline %q {\n  workload = \"container-service\"\n", version, binding.Pipeline)
	if t.Build != nil {
		writeSteps(&out, "build", []step{{"dockerfile", t.Build.Dockerfile}, {"check", t.Build.Check}})
	}
	for _, stage := range t.Stages {
		writeSteps(&out, fmt.Sprintf("stage %q", stage.Name),
			[]step{{"approval", stage.Approval}, {"check", stage.Check}, {"healthy_for", stage.HealthyFor}})
	}
	out.WriteString("}\n")
	return out.Bytes(), nil
}

type step struct {
	name string
	rule *templates.Rule
}

// writeSteps writes one block with its equals signs aligned.
func writeSteps(out *bytes.Buffer, header string, steps []step) {
	steps = slices.DeleteFunc(steps, func(s step) bool { return s.rule == nil })
	if len(steps) == 0 {
		fmt.Fprintf(out, "\n  %s {}\n", header)
		return
	}
	width := 0
	for _, s := range steps {
		width = max(width, len(s.name))
	}
	fmt.Fprintf(out, "\n  %s {\n", header)
	for _, s := range steps {
		fmt.Fprintf(out, "    %-*s = %s\n", width, s.name, ruleText(s.rule))
	}
	out.WriteString("  }\n")
}

func ruleText(rule *templates.Rule) string {
	switch {
	case rule.Any:
		return "{ any = true }"
	case rule.Min != "":
		return fmt.Sprintf("{ min = %q, max = %q }", rule.Min, rule.Max)
	case len(rule.OneOf) > 0:
		quoted := make([]string, len(rule.OneOf))
		for i, value := range rule.OneOf {
			quoted[i] = fmt.Sprintf("%q", value)
		}
		return "{ one_of = [" + strings.Join(quoted, ", ") + "] }"
	}
	return fmt.Sprintf("%q", rule.Value)
}
