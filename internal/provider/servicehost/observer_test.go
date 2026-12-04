package servicehost

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
)

const (
	toolingAccount = "111111111111"
	workAccount    = "222222222222"
	readRole       = "arn:aws:iam::222222222222:role/ops/HostReader"
	hostID         = "i-0123456789abcdef0"
)

type transport func(*http.Request) (*http.Response, error)

func (fn transport) Do(req *http.Request) (*http.Response, error) { return fn(req) }

func TestVerifyObservedHost(t *testing.T) {
	t.Setenv("AWS_ENDPOINT_URL", "http://unused.invalid")
	t.Setenv("AWS_ENDPOINT_URL_EC2", "http://unused.invalid")
	getIdentity := func(account, arn string) string {
		return "<GetCallerIdentityResponse><GetCallerIdentityResult><Account>" + account + "</Account><Arn>" + arn + "</Arn></GetCallerIdentityResult></GetCallerIdentityResponse>"
	}
	const targetRole = "arn:aws:sts::222222222222:assumed-role/HostReader/jaws-verify-host"
	bodies := []string{
		getIdentity(toolingAccount, "arn:aws:iam::111111111111:user/operator"),
		"<AssumeRoleResponse><AssumeRoleResult><Credentials><AccessKeyId>WORKLOAD</AccessKeyId><SecretAccessKey>testing</SecretAccessKey><SessionToken>local</SessionToken><Expiration>2099-01-01T00:00:00Z</Expiration></Credentials></AssumeRoleResult></AssumeRoleResponse>",
		getIdentity(workAccount, targetRole),
		"<DescribeInstancesResponse><reservationSet><item><ownerId>222222222222</ownerId><instancesSet><item><instanceId>" + hostID + "</instanceId><instanceState><name>running</name></instanceState></item></instancesSet></item></reservationSet></DescribeInstancesResponse>",
		`{"InstanceInformationList":[{"InstanceId":"i-0123456789abcdef0","ResourceType":"EC2Instance","PlatformType":"Linux","PingStatus":"Online"}]}`,
	}
	actions := []string{"GetCallerIdentity", "AssumeRole", "GetCallerIdentity", "DescribeInstances", "AmazonSSM.DescribeInstanceInformation"}
	hosts := []string{"sts.us-west-2.amazonaws.com", "sts.us-west-2.amazonaws.com", "sts.eu-west-1.amazonaws.com", "ec2.eu-west-1.amazonaws.com", "ssm.eu-west-1.amazonaws.com"}
	for _, tc := range []struct {
		name   string
		call   int
		before string
		after  string
	}{
		{"ready", -1, "", ""},
		{"wrong tooling", 0, toolingAccount, "999999999999"},
		{"denied assumption", 1, "", ""},
		{"wrong workload", 2, workAccount, "999999999999"},
		{"wrong assumed role", 2, "/HostReader/", "/Other/"},
		{"wrong reservation owner", 3, workAccount, toolingAccount},
		{"wrong instance", 3, hostID, "i-00000000"},
		{"stopped", 3, "running", "stopped"},
		{"more reservations", 3, "</DescribeInstancesResponse>", "<nextToken>more</nextToken></DescribeInstancesResponse>"},
		{"empty SSM", 4, bodies[4], "{}"},
		{"wrong SSM node", 4, hostID, "i-00000000"},
		{"hybrid managed node", 4, "EC2Instance", "ManagedInstance"},
		{"non-Linux", 4, "Linux", "Windows"},
		{"offline", 4, "Online", "ConnectionLost"},
		{"more nodes", 4, `{"InstanceInformationList"`, `{"NextToken":"more","InstanceInformationList"`},
		{"SSM unavailable", 4, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			httpClient := transport(func(req *http.Request) (*http.Response, error) {
				i := calls
				calls++
				if i >= len(actions) || req.URL.Host != hosts[i] {
					t.Fatalf("unexpected request %d to %s", i+1, req.URL.Host)
				}
				key := "TOOLING"
				if i >= 2 {
					key = "WORKLOAD"
				}
				if req.Method != "POST" || !strings.Contains(req.Header.Get("Authorization"), "Credential="+key+"/") {
					t.Fatalf("wrong caller or HTTP method for %s", actions[i])
				}
				data, err := io.ReadAll(req.Body)
				if err != nil {
					t.Fatal(err)
				}
				if i == 4 {
					var filters map[string]any
					want := map[string]any{"Filters": []any{map[string]any{"Key": "InstanceIds", "Values": []any{hostID}}}}
					if req.Header.Get("X-Amz-Target") != actions[i] || json.Unmarshal(data, &filters) != nil || !reflect.DeepEqual(filters, want) {
						t.Fatalf("unbounded SSM request: %s", data)
					}
				} else {
					form, err := url.ParseQuery(string(data))
					if err != nil || form.Get("Action") != actions[i] {
						t.Fatalf("unexpected action: %s", data)
					}
					if i == 1 && (form.Get("RoleArn") != readRole || form.Get("RoleSessionName") != "jaws-verify-host") {
						t.Fatalf("unexpected role request: %s", data)
					}
					if i == 1 {
						var policy map[string]any
						want := map[string]any{"Version": "2012-10-17", "Statement": []any{map[string]any{
							"Effect": "Allow", "Resource": "*", "Action": []any{"ec2:DescribeInstances", "ssm:DescribeInstanceInformation"},
							"Condition": map[string]any{"StringEquals": map[string]any{"aws:RequestedRegion": "eu-west-1"}},
						}}}
						if json.Unmarshal([]byte(form.Get("Policy")), &policy) != nil || !reflect.DeepEqual(policy, want) {
							t.Fatalf("unexpected STS session policy: %s", form.Get("Policy"))
						}
					}
					if i == 3 && (form.Get("InstanceId.1") != hostID || len(form) != 3) {
						t.Fatalf("unbounded EC2 request: %s", data)
					}
				}
				status := http.StatusOK
				body := bodies[i]
				if i == tc.call {
					body = strings.Replace(body, tc.before, tc.after, 1)
					if tc.before == "" {
						status, body = http.StatusForbidden, ""
					}
				}
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			cfg := aws.Config{
				Region: "us-west-2", BaseEndpoint: aws.String("http://unused.invalid"), HTTPClient: httpClient,
				Credentials: credentials.NewStaticCredentialsProvider("TOOLING", "testing", ""),
				Retryer:     func() aws.Retryer { return aws.NopRetryer{} },
			}
			observer, err := newObserver(context.Background(), toolingAccount, cfg)
			got := ""
			if err == nil {
				got, err = observer.Verify(t.Context(), workAccount, "eu-west-1", readRole, hostID)
			}
			if tc.call >= 0 {
				if err == nil || got != "" || calls != tc.call+1 {
					t.Fatalf("expected hold after %s, ARN %q, error %v, %d calls", actions[tc.call], got, err, calls)
				}
			} else if err != nil || got != "arn:aws:ec2:eu-west-1:222222222222:instance/"+hostID || calls != len(actions) {
				t.Fatalf("unexpected observation: ARN %q, error %v, %d calls", got, err, calls)
			}
		})
	}
}

func TestValidateBinding(t *testing.T) {
	for _, args := range [][4]string{
		{toolingAccount, "us-east-1", readRole, hostID},
		{workAccount, "us-east-1", strings.Replace(readRole, ":iam:", ":sts:", 1), hostID},
		{workAccount, "us-east-1", strings.Replace(readRole, "arn:aws:", "arn:aws-us-gov:", 1), hostID},
		{workAccount, "us-east-1", readRole, "tag:example"},
		{workAccount, "us-gov-west-1", readRole, hostID},
		{workAccount, "cn-north-1", readRole, hostID},
		{workAccount, "us-iso-east-1", readRole, hostID},
		{workAccount, "eusc-de-east-1", readRole, hostID},
	} {
		if err := ValidateBinding(args[0], args[1], args[2], args[3]); err == nil {
			t.Errorf("accepted invalid binding: %v", args)
		}
	}
}
