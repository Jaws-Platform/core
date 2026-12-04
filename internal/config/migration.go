package config

import (
	"errors"
	"fmt"
	"maps"
	"slices"
)

// This comparison only describes proposed grants for the supplied legacy
// project. It always returns a version error and never creates a usable Project.
func (p *Platform) compareLegacyOperations(d *declaration) error {
	var old Project
	if err := d.decode(&old); err != nil {
		return d.problem("project", "cannot read %v operation selections: %v", d.data["contract_version"], err)
	}
	findings := []error{d.problem("contract_version",
		"project %q uses %v; the platform requires %v. Read-only operation comparison:", old.Name, d.data["contract_version"], p.data["contract_version"])}
	entry, ok := p.Onboarding[old.Name]
	if !ok {
		findings = append(findings, d.problem("project", "%q has no proposed enrollment", old.Name))
	}
	for _, kind := range []string{"deployment", "job"} {
		ops := old.Deployment
		otherKind := "job"
		if kind == "job" {
			ops = old.Job
			otherKind = "deployment"
		}
		bindings := entry.operations(kind)
		for _, name := range slices.Sorted(maps.Keys(ops)) {
			field := kind + "." + name
			uses := ops[name].Uses
			binding, found := bindings[name]
			if !found {
				if other, changed := entry.operations(otherKind)[name]; changed {
					findings = append(findings, d.problem(field, "previous uses %q; kind changed to %s with %s", uses, otherKind, describeBinding(other)))
				} else {
					findings = append(findings, d.problem(field, "previous uses %q; missing proposed %s binding for this name", uses, kind))
				}
				continue
			}
			status := "pipeline matches"
			if uses != binding.Pipeline {
				status = "pipeline changed"
			}
			findings = append(findings, d.problem(field, "previous uses %q; proposed %s (%s)", uses, describeBinding(binding), status))
		}
		for _, name := range slices.Sorted(maps.Keys(bindings)) {
			if _, existed := ops[name]; !existed {
				field := "onboarding." + old.Name + "." + kind + "s." + name
				findings = append(findings, p.problem(field, "new %s binding: %s; no previous %s with this name", kind, describeBinding(bindings[name]), kind))
			}
		}
	}
	return errors.Join(findings...)
}

func describeBinding(binding operationBinding) string {
	desc := fmt.Sprintf("pipeline %q", binding.Pipeline)
	if binding.Service != "" {
		desc += fmt.Sprintf(", service %q", binding.Service)
	}
	return desc
}
