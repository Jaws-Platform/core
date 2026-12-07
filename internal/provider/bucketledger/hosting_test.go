package bucketledger

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"

	"github.com/Jaws-Platform/core/internal/testutil/dynamotest"
	"github.com/Jaws-Platform/core/internal/workload/bucket"
	"github.com/Jaws-Platform/core/internal/workload/hosting"
)

func TestDynamoDBLocalHostingSharesBucketCeiling(t *testing.T) {
	const table = "arn:aws:dynamodb:us-east-1:111111111111:table/example-provisioning"
	ctx := t.Context()
	store, err := Open(ctx, dynamotest.Config(t, table), table)
	if err != nil {
		t.Fatal(err)
	}
	b := bucket.Binding{ID: "bucket", Project: "docs", Kind: bucket.Kind, Name: "results", Account: "111111111111", PhysicalName: "docs-results"}
	if _, err := store.Reserve(ctx, b, 1); err != nil {
		t.Fatal(err)
	}
	s := b
	s.Kind, s.Name, s.PhysicalName, s.ID, s.HostingOwner = hosting.Kind, "web", "docs-web", "pair", "pair"
	o := s
	o.Kind = bucket.Kind
	plan := hosting.Plan{Pair: hosting.Pair{Site: s, Origin: o}, SiteLimit: 1, OriginLimit: 1, Spec: hosting.Spec{Hostname: "docs.example.com"}}
	if err := store.ReserveHosting(ctx, plan); err == nil {
		t.Fatal("hosting exceeded the shared S3 ceiling")
	}
	if count, err := store.Usage(ctx, s.Project, s.Kind); err != nil || count != 0 {
		t.Fatalf("partial hosting reservation: %d, %v", count, err)
	}
	plan.OriginLimit = 2
	for range 2 {
		if err := store.ReserveHosting(ctx, plan); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Reserve(ctx, bucket.Binding{ID: "third", Project: b.Project, Kind: b.Kind, Name: "third", PhysicalName: "docs-third"}, 2); err == nil {
		t.Fatal("standalone bucket exceeded the shared S3 ceiling")
	}
	if err := store.RetainHosting(ctx, plan.Pair); err == nil {
		t.Fatal("retained an incomplete pair")
	}
	if err := store.Transition(ctx, o, bucket.InFlight, bucket.Ready); err == nil {
		t.Fatal("standalone bucket marked a hosting origin ready")
	}
	if err := store.ReadyHosting(ctx, plan.Pair); err != nil {
		t.Fatal(err)
	}
	if err := store.RetainHosting(ctx, plan.Pair); err != nil {
		t.Fatal(err)
	}
	for kind, want := range map[string]int{bucket.Kind: 2, hosting.Kind: 1} {
		if count, err := store.Usage(ctx, b.Project, kind); err != nil || count != want {
			t.Fatalf("%s count=%d: %v", kind, count, err)
		}
	}
}

type hostingLedgerHTTP func(*http.Request) (*http.Response, error)

func (f hostingLedgerHTTP) Do(req *http.Request) (*http.Response, error) { return f(req) }

func TestHostingUsesOneConditionalTransaction(t *testing.T) {
	const table = "arn:aws:dynamodb:us-east-1:111111111111:table/example-provisioning"
	var transactions []map[string]json.RawMessage
	cfg := aws.Config{Region: "us-east-1", Credentials: credentials.NewStaticCredentialsProvider("test", "test", ""),
		HTTPClient: hostingLedgerHTTP(func(req *http.Request) (*http.Response, error) {
			switch req.Header.Get("X-Amz-Target") {
			case "DynamoDB_20120810.GetItem":
			case "DynamoDB_20120810.TransactWriteItems":
				var input struct {
					Items []map[string]json.RawMessage `json:"TransactItems"`
				}
				if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
					t.Fatal(err)
				}
				transactions = append(transactions, input.Items...)
			default:
				t.Fatalf("unexpected ledger request: %s", req.Header.Get("X-Amz-Target"))
			}
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("{}"))}, nil
		}),
	}
	s := &Store{table: aws.String(table), db: dynamodb.NewFromConfig(cfg)}
	site := bucket.Binding{ID: "pair", Name: "web", Project: "docs", Kind: hosting.Kind, Account: "333333333333",
		PhysicalName: "example-docs-web", HostingOwner: "pair"}
	origin := site
	origin.Kind = bucket.Kind
	p := hosting.Plan{Pair: hosting.Pair{Site: site, Origin: origin}, SiteLimit: 1, OriginLimit: 2,
		Spec: hosting.Spec{Hostname: "docs.example.com"}}
	if err := s.ReserveHosting(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if len(transactions) != 6 {
		t.Fatalf("unexpected reservation writes: %d", len(transactions))
	}
	for i, kind := range []string{hosting.Kind, bucket.Kind} {
		update := string(transactions[2*i+1]["Update"])
		if !strings.Contains(update, `"S":"docs/`+kind+`"`) ||
			!strings.Contains(update, "occupied < :limit") || !strings.Contains(update, "ADD occupied :one") {
			t.Fatalf("missing conditional shared counter for %s: %s", kind, update)
		}
	}
	for i, expected := range []string{"hostname/docs.example.com", "adopted-bucket/example-docs-web"} {
		if put := string(transactions[4+i]["Put"]); !strings.Contains(put, expected) || !strings.Contains(put, "attribute_not_exists(pk)") {
			t.Fatalf("missing exclusive claim %s: %s", expected, put)
		}
	}
}

func TestAttachmentReusesConditionalReadyOriginWithoutCharging(t *testing.T) {
	const table = "arn:aws:dynamodb:us-east-1:111111111111:table/example-provisioning"
	origin := bucket.Binding{ID: "existing", Name: "content", Project: "docs", Kind: bucket.Kind, Account: "333333333333",
		PhysicalName: "prior-s3-origin", Environment: "prod", StateBucket: "state", StateKey: "origin.tfstate"}
	site := origin
	site.ID, site.Kind, site.Name, site.OriginName, site.HostingOwner, site.ReusedOrigin = "site", hosting.Kind, "web", "content", "site", true
	original, _ := json.Marshal(origin)
	origin.HostingOwner = site.ID
	var transactions []map[string]json.RawMessage
	cfg := aws.Config{Region: "us-east-1", Credentials: credentials.NewStaticCredentialsProvider("test", "test", ""),
		HTTPClient: hostingLedgerHTTP(func(req *http.Request) (*http.Response, error) {
			body := "{}"
			switch req.Header.Get("X-Amz-Target") {
			case "DynamoDB_20120810.GetItem":
				wire, err := io.ReadAll(req.Body)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(wire), "binding/content") {
					item := map[string]map[string]string{"pk": {"S": "docs/s3-bucket"}, "sk": {"S": "binding/content"},
						"binding": {"S": string(original)}, "phase": {"S": bucket.Ready}}
					raw, _ := json.Marshal(map[string]any{"Item": item})
					body = string(raw)
				}
			case "DynamoDB_20120810.TransactWriteItems":
				var input struct {
					Items []map[string]json.RawMessage `json:"TransactItems"`
				}
				if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
					t.Fatal(err)
				}
				transactions = append(transactions, input.Items...)
			default:
				t.Fatalf("unexpected request: %s", req.Header.Get("X-Amz-Target"))
			}
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
		}),
	}
	s := &Store{table: aws.String(table), db: dynamodb.NewFromConfig(cfg)}
	if err := s.ReserveHosting(t.Context(), hosting.Plan{Pair: hosting.Pair{Site: site, Origin: origin},
		SiteLimit: 1, OriginLimit: 0, Spec: hosting.Spec{Hostname: "docs.example.com"}}); err != nil {
		t.Fatal(err)
	}
	if len(transactions) != 5 {
		t.Fatalf("attachment writes=%d", len(transactions))
	}
	update := string(transactions[2]["Update"])
	if !strings.Contains(update, "binding/content") || !strings.Contains(update, "binding = :standalone AND phase = :ready") ||
		!strings.Contains(update, `"S":"ready"`) || strings.Contains(update, "occupied") {
		t.Fatalf("attachment did not conditionally claim the prior row: %s", update)
	}
}
