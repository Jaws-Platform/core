// Package awsorganization defines organization evidence shared by owner previews.
package awsorganization

import (
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws/arn"
)

type Snapshot struct {
	OrganizationID string
	ManagementID   string
	RootID         string
	AllFeatures    bool
	Accounts       map[string]Account
	OUs            map[string]OU
}

type Account struct {
	State string
	// Ancestors starts with the organization root and ends at the immediate parent.
	Ancestors []string
}

type OU struct {
	ParentID string
	Name     string
}

func VerifyAncestors(root string, ous map[string]OU, path []string) error {
	if len(path) == 0 || path[0] != root {
		return fmt.Errorf("account placement does not reach the verified organization root")
	}
	seen := map[string]bool{root: true}
	for i, id := range path[1:] {
		ou, found := ous[id]
		if seen[id] || !found || ou.Name == "" || ou.ParentID != path[i] {
			return fmt.Errorf("account placement has unverifiable OU parentage")
		}
		seen[id] = true
	}
	return nil
}

// AuthorizeReader compares a bound IAM role with the verified STS role session.
func AuthorizeReader(roleARN, caller string) error {
	role, _ := arn.Parse(roleARN)
	identity, err := arn.Parse(caller)
	name := role.Resource[strings.LastIndexByte(role.Resource, '/')+1:]
	parts := strings.Split(identity.Resource, "/")
	if err != nil || identity.Service != "sts" || identity.Region != "" || identity.Partition != role.Partition ||
		identity.AccountID != role.AccountID || len(parts) != 3 || parts[0] != "assumed-role" ||
		parts[1] != name || parts[2] == "" {
		return fmt.Errorf("AWS caller does not match the bound owner preview role")
	}
	return nil
}
