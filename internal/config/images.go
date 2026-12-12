package config

import (
	"maps"
	"slices"
)

const ImageRepositoryKind = "image-repository"

// ImageRepositoryGrant is the platform decision for one image repository
// declaration. Capacity is checked against the ledger by the workload.
type ImageRepositoryGrant struct {
	BucketGrant
	Public     bool
	KeepImages int // zero keeps every image
}

// ImagePublisher is who may push to a project's image repositories: runs of
// the enrolled repository in one protected GitHub environment.
type ImagePublisher struct {
	Project, Job, Pipeline        string
	Repository, GithubEnvironment string
	Targets                       []ImageRepositoryGrant
}

func (p *Platform) ResolveImageRepository(proj *Project, name string) (ImageRepositoryGrant, error) {
	resource := proj.Resource[name]
	field := "resource." + name
	if resource.Origin != nil {
		return ImageRepositoryGrant{}, proj.problem(field+".origin", "only a static-site request can reference an origin")
	}
	grant, err := p.resolveInfrastructure(proj, name, resource.Uses)
	if err != nil {
		return ImageRepositoryGrant{}, err
	}
	if grant.Kind != ImageRepositoryKind {
		return ImageRepositoryGrant{}, proj.problem(field+".uses", "select an image-repository offering")
	}
	out := ImageRepositoryGrant{BucketGrant: grant, Public: p.Offerings[grant.Offering].Visibility == "public"}
	if resource.KeepImages != nil {
		if out.Public {
			return ImageRepositoryGrant{}, proj.problem(field+".keep_images", "a public repository keeps every image; ECR Public has no lifecycle policies")
		}
		out.KeepImages = *resource.KeepImages
	}
	return out, nil
}

// publishTargets resolves a publish-image repository input, a label or a list
// of labels, to image repositories this project declares.
func (p *Platform) publishTargets(proj *Project, field string, value any) ([]ImageRepositoryGrant, error) {
	var names []string
	switch v := value.(type) {
	case string:
		names = []string{v}
	case []any:
		for _, item := range v {
			names = append(names, item.(string)) // schema guarantees string items
		}
	}
	if len(names) == 0 {
		return nil, proj.problem(field, "name at least one image repository")
	}
	var targets []ImageRepositoryGrant
	for _, name := range names {
		resource, ok := proj.Resource[name]
		if !ok || p.Offerings[resource.Uses].Kind != ImageRepositoryKind {
			return nil, proj.problem(field, "%q must be an image repository this project declares", name)
		}
		target, err := p.ResolveImageRepository(proj, name)
		if err != nil {
			return nil, err
		}
		targets = append(targets, target)
	}
	return targets, nil
}

// ImagePublishers lists the project's publish-image jobs in name order.
func (p *Platform) ImagePublishers(proj *Project) ([]ImagePublisher, error) {
	var out []ImagePublisher
	for _, name := range slices.Sorted(maps.Keys(proj.Job)) {
		job := proj.Job[name]
		pipe := p.Pipelines[job.Pipeline]
		if pipe.Workload != "publish-image" {
			continue
		}
		targets, err := p.publishTargets(proj, "job."+name+".inputs.repository", job.Inputs["repository"])
		if err != nil {
			return nil, err
		}
		out = append(out, ImagePublisher{
			Project: proj.Name, Job: name, Pipeline: job.Pipeline,
			Repository: p.Projects[proj.Name].Repository, GithubEnvironment: pipe.GithubEnvironment, Targets: targets,
		})
	}
	return out, nil
}

func (p *Platform) ImageApprovalRequired(project, environment string) bool {
	return slices.Contains(p.Projects[project].Grants[ImageRepositoryKind].ApprovalRequiredIn, environment)
}
