package config

import (
	"github.com/Jaws-Platform/core/internal/artifact"
)

// containerBuildInputs are the repository paths a release workflow reads
// before the platform has reviewed the project.
var containerBuildInputs = []string{"dockerfile", "smoke_test", "acceptance_test"}

// ReadContainerInputs reads one deployment's build inputs from a project
// declaration without a platform. The schema and path checks apply, but
// delegation and enrollment are checked again by the platform at submission.
func ReadContainerInputs(path, deployment string) (map[string]string, error) {
	d, err := readDeclaration(path, "project")
	if err != nil {
		return nil, err
	}
	if err := d.validate("project"); err != nil {
		return nil, err
	}
	proj := new(Project)
	if err := d.decode(proj); err != nil {
		return nil, err
	}
	proj.declaration = d
	op, ok := proj.Deployment[deployment]
	if !ok {
		return nil, proj.problem("deployment", "no deployment %q", deployment)
	}
	inputs := map[string]string{}
	for _, key := range containerBuildInputs {
		value, ok := op.Inputs[key]
		if !ok {
			continue
		}
		where := "deployment." + deployment + ".inputs." + key
		str, ok := value.(string)
		if !ok {
			return nil, proj.problem(where, "expected a string")
		}
		if err := artifact.ValidateKey(str); err != nil {
			return nil, proj.problem(where, "%v", err)
		}
		inputs[key] = str
	}
	if inputs["dockerfile"] == "" || inputs["smoke_test"] == "" {
		return nil, proj.problem("deployment."+deployment+".inputs", "expected dockerfile and smoke_test inputs")
	}
	return inputs, nil
}
