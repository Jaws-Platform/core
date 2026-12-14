package config

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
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

const templateCopy = "pipeline.hcl"

// readTemplateCopy reads the file TemplateFile writes, from the directory that
// holds the project's declaration, and returns the pipeline's name and template.
// Only the owner can correct it, so every failure says to ask for a new one.
func readTemplateCopy(root *os.Root, version string) (string, templates.Template, error) {
	path := filepath.Join(root.Name(), templateCopy)
	if _, err := root.Lstat(templateCopy); errors.Is(err, os.ErrNotExist) {
		return "", templates.Template{}, fmt.Errorf("%s: missing; ask your platform owner for the output of jaws core template", path)
	}
	name, t, err := parseTemplateCopy(root, version)
	if err != nil {
		return "", templates.Template{}, errors.Join(err, fmt.Errorf("%s: this file is generated; ask your platform owner for a new copy", path))
	}
	return name, t, nil
}

func parseTemplateCopy(root *os.Root, version string) (string, templates.Template, error) {
	var none templates.Template
	d, err := parseDeclaration(root, templateCopy)
	if err != nil {
		return "", none, err
	}
	// Another version may have blocks this one cannot read, so look first.
	if got, err := d.header("contract_version"); err != nil {
		return "", none, err
	} else if got != version {
		return "", none, d.problem("contract_version", "the project uses %s; ask your platform owner for a new copy", version)
	}
	if err := d.readLiteral("pipeline"); err != nil {
		return "", none, err
	}
	if err := d.only("", d.data, "contract_version", "pipeline"); err != nil {
		return "", none, err
	}
	entries, _ := d.data["pipeline"].(map[string]any)
	if len(entries) != 1 {
		return "", none, d.problem("pipeline", "expected one pipeline block")
	}
	name := slices.Collect(maps.Keys(entries))[0]
	field := "pipeline." + name
	fields := entries[name].(map[string]any)
	if err := d.only(field, fields, "workload", "build", "stage"); err != nil {
		return "", none, err
	}
	if fields["workload"] != "container-service" {
		return "", none, d.problem(field+".workload", "expected \"container-service\"")
	}
	t, err := d.template(name, fields)
	return name, t, err
}

// only refuses every field but those named.
func (d *declaration) only(prefix string, fields map[string]any, names ...string) error {
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		if !slices.Contains(names, name) {
			return d.problem(fieldPath(prefix, name), "unexpected field")
		}
	}
	return nil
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
