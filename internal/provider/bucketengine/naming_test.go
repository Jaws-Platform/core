package bucketengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func fixtureConfig(send transport) aws.Config {
	return aws.Config{Region: "us-west-2", Credentials: credentials.NewStaticCredentialsProvider("fixture", "fixture", ""), HTTPClient: send, RetryMaxAttempts: 1}
}

func TestGlobalNameObservation(t *testing.T) {
	i := testIntent()
	i.PhysicalName = "finance-results"
	for _, tc := range []struct {
		name             string
		head, version    int
		code             string
		taken, uncertain bool
	}{
		{"bucket in different region", 200, 0, "", true, false},
		{"unavailable to role", 403, 0, "", false, true},
		{"redirect", 301, 0, "", false, true},
		{"server failure", 500, 0, "", false, true},
		{"explicit absence", 404, 404, "NoSuchBucket", false, false},
		{"bare 404 twice", 404, 404, "", false, true},
		{"access denied on confirmation", 404, 403, "AccessDenied", false, true},
		{"appeared during confirmation", 404, 200, "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			cfg := fixtureConfig(func(r *http.Request) (*http.Response, error) {
				calls++
				if !strings.HasPrefix(r.URL.Host, i.PhysicalName+".s3.") || r.Header.Get("Authorization") == "" {
					t.Fatal(r.URL)
				}
				if r.Method == "HEAD" && calls == 1 {
					if r.Header.Get("X-Amz-Expected-Bucket-Owner") != "" {
						t.Fatal("global probe limited to bound owner")
					}
					res := response(tc.head, "")
					if tc.head != 301 {
						res.Header.Set("x-amz-bucket-region", "eu-west-1")
					}
					return res, nil
				}
				if tc.version == 0 || calls != 2 || r.Method != "GET" || !r.URL.Query().Has("versioning") || r.Header.Get("X-Amz-Expected-Bucket-Owner") != i.Account {
					t.Fatalf("unexpected confirmation %s %s", r.Method, r.URL)
				}
				if tc.version == 200 {
					return response(200, "<VersioningConfiguration/>"), nil
				}
				return response(tc.version, "<Error><Code>"+tc.code+"</Code></Error>"), nil
			})
			taken, err := nameTaken(context.Background(), s3.NewFromConfig(cfg), i)
			if taken != tc.taken || (err != nil) != tc.uncertain || (calls == 2) != (tc.version != 0) {
				t.Fatalf("taken=%v, err=%v, calls=%d", taken, err, calls)
			}
		})
	}
}

func TestRegionalRedirectNeedsSuccessfulSignedConfirmation(t *testing.T) {
	i := testIntent()
	for _, status := range []int{200, 403, 404} {
		calls := 0
		cfg := fixtureConfig(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.Method != "HEAD" || r.Header.Get("Authorization") == "" {
				t.Fatalf("unexpected probe: %s", r.URL)
			}
			if calls == 1 {
				got := response(301, "")
				got.Header.Set("x-amz-bucket-region", "eu-west-1")
				return got, nil
			}
			if r.URL.Host != i.PhysicalName+".s3.eu-west-1.amazonaws.com" || calls != 2 {
				t.Fatal(r.URL)
			}
			return response(status, ""), nil
		})
		taken, err := nameTaken(context.Background(), s3.NewFromConfig(cfg), i)
		if calls != 2 || taken != (status == 200) || (err != nil) != (status != 200) {
			t.Fatalf("status %d: taken=%v err=%v calls=%d", status, taken, err, calls)
		}
	}
}

func TestWorkloadAccountVerifiedBeforeProbe(t *testing.T) {
	i := testIntent()
	tooling := "444455556666"
	for _, target := range []string{i.Account, "777788889999"} {
		calls := 0
		cfg := fixtureConfig(func(r *http.Request) (*http.Response, error) {
			calls++
			if !strings.HasPrefix(r.URL.Host, "sts.") {
				t.Fatalf("before account verification: %s", r.URL)
			}
			if err := r.ParseForm(); err != nil {
				return nil, err
			}
			switch r.Form.Get("Action") {
			case "GetCallerIdentity":
				account := tooling
				if strings.Contains(r.Header.Get("Authorization"), "Credential=targetfixture/") {
					account = target
				}
				return response(200, "<GetCallerIdentityResponse><GetCallerIdentityResult><Account>"+account+"</Account></GetCallerIdentityResult></GetCallerIdentityResponse>"), nil
			case "AssumeRole":
				if r.Form.Get("RoleArn") != i.ProvisionRole || r.Form.Get("RoleSessionName") != "jaws-"+i.BindingID {
					t.Fatal(r.Form)
				}
				return response(200, "<AssumeRoleResponse><AssumeRoleResult><Credentials><AccessKeyId>targetfixture</AccessKeyId><SecretAccessKey>fixture</SecretAccessKey><SessionToken>fixture</SessionToken><Expiration>2099-01-01T00:00:00Z</Expiration></Credentials></AssumeRoleResult></AssumeRoleResponse>"), nil
			default:
				t.Fatal(r.Form)
				return nil, nil
			}
		})
		engine := Engine{cfg: Config{ToolingAccount: tooling}}
		c, err := engine.connectWithConfig(context.Background(), i, cfg)
		if (err == nil) != (target == i.Account) || (c.bucket != nil) != (target == i.Account) || calls != 3 {
			t.Fatalf("account=%s calls=%d error=%v", target, calls, err)
		}
	}
}

func TestKnownCreateCollisionDiagnostic(t *testing.T) {
	// Produced by the pinned OpenTofu and provider against an S3 fixture.
	summary := "creating S3 Bucket (finance-results): operation error S3: CreateBucket, https response error StatusCode: 409, RequestID: EXAMPLEREQUEST, HostID: exampleHostID=, BucketAlreadyExists: The requested bucket name is not available."
	row := func(address, summary string) []byte {
		b, _ := json.Marshal(map[string]any{"type": "diagnostic", "diagnostic": map[string]string{"severity": "error", "address": address, "summary": summary}})
		return b
	}
	for _, tc := range []struct {
		name               string
		output             []byte
		creating, conflict bool
	}{
		{"verified S3 conflict", row(addresses[0], summary), true, true},
		{"different operation", row(addresses[0], summary), false, false},
		{"wrong bucket", row(addresses[0], strings.ReplaceAll(summary, "finance-results", "results")), true, false},
		{"wrong resource", row(addresses[1], summary), true, false},
		{"untyped 409", row(addresses[0], strings.ReplaceAll(summary, "BucketAlreadyExists", "OperationAborted")), true, false},
		{"possibly our earlier create", row(addresses[0], strings.ReplaceAll(summary, "BucketAlreadyExists", "BucketAlreadyOwnedByYou")), true, false},
		{"another state error", append(row(addresses[0], summary), row("", "error saving state")...), true, false},
		{"truncated output", append(row(addresses[0], summary), '{'), true, false},
		{"lost response", nil, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := rootLayout.applyError(tc.output, errors.New("exit 1"), "finance-results", tc.creating)
			if err == nil || errors.Is(err, ErrNameTaken) != tc.conflict {
				t.Fatal(err)
			}
		})
	}
}

func TestRecordedStateAndLockTargets(t *testing.T) {
	e := Engine{cfg: Config{StateBucket: "new-state", StateRegion: "us-west-2", ToolingAccount: "444455556666"}}
	saved, err := e.WithBackend("old-state", "us-east-1", "", false)
	if err != nil {
		t.Fatal(err)
	}
	i := testIntent()
	i.StateKey = "jaws/private-bucket/" + i.PhysicalName + "/" + i.BindingID + ".tfstate"
	init, err := saved.backendArgs(i)
	if err != nil || !slices.Contains(init, "-backend-config=bucket=old-state") || !slices.Contains(init, "-backend-config=region=us-east-1") || !slices.Contains(init, "-backend-config=key="+i.StateKey) || e.cfg.StateBucket != "new-state" {
		t.Fatalf("init=%v err=%v", init, err)
	}
	if !strings.Contains(string(module), "use_lockfile = true") {
		t.Fatal("S3 lock disabled")
	}
	for _, unsafe := range []string{"", "../" + i.BindingID + ".tfstate", "a/../" + i.BindingID + ".tfstate", "a/other.tfstate", "/a/" + i.BindingID + ".tfstate"} {
		i.StateKey = unsafe
		if _, err := saved.backendArgs(i); err == nil {
			t.Errorf("accepted %q", unsafe)
		}
	}
}

func TestVerifyCollisionRequiresEmptyStateAndCompleteAccountListing(t *testing.T) {
	if err := rootLayout.checkEmptyState([]byte(`{"format_version":"1.0"}`)); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"", `{"format_version":"2.0"}`, `{"format_version":"1.0","values":{"root_module":{"resources":[{}]}}}`, `{"format_version":"1.0","values":{"root_module":{"child_modules":[{}]}}}`} {
		if rootLayout.checkEmptyState([]byte(d)) == nil {
			t.Fatal(d)
		}
	}
	for _, tc := range []struct {
		name             string
		owned, uncertain bool
	}{
		{"exact match on second page", true, false}, {"all pages exclude name", false, false}, {"second page denied", false, true}, {"missing prefix echo", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			cfg := fixtureConfig(func(r *http.Request) (*http.Response, error) {
				calls++
				q := r.URL.Query()
				if q.Get("prefix") != "finance-results" || q.Get("max-buckets") != "100" || q.Has("bucket-region") || (q.Get("continuation-token") == "next") != (calls == 2) {
					t.Fatal(r.URL)
				}
				prefix := "<Prefix>finance-results</Prefix>"
				if tc.name == "missing prefix echo" {
					prefix = ""
				}
				tail := "<ContinuationToken>next</ContinuationToken>"
				items := "<Bucket><Name>finance-results-data</Name></Bucket>"
				if calls == 2 {
					tail = ""
					if tc.name == "second page denied" {
						return response(403, "<Error><Code>AccessDenied</Code></Error>"), nil
					}
					if tc.owned {
						items = "<Bucket><Name>finance-results</Name></Bucket>"
					}
				}
				return response(200, fmt.Sprintf("<ListAllMyBucketsResult>%s<Owner><ID>example</ID></Owner><Buckets>%s</Buckets>%s</ListAllMyBucketsResult>", prefix, items, tail)), nil
			})
			owned, err := accountOwns(context.Background(), s3.NewFromConfig(cfg), "finance-results")
			if owned != tc.owned || (err != nil) != tc.uncertain || (calls == 1) != (tc.name == "missing prefix echo") {
				t.Fatalf("owned=%v err=%v calls=%d", owned, err, calls)
			}
		})
	}
}
