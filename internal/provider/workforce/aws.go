// Package workforce observes the AWS resources required for workforce preview.
package workforce

import (
	"context"
	"fmt"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/provider/awsorganization"
	preview "github.com/Jaws-Platform/core/internal/workload/workforce"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/identitystore"
	"github.com/aws/aws-sdk-go-v2/service/organizations"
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

	topology, err := awsorganization.Observe(ctx, c.org, b.OrganizationID, b.ManagementID, policy)
	if err != nil {
		return preview.Snapshot{}, err
	}
	actual := preview.Snapshot{OrganizationID: topology.OrganizationID, ManagementID: topology.ManagementID, RootID: topology.RootID, Accounts: topology.Accounts, OUs: topology.OUs}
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

func collect[P, O, T any](ctx context.Context, operation string, pages interface {
	HasMorePages() bool
	NextPage(context.Context, ...func(*O)) (*P, error)
}, items func(*P) []T) ([]T, error) {
	return awsorganization.Collect(ctx, operation, pages, items)
}
