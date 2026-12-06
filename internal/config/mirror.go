package config

import (
	"slices"
	"strings"

	"github.com/Jaws-Platform/core/internal/artifact"
)

type MirrorBinding struct {
	Project         string   `json:"project"`
	Repository      string   `json:"repository"`
	Job             string   `json:"job"`
	Pipeline        string   `json:"pipeline"`
	Destination     string   `json:"destination"`
	Paths           []string `json:"paths"`
	ProjectRevision string   `json:"project_revision"`
}

func (p *Platform) ResolveMirror(proj *Project, name string) (MirrorBinding, error) {
	op, ok := proj.Job[name]
	if !ok {
		return MirrorBinding{}, proj.problem("job", "no job %q", name)
	}
	pipe := p.Pipelines[op.Pipeline]
	if pipe.Workload != "private-mirror" || len(pipe.Writes) != 1 || strings.TrimSpace(pipe.Writes[0]) == "" {
		return MirrorBinding{}, proj.problem("job."+name, "expected a private-mirror pipeline with one write destination")
	}
	selected, _ := op.Inputs["paths"].([]any)
	if len(selected) == 0 {
		return MirrorBinding{}, proj.problem("job."+name+".inputs.paths", "expected at least one selected path")
	}
	var paths []string
	for _, value := range selected {
		prefix := value.(string) // LoadProject validates the type and the owner grant.
		if !strings.HasSuffix(prefix, "/") || strings.ContainsAny(prefix, "*?%") || artifact.ValidateKey(strings.TrimSuffix(prefix, "/")) != nil {
			return MirrorBinding{}, proj.problem("job."+name+".inputs.paths", "expected literal directory prefixes ending in /")
		}
		for _, prior := range paths {
			if strings.HasPrefix(prefix, prior) || strings.HasPrefix(prior, prefix) {
				return MirrorBinding{}, proj.problem("job."+name+".inputs.paths", "mirror prefixes overlap")
			}
		}
		paths = append(paths, prefix)
	}
	slices.Sort(paths)
	return MirrorBinding{Project: proj.Name, Repository: p.Onboarding[proj.Name].Repository, Job: name,
		Pipeline: op.Pipeline, Destination: pipe.Writes[0], Paths: paths, ProjectRevision: proj.revision}, nil
}
