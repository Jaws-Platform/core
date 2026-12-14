package config

import (
	"errors"
	"slices"

	templates "github.com/Jaws-Platform/contract/pipeline"
)

// ToolingReview describes declarations, before any account or target has been observed.
type ToolingReview struct {
	ContractVersion    string                    `json:"contract_version,omitempty"`
	RestrictedAccounts []string                  `json:"restricted_accounts,omitempty"`
	Status             string                    `json:"status"`
	PolicyRevision     string                    `json:"policy_revision"`
	ToolingAccount     string                    `json:"tooling_account"`
	Projects           map[string]ReleaseProject `json:"projects"`
}

type ReleaseProject struct {
	EnvironmentOrder []string                     `json:"environment_order,omitempty"`
	Region           string                       `json:"region,omitempty"`
	Repository       string                       `json:"repository"`
	NamePrefix       string                       `json:"name_prefix,omitempty"`
	ImageSources     []string                     `json:"image_sources"`
	Deployments      map[string]releaseDeployment `json:"deployments"`
}

type releaseDeployment struct {
	Pipeline string          `json:"pipeline"`
	Service  string          `json:"service"`
	Stages   []enrolledStage `json:"stages"`
}

type enrolledStage struct {
	Target       string `json:"target"`
	AccountAlias string `json:"account_alias"`
	AccountID    string `json:"aws_account_id"`
	Before       []gate `json:"before_deploy,omitempty"`
	After        []gate `json:"after_deploy,omitempty"`
	// From Contract 0.22.0: the template's limit on each step.
	Approval   *templates.Rule `json:"approval,omitempty"`
	Check      *templates.Rule `json:"check,omitempty"`
	HealthyFor *templates.Rule `json:"healthy_for,omitempty"`
}

func (p *Platform) ToolingEnrollment() (ToolingReview, error) {
	account, ok := p.Accounts[p.Tooling]
	if !ok {
		return ToolingReview{}, p.problem("tooling_account", "service tooling requires a registered tooling account")
	}
	review := ToolingReview{
		Status: "prepared only, installed identities unverified", PolicyRevision: p.PolicyRevision,
		ToolingAccount: account.ID, Projects: make(map[string]ReleaseProject),
	}
	if p.typed {
		review.ContractVersion, _ = p.data["contract_version"].(string)
		for _, a := range p.Accounts {
			if a.Kind != "workload" {
				review.RestrictedAccounts = append(review.RestrictedAccounts, a.ID)
			}
		}
		if p.managementID != "" && !slices.Contains(review.RestrictedAccounts, p.managementID) {
			review.RestrictedAccounts = append(review.RestrictedAccounts, p.managementID)
		}
		slices.Sort(review.RestrictedAccounts)
	}
	for name, entry := range p.Projects {
		deployments := map[string]releaseDeployment{}
		for operation, binding := range entry.Deployments {
			pipe := p.Pipelines[binding.Pipeline]
			if pipe.Workload != "container-service" {
				continue
			}
			if err := p.checkRoute(p.projectPath(name), entry, pipe); err != nil {
				return ToolingReview{}, err
			}
			d := releaseDeployment{Pipeline: binding.Pipeline, Service: binding.Service}
			for i, stage := range pipe.Stages {
				alias := entry.Environments[stage.Target]
				enrolled := enrolledStage{
					Target: stage.Target, AccountAlias: alias, AccountID: p.Accounts[alias].ID,
					Before: stage.Before, After: stage.After,
				}
				if pipe.Template != nil {
					steps := pipe.Template.Stages[i]
					enrolled.Approval, enrolled.Check, enrolled.HealthyFor = steps.Approval, steps.Check, steps.HealthyFor
				}
				d.Stages = append(d.Stages, enrolled)
			}
			deployments[operation] = d
		}
		if len(deployments) > 0 {
			var order []string
			if p.typed {
				order = slices.Clone(entry.Targets)
			}
			review.Projects[name] = ReleaseProject{EnvironmentOrder: order,
				Region:     p.ProjectRegion(name),
				Repository: entry.Repository, NamePrefix: entry.NamePrefix,
				ImageSources: entry.ImageSources, Deployments: deployments,
			}
		}
	}
	if len(review.Projects) == 0 {
		return ToolingReview{}, errors.New("platform has no enrolled container-service deployments")
	}
	return review, nil
}
