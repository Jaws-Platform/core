package bucketengine

import (
	"context"

	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func testIntent() Intent {
	return Intent{
		BindingID: "01010101010101010101010101010101", PhysicalName: "jaws-example-bucket",
		Account: "111122223333", Region: "us-west-2", ProvisionRole: "arn:aws:iam::111122223333:role/provision",
		DataRole: "arn:aws:iam::111122223333:role/importer", RecoveryRole: "arn:aws:iam::444455556666:role/recovery", Prefix: "datasets/results/",
	}
}

func TestPins(t *testing.T) {
	if moduleChecksum() != ModuleDigest {
		t.Fatal("embedded module differs from release pin")
	}
	for _, setting := range []string{"use_lockfile = true", "encrypt      = true", "prevent_destroy = true", "max_retries = 1", Version, ProviderVersion} {
		if !strings.Contains(string(module), setting) {
			t.Error(setting)
		}
	}
	if !strings.Contains(string(providerLock), ProviderVersion) || !strings.Contains(string(providerLock), "zh:") {
		t.Fatal("missing provider lock")
	}
	path := filepath.Join(t.TempDir(), "tofu")
	if err := os.WriteFile(path, []byte("unverified"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := pinnedArchive(path); err == nil {
		t.Fatal("accepted a substitute executable")
	}
}

func TestPlanRejectsReplacementAndUnexpectedCreate(t *testing.T) {
	for _, tc := range []struct {
		actions     []string
		present, ok bool
	}{
		{[]string{"create"}, false, true}, {[]string{"no-op"}, true, true}, {[]string{"delete", "create"}, true, false}, {[]string{"create"}, true, false}, {[]string{"update"}, false, false},
	} {
		var changes []map[string]any
		for k, addr := range addresses {
			actions := []string{"create"}
			if k == 0 {
				actions = tc.actions
			}
			changes = append(changes, map[string]any{"address": addr, "change": map[string]any{"actions": actions}})
		}
		b, _ := json.Marshal(map[string]any{"format_version": "1.2", "resource_changes": changes})
		if (rootLayout.checkPlan(b, tc.present, false) == nil) != tc.ok {
			t.Errorf("%v, present %t", tc.actions, tc.present)
		}
	}
}

func TestStateBoundToPhysicalIdentity(t *testing.T) {
	i := testIntent()
	for _, tc := range []struct {
		bucket, id, tag string
		conforms        bool
	}{
		{i.PhysicalName, i.PhysicalName, i.BindingID, true}, {"other", "other", i.BindingID, false}, {i.PhysicalName, i.PhysicalName, "foreign", false},
	} {
		b := fmt.Sprintf(`{"format_version":"1.0","values":{"root_module":{"resources":[{"address":"aws_s3_bucket.private","values":{"bucket":%q,"id":%q,"tags":{"JAWSBinding":%q}}}]}}}`, tc.bucket, tc.id, tc.tag)
		state, err := rootLayout.checkState([]byte(b), i)
		if (err == nil && state.tracked) != tc.conforms {
			t.Errorf("%+v: tracked=%t, %v", tc, state.tracked, err)
		}
	}
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) Do(r *http.Request) (*http.Response, error) { return f(r) }

func response(n int, b string) *http.Response {
	return &http.Response{StatusCode: n, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(b))}
}

func TestProofBeforeImport(t *testing.T) {
	i := testIntent()
	for _, tc := range []struct {
		name, tag, event string
		tracked, success bool
	}{
		{"tag and protected state", i.BindingID, "", true, true}, {"tag alone", i.BindingID, "", false, false}, {"no evidence", "", "", false, false},
		{"matching create", i.BindingID, "ours", false, true}, {"matching event without current tag", "", "ours", false, false}, {"foreign create", i.BindingID, "foreign", false, false}, {"delete after matching create", i.BindingID, "deleted", false, false}, {"wrong tag", "foreign", "ours", false, false},
		{"verified competing reservation", strings.Repeat("2", 32), "competitor", false, false},
		{"unverified competing reservation", strings.Repeat("2", 32), "foreign", false, false},
		{"east state and tag", i.BindingID, "", true, true},
		{"east ambiguous create", i.BindingID, "ours", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i := i
			if strings.HasPrefix(tc.name, "east ") {
				i.Region = "us-east-1"
			}
			cfg := aws.Config{Region: i.Region, Credentials: credentials.NewStaticCredentialsProvider("test", "test", "")}
			cfg.HTTPClient = transport(func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Host, "s3.") {
					if !r.URL.Query().Has("tagging") || r.Header.Get("X-Amz-Expected-Bucket-Owner") != i.Account {
						t.Fatalf("unexpected observation %s", r.URL)
					}
					return response(200, "<Tagging><TagSet>"+tagXML(tc.tag)+"</TagSet></Tagging>"), nil
				}
				if !strings.HasPrefix(r.URL.Host, "cloudtrail.") {
					t.Fatalf("unexpected request to %s", r.URL)
				}
				events := []map[string]any{}
				at := time.Now().UTC().Truncate(time.Second)
				if tc.event != "" {
					ev := event{EventName: "CreateBucket", EventSource: "s3.amazonaws.com", AWSRegion: i.Region, RecipientAccountID: i.Account, EventTime: at}
					ev.RequestParameters.BucketName = i.PhysicalName
					ev.UserIdentity.Type = "AssumedRole"
					ev.UserIdentity.SessionContext.SessionIssuer.ARN = i.ProvisionRole
					ev.UserIdentity.ARN = sessionARN(i)
					if tc.event == "competitor" {
						other := i
						other.BindingID = tc.tag
						ev.UserIdentity.ARN = sessionARN(other)
					}
					if tc.event == "foreign" {
						ev.UserIdentity.ARN += "-other"
					}
					add := func() {
						b, _ := json.Marshal(ev)
						events = append(events, map[string]any{"CloudTrailEvent": string(b), "EventTime": ev.EventTime.Unix()})
					}
					if tc.event == "deleted" {
						ev.EventTime = at.Add(time.Second)
						ev.EventName = "DeleteBucket"
						add()
						ev.EventTime = at
						ev.EventName = "CreateBucket"
					}
					add()
				}
				b, _ := json.Marshal(map[string]any{"Events": events})
				return response(200, string(b)), nil
			})
			c := clients{target: cfg, bucket: s3.NewFromConfig(cfg)}
			for _, l := range []layout{rootLayout, childLayout} {
				dir := t.TempDir()
				r := run{dir: dir, env: []string{"HOME=" + dir}}
				if err := os.WriteFile(filepath.Join(dir, "tofu"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > imported\n"), 0700); err != nil {
					t.Fatal(err)
				}
				err := l.resume(t.Context(), r, c, i, tc.tracked)
				if (err == nil) != tc.success || errors.Is(err, ErrNameTaken) != (tc.event == "competitor") {
					t.Fatalf("success=%t; got %v", tc.success, err)
				}
				data, err := os.ReadFile(filepath.Join(dir, "imported"))
				if tc.success && !tc.tracked {
					want := "import\n-input=false\n-no-color\n-lock-timeout=60s\n" + l.address(addresses[0]) + "\n" + i.PhysicalName + "\n"
					if err != nil || string(data) != want {
						t.Fatalf("wrong import: %q %v", data, err)
					}
				} else if !errors.Is(err, os.ErrNotExist) {
					t.Fatal("unexpected recovery import")
				}
			}
		})
	}
}

func tagXML(value string) string {
	if value == "" {
		return ""
	}
	return "<Tag><Key>JAWSBinding</Key><Value>" + value + "</Value></Tag>"
}

func TestAccessReview(t *testing.T) {
	i := testIntent()
	actual := policy(i)
	if err := checkPolicy(actual, actual); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{i.RecoveryRole, i.DataRole, i.Prefix, "PrefixBoundary", "DataActions", "RecoveryEncryption", "NoCustomerKeys"} {
		if checkPolicy(strings.ReplaceAll(actual, scope, "changed"), actual) == nil {
			t.Fatal("accepted changed scope", scope)
		}
	}
	e := Engine{cfg: Config{ToolingAccount: "444455556666"}}
	if err := e.validate(i); err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{"", "../", "team/*/", "team/?/", "team/\u0024{aws:username}/"} {
		i.Prefix = prefix
		if e.validate(i) == nil {
			t.Errorf("accepted %q", prefix)
		}
	}
}

func TestVerifyAbsentRequiresExplicitAWSResponse(t *testing.T) {
	i := testIntent()
	for _, tc := range []struct {
		code    string
		status  int
		absence bool
	}{{"NoSuchBucket", 404, true}, {"AccessDenied", 403, false}, {"", 404, false}, {"", 200, false}} {
		cfg := aws.Config{Region: i.Region, Credentials: credentials.NewStaticCredentialsProvider("test", "test", "")}
		cfg.HTTPClient = transport(func(r *http.Request) (*http.Response, error) {
			if r.Header.Get("X-Amz-Expected-Bucket-Owner") != i.Account {
				t.Fatal("owner missing")
			}
			if r.Method == "HEAD" {
				return response(404, ""), nil
			}
			return response(tc.status, "<Error><Code>"+tc.code+"</Code></Error>"), nil
		})
		found, err := exists(context.Background(), s3.NewFromConfig(cfg), i.PhysicalName, i.Account, i.Region)
		if (!found && err == nil) != tc.absence {
			t.Errorf("%+v: found=%t %v", tc, found, err)
		}
	}
}

func TestReadinessObservesStorageAndAccess(t *testing.T) {
	i := testIntent()
	for _, tc := range []string{"ready", "versioning", "lifecycle", "ownershipControls", "policy"} {
		t.Run(tc, func(t *testing.T) {
			cfg := aws.Config{Region: i.Region, Credentials: credentials.NewStaticCredentialsProvider("fixture", "fixture", "")}
			cfg.HTTPClient = transport(func(r *http.Request) (*http.Response, error) {
				if r.Header.Get("X-Amz-Expected-Bucket-Owner") != i.Account {
					t.Fatal("missing expected owner")
				}
				q := r.URL.Query()
				switch {
				case q.Has("publicAccessBlock"):
					return response(200, "<PublicAccessBlockConfiguration><BlockPublicAcls>true</BlockPublicAcls><BlockPublicPolicy>true</BlockPublicPolicy><IgnorePublicAcls>true</IgnorePublicAcls><RestrictPublicBuckets>true</RestrictPublicBuckets></PublicAccessBlockConfiguration>"), nil
				case q.Has("versioning"):
					status := "Enabled"
					if tc == "versioning" {
						status = "Suspended"
					}
					return response(200, "<VersioningConfiguration><Status>"+status+"</Status></VersioningConfiguration>"), nil
				case q.Has("encryption"):
					return response(200, "<ServerSideEncryptionConfiguration><Rule><ApplyServerSideEncryptionByDefault><SSEAlgorithm>AES256</SSEAlgorithm></ApplyServerSideEncryptionByDefault></Rule></ServerSideEncryptionConfiguration>"), nil
				case q.Has("lifecycle"):
					if tc == "lifecycle" {
						return response(200, "<LifecycleConfiguration><Rule><Status>Enabled</Status><NoncurrentVersionExpiration><NoncurrentDays>30</NoncurrentDays></NoncurrentVersionExpiration></Rule></LifecycleConfiguration>"), nil
					}
					return response(404, "<Error><Code>NoSuchLifecycleConfiguration</Code></Error>"), nil
				case q.Has("ownershipControls"):
					owner := "BucketOwnerEnforced"
					if tc == "ownershipControls" {
						owner = "ObjectWriter"
					}
					return response(200, "<OwnershipControls><Rule><ObjectOwnership>"+owner+"</ObjectOwnership></Rule></OwnershipControls>"), nil
				case q.Has("policyStatus"):
					return response(200, "<PolicyStatus><IsPublic>false</IsPublic></PolicyStatus>"), nil
				case q.Has("policy"):
					b := policy(i)
					if tc == "policy" {
						b = strings.ReplaceAll(b, i.Prefix, "outside/")
					}
					return response(200, b), nil
				default:
					t.Fatalf("unexpected request to %s", r.URL)
					return nil, nil
				}
			})
			err := ready(context.Background(), s3.NewFromConfig(cfg), i)
			if (err == nil) != (tc == "ready") {
				t.Fatalf("got %v", err)
			}
		})
	}
}
