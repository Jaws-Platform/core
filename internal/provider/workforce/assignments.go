package workforce

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/Jaws-Platform/core/internal/config"
	preview "github.com/Jaws-Platform/core/internal/workload/workforce"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssoadmin"
	ssotypes "github.com/aws/aws-sdk-go-v2/service/ssoadmin/types"
)

func (c clients) assignments(ctx context.Context, b preview.Binding, policy config.WorkforcePolicy, actual *preview.Snapshot) error {
	seen := map[preview.AssignmentKey]bool{}
	inScope := map[string]bool{}
	for _, alias := range slices.Sorted(maps.Keys(policy.Accounts)) {
		id := policy.Accounts[alias].ID
		if id == actual.ManagementID || actual.Accounts[id].State != "ACTIVE" {
			continue
		}
		inScope[id] = true
		keys, err := c.accountAssignments(ctx, b, id)
		if err != nil {
			return fmt.Errorf("verify assignments for %q: %w", alias, err)
		}
		for _, key := range keys {
			seen[key] = true
		}
	}
	actual.Applications = map[string][]string{}
	actual.Uncertainty = map[string][]string{}
	for _, alias := range slices.Sorted(maps.Keys(policy.ManagedGroups)) {
		// Only investigate outside uses of groups explicitly bound in protected state.
		id := b.ManagedGroups[alias]
		if id == "" || actual.Groups[id].DisplayName != policy.ManagedGroups[alias].DisplayName {
			continue
		}
		outside, apps, uncertain, err := c.groupUses(ctx, b.InstanceARN, id)
		if err != nil {
			return err
		}
		for _, key := range outside {
			if inScope[key.AccountID] && !seen[key] {
				return fmt.Errorf("assignment observations disagree for managed group %q", alias)
			}
			seen[key] = true
		}
		actual.Applications[id], actual.Uncertainty[id] = apps, uncertain
	}
	actual.Assignments = slices.Collect(maps.Keys(seen))
	return nil
}

func (c clients) accountAssignments(ctx context.Context, b preview.Binding, id string) ([]preview.AssignmentKey, error) {
	provisioned, err := collect(ctx, "list provisioned permission sets", ssoadmin.NewListPermissionSetsProvisionedToAccountPaginator(c.sso,
		&ssoadmin.ListPermissionSetsProvisionedToAccountInput{InstanceArn: &b.InstanceARN, AccountId: &id}),
		func(p *ssoadmin.ListPermissionSetsProvisionedToAccountOutput) []string { return p.PermissionSets })
	if err != nil {
		return nil, err
	}
	sets := map[string]bool{}
	for _, set := range provisioned {
		sets[set] = true
	}
	// A bound standard set can have a visible assignment before provisioning settles.
	for _, set := range b.PermissionSets {
		sets[set.ARN] = true
	}
	var result []preview.AssignmentKey
	for _, arn := range slices.Sorted(maps.Keys(sets)) {
		assignments, err := collect(ctx, "list account assignments", ssoadmin.NewListAccountAssignmentsPaginator(c.sso,
			&ssoadmin.ListAccountAssignmentsInput{InstanceArn: &b.InstanceARN, AccountId: &id, PermissionSetArn: &arn}),
			func(p *ssoadmin.ListAccountAssignmentsOutput) []ssotypes.AccountAssignment {
				return p.AccountAssignments
			})
		if err != nil {
			return nil, err
		}
		for _, item := range assignments {
			if aws.ToString(item.AccountId) != id || aws.ToString(item.PermissionSetArn) != arn {
				return nil, fmt.Errorf("AWS returned an assignment outside the requested account or permission set")
			}
			result = append(result, preview.AssignmentKey{AccountID: id, PermissionARN: arn,
				PrincipalKey: preview.PrincipalKey{ID: aws.ToString(item.PrincipalId), Type: string(item.PrincipalType)}})
		}
	}
	return result, nil
}

func (c clients) groupUses(ctx context.Context, instance, id string) ([]preview.AssignmentKey, []string, []string, error) {
	principal := preview.PrincipalKey{Type: preview.GroupPrincipal, ID: id}
	var uncertain []string
	accounts, err := collect(ctx, "list account assignments for group", ssoadmin.NewListAccountAssignmentsForPrincipalPaginator(c.sso,
		&ssoadmin.ListAccountAssignmentsForPrincipalInput{InstanceArn: &instance, PrincipalId: &id, PrincipalType: ssotypes.PrincipalTypeGroup}),
		func(p *ssoadmin.ListAccountAssignmentsForPrincipalOutput) []ssotypes.AccountAssignmentForPrincipal {
			return p.AccountAssignments
		})
	if err != nil {
		uncertain = append(uncertain, "account assignments outside eligible registered member accounts could be incomplete")
	}
	var keys []preview.AssignmentKey
	for _, item := range accounts {
		if aws.ToString(item.PrincipalId) != id || item.PrincipalType != ssotypes.PrincipalTypeGroup {
			return nil, nil, nil, fmt.Errorf("AWS returned an assignment for a different group")
		}
		keys = append(keys, preview.AssignmentKey{AccountID: aws.ToString(item.AccountId), PermissionARN: aws.ToString(item.PermissionSetArn), PrincipalKey: principal})
	}

	applications, err := collect(ctx, "list application assignments for group", ssoadmin.NewListApplicationAssignmentsForPrincipalPaginator(c.sso,
		&ssoadmin.ListApplicationAssignmentsForPrincipalInput{InstanceArn: &instance, PrincipalId: &id, PrincipalType: ssotypes.PrincipalTypeGroup}),
		func(p *ssoadmin.ListApplicationAssignmentsForPrincipalOutput) []ssotypes.ApplicationAssignmentForPrincipal {
			return p.ApplicationAssignments
		})
	if err != nil {
		uncertain = append(uncertain, "Identity Center application assignments could be incomplete")
	}
	var apps []string
	for _, item := range applications {
		if aws.ToString(item.PrincipalId) != id || item.PrincipalType != ssotypes.PrincipalTypeGroup || aws.ToString(item.ApplicationArn) == "" {
			return nil, nil, nil, fmt.Errorf("AWS returned an invalid application assignment for the group")
		}
		apps = append(apps, *item.ApplicationArn)
	}
	slices.Sort(apps)
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}
	return keys, slices.Compact(apps), uncertain, nil
}
