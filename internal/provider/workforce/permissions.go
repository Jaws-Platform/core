package workforce

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	preview "github.com/Jaws-Platform/core/internal/workload/workforce"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/aws/aws-sdk-go-v2/service/ssoadmin"
	ssotypes "github.com/aws/aws-sdk-go-v2/service/ssoadmin/types"
)

func (c clients) permissionSets(ctx context.Context, b preview.Binding) (map[string]preview.PermissionBinding, error) {
	sets := map[string]preview.PermissionBinding{}
	instance, _ := arn.Parse(b.InstanceARN)
	for _, label := range slices.Sorted(maps.Keys(b.PermissionSets)) {
		bound := b.PermissionSets[label]
		describe := &ssoadmin.DescribePermissionSetInput{InstanceArn: &b.InstanceARN, PermissionSetArn: &bound.ARN}
		actual, err := c.sso.DescribePermissionSet(ctx, describe)
		if err != nil {
			return nil, fmt.Errorf("verify permission set %q (a missing set requires owner-reviewed bootstrap): %w", label, err)
		}
		set := actual.PermissionSet
		if set == nil || aws.ToString(set.PermissionSetArn) != bound.ARN || aws.ToString(set.Name) != bound.Name ||
			aws.ToString(set.SessionDuration) != bound.SessionDuration {
			return nil, fmt.Errorf("permission set %q does not match the bound ARN, name or session duration", label)
		}
		if err := c.verifyPolicies(ctx, b.InstanceARN, bound.ARN, label, instance.Partition); err != nil {
			return nil, fmt.Errorf("verify permission set %q policies: %w", label, err)
		}
		sets[label] = bound
	}
	return sets, nil
}

func (c clients) verifyPolicies(ctx context.Context, instance, permission, label, partition string) error {
	managed, err := collect(ctx, "list AWS managed policies", ssoadmin.NewListManagedPoliciesInPermissionSetPaginator(c.sso,
		&ssoadmin.ListManagedPoliciesInPermissionSetInput{InstanceArn: &instance, PermissionSetArn: &permission}),
		func(p *ssoadmin.ListManagedPoliciesInPermissionSetOutput) []ssotypes.AttachedManagedPolicy {
			return p.AttachedManagedPolicies
		})
	if err != nil {
		return err
	}
	expected := "AdministratorAccess"
	if label == "read_only" {
		expected = "ReadOnlyAccess"
	}
	if len(managed) != 1 || aws.ToString(managed[0].Arn) != "arn:"+partition+":iam::aws:policy/"+expected {
		return fmt.Errorf("expected exactly the AWS-managed %s policy", expected)
	}
	customer, err := collect(ctx, "list customer-managed policies", ssoadmin.NewListCustomerManagedPolicyReferencesInPermissionSetPaginator(c.sso,
		&ssoadmin.ListCustomerManagedPolicyReferencesInPermissionSetInput{InstanceArn: &instance, PermissionSetArn: &permission}),
		func(p *ssoadmin.ListCustomerManagedPolicyReferencesInPermissionSetOutput) []ssotypes.CustomerManagedPolicyReference {
			return p.CustomerManagedPolicyReferences
		})
	if err != nil {
		return err
	}
	if len(customer) != 0 {
		return fmt.Errorf("unexpected customer-managed policies")
	}
	boundary, err := c.sso.GetPermissionsBoundaryForPermissionSet(ctx,
		&ssoadmin.GetPermissionsBoundaryForPermissionSetInput{InstanceArn: &instance, PermissionSetArn: &permission})
	var missing *ssotypes.ResourceNotFoundException
	if err != nil && !errors.As(err, &missing) {
		return fmt.Errorf("read permissions boundary: %w", err)
	}
	if boundary != nil && boundary.PermissionsBoundary != nil {
		return fmt.Errorf("unexpected permissions boundary")
	}
	inline, err := c.sso.GetInlinePolicyForPermissionSet(ctx,
		&ssoadmin.GetInlinePolicyForPermissionSetInput{InstanceArn: &instance, PermissionSetArn: &permission})
	if err != nil {
		return fmt.Errorf("read inline policy: %w", err)
	}
	policy := strings.TrimSpace(aws.ToString(inline.InlinePolicy))
	if label == "read_only" {
		if !standardReadOnlyDeny(policy) {
			return fmt.Errorf("expected unconditional denies for secretsmanager:GetSecretValue and kms:Decrypt")
		}
	} else if policy != "" {
		return fmt.Errorf("unexpected administrator inline policy")
	}
	return nil
}

type policyStrings []string

func (s *policyStrings) UnmarshalJSON(raw []byte) error {
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		*s = []string{single}
		return nil
	}
	return json.Unmarshal(raw, (*[]string)(s))
}

func standardReadOnlyDeny(policy string) bool {
	var body struct {
		Version   string
		Statement []struct {
			Sid      string
			Effect   string
			Action   policyStrings
			Resource policyStrings
		}
	}
	dec := json.NewDecoder(strings.NewReader(policy))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || body.Version != "2012-10-17" {
		return false
	}
	if _, err := dec.Token(); err != io.EOF {
		return false
	}
	actions := map[string]bool{}
	for _, statement := range body.Statement {
		if statement.Effect != "Deny" || !slices.Equal(statement.Resource, []string{"*"}) || len(statement.Action) == 0 {
			return false
		}
		for _, action := range statement.Action {
			actions[strings.ToLower(action)] = true
		}
	}
	return len(actions) == 2 && actions["secretsmanager:getsecretvalue"] && actions["kms:decrypt"]
}
