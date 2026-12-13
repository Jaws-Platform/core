package config

import (
	"github.com/Jaws-Platform/core/internal/artifact"
)

// ContainerBuild is what a release workflow reads from a project declaration
// before the platform has reviewed the project.
type ContainerBuild struct {
	Project    string `json:"project"`
	Deployment string `json:"deployment"`
	Dockerfile string `json:"dockerfile"`
}

// ReadContainerBuild reads one deployment's build inputs without a platform.
// The schema and path checks apply. Nothing here checks that the owner
// delegated the build or enrolled the project.
func ReadContainerBuild(path, deployment string) (ContainerBuild, error) {
	var build ContainerBuild
	d, err := readDeclaration(path, "project")
	if err != nil {
		return build, err
	}
	if err := d.validate("project"); err != nil {
		return build, err
	}
	proj := new(Project)
	if err := d.decode(proj); err != nil {
		return build, err
	}
	proj.declaration = d
	op, ok := proj.Deployment[deployment]
	if !ok {
		return build, proj.problem("deployment", "no deployment %q", deployment)
	}
	where := "deployment." + deployment + ".inputs"
	dockerfile, _ := op.Inputs["dockerfile"].(string)
	if dockerfile == "" {
		return build, proj.problem(where, "expected a dockerfile input")
	}
	if err := artifact.ValidateKey(dockerfile); err != nil {
		return build, proj.problem(where+".dockerfile", "%v", err)
	}
	return ContainerBuild{Project: proj.Name, Deployment: deployment, Dockerfile: dockerfile}, nil
}
