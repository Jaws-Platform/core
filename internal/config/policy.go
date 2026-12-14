package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	templates "github.com/Jaws-Platform/contract/pipeline"

	"github.com/Jaws-Platform/core/internal/artifact"
)

type Platform struct {
	managementID string
	*declaration
	Environments            map[string]Environment `json:"environment"`
	AccountByID             map[string]string      `json:"-"`
	ApplicationsByAccount   map[string][]string    `json:"-"`
	ProjectIDsByApplication map[string][]string    `json:"-"`
	PolicyRevision          string                 `json:"-"`
	Tooling                 string                 `json:"tooling_account"`
	WorkforcePolicy
	Contacts     ContactPolicy               `json:"-"`
	Profiles     map[string]computeProfile   `json:"profile"`
	Sites        map[string]siteRegistration `json:"site"`
	Pipelines    map[string]pipeline         `json:"pipeline"`
	Offerings    map[string]offering         `json:"infrastructure"`
	Projects     map[string]projectBinding   `json:"project"`
	Applications map[string]application      `json:"application"`
	Approvers    map[string]approver         `json:"approver"`
}

type siteRegistration struct {
	URL      string
	Owned    []string `json:"owned_files"`
	Paths    []string `json:"owned_paths"`
	Audience []string
	Hosting  *siteHosting
	Mounts   map[string]struct {
		ReadPrefixes []string `json:"read_prefixes"`
	}
}

type siteHosting struct {
	Resource, Environment string
	ZoneID                string `json:"hosted_zone_id"`
	ErrorPage             string `json:"error_page"`
}

type offering struct {
	Kind       string
	Visibility string
	Origin     json.RawMessage
	SiteOrigin bool `json:"site_origin"`
}

type application struct {
	Placement        string
	Order, Supported []string
	Region           string
	Environments     map[string]string
}

type projectBinding struct {
	gpuAccess
	Application       string
	Targets           []string
	Repository, Site  string
	NamePrefix        string   `json:"name_prefix"`
	Pipelines         []string // flat pipeline grants in 0.5.0 and 0.6.0
	Jobs, Deployments map[string]operationBinding
	Environments      map[string]string
	ImageSources      []string                 `json:"image_sources"`
	Grants            map[string]resourceGrant `json:"infrastructure_grants"`
	LegacyGrants      map[string]resourceGrant `json:"resource_grants"`
}

type gate struct {
	Test       string `json:"test,omitempty"`
	Approval   string `json:"approval,omitempty"`
	HealthyFor string `json:"healthy_for,omitempty"`
	Evaluation *struct {
		Producer string `json:"producer"`
		Baseline string `json:"baseline"`
		Reuse    string `json:"reuse"`
	} `json:"verified_evaluation,omitempty"`
}

type pipeline struct {
	gpuPipeline
	Workload, Profile, Evaluation string
	GithubEnvironment             string   `json:"github_environment"`
	Inputs                        []string `json:"project_inputs"`
	Profiles                      []string `json:"allowed_profiles"`
	Paths                         []string `json:"allowed_paths"`
	Reads, Writes                 []string
	Stages                        []stageTarget
	Template                      *templates.Template `json:"-"` // set from Contract 0.22.0
}

type operationBinding struct {
	Pipeline, Service string
}

type operation struct {
	operationBinding `json:"-"`
	Uses             string // flat pipeline grants in 0.5.0 and 0.6.0
	Inputs           map[string]any
	Written          *templates.Project `json:"-"` // set from Contract 0.22.0 for a service
}

type Project struct {
	*declaration
	Name            string `json:"project"`
	Deployment, Job map[string]operation
	Resource        map[string]Resource
}

type SiteBinding struct {
	Pipeline       string   `json:"pipeline,omitempty"`
	Project        string   `json:"project"`
	Site           string   `json:"site"`
	URL            string   `json:"url"`
	Directory      string   `json:"directory"`
	Owned          []string `json:"owned_files"`
	Paths          []string `json:"owned_paths,omitempty"`
	Private        bool     `json:"private_site,omitempty"`
	Mirrors        []string `json:"mirror_routes,omitempty"`
	ManagedAccount string   `json:"-"`
}

func LoadPlatform(path string) (*Platform, error) {
	return loadPlatform(path, nil)
}

// ReviewPlatform reports upgrade findings even when the pinned schema rejects the old version.
func ReviewPlatform(path string, warn func(error)) (*Platform, error) {
	return loadPlatform(path, warn)
}

func loadPlatform(path string, warn func(error)) (*Platform, error) {
	d, err := readDeclaration(path, "platform")
	if err != nil {
		return nil, err
	}
	return validatePlatform(d, warn)
}

func validatePlatform(d *declaration, warn func(error)) (*Platform, error) {
	var err error
	p := &Platform{declaration: d}
	if err := p.decodePlatform(warn); err != nil {
		return nil, err
	}
	if d.data["contract_version"] == "0.11.0" {
		for name, entry := range p.Projects {
			entry.Grants = entry.LegacyGrants
			p.Projects[name] = entry
		}
	}
	if err := p.checkSiteHosting(); err != nil {
		return nil, err
	}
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
	p.Contacts, err = d.contactPolicy()
	if err != nil {
		return nil, err
	}
	if err := p.checkWorkforce(); err != nil {
		return nil, err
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
	services := make(map[serviceTarget]serviceGrant)
	for _, name := range slices.Sorted(maps.Keys(p.Projects)) {
		entry := p.Projects[name]
		field := p.projectPath(name)
		_, ok := p.Sites[entry.Site]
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
		if err := p.checkEnrollment(name, entry, services); err != nil {
			return nil, err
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
					if step.Test == "project.acceptance_test" && !slices.Contains(pipe.Inputs, "acceptance_test") {
						return p.problem(field, "test step requires a delegated acceptance_test")
					}
					if step.Evaluation == nil {
						continue
					}
					producer, job, ok := strings.Cut(step.Evaluation.Producer, "/")
					if _, exists := p.Projects[producer]; !exists || !ok || job == "" || strings.Contains(job, "/") {
						return p.problem(field, "expected an onboarded project/job producer")
					}
					if !p.legacyOperations() && p.Pipelines[p.Projects[producer].Jobs[job].Pipeline].Evaluation != "sprt" {
						return p.problem(field, "%s must be bound to an SPRT evaluation job", step.Evaluation.Producer)
					}
					if proj := reviewed[producer]; proj != nil && p.Pipelines[proj.Job[job].Pipeline].Evaluation != "sprt" {
						return p.problem(field, "%s must be an SPRT evaluation job", step.Evaluation.Producer)
					}
				}
			}
		}
	}
	return nil
}

func (p *Platform) LoadProject(path, repo string) (*Project, error) {
	d, err := readDeclaration(path, "project")
	if err != nil {
		return nil, err
	}
	return p.loadProject(d, repo)
}

func (p *Platform) loadProject(d *declaration, repo string) (*Project, error) {
	proj := new(Project)
	if err := d.validate("project"); err != nil {
		return nil, err
	}
	if d.data["contract_version"] != p.data["contract_version"] {
		return nil, d.problem("contract_version", "project and platform must use the same Contract version (%v)", p.data["contract_version"])
	}
	if err := d.decode(proj); err != nil {
		return nil, err
	}
	proj.declaration = d
	entry, ok := p.Projects[proj.Name]
	if !ok {
		return nil, proj.problem("project", "%q is not onboarded", proj.Name)
	}
	if repo != "" && repo != entry.Repository {
		return nil, proj.problem("project", "repository URL must match the enrolled URL %q exactly", entry.Repository)
	}
	for _, name := range slices.Sorted(maps.Keys(proj.Resource)) {
		kind := p.Offerings[proj.Resource[name].Uses].Kind
		if kind != ImageRepositoryKind && proj.Resource[name].KeepImages != nil {
			return nil, proj.problem("resource."+name+".keep_images", "only an image repository takes keep_images")
		}
		if kind == ImageRepositoryKind {
			if _, err := p.ResolveImageRepository(proj, name); err != nil {
				return nil, err
			}
		} else if kind == "static-site" {
			if _, err := p.ResolveHosting(proj, name); err != nil {
				return nil, err
			}
		} else if _, err := p.ResolveBucket(proj, name); err != nil {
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
			if d.legacyOperations() {
				if !slices.Contains(entry.Pipelines, op.Uses) {
					return nil, proj.problem(field+".uses", "project does not grant pipeline %q", op.Uses)
				}
				op.Pipeline = op.Uses
				if expected := p.Pipelines[op.Pipeline].operationKind(); expected != kind {
					return nil, proj.problem(field, "%s requires a %s block", op.Pipeline, expected)
				}
			} else {
				binding, ok := entry.operations(kind)[name]
				if !ok {
					return nil, proj.problem(field, "enrollment does not bind this %s name", kind)
				}
				op.operationBinding = binding
			}
			pipe := p.Pipelines[op.Pipeline]
			if kind == "deployment" {
				written, err := d.serviceProject(name)
				if err != nil {
					return nil, err
				}
				switch {
				case written == nil && pipe.Template != nil:
					return nil, proj.problem(field, "this deployment writes out its pipeline, %q, in place of inputs", op.Pipeline)
				case written != nil && pipe.Template == nil:
					return nil, proj.problem(field, "%q is not a service pipeline; use inputs", op.Pipeline)
				case written != nil:
					if err := d.fit(name, op.Pipeline, *pipe.Template, *written); err != nil {
						return nil, err
					}
				}
				op.Written = written
			}
			ops[name] = op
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
				if pipe.Workload == "publish-image" {
					if _, err := p.publishTargets(proj, where, val); err != nil {
						return nil, err
					}
				}
			}
		}
	}
	return proj, nil
}

func (p pipeline) checkInput(key string, value any) error {
	var selected []string
	if key == "repository" {
		return nil // resolved against the project's own declarations
	}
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
	case "entrypoint", "restore_test", "fixture", "manifest", "audit_file", "settings", "openings", "acceptance_test", "dockerfile", "smoke_test":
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
	workload := p.Pipelines[op.Pipeline].Workload
	if workload != "site-publish" && workload != "private-site" {
		return SiteBinding{}, proj.problem("deployment."+name, "%q is design-only for site publishing", workload)
	}
	alias := p.Projects[proj.Name].Site
	site := p.Sites[alias]
	owned := slices.Clone(site.Owned)
	slices.Sort(owned)
	paths := slices.Clone(site.Paths)
	if owned == nil && paths == nil {
		// An explicit empty owned_files grant remains empty.
		paths = []string{"**"}
	}
	slices.Sort(paths)
	binding := SiteBinding{Project: proj.Name, Site: alias, URL: site.URL, Directory: op.Inputs["directory"].(string), Owned: owned, Paths: paths}
	if site.Hosting != nil {
		grant, err := p.ResolveHosting(proj, site.Hosting.Resource)
		if err != nil {
			return SiteBinding{}, err
		}
		binding.ManagedAccount = grant.Hosting.AccountID
	}
	if workload == "private-site" {
		binding.Private = true
		for _, mount := range slices.Sorted(maps.Keys(site.Mounts)) {
			for _, prefix := range site.Mounts[mount].ReadPrefixes {
				if !strings.HasSuffix(prefix, "/") || strings.ContainsAny(prefix, "*?%") || artifact.ValidateKey(strings.TrimSuffix(prefix, "/")) != nil {
					return SiteBinding{}, p.problem("site."+alias+".mounts."+mount, "expected a literal directory prefix ending in /")
				}
				binding.Mirrors = append(binding.Mirrors, "/files/"+mount+"/"+prefix+"*")
			}
		}
		slices.Sort(binding.Mirrors)
	}
	if !proj.legacyOperations() {
		binding.Pipeline = op.Pipeline
	}
	return binding, nil
}

func (p *Platform) Review(paths []string) (map[string]*Project, error) {
	reviewed := map[string]*Project{}
	seen := map[string]bool{}
	var findings []error
	for _, path := range paths {
		d, err := readDeclaration(path, "project")
		if err != nil {
			findings = append(findings, err)
			continue
		}
		if name, ok := d.data["project"].(string); ok {
			if seen[name] {
				findings = append(findings, d.problem("project", "duplicate project %q in review set", name))
			}
			seen[name] = true
		}
		if !p.legacyOperations() && d.legacyOperations() {
			findings = append(findings, p.compareLegacyOperations(d))
			continue
		}
		project, err := p.loadProject(d, "")
		if err != nil {
			findings = append(findings, err)
			continue
		}
		reviewed[project.Name] = project
	}
	if err := errors.Join(findings...); err != nil {
		return nil, err
	}
	return reviewed, p.checkGates(reviewed)
}
