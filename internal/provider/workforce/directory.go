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
	idtypes "github.com/aws/aws-sdk-go-v2/service/identitystore/types"
)

func (c clients) directory(ctx context.Context, actual *preview.Snapshot) error {
	store := &actual.StoreID
	users, err := collect(ctx, "list identity store users", identitystore.NewListUsersPaginator(c.store, &identitystore.ListUsersInput{IdentityStoreId: store}),
		func(p *identitystore.ListUsersOutput) []idtypes.User { return p.Users })
	if err != nil {
		return err
	}
	actual.Users = map[string]preview.User{}
	for _, user := range users {
		id, name := aws.ToString(user.UserId), aws.ToString(user.UserName)
		if _, seen := actual.Users[id]; seen || id == "" || name == "" || aws.ToString(user.IdentityStoreId) != *store {
			return fmt.Errorf("unexpected identity store user response")
		}
		actual.Users[id] = preview.User{Username: name}
	}
	groups, err := collect(ctx, "list identity store groups", identitystore.NewListGroupsPaginator(c.store, &identitystore.ListGroupsInput{IdentityStoreId: store}),
		func(p *identitystore.ListGroupsOutput) []idtypes.Group { return p.Groups })
	if err != nil {
		return err
	}
	actual.Groups = map[string]preview.Group{}
	for _, group := range groups {
		id, name := aws.ToString(group.GroupId), aws.ToString(group.DisplayName)
		if _, seen := actual.Groups[id]; seen || id == "" || name == "" || aws.ToString(group.IdentityStoreId) != *store {
			return fmt.Errorf("unexpected identity store group response")
		}
		actual.Groups[id] = preview.Group{DisplayName: name, External: len(group.ExternalIds) > 0}
	}
	return nil
}

func (c clients) rosters(ctx context.Context, policy config.WorkforcePolicy, actual *preview.Snapshot) error {
	needed := map[string]bool{}
	names := map[string]bool{}
	for _, assignment := range actual.Assignments {
		if assignment.Type == preview.GroupPrincipal {
			needed[assignment.ID] = true
		}
	}
	recordGroups := func(access map[string]config.AccessGrant) {
		for _, grant := range access {
			for _, name := range grant.Groups {
				names[name] = true
			}
		}
	}
	var visit func(config.WorkforceScope)
	visit = func(scope config.WorkforceScope) {
		recordGroups(scope.Access)
		for _, child := range scope.OUs {
			visit(child)
		}
	}
	for _, scope := range policy.Organizations {
		visit(scope)
	}
	for _, acct := range policy.Accounts {
		recordGroups(acct.Access)
	}
	for _, managed := range policy.ManagedGroups {
		names[managed.DisplayName] = true
	}
	for id, group := range actual.Groups {
		if names[group.DisplayName] {
			needed[id] = true
		}
	}
	for _, id := range slices.Sorted(maps.Keys(needed)) {
		group, ok := actual.Groups[id]
		if !ok {
			return fmt.Errorf("group assignment refers to an unverified identity %q", id)
		}
		members, err := collect(ctx, "list direct group memberships", identitystore.NewListGroupMembershipsPaginator(c.store,
			&identitystore.ListGroupMembershipsInput{IdentityStoreId: &actual.StoreID, GroupId: &id}),
			func(p *identitystore.ListGroupMembershipsOutput) []idtypes.GroupMembership { return p.GroupMemberships })
		if err != nil {
			return fmt.Errorf("verify roster for %q: %w", group.DisplayName, err)
		}
		group.Members = map[string]string{}
		for _, member := range members {
			user, direct := member.MemberId.(*idtypes.MemberIdMemberUserId)
			if !direct || aws.ToString(member.GroupId) != id || aws.ToString(member.IdentityStoreId) != actual.StoreID ||
				aws.ToString(member.MembershipId) == "" {
				return fmt.Errorf("unexpected direct membership in group %q", group.DisplayName)
			}
			if _, ok := actual.Users[user.Value]; !ok || group.Members[user.Value] != "" {
				return fmt.Errorf("unverified or duplicate member in group %q", group.DisplayName)
			}
			group.Members[user.Value] = *member.MembershipId
		}
		actual.Groups[id] = group
	}
	return nil
}
