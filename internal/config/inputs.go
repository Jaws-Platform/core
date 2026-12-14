package config

import (
	"maps"
	"path/filepath"
	"slices"

	templates "github.com/Jaws-Platform/contract/pipeline"

	"github.com/Jaws-Platform/core/internal/artifact"
)

// ContainerBuild is what a release workflow reads from a project declaration
// before the platform has reviewed the project.
type ContainerBuild struct {
	Project    string `json:"project"`
	Deployment string `json:"deployment"`
	Dockerfile string `json:"dockerfile"`
	// The pipeline the deployment writes out, from Contract 0.22.0.
	Pipeline *templates.Project `json:"pipeline,omitempty"`
}

// ReadContainerBuild reads one deployment's build inputs without a platform.
// The schema and path checks apply, and a written pipeline must fit the copy of
// its template beside the declaration. Nothing here checks that the owner
// delegated the build or enrolled the project, or that the copy is current.
func ReadContainerBuild(path, deployment string) (ContainerBuild, error) {
	var build ContainerBuild
	root, name, err := openEntry(path, "project")
	if err != nil {
		return build, err
	}
	defer root.Close()
	d, err := readProjectFile(root, name, "deployment", "job", "resource")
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
	written, err := d.serviceProject(deployment)
	if err != nil {
		return build, err
	}
	version, _ := d.data["contract_version"].(string)
	if written != nil {
		copied, err := readTemplateCopy(root, version)
		if err != nil {
			return build, err
		}
		t, ok := copied[written.Pipeline]
		if !ok {
			return build, proj.problem("deployment."+deployment+".pipeline", "%q is not in %s, which has %s; ask your platform owner for a new copy",
				written.Pipeline, filepath.Join(root.Name(), templateCopy), quotedNames(slices.Sorted(maps.Keys(copied))))
		}
		if err := d.fit(deployment, written.Pipeline, t, *written); err != nil {
			return build, err
		}
		if written.Build == nil {
			return build, proj.problem("deployment."+deployment, "this pipeline has no build block, so there is no image to build")
		}
		return ContainerBuild{Project: proj.Name, Deployment: deployment, Dockerfile: written.Build.Dockerfile, Pipeline: written}, nil
	}
	if writesPipelines(version) {
		return build, proj.problem("deployment."+deployment, "from Contract 0.22.0 a service writes out its pipeline in place of inputs")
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
