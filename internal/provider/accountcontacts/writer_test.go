package accountcontacts

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/workload/contacts"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
)

func TestMemberContactWriter(t *testing.T) {
	const owner = "111111111111"
	const member = "222222222222"
	for _, scenario := range []string{"security", "billing", "operations", "primary", "retryable-error", "project", "management", "wrong-account"} {
		t.Run(scenario, func(t *testing.T) {
			a := &contacts.Authority{AccountID: member, Role: config.Security, WriterRoleARN: "arn:aws:iam::111111111111:role/Writer", PreviousOwner: "none", ExclusiveWriter: strings.Repeat("a", 64), Recovery: strings.Repeat("b", 64)}
			b := contacts.Binding{
				OrganizationID: "o-1234567890", ManagementID: owner, Region: "us-east-1", Accounts: map[string]string{"owner": owner, "member": member},
				ReaderRoleARN: "arn:aws:iam::111111111111:role/Reader", Operation: a,
			}
			fields := config.ContactFields{"name": "Example", "email": "team@example.org", "title": "Lead", "phone": "+12025550101"}
			if scenario == "management" {
				a.AccountID = owner
			}
			if scenario == "billing" || scenario == "operations" {
				a.Role = config.ContactRole(scenario)
			}
			want := map[string]any{"AccountId": member, "AlternateContactType": strings.ToUpper(string(a.Role)), "Name": "Example", "Title": "Lead", "EmailAddress": "team@example.org", "PhoneNumber": "+12025550101"}
			op := "/putAlternateContact"
			if scenario == "primary" {
				a.Role = config.Primary
				op = "/putContactInformation"
				fields = config.ContactFields{"full_name": "Example", "phone": "+12025550100", "company_name": "Company", "website_url": "https://example.org", "address.line1": "1 Example", "address.line3": "Office", "address.city": "Denver", "address.postal_code": "80202", "address.country_code": "US", "address.state_or_region": "CO", "address.district_or_county": "Denver"}
				want = map[string]any{"AccountId": member, "ContactInformation": map[string]any{
					"FullName": "Example", "PhoneNumber": "+12025550100", "CompanyName": "Company", "WebsiteUrl": "https://example.org", "AddressLine1": "1 Example", "AddressLine3": "Office", "City": "Denver", "PostalCode": "80202", "CountryCode": "US", "StateOrRegion": "CO", "DistrictOrCounty": "Denver",
				}}
			}
			calls := 0
			httpClient := readFixture(func(r *http.Request) (*http.Response, error) {
				response := func(status int, mime, body string) (*http.Response, error) {
					return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {mime}}, Body: io.NopCloser(strings.NewReader(body))}, nil
				}
				if strings.HasPrefix(r.URL.Host, "sts.") {
					role, id := "Writer", owner
					if scenario == "project" {
						role = "ProjectAuthor"
					}
					if scenario == "wrong-account" {
						id = member
					}
					return response(200, "text/xml", `<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><GetCallerIdentityResult><Arn>arn:aws:sts::`+id+`:assumed-role/`+role+`/test</Arn><Account>`+id+`</Account></GetCallerIdentityResult></GetCallerIdentityResponse>`)
				}
				calls++
				var got map[string]any
				if r.URL.Path != op || json.NewDecoder(r.Body).Decode(&got) != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("unexpected operation or payload: %s %v", r.URL.Path, got)
				}
				if scenario == "retryable-error" {
					return response(500, "application/json", `{"__type":"InternalServerException","message":"must stay private"}`)
				}
				return response(200, "application/json", "{}")
			})
			cfg := aws.Config{Region: b.Region, HTTPClient: httpClient, Credentials: credentials.NewStaticCredentialsProvider("test", "test", "")}
			put, err := OpenWriter(t.Context(), cfg, b)
			if scenario == "project" || scenario == "management" || scenario == "wrong-account" {
				if err == nil || put != nil || calls != 0 {
					t.Fatal("unauthorized writer")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			err = put(t.Context(), fields)
			if calls != 1 || (err != nil) != (scenario == "retryable-error") || (err != nil && strings.Contains(err.Error(), "must stay private")) {
				t.Fatalf("calls %d, err %v", calls, err)
			}
		})
	}
}
