// Package workforce compares a verified AWS observation to platform owner intent.
package workforce

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws/arn"
)

type Binding struct {
	OrganizationAlias string                       `json:"organization_alias,omitempty"`
	OrganizationID    string                       `json:"organization_id"`
	ManagementID      string                       `json:"management_account_id"`
	Region            string                       `json:"region"`
	InstanceARN       string                       `json:"instance_arn"`
	StoreID           string                       `json:"identity_store_id"`
	ReaderRoleARN     string                       `json:"reader_role_arn"`
	PermissionSets    map[string]PermissionBinding `json:"permission_sets"`
	Users             map[string]string            `json:"user_ids,omitempty"`
	Groups            map[string]string            `json:"group_ids,omitempty"`
	ManagedGroups     map[string]string            `json:"native_managed_group_ids,omitempty"`
	Assignments       []RecordedAssignment         `json:"assignment_ownership,omitempty"`
}

type PermissionBinding struct {
	ARN             string `json:"arn"`
	Name            string `json:"name"`
	SessionDuration string `json:"session_duration"`
	Owner           string `json:"owner"`
}

type RecordedAssignment struct {
	AssignmentKey
	Owner   string   `json:"owner"`
	Sources []Source `json:"sources,omitempty"`
}

type PrincipalKey struct {
	Type string `json:"principal_type"`
	ID   string `json:"principal_id"`
}

type AssignmentKey struct {
	AccountID     string `json:"account_id"`
	PermissionARN string `json:"permission_set_arn"`
	PrincipalKey
}

type Source struct {
	Scope string   `json:"scope"`
	Alias string   `json:"alias"`
	OU    []string `json:"ou_path,omitempty"`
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

type User struct {
	Username string
}

type Group struct {
	DisplayName string
	External    bool
	// Members maps stable user ID to stable direct membership ID.
	Members map[string]string
}

type Snapshot struct {
	OrganizationID string
	ManagementID   string
	InstanceARN    string
	StoreID        string
	RootID         string
	Accounts       map[string]Account
	OUs            map[string]OU
	Users          map[string]User
	Groups         map[string]Group
	PermissionSets map[string]PermissionBinding
	Assignments    []AssignmentKey
	Applications   map[string][]string
	Uncertainty    map[string][]string
}

const (
	UserPrincipal  = "USER"
	GroupPrincipal = "GROUP"
	JawsOwner      = "jaws"
	V1Owner        = "v1"
	ExternalOwner  = "external"
)

var (
	accountID = regexp.MustCompile(`^[0-9]{12}$`)
	orgID     = regexp.MustCompile(`^o-[a-z0-9]{10,32}$`)
)

func (b Binding) Validate() error {
	instance, err := arn.Parse(b.InstanceARN)
	if err != nil || instance.Service != "sso" || !strings.HasPrefix(instance.Resource, "instance/ssoins-") || instance.AccountID != "" || instance.Region != "" {
		return fmt.Errorf("bind an organization Identity Center instance ARN")
	}
	role, err := arn.Parse(b.ReaderRoleARN)
	if err != nil || role.Partition != instance.Partition || role.Service != "iam" || role.Region != "" ||
		role.AccountID != b.ManagementID || !strings.HasPrefix(role.Resource, "role/") || strings.HasSuffix(role.Resource, "/") {
		return fmt.Errorf("bind an owner-authorized read-only IAM role in the management account")
	}
	if !accountID.MatchString(b.ManagementID) || !orgID.MatchString(b.OrganizationID) || b.Region == "" || b.StoreID == "" {
		return fmt.Errorf("bind the organization, management account, Identity Center region and identity store")
	}

	permissionARNs := map[string]bool{}
	for label, set := range b.PermissionSets {
		if (label != "read_only" && label != "administrator") || set.Name == "" || set.SessionDuration == "" ||
			!validOwner(set.Owner) || !b.containsPermission(set.ARN) || permissionARNs[set.ARN] {
			return fmt.Errorf("invalid or competing permission set binding for %q", label)
		}
		permissionARNs[set.ARN] = true
	}
	for _, names := range []map[string]string{b.Users, b.Groups, b.ManagedGroups} {
		ids := map[string]string{}
		for name, id := range names {
			if previous, exists := ids[id]; name == "" || id == "" || exists {
				return fmt.Errorf("invalid or competing identity binding for %q and %q", name, previous)
			}
			ids[id] = name
		}
	}
	keys := map[AssignmentKey]bool{}
	for _, assignment := range b.Assignments {
		if !accountID.MatchString(assignment.AccountID) || !b.containsPermission(assignment.PermissionARN) ||
			(assignment.Type != UserPrincipal && assignment.Type != GroupPrincipal) || assignment.ID == "" ||
			!validOwner(assignment.Owner) || keys[assignment.AssignmentKey] {
			return fmt.Errorf("invalid or competing AWS assignment ownership for %+v", assignment.AssignmentKey)
		}
		keys[assignment.AssignmentKey] = true
	}
	return nil
}

func (b Binding) containsPermission(value string) bool {
	instance, _ := arn.Parse(b.InstanceARN)
	set, err := arn.Parse(value)
	_, id, _ := strings.Cut(instance.Resource, "/")
	prefix := "permissionSet/" + id + "/ps-"
	return err == nil && set.Partition == instance.Partition && set.Service == "sso" &&
		set.AccountID == "" && set.Region == "" && strings.HasPrefix(set.Resource, prefix) &&
		len(set.Resource) > len(prefix) && !strings.Contains(set.Resource[len(prefix):], "/")
}

func validOwner(owner string) bool {
	return owner == JawsOwner || owner == V1Owner || owner == ExternalOwner
}

// AuthorizeReader checks the STS identity before reading organization or directory data.
func (b Binding) AuthorizeReader(caller string) error {
	role, _ := arn.Parse(b.ReaderRoleARN)
	identity, err := arn.Parse(caller)
	name := role.Resource[strings.LastIndexByte(role.Resource, '/')+1:]
	parts := strings.Split(identity.Resource, "/")
	if err != nil || identity.Service != "sts" || identity.Partition != role.Partition ||
		identity.AccountID != b.ManagementID || len(parts) != 3 || parts[0] != "assumed-role" ||
		parts[1] != name || parts[2] == "" {
		return fmt.Errorf("AWS caller does not match the bound owner preview role")
	}
	return nil
}
