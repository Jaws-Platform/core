package config

import "errors"

// ToolingReview describes declarations, before any account or target has been observed.
type ToolingReview struct {
	Status         string                    `json:"status"`
	PolicyRevision string                    `json:"policy_revision"`
	ToolingAccount string                    `json:"tooling_account"`
	Projects       map[string]ReleaseProject `json:"projects"`
}

type ReleaseProject struct {
	Repository   string                       `json:"repository"`
	NamePrefix   string                       `json:"name_prefix,omitempty"`
	ImageSources []string                     `json:"image_sources"`
	Deployments  map[string]releaseDeployment `json:"deployments"`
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
}

func (p *Platform) ToolingEnrollment() (ToolingReview, error) {
	if p.data["contract_version"] != "0.7.0" {
		return ToolingReview{}, errors.New("service tooling preparation requires the named service deployments of contract 0.7.0")
	}
	account, ok := p.Accounts[p.Tooling]
	if !ok {
		return ToolingReview{}, p.problem("tooling_account", "service tooling requires a registered tooling account")
	}
	review := ToolingReview{
		Status: "prepared only, installed identities unverified", PolicyRevision: p.PolicyRevision,
		ToolingAccount: account.ID, Projects: make(map[string]ReleaseProject),
	}
	for name, entry := range p.Onboarding {
		deployments := map[string]releaseDeployment{}
		for operation, binding := range entry.Deployments {
			pipe := p.Pipelines[binding.Pipeline]
			if pipe.Workload != "container-service" {
				continue
			}
			d := releaseDeployment{Pipeline: binding.Pipeline, Service: binding.Service}
			for _, stage := range pipe.Stages {
				alias := entry.Environments[stage.Target]
				d.Stages = append(d.Stages, enrolledStage{
					Target: stage.Target, AccountAlias: alias, AccountID: p.Accounts[alias].ID,
					Before: stage.Before, After: stage.After,
				})
			}
			deployments[operation] = d
		}
		if len(deployments) > 0 {
			review.Projects[name] = ReleaseProject{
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
