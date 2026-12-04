// Package servicehost observes the account and EC2/SSM identity of a singleton host.
package servicehost

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

var (
	accountID = regexp.MustCompile(`^[0-9]{12}$`)
	// The commercial AWS partition's region pattern in the pinned EC2 SDK.
	regionName = regexp.MustCompile(`^(us|eu|ap|sa|ca|me|af|il|mx)-[a-z0-9]+-[0-9]+$`)
	instanceID = regexp.MustCompile(`^i-([0-9a-f]{8}|[0-9a-f]{17})$`)
	rolePath   = regexp.MustCompile(`^role/([a-zA-Z0-9_+=,@.-]+/)*[a-zA-Z0-9_+=,@.-]+$`)
)

type Observer struct {
	tooling aws.Config
	sts     *sts.Client
}

func New(ctx context.Context, toolingAccount, region string) (*Observer, error) {
	if !accountID.MatchString(toolingAccount) || !regionName.MatchString(region) {
		return nil, errors.New("expected a twelve-digit tooling account and a commercial AWS region")
	}
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
	if err != nil {
		return nil, err
	}
	return newObserver(ctx, toolingAccount, cfg)
}

// Observations rely on the SDK's AWS endpoints, including when the operator
// has configured custom service endpoints for local development.
func identityClient(cfg aws.Config) *sts.Client {
	return sts.NewFromConfig(cfg, func(o *sts.Options) { o.BaseEndpoint = nil })
}

func newObserver(ctx context.Context, account string, cfg aws.Config) (*Observer, error) {
	client := identityClient(cfg)
	id, err := client.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return nil, fmt.Errorf("verify tooling caller identity: %w", err)
	}
	caller, err := arn.Parse(aws.ToString(id.Arn))
	if err != nil || caller.Partition != "aws" || caller.AccountID != account || aws.ToString(id.Account) != account {
		return nil, errors.New("caller is outside the registered tooling account")
	}
	return &Observer{cfg, client}, nil
}

// ValidateBinding checks the complete local binding before any credentials are loaded.
func ValidateBinding(account, region, roleARN, id string) error {
	role, err := arn.Parse(roleARN)
	if err != nil || !accountID.MatchString(account) || role.Partition != "aws" || role.Service != "iam" ||
		role.Region != "" || role.AccountID != account || !rolePath.MatchString(role.Resource) {
		return errors.New("verification role must be a commercial AWS IAM role in the expected workload account")
	}
	if !regionName.MatchString(region) || !instanceID.MatchString(id) {
		return errors.New("expected a commercial AWS region and an exact EC2 instance ID")
	}
	return nil
}

// Verify assumes exactly the supplied workload read role and returns the ARN of
// the one running instance confirmed by EC2 and the online Linux SSM agent.
func (o *Observer) Verify(ctx context.Context, account, region, roleARN, id string) (string, error) {
	if err := ValidateBinding(account, region, roleARN, id); err != nil {
		return "", err
	}
	const session = "jaws-verify-host"
	target := o.tooling
	target.Region = region
	// Even a broader role gets only these regional reads in this session. Both
	// Describe APIs require Resource "*"; their requests select the exact ID.
	const inspectionPolicy = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["ec2:DescribeInstances","ssm:DescribeInstanceInformation"],"Resource":"*","Condition":{"StringEquals":{"aws:RequestedRegion":%q}}}]}`
	target.Credentials = aws.NewCredentialsCache(stscreds.NewAssumeRoleProvider(o.sts, roleARN,
		func(o *stscreds.AssumeRoleOptions) {
			o.RoleSessionName = session
			o.Policy = aws.String(fmt.Sprintf(inspectionPolicy, region))
		}))
	caller, err := identityClient(target).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return "", fmt.Errorf("verify assumed workload identity: %w", err)
	}
	want := "arn:aws:sts::" + account + ":assumed-role/" + path.Base(roleARN) + "/" + session
	if aws.ToString(caller.Account) != account || aws.ToString(caller.Arn) != want {
		return "", errors.New("caller identity does not match the bound workload account and read role")
	}
	hosts, err := ec2.NewFromConfig(target, func(o *ec2.Options) { o.BaseEndpoint = nil }).DescribeInstances(ctx,
		&ec2.DescribeInstancesInput{InstanceIds: []string{id}})
	if err != nil {
		return "", fmt.Errorf("observe EC2 host: %w", err)
	}
	if aws.ToString(hosts.NextToken) != "" || len(hosts.Reservations) != 1 {
		return "", errors.New("expected exactly one EC2 reservation")
	}
	r := hosts.Reservations[0]
	if aws.ToString(r.OwnerId) != account || len(r.Instances) != 1 {
		return "", errors.New("expected one instance owned by the workload account")
	}
	host := r.Instances[0]
	if aws.ToString(host.InstanceId) != id || host.State == nil || host.State.Name != ec2types.InstanceStateNameRunning {
		return "", errors.New("EC2 did not confirm the bound instance is running")
	}
	nodes, err := ssm.NewFromConfig(target, func(o *ssm.Options) { o.BaseEndpoint = nil }).DescribeInstanceInformation(ctx,
		&ssm.DescribeInstanceInformationInput{Filters: []ssmtypes.InstanceInformationStringFilter{{Key: aws.String("InstanceIds"), Values: []string{id}}}})
	if err != nil {
		return "", fmt.Errorf("observe SSM managed node: %w", err)
	}
	if aws.ToString(nodes.NextToken) != "" || len(nodes.InstanceInformationList) != 1 {
		return "", errors.New("expected exactly one SSM managed node")
	}
	node := nodes.InstanceInformationList[0]
	if aws.ToString(node.InstanceId) != id || node.ResourceType != ssmtypes.ResourceTypeEc2Instance ||
		node.PlatformType != ssmtypes.PlatformTypeLinux || node.PingStatus != ssmtypes.PingStatusOnline {
		return "", errors.New("SSM did not confirm the bound EC2 instance is an online Linux managed node")
	}
	return "arn:aws:ec2:" + region + ":" + aws.ToString(r.OwnerId) + ":instance/" + aws.ToString(host.InstanceId), nil
}
