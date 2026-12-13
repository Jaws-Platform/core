package config

import (
	"maps"
	"slices"
)

func (p pipeline) operationKind() string {
	switch p.Workload {
	case "site-publish", "private-site", "container-service", "databricks-workspace":
		return "deployment"
	default:
		return "job"
	}
}

func (e projectBinding) operations(kind string) map[string]operationBinding {
	if kind == "job" {
		return e.Jobs
	}
	return e.Deployments
}

type serviceTarget struct{ account, service string }
type routeStage struct{ stage, account string }
type serviceGrant struct {
	field, pipeline, region string
	route                   []routeStage
}

func (p *Platform) checkEnrollment(project string, entry projectBinding, services map[serviceTarget]serviceGrant) error {
	field := p.projectPath(project)
	for _, alias := range entry.Pipelines {
		if err := p.checkPipeline(field+".pipelines", operationBinding{Pipeline: alias}, entry, "", services); err != nil {
			return err
		}
	}
	for _, kind := range []string{"job", "deployment"} {
		bindings := entry.operations(kind)
		for _, name := range slices.Sorted(maps.Keys(bindings)) {
			where := field + "." + kind + "s." + name
			if _, duplicate := entry.Jobs[name]; kind == "deployment" && duplicate {
				return p.problem(where, "operation name already bound as a job")
			}
			if err := p.checkPipeline(where, bindings[name], entry, kind, services); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *Platform) checkPipeline(field string, binding operationBinding, entry projectBinding, kind string, services map[serviceTarget]serviceGrant) error {
	pipe, ok := p.Pipelines[binding.Pipeline]
	if !ok {
		return p.problem(field, "unknown pipeline %q", binding.Pipeline)
	}
	if kind != "" && kind != pipe.operationKind() {
		return p.problem(field, "%s requires a %s binding", binding.Pipeline, pipe.operationKind())
	}
	if binding.Service != "" && pipe.Workload != "container-service" {
		return p.problem(field+".service", "only a container-service deployment takes a service target")
	}
	switch pipe.Workload {
	case "gpu-training", "restore-qualification":
		if pipe.Environment != "" {
			return p.checkGPUJob(field, entry, pipe)
		}
	case "publish-image":
		if _, ok := entry.Grants[ImageRepositoryKind]; !ok {
			return p.problem(field, "%s requires an %s grant on this enrollment", binding.Pipeline, ImageRepositoryKind)
		}
	case "site-publish", "private-site":
		if entry.Site == "" {
			return p.problem(field, "%s requires a site", binding.Pipeline)
		}
		if (len(p.Sites[entry.Site].Audience) > 0) != (pipe.Workload == "private-site") {
			return p.problem(field, "site audience and pipeline disagree")
		}
	case "container-service":
		if len(entry.ImageSources) == 0 {
			return p.problem(field, "service releases require an approved image source")
		}
		if err := p.checkRoute(field, entry, pipe); err != nil {
			return err
		}
		route := make([]routeStage, 0, len(pipe.Stages))
		seen := map[string]bool{}
		for _, stage := range pipe.Stages {
			alias, ok := entry.Environments[stage.Target]
			if !ok || seen[stage.Target] {
				return p.problem(field, "release stages need distinct, bound environments")
			}
			seen[stage.Target] = true
			route = append(route, routeStage{stage.Target, p.Accounts[alias].ID})
		}
		if kind == "" { // Legacy enrollment grants a pipeline without a service target.
			return nil
		}
		if binding.Service == "" {
			return p.problem(field, "container-service deployment requires its service target")
		}
		for _, stage := range route {
			target := serviceTarget{stage.account, binding.Service}
			if previous, ok := services[target]; ok && (previous.pipeline != binding.Pipeline || !slices.Equal(route, previous.route)) {
				return p.problem(field, "service %q in account %s has a conflicting pipeline or route at %s", binding.Service, stage.account, previous.field)
			}
			region := p.Applications[entry.Application].Region
			if previous, ok := services[target]; ok && previous.region != "" {
				if region != "" && previous.region != region {
					return p.problem(field, "service %q has a conflicting application region at %s", binding.Service, previous.field)
				}
				continue
			}
			services[target] = serviceGrant{field, binding.Pipeline, region, route}
		}
	}
	return nil
}
