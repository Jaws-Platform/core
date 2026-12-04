package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Jaws-Platform/core/internal/artifact"
)

type Platform struct {
	*declaration
	PolicyRevision string `json:"-"`
	Tooling        string `json:"tooling_account"`
	Accounts       map[string]struct {
		ID string `json:"aws_account_id"`
	} `json:"account"`
	Profiles map[string]struct{} `json:"profile"`
	Sites    map[string]struct {
		URL      string
		Owned    []string `json:"owned_files"`
		Audience []string
	} `json:"site"`
	Pipelines  map[string]pipeline              `json:"pipeline"`
	Offerings  map[string]struct{ Kind string } `json:"resource_type"`
	Onboarding map[string]onboarding
}

type onboarding struct {
	Repository, Site string
	NamePrefix       string `json:"name_prefix"`
	Pipelines        []string
	Environments     map[string]string
	ImageSources     []string                 `json:"image_sources"`
	Grants           map[string]resourceGrant `json:"resource_grants"`
}

type gate struct {
	Test       string
	Evaluation *struct{ Producer string } `json:"verified_evaluation"`
}

type pipeline struct {
	Workload, Profile, Evaluation string
	Inputs                        []string `json:"project_inputs"`
	Profiles                      []string `json:"allowed_profiles"`
	Paths                         []string `json:"allowed_paths"`
	Reads, Writes                 []string
	Stages                        []struct {
		Target string
		Before []gate `json:"before_deploy"`
		After  []gate `json:"after_deploy"`
	}
}

type operation struct {
	Uses   string
	Inputs map[string]any
}

type Project struct {
	*declaration
	Name            string `json:"project"`
	Deployment, Job map[string]operation
	Resource        map[string]Resource
}

type SiteBinding struct {
	Project   string   `json:"project"`
	Site      string   `json:"site"`
	URL       string   `json:"url"`
	Directory string   `json:"directory"`
	Owned     []string `json:"owned_files"`
}

func LoadPlatform(path string) (*Platform, error) {
	p := new(Platform)
	d, err := readDeclaration(path, "platform", p)
	if err != nil {
		return nil, err
	}
	p.declaration = d
	p.PolicyRevision = d.revision
	if _, ok := p.Accounts[p.Tooling]; p.Tooling != "" && !ok {
		return nil, p.problem("tooling_account", "select a registered tooling account")
	}
	ids := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(p.Accounts)) {
		acct := p.Accounts[name]
		if prev, ok := ids[acct.ID]; ok {
			return nil, p.problem("account."+name+".aws_account_id", "account ID already registered under %q", prev)
		}
		ids[acct.ID] = name
	}
	for name, pipe := range p.Pipelines {
		profiles := slices.Clone(pipe.Profiles)
		if pipe.Profile != "" {
			profiles = append(profiles, pipe.Profile)
		}
		for _, profile := range profiles {
			if _, ok := p.Profiles[profile]; !ok {
				return nil, p.problem("pipeline."+name, "unknown profile %q", profile)
			}
		}
	}
	for name, entry := range p.Onboarding {
		field := "onboarding." + name
		site, ok := p.Sites[entry.Site]
		if entry.Site != "" && !ok {
			return nil, p.problem(field+".site", "unknown site %q", entry.Site)
		}
		for env, acct := range entry.Environments {
			if _, ok := p.Accounts[acct]; !ok {
				return nil, p.problem(field+".environments."+env, "unknown account %q", acct)
			}
		}
		if err := p.checkResourceGrants(name, entry); err != nil {
			return nil, err
		}
		for _, alias := range entry.Pipelines {
			pipe, ok := p.Pipelines[alias]
			if !ok {
				return nil, p.problem(field+".pipelines", "unknown pipeline %q", alias)
			}
			switch pipe.Workload {
			case "site-publish", "private-site":
				if entry.Site == "" {
					return nil, p.problem(field, "%s requires a site", alias)
				}
				if (len(site.Audience) > 0) != (pipe.Workload == "private-site") {
					return nil, p.problem(field+".site", "site audience and pipeline disagree")
				}
			case "container-service":
				seen := map[string]bool{}
				for _, stage := range pipe.Stages {
					if _, ok := entry.Environments[stage.Target]; !ok || seen[stage.Target] {
						return nil, p.problem(field, "release stages need distinct, bound environments")
					}
					seen[stage.Target] = true
				}
				if len(entry.ImageSources) == 0 {
					return nil, p.problem(field, "service releases require an approved image source")
				}
			}
		}
	}
	return p, p.checkGates(nil)
}

func (p *Platform) checkGates(reviewed map[string]*Project) error {
	for alias, pipe := range p.Pipelines {
		field := "pipeline." + alias + ".stages"
		for _, stage := range pipe.Stages {
			for _, steps := range [][]gate{stage.Before, stage.After} {
				for _, step := range steps {
					if step.Test != "" && !slices.Contains(pipe.Inputs, "acceptance_test") {
						return p.problem(field, "test step requires a delegated acceptance_test")
					}
					if step.Evaluation == nil {
						continue
					}
					producer, job, ok := strings.Cut(step.Evaluation.Producer, "/")
					if _, exists := p.Onboarding[producer]; !exists || !ok || job == "" || strings.Contains(job, "/") {
						return p.problem(field, "expected an onboarded project/job producer")
					}
					if proj := reviewed[producer]; proj != nil && p.Pipelines[proj.Job[job].Uses].Evaluation != "sprt" {
						return p.problem(field, "%s must be an SPRT evaluation job", step.Evaluation.Producer)
					}
				}
			}
		}
	}
	return nil
}

func (p *Platform) LoadProject(path, repo string) (*Project, error) {
	proj := new(Project)
	d, err := readDeclaration(path, "project", proj)
	if err != nil {
		return nil, err
	}
	proj.declaration = d
	entry, ok := p.Onboarding[proj.Name]
	if !ok {
		return nil, proj.problem("project", "%q is not onboarded", proj.Name)
	}
	if repo != "" && repo != entry.Repository {
		return nil, proj.problem("project", "repository URL must match the enrolled URL %q exactly", entry.Repository)
	}
	for _, name := range slices.Sorted(maps.Keys(proj.Resource)) {
		if _, err := p.ResolveBucket(proj, name); err != nil {
			return nil, err
		}
	}
	for _, kind := range []string{"deployment", "job"} {
		ops := proj.Deployment
		if kind == "job" {
			ops = proj.Job
		}
		for name, op := range ops {
			field := kind + "." + name
			if _, exists := proj.Deployment[name]; kind == "job" && exists {
				return nil, proj.problem(field, "operation name already used in this project")
			}
			if !slices.Contains(entry.Pipelines, op.Uses) {
				return nil, proj.problem(field+".uses", "onboarding does not grant pipeline %q", op.Uses)
			}
			pipe := p.Pipelines[op.Uses]
			expected := "job"
			switch pipe.Workload {
			case "site-publish", "private-site", "container-service", "databricks-workspace":
				expected = "deployment"
			}
			if expected != kind {
				return nil, proj.problem(field, "%s requires a %s block", op.Uses, expected)
			}
			for _, input := range pipe.Inputs {
				if _, ok := op.Inputs[input]; !ok {
					return nil, proj.problem(field+".inputs", "missing required input %q", input)
				}
			}
			for key, val := range op.Inputs {
				where := field + ".inputs." + key
				if !slices.Contains(pipe.Inputs, key) {
					return nil, proj.problem(where, "input not delegated by this pipeline")
				}
				if err := pipe.checkInput(key, val); err != nil {
					return nil, proj.problem(where, "%v", err)
				}
			}
		}
	}
	return proj, nil
}

func (p pipeline) checkInput(key string, value any) error {
	var selected []string
	if key == "paths" || key == "reads" {
		list, ok := value.([]any)
		if !ok || len(list) == 0 {
			return fmt.Errorf("expected a nonempty list")
		}
		for _, elem := range list {
			selected = append(selected, elem.(string))
		} // schema guarantees string items
	} else {
		str, ok := value.(string)
		if !ok {
			return fmt.Errorf("expected a string")
		}
		selected = []string{str}
	}
	var allowed []string
	switch key {
	case "paths":
		allowed = p.Paths
	case "reads", "dataset":
		allowed = p.Reads
	case "output":
		allowed = p.Writes
	case "profile":
		allowed = p.Profiles
	case "directory":
		if selected[0] == "." {
			return nil
		}
		fallthrough
	case "entrypoint", "manifest", "audit_file", "settings", "openings", "acceptance_test":
		return artifact.ValidateKey(selected[0])
	default:
		return nil
	}
	for _, item := range selected {
		if !slices.Contains(allowed, item) {
			return fmt.Errorf("selection outside platform policy")
		}
	}
	return nil
}

func (p *Platform) ResolveSite(proj *Project, name string) (SiteBinding, error) {
	op, ok := proj.Deployment[name]
	if !ok {
		return SiteBinding{}, proj.problem("deployment", "no deployment %q", name)
	}
	if workload := p.Pipelines[op.Uses].Workload; workload != "site-publish" {
		return SiteBinding{}, proj.problem("deployment."+name, "%q is design-only; Core supports public site-publish only", workload)
	}
	alias := p.Onboarding[proj.Name].Site
	site := p.Sites[alias]
	owned := slices.Clone(site.Owned)
	slices.Sort(owned)
	return SiteBinding{proj.Name, alias, site.URL, op.Inputs["directory"].(string), owned}, nil
}

func (p *Platform) Review(paths []string) (map[string]*Project, error) {
	reviewed := map[string]*Project{}
	for _, path := range paths {
		project, err := p.LoadProject(path, "")
		if err != nil {
			return nil, err
		}
		if reviewed[project.Name] != nil {
			return nil, project.problem("project", "duplicate project in review set")
		}
		reviewed[project.Name] = project
	}
	return reviewed, p.checkGates(reviewed)
}
