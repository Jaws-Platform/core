// Package workforce observes the AWS resources required for workforce preview.
package workforce

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/Jaws-Platform/core/internal/config"
	preview "github.com/Jaws-Platform/core/internal/workload/workforce"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/identitystore"
	"github.com/aws/aws-sdk-go-v2/service/organizations"
	orgtypes "github.com/aws/aws-sdk-go-v2/service/organizations/types"
	"github.com/aws/aws-sdk-go-v2/service/ssoadmin"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

type clients struct {
	org   *organizations.Client
	sso   *ssoadmin.Client
	store *identitystore.Client
	sts   *sts.Client
}

func Observe(ctx context.Context, cfg aws.Config, binding preview.Binding, policy config.WorkforcePolicy) (preview.Snapshot, error) {
	return (clients{organizations.NewFromConfig(cfg), ssoadmin.NewFromConfig(cfg),
		identitystore.NewFromConfig(cfg), sts.NewFromConfig(cfg)}).observe(ctx, binding, policy)
}

func (c clients) observe(ctx context.Context, b preview.Binding, policy config.WorkforcePolicy) (preview.Snapshot, error) {
	if err := b.Validate(); err != nil {
		return preview.Snapshot{}, err
	}
	caller, err := c.sts.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return preview.Snapshot{}, fmt.Errorf("verify AWS preview caller: %w", err)
	}
	if err := b.AuthorizeReader(aws.ToString(caller.Arn)); err != nil {
		return preview.Snapshot{}, err
	}

	actual, err := c.organization(ctx, b, policy)
	if err != nil {
		return preview.Snapshot{}, err
	}
	instance, err := c.sso.DescribeInstance(ctx, &ssoadmin.DescribeInstanceInput{InstanceArn: &b.InstanceARN})
	if err != nil {
		return preview.Snapshot{}, fmt.Errorf("verify IAM Identity Center instance: %w", err)
	}
	if aws.ToString(instance.InstanceArn) != b.InstanceARN || aws.ToString(instance.IdentityStoreId) != b.StoreID ||
		aws.ToString(instance.OwnerAccountId) != actual.ManagementID || string(instance.Status) != "ACTIVE" ||
		(instance.PrimaryRegion != nil && *instance.PrimaryRegion != b.Region) ||
		(instance.PermissionSetsEnabled != nil && !*instance.PermissionSetsEnabled) {
		return preview.Snapshot{}, fmt.Errorf("AWS did not confirm the bound active IAM Identity Center instance and identity store")
	}
	actual.InstanceARN, actual.StoreID = aws.ToString(instance.InstanceArn), aws.ToString(instance.IdentityStoreId)
	actual.PermissionSets, err = c.permissionSets(ctx, b)
	if err != nil {
		return preview.Snapshot{}, err
	}
	if err := c.directory(ctx, &actual); err != nil {
		return preview.Snapshot{}, err
	}
	if err := c.assignments(ctx, b, policy, &actual); err != nil {
		return preview.Snapshot{}, err
	}
	if err := c.rosters(ctx, policy, &actual); err != nil {
		return preview.Snapshot{}, err
	}
	return actual, nil
}

func (c clients) organization(ctx context.Context, b preview.Binding, policy config.WorkforcePolicy) (preview.Snapshot, error) {
	empty := preview.Snapshot{}
	org, err := c.org.DescribeOrganization(ctx, &organizations.DescribeOrganizationInput{})
	if err != nil {
		return empty, fmt.Errorf("verify AWS organization: %w", err)
	}
	if org.Organization == nil || aws.ToString(org.Organization.Id) != b.OrganizationID ||
		aws.ToString(org.Organization.MasterAccountId) != b.ManagementID {
		return empty, fmt.Errorf("AWS did not confirm the bound organization and management account")
	}
	roots, err := collect(ctx, "list organization roots", organizations.NewListRootsPaginator(c.org, &organizations.ListRootsInput{}),
		func(p *organizations.ListRootsOutput) []orgtypes.Root { return p.Roots })
	if err != nil {
		return empty, err
	}
	if len(roots) != 1 || aws.ToString(roots[0].Id) == "" {
		return empty, fmt.Errorf("expected one verified AWS organization root")
	}
	root := *roots[0].Id
	actual := preview.Snapshot{OrganizationID: b.OrganizationID, ManagementID: b.ManagementID, RootID: root,
		Accounts: map[string]preview.Account{}, OUs: map[string]preview.OU{}}

	accounts, err := collect(ctx, "list organization accounts", organizations.NewListAccountsPaginator(c.org, &organizations.ListAccountsInput{}),
		func(p *organizations.ListAccountsOutput) []orgtypes.Account { return p.Accounts })
	if err != nil {
		return empty, err
	}
	for _, acct := range accounts {
		// AWS is replacing Status with State. Older observations may return Status alone.
		state := string(acct.State)
		if state == "" {
			state = string(acct.Status)
		}
		actual.Accounts[aws.ToString(acct.Id)] = preview.Account{State: state}
	}
	for _, alias := range slices.Sorted(maps.Keys(policy.Accounts)) {
		id := policy.Accounts[alias].ID
		account, ok := actual.Accounts[id]
		if !ok || account.State == "" {
			return empty, fmt.Errorf("cannot verify organization membership and state of registered account %q", alias)
		}
		account.Ancestors, err = c.accountPath(ctx, root, id, actual.OUs)
		if err != nil {
			return empty, fmt.Errorf("verify placement for account %q: %w", alias, err)
		}
		actual.Accounts[id] = account
	}
	for _, scope := range policy.Organizations {
		if err := c.declaredOUs(ctx, root, scope, actual.OUs); err != nil {
			return empty, err
		}
	}
	return actual, nil
}

func (c clients) accountPath(ctx context.Context, root, account string, ous map[string]preview.OU) ([]string, error) {
	child := account
	path := []string{}
	seen := map[string]bool{}
	for {
		parent, err := c.parent(ctx, child)
		if err != nil {
			return nil, err
		}
		id := aws.ToString(parent.Id)
		if child != account {
			ou, err := c.org.DescribeOrganizationalUnit(ctx, &organizations.DescribeOrganizationalUnitInput{OrganizationalUnitId: &child})
			if err != nil {
				return nil, fmt.Errorf("describe parent OU: %w", err)
			}
			if ou.OrganizationalUnit == nil || aws.ToString(ou.OrganizationalUnit.Id) != child || aws.ToString(ou.OrganizationalUnit.Name) == "" {
				return nil, fmt.Errorf("AWS returned an incomplete OU")
			}
			info := preview.OU{ParentID: id, Name: *ou.OrganizationalUnit.Name}
			if prior, ok := ous[child]; ok && prior != info {
				return nil, fmt.Errorf("observed inconsistent OU placement")
			}
			ous[child] = info
		}
		path = append(path, id)
		if parent.Type == "ROOT" && id == root {
			slices.Reverse(path)
			return path, nil
		}
		if parent.Type != "ORGANIZATIONAL_UNIT" || seen[id] || id == "" {
			return nil, fmt.Errorf("parent chain did not reach the verified root")
		}
		seen[id] = true
		child = id
	}
}

func (c clients) parent(ctx context.Context, child string) (orgtypes.Parent, error) {
	result, err := collect(ctx, "list account or OU parents", organizations.NewListParentsPaginator(c.org, &organizations.ListParentsInput{ChildId: &child}),
		func(p *organizations.ListParentsOutput) []orgtypes.Parent { return p.Parents })
	if err != nil {
		return orgtypes.Parent{}, err
	}
	if len(result) != 1 {
		return orgtypes.Parent{}, fmt.Errorf("expected one account or OU parent")
	}
	return result[0], nil
}

func (c clients) declaredOUs(ctx context.Context, parent string, scope config.WorkforceScope, observed map[string]preview.OU) error {
	if len(scope.OUs) == 0 {
		return nil
	}
	children, err := collect(ctx, "list child OUs", organizations.NewListOrganizationalUnitsForParentPaginator(c.org,
		&organizations.ListOrganizationalUnitsForParentInput{ParentId: &parent}),
		func(p *organizations.ListOrganizationalUnitsForParentOutput) []orgtypes.OrganizationalUnit {
			return p.OrganizationalUnits
		})
	if err != nil {
		return err
	}
	for _, child := range children {
		name, id := aws.ToString(child.Name), aws.ToString(child.Id)
		if id == "" || name == "" {
			return fmt.Errorf("AWS returned an incomplete OU")
		}
		info := preview.OU{ParentID: parent, Name: name}
		if prev, ok := observed[id]; ok && prev != info {
			return fmt.Errorf("OU %q changed during observation", name)
		}
		observed[id] = info
		if sub, declared := scope.OUs[name]; declared {
			if err := c.declaredOUs(ctx, id, sub, observed); err != nil {
				return err
			}
		}
	}
	return nil
}

type paginator[P, O any] interface {
	HasMorePages() bool
	NextPage(context.Context, ...func(*O)) (*P, error)
}

func collect[P, O, T any](ctx context.Context, operation string, pages paginator[P, O], items func(*P) []T) ([]T, error) {
	var result []T
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return result, fmt.Errorf("%s: %w", operation, err)
		}
		result = append(result, items(page)...)
	}
	return result, nil
}
