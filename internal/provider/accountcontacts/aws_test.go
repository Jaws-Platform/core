package accountcontacts

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/workload/contacts"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
)

type readFixture func(*http.Request) (*http.Response, error)

func (f readFixture) Do(r *http.Request) (*http.Response, error) { return f(r) }

func TestOrganizationAndAccountReadPaths(t *testing.T) {
	const owner = "111111111111"
	const member = "222222222222"
	binding := contacts.Binding{
		OrganizationID: "o-1234567890", ManagementID: owner, Region: "us-east-1",
		ReaderRoleARN: "arn:aws:iam::" + owner + ":role/ContactReader",
		Accounts:      map[string]string{"owner": owner, "member": member},
	}
	policy := config.WorkforcePolicy{Accounts: map[string]config.WorkforceAccount{"owner": {ID: owner}, "member": {ID: member}}}
	for _, scenario := range []string{"valid", "project-role", "trusted-access-disabled", "read-denied", "wrong-alternate", "move-during-read", "member-drift"} {
		t.Run(scenario, func(t *testing.T) {
			binding := binding
			if scenario == "member-drift" {
				binding.Operation = &contacts.Authority{AccountID: member, Role: config.Security}
			}
			calls := map[string]int{}
			httpClient := readFixture(func(r *http.Request) (*http.Response, error) {
				response := func(status int, mime, body string) (*http.Response, error) {
					return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {mime}}, Body: io.NopCloser(strings.NewReader(body))}, nil
				}
				if strings.HasPrefix(r.URL.Host, "sts.") {
					role := "ContactReader"
					if scenario == "project-role" {
						role = "ProjectAuthor"
					}
					return response(200, "text/xml", `<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><GetCallerIdentityResult><Arn>arn:aws:sts::`+
						owner+`:assumed-role/`+role+`/test</Arn><Account>`+owner+`</Account></GetCallerIdentityResult></GetCallerIdentityResponse>`)
				}
				var input map[string]any
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
					t.Fatal(err)
				}
				target := r.Header.Get("X-Amz-Target")
				op := target[strings.LastIndexByte(target, '.')+1:]
				if op == "" {
					op = strings.TrimPrefix(r.URL.Path, "/")
				}
				calls[op]++
				mime, body := "application/x-amz-json-1.1", ""
				switch op {
				case "DescribeOrganization":
					body = `{"Organization":{"Id":"o-1234567890","MasterAccountId":"` + owner + `","FeatureSet":"ALL"}}`
				case "ListRoots":
					body = `{"Roots":[{"Id":"r-test"}]}`
				case "ListAccounts":
					body = `{"Accounts":[{"Id":"` + owner + `","State":"ACTIVE"},{"Id":"` + member + `","State":"ACTIVE"}]}`
					if scenario == "move-during-read" && calls[op] > 1 {
						body = `{"Accounts":[{"Id":"` + owner + `","State":"ACTIVE"}]}`
					}
				case "ListParents":
					body = `{"Parents":[{"Id":"r-test","Type":"ROOT"}]}`
				case "ListAWSServiceAccessForOrganization":
					body = `{"EnabledServicePrincipals":[{"ServicePrincipal":"account.amazonaws.com"}]}`
					if scenario == "trusted-access-disabled" {
						body = `{"EnabledServicePrincipals":[]}`
					}
				case "getContactInformation", "getAlternateContact":
					mime = "application/json"
					id, scoped := input["AccountId"]
					if scoped && id != member {
						t.Fatalf("incorrect explicit AccountId")
					}
					if scoped {
						calls["member"]++
					} else {
						calls["owner"]++
					}
					if op == "getContactInformation" {
						body = `{"ContactInformation":{"FullName":"Example","PhoneNumber":"+12025550101","City":"Example","AddressLine1":"1 Example","PostalCode":"80202","CountryCode":"US","StateOrRegion":"CO"}}`
						break
					}
					if scenario == "read-denied" {
						return response(403, mime, `{"__type":"AccessDeniedException","message":"must stay private"}`)
					}
					kind, ok := input["AlternateContactType"].(string)
					if !ok || (kind != "BILLING" && kind != "SECURITY" && kind != "OPERATIONS") {
						t.Fatal("incorrect alternate type in request")
					}
					if kind == "OPERATIONS" {
						return response(404, mime, `{"__type":"ResourceNotFoundException","message":"missing alternate contact"}`)
					}
					if scenario == "wrong-alternate" {
						kind = "OPERATIONS"
					}
					body = fmt.Sprintf(`{"AlternateContact":{"AlternateContactType":%q,"Name":"Example","Title":"Contact","EmailAddress":"team@example.org","PhoneNumber":"+12025550101"}}`, kind)
					if scenario == "member-drift" && scoped && calls["member"] > 4 && kind == "SECURITY" {
						body = strings.Replace(body, `"Title":"Contact"`, `"Title":"Drift"`, 1)
					}
				default:
					t.Fatalf("unexpected API operation %q", op)
				}
				return response(200, mime, body)
			})
			cfg := aws.Config{Region: binding.Region, HTTPClient: httpClient, Credentials: credentials.NewStaticCredentialsProvider("test", "test", "")}
			_, observed, err := Observe(t.Context(), cfg, binding, policy)
			if scenario != "valid" {
				if err == nil || observed != nil || strings.Contains(err.Error(), "must stay private") {
					t.Fatalf("expected a redacted, closed failure, got %v", err)
				}
				if (scenario == "project-role" && len(calls) != 0) || (scenario == "trusted-access-disabled" && calls["member"]+calls["owner"] != 0) {
					t.Fatal("contact observation started before authorization or trusted access")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if calls["member"] != 4 || calls["owner"] != 4 || calls["ListParents"] != 4 {
				t.Fatalf("want both read paths and a post-read ancestry check, got %v", calls)
			}
			absent, ok := observed[member][config.Operations]
			if len(observed[owner]) != 4 || len(observed[member]) != 4 || !ok || absent != nil {
				t.Fatal("missing confirmed contact observations")
			}
		})
	}
}
