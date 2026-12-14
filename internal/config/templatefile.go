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

// TemplateFile writes the copy that a project keeps beside its declaration: the
// template of every pipeline its service deployments use. The copy shows
// limits and grants nothing.
func (p *Platform) TemplateFile(project string) ([]byte, error) {
	entry, ok := p.Projects[project]
	if !ok {
		return nil, p.problem("project", "no project %q", project)
	}
	used := map[string]*templates.Template{}
	for _, binding := range entry.Deployments {
		if t := p.Pipelines[binding.Pipeline].Template; t != nil {
			used[binding.Pipeline] = t
		}
	}
	if len(used) == 0 {
		return nil, p.problem(p.projectPath(project), "no deployment of %q has a service pipeline written as a template", project)
	}
	// Every value has passed the template's forms, which leave no character
	// that HCL would read differently from a Go string.
	var out bytes.Buffer
	version, _ := p.data["contract_version"].(string)
	out.WriteString("# Generated from the platform owner's template. It shows the limits and grants nothing.\n")
	fmt.Fprintf(&out, "contract_version = %q\n", version)
	for _, name := range slices.Sorted(maps.Keys(used)) {
		t := used[name]
		fmt.Fprintf(&out, "\npipeline %q {\n  workload = \"container-service\"\n", name)
		if t.Build != nil {
			writeSteps(&out, "build", []step{{"dockerfile", t.Build.Dockerfile}, {"check", t.Build.Check}})
		}
		for _, stage := range t.Stages {
			writeSteps(&out, fmt.Sprintf("stage %q", stage.Name),
				[]step{{"approval", stage.Approval}, {"check", stage.Check}, {"healthy_for", stage.HealthyFor}})
		}
		out.WriteString("}\n")
	}
	return out.Bytes(), nil
}

const templateCopy = "pipeline.hcl"

// readTemplateCopy reads the file TemplateFile writes, from the directory that
// holds the project's declaration, and returns its templates by pipeline name.
// Only the owner can correct it, so every failure says to ask for a new one.
func readTemplateCopy(root *os.Root, version string) (map[string]templates.Template, error) {
	path := filepath.Join(root.Name(), templateCopy)
	if _, err := root.Lstat(templateCopy); errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s: missing; ask your platform owner for the output of jaws core template", path)
	}
	copied, err := parseTemplateCopy(root, version)
	if err != nil {
		return nil, errors.Join(err, fmt.Errorf("%s: this file is generated; ask your platform owner for a new copy", path))
	}
	return copied, nil
}

func parseTemplateCopy(root *os.Root, version string) (map[string]templates.Template, error) {
	d, err := parseDeclaration(root, templateCopy)
	if err != nil {
		return nil, err
	}
	// Another version may have blocks this one cannot read, so look first.
	if got, err := d.header("contract_version"); err != nil {
		return nil, err
	} else if got != version {
		return nil, d.problem("contract_version", "the project uses %s; ask your platform owner for a new copy", version)
	}
	if err := d.readLiteral("pipeline"); err != nil {
		return nil, err
	}
	if err := d.only("", d.data, "contract_version", "pipeline"); err != nil {
		return nil, err
	}
	entries, _ := d.data["pipeline"].(map[string]any)
	if len(entries) == 0 {
		return nil, d.problem("pipeline", "expected a pipeline block")
	}
	copied := map[string]templates.Template{}
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		field := "pipeline." + name
		fields := entries[name].(map[string]any)
		if err := d.only(field, fields, "workload", "build", "stage"); err != nil {
			return nil, err
		}
		if fields["workload"] != "container-service" {
			return nil, d.problem(field+".workload", "expected \"container-service\"")
		}
		if copied[name], err = d.template(name, fields); err != nil {
			return nil, err
		}
	}
	return copied, nil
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
		return "{ one_of = [" + quotedNames(rule.OneOf) + "] }"
	}
	return fmt.Sprintf("%q", rule.Value)
}

func quotedNames(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = fmt.Sprintf("%q", name)
	}
	return strings.Join(quoted, ", ")
}
