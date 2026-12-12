package config

import (
	"fmt"
	"slices"
)

// Resource is a project infrastructure selection.
type Resource struct {
	Uses, Environment string
	Origin            *OriginReference
	KeepImages        *int `json:"keep_images"`
}

type OriginReference struct {
	Resource   string `json:"resource"`
	Capability string `json:"capability"`
}

type resourceGrant struct {
	Dependencies       map[string][]string
	Infrastructure     []string `json:"infrastructure"`
	Environments       []string
	MaxPerProject      int      `json:"max_per_project"`
	AllowedNames       []string `json:"allowed_names"`
	ApprovalRequiredIn []string `json:"approval_required_in"`
}

// BucketGrant is the platform decision for one declaration. The workload checks
// capacity against the current ledger, including whether a reservation already exists.
type BucketGrant struct {
	Region                                      string
	Project, Name, Kind, Offering, Environment  string
	NamePrefix                                  string
	AccountID, ToolingAccountID, PolicyRevision string
	MaxPerProject                               int
	ApprovalRequired                            bool
}

func (p *Platform) checkResourceGrants(project string, entry projectBinding) error {
	for kind, grant := range entry.Grants {
		field := p.projectPath(project) + "." + p.grantField() + "." + kind
		for _, offering := range grant.Infrastructure {
			if p.Offerings[offering].Kind != kind {
				return p.problem(field+".infrastructure", "%q must be a registered %s offering", offering, kind)
			}
		}
		for site, origins := range grant.Dependencies {
			if kind != "s3-bucket" || p.Offerings[site].Kind != "static-site" {
				return p.problem(field+".dependencies", "%q must name a registered static-site offering in an S3 grant", site)
			}
			for _, origin := range origins {
				if p.Offerings[origin].Kind != "s3-bucket" {
					return p.problem(field+".dependencies."+site, "%q must be a registered s3-bucket offering", origin)
				}
			}
		}
		for i, env := range grant.Environments {
			at := fmt.Sprintf("%s.environments.%d", field, i)
			if p.typed {
				if err := p.workload(at, env); err != nil {
					return err
				}
			}
			if _, ok := entry.Environments[env]; !ok {
				return p.problem(at, "%q must map to a registered account on this enrollment", env)
			}
		}
		for i, env := range grant.ApprovalRequiredIn {
			at := fmt.Sprintf("%s.approval_required_in.%d", field, i)
			if p.typed {
				if err := p.workload(at, env); err != nil {
					return err
				}
			}
			if !slices.Contains(grant.Environments, env) {
				return p.problem(at, "%q must be a granted environment", env)
			}
		}
	}
	return nil
}

func (p *Platform) BucketApprovalRequired(project, environment string) bool {
	grant := p.Projects[project].Grants["s3-bucket"]
	return slices.Contains(grant.ApprovalRequiredIn, environment)
}

func (p *Platform) BucketLimit(project string) int {
	return p.Projects[project].Grants["s3-bucket"].MaxPerProject
}

func (p *Platform) grantField() string {
	if p.data["contract_version"] == "0.11.0" {
		return "resource_grants"
	}
	return "infrastructure_grants"
}

func (p *Platform) ResolveBucket(proj *Project, name string) (BucketGrant, error) {
	if proj.Resource[name].Origin != nil {
		return BucketGrant{}, proj.problem("resource."+name+".origin", "only a static-site request can reference an origin")
	}
	grant, err := p.resolveInfrastructure(proj, name, proj.Resource[name].Uses)
	if err == nil && (grant.Kind != "s3-bucket" || p.Offerings[grant.Offering].SiteOrigin) {
		return BucketGrant{}, proj.problem("resource."+name+".uses", "select a standalone S3 bucket offering; site origins are provisioned with hosting")
	}
	return grant, err
}

func (p *Platform) resolveInfrastructure(proj *Project, name, alias string) (BucketGrant, error) {
	return p.resolveGrantedOffering(proj, name, name, alias, "")
}

// parent selects dependency authorization. The environment comes from the
// declaration while the permission check uses the actual origin label.
func (p *Platform) resolveGrantedOffering(proj *Project, declaration, name, alias, parent string) (BucketGrant, error) {
	field := "resource." + declaration
	resource, ok := proj.Resource[declaration]
	if !ok {
		return BucketGrant{}, proj.problem("resource", "no declaration %q", name)
	}
	offering, ok := p.Offerings[alias]
	if !ok {
		return BucketGrant{}, proj.problem(field+".uses", "unknown platform offering %q", alias)
	}
	if p.typed {
		if err := p.workload("environment", resource.Environment); err != nil {
			return BucketGrant{}, err
		}
	}
	entry := p.Projects[proj.Name]
	grantField := p.projectPath(proj.Name) + "." + p.grantField() + "." + offering.Kind
	grant, ok := entry.Grants[offering.Kind]
	allowed := grant.Infrastructure
	list := ".infrastructure"
	if parent != "" {
		allowed, list = grant.Dependencies[parent], ".dependencies."+parent
	}
	switch {
	case !ok:
		return BucketGrant{}, proj.problem(field+".uses", "missing grant %s", grantField)
	case !slices.Contains(allowed, alias):
		return BucketGrant{}, proj.problem(field+".uses", "%s%s does not grant %q", grantField, list, alias)
	case !slices.Contains(grant.Environments, resource.Environment):
		return BucketGrant{}, proj.problem(field+".environment", "%s.environments does not grant %q", grantField, resource.Environment)
	case grant.AllowedNames != nil && !slices.Contains(grant.AllowedNames, name):
		return BucketGrant{}, proj.problem(field, "%s.allowed_names does not include %q", grantField, name)
	}
	if err := p.CheckDestination(p.Accounts[entry.Environments[resource.Environment]].ID, ""); err != nil {
		return BucketGrant{}, err
	}
	return BucketGrant{
		Region:  p.ProjectRegion(proj.Name),
		Project: proj.Name, Name: name, Kind: offering.Kind, Offering: alias, Environment: resource.Environment,
		AccountID: p.Accounts[entry.Environments[resource.Environment]].ID, ToolingAccountID: p.Accounts[p.Tooling].ID,
		PolicyRevision: p.PolicyRevision, MaxPerProject: grant.MaxPerProject, NamePrefix: entry.NamePrefix,
		ApprovalRequired: slices.Contains(grant.ApprovalRequiredIn, resource.Environment),
	}, nil
}
