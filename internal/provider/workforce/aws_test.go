package workforce

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Jaws-Platform/core/internal/config"
	preview "github.com/Jaws-Platform/core/internal/workload/workforce"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
)

type awsReadFixture func(*http.Request) (*http.Response, error)

func (f awsReadFixture) Do(r *http.Request) (*http.Response, error) { return f(r) }

func TestObserveReadOnlyBindingAndOutsideVisibility(t *testing.T) {
	const (
		owner      = "101010101010"
		member     = "202020202020"
		group      = "group-1"
		instanceID = "ssoins-1010101010101111"
	)
	b := preview.Binding{
		OrganizationAlias: "example", OrganizationID: "o-1234567890", ManagementID: owner,
		ReaderRoleARN: "arn:aws:iam::" + owner + ":role/OwnerReview", Region: "us-east-1",
		InstanceARN: "arn:aws:sso:::instance/" + instanceID, StoreID: "d-1234567890",
		ManagedGroups: map[string]string{"team": group},
		PermissionSets: map[string]preview.PermissionBinding{"read_only": {
			ARN:  "arn:aws:sso:::permissionSet/" + instanceID + "/ps-1010101010101111",
			Name: "ReadOnlyAccess", SessionDuration: "PT4H", Owner: "v1",
		}},
	}
	policy := config.WorkforcePolicy{
		Accounts:      map[string]config.WorkforceAccount{"member": {ID: member}},
		Organizations: map[string]config.WorkforceScope{"example": {OUs: map[string]config.WorkforceScope{"Engineering": {Accounts: []string{"member"}}}}},
		ManagedGroups: map[string]config.ManagedGroup{"team": {DisplayName: "Engineering Team", Members: []string{"casey@example.com"}}},
	}
	arn := b.PermissionSets["read_only"].ARN
	role := "OwnerReview"
	for _, denyAppRead := range []bool{false, true} {
		var calls []string
		httpClient := awsReadFixture(func(r *http.Request) (*http.Response, error) {
			target := r.Header.Get("X-Amz-Target")
			if strings.HasPrefix(r.URL.Host, "sts.") {
				calls = append(calls, "GetCallerIdentity")
				payload := `<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><GetCallerIdentityResult><Arn>arn:aws:sts::` +
					owner + `:assumed-role/` + role + `/session</Arn><Account>` + owner +
					`</Account></GetCallerIdentityResult></GetCallerIdentityResponse>`
				return fakeResponse(200, "text/xml", payload), nil
			}
			op := target[strings.LastIndexByte(target, '.')+1:]
			calls = append(calls, op)
			var request map[string]string
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Fatal(err)
			}
			var body string
			switch op {
			case "DescribeOrganization":
				body = `{"Organization":{"Id":"` + b.OrganizationID + `","MasterAccountId":"` + owner + `"}}`
			case "ListRoots":
				body = `{"Roots":[{"Id":"r-0001"}]}`
			case "ListAccounts":
				if request["NextToken"] == "" {
					body = `{"Accounts":[],"NextToken":"page-2"}`
				} else {
					body = `{"Accounts":[{"Id":"` + member + `","State":"ACTIVE"},{"Id":"` + owner + `","State":"ACTIVE"}]}`
				}
			case "ListParents":
				if request["ChildId"] == member {
					body = `{"Parents":[{"Id":"ou-0001-00000001","Type":"ORGANIZATIONAL_UNIT"}]}`
				} else {
					body = `{"Parents":[{"Id":"r-0001","Type":"ROOT"}]}`
				}
			case "DescribeOrganizationalUnit":
				body = `{"OrganizationalUnit":{"Id":"ou-0001-00000001","Name":"Engineering"}}`
			case "ListOrganizationalUnitsForParent":
				body = `{"OrganizationalUnits":[{"Id":"ou-0001-00000001","Name":"Engineering"}]}`
			case "DescribeInstance":
				body = `{"InstanceArn":"` + b.InstanceARN + `","IdentityStoreId":"` + b.StoreID + `","OwnerAccountId":"` + owner + `","Status":"ACTIVE"}`
			case "DescribePermissionSet":
				body = `{"PermissionSet":{"PermissionSetArn":"` + arn + `","Name":"ReadOnlyAccess","SessionDuration":"PT4H"}}`
			case "ListManagedPoliciesInPermissionSet":
				body = `{"AttachedManagedPolicies":[{"Arn":"arn:aws:iam::aws:policy/ReadOnlyAccess"}]}`
			case "ListCustomerManagedPolicyReferencesInPermissionSet":
				body = `{"CustomerManagedPolicyReferences":[]}`
			case "GetPermissionsBoundaryForPermissionSet":
				return fakeResponse(400, "application/x-amz-json-1.1", `{"__type":"ResourceNotFoundException","Message":"No boundary"}`), nil
			case "GetInlinePolicyForPermissionSet":
				body = `{"InlinePolicy":"{\"Version\":\"2012-10-17\",\"Statement\":[{\"Effect\":\"Deny\",\"Action\":[\"kms:Decrypt\",\"secretsmanager:GetSecretValue\"],\"Resource\":\"*\"}]}"}`
			case "ListUsers":
				body = `{"Users":[{"UserId":"user-1","UserName":"casey@example.com","IdentityStoreId":"` + b.StoreID + `"}]}`
			case "ListGroups":
				body = `{"Groups":[{"GroupId":"` + group + `","DisplayName":"Engineering Team","IdentityStoreId":"` + b.StoreID + `"}]}`
			case "ListPermissionSetsProvisionedToAccount":
				body = `{"PermissionSets":[]}`
			case "ListAccountAssignments":
				if request["AccountId"] != member || request["PermissionSetArn"] != arn {
					t.Fatalf("unexpected account assignment query %+v", request)
				}
				body = `{"AccountAssignments":[]}`
			case "ListAccountAssignmentsForPrincipal":
				body = `{"AccountAssignments":[{"AccountId":"` + owner + `","PermissionSetArn":"` + arn + `","PrincipalId":"` + group + `","PrincipalType":"GROUP"}]}`
			case "ListApplicationAssignmentsForPrincipal":
				if denyAppRead {
					return fakeResponse(403, "application/x-amz-json-1.1", `{"__type":"AccessDeniedException","Message":"Denied"}`), nil
				}
				body = `{"ApplicationAssignments":[{"ApplicationArn":"arn:aws:sso::101010101010:application/example","PrincipalId":"` + group + `","PrincipalType":"GROUP"}]}`
			case "ListGroupMemberships":
				body = `{"GroupMemberships":[]}`
			default:
				t.Fatalf("unexpected AWS operation %q", target)
			}
			return fakeResponse(200, "application/x-amz-json-1.1", body), nil
		})
		cfg := aws.Config{Region: b.Region, HTTPClient: httpClient, Credentials: credentials.NewStaticCredentialsProvider("fake", "fake", "")}
		actual, err := Observe(t.Context(), cfg, b, policy)
		if err != nil {
			t.Fatal(err)
		}
		report, err := preview.Preview(policy, "revision", b, actual, "")
		if err != nil {
			t.Fatal(err)
		}
		review := report.ManagedGroups[0]
		if !review.RosterHold || len(review.Outside) != 1 || review.Outside[0].AccountID != owner ||
			(denyAppRead && len(review.Uncertainty) != 1) || (!denyAppRead && len(review.Applications) != 1) {
			t.Fatalf("invalid outside coverage %+v", review)
		}
		if len(actual.Accounts[member].Ancestors) != 2 || len(report.MembershipChanges) != 1 || len(report.AssignmentChanges) != 0 {
			t.Fatalf("invalid report %+v", report)
		}
		calls = nil
		role = "ProjectRole"
		if _, err := Observe(t.Context(), cfg, b, policy); err == nil || len(calls) != 1 || calls[0] != "GetCallerIdentity" {
			t.Fatalf("unauthorized caller got past STS: %v, calls %v", err, calls)
		}
		role = "OwnerReview"
	}
}

func fakeResponse(status int, contentType, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(strings.NewReader(body))}
}
