package bucketledger

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Jaws-Platform/core/internal/workload/bucket"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
)

type requestFunc func(*http.Request) (*http.Response, error)

func (f requestFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }

func fixtureConfig() aws.Config {
	return aws.Config{Region: "us-east-1", Credentials: credentials.NewStaticCredentialsProvider("testing", "testing", "")}
}

func TestOpenInspectsBoundRegionalLedger(t *testing.T) {
	const arn = "arn:aws:dynamodb:us-west-2:123456789012:table/provisioning"
	cases := []string{"good", "different table", "wrong keys", "replicated", "backup disabled", "TTL enabled"}
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := fixtureConfig()
			cfg.HTTPClient = requestFunc(func(req *http.Request) (*http.Response, error) {
				t.Helper()
				if !strings.HasSuffix(req.URL.Host, ".us-west-2.amazonaws.com") {
					t.Fatalf("unexpected host %s", req.URL.Host)
				}
				var input struct{ TableName string }
				if err := json.NewDecoder(req.Body).Decode(&input); err != nil || input.TableName != arn {
					t.Fatalf("unexpected request %v %v", input, err)
				}
				body := ""
				switch req.Header.Get("X-Amz-Target") {
				case "DynamoDB_20120810.DescribeTable":
					body = fmt.Sprintf(`{"Table":{"TableArn":%q,"TableStatus":"ACTIVE","KeySchema":[{"AttributeName":"pk","KeyType":"HASH"},{"AttributeName":"sk","KeyType":"RANGE"}],"AttributeDefinitions":[{"AttributeName":"pk","AttributeType":"S"},{"AttributeName":"sk","AttributeType":"S"}]}}`, arn)
					switch name {
					case "different table":
						body = strings.Replace(body, "123456789012", "999999999999", 1)
					case "wrong keys":
						body = strings.Replace(body, "RANGE", "HASH", 1)
					case "replicated":
						body = strings.Replace(body, `"TableStatus":`, `"Replicas":[{"RegionName":"us-east-1"}],"TableStatus":`, 1)
					}
				case "DynamoDB_20120810.DescribeContinuousBackups":
					status := "ENABLED"
					if name == "backup disabled" {
						status = "DISABLED"
					}
					body = fmt.Sprintf(`{"ContinuousBackupsDescription":{"PointInTimeRecoveryDescription":{"PointInTimeRecoveryStatus":%q}}}`, status)
				case "DynamoDB_20120810.DescribeTimeToLive":
					status := "DISABLED"
					if name == "TTL enabled" {
						status = "ENABLED"
					}
					body = fmt.Sprintf(`{"TimeToLiveDescription":{"TimeToLiveStatus":%q}}`, status)
				default:
					t.Fatalf("unexpected AWS operation: %s", req.Header.Get("X-Amz-Target"))
				}
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			_, err := Open(t.Context(), cfg, arn)
			if (err == nil) != (name == "good") {
				t.Fatal(err)
			}
		})
	}
}

func TestLostReservationResponseAndTransactionConflict(t *testing.T) {
	b := bucket.Binding{Project: "reports", Kind: bucket.Kind, Name: "results", ID: "binding-one", Account: "222222222222", PhysicalName: "reports-results"}
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	row := map[string]map[string]string{
		"pk": {"S": "reports/s3-bucket"}, "sk": {"S": "binding/results"}, "phase": {"S": bucket.InFlight}, "binding": {"S": string(data)},
	}
	cfg := fixtureConfig()
	cfg.RetryMaxAttempts = 1
	writes := 0
	cfg.HTTPClient = requestFunc(func(r *http.Request) (*http.Response, error) {
		var body string
		code := 200
		switch r.Header.Get("X-Amz-Target") {
		case "DynamoDB_20120810.GetItem":
			body = "{}"
			if writes == 2 {
				j, err := json.Marshal(map[string]any{"Item": row})
				if err != nil {
					t.Fatal(err)
				}
				body = string(j)
			}
		case "DynamoDB_20120810.TransactWriteItems":
			writes++
			switch writes {
			case 1:
				code = 400
				body = `{"__type":"TransactionCanceledException","CancellationReasons":[{"Code":"TransactionConflict"}]}`
			case 2:
				return nil, io.ErrUnexpectedEOF // server commits but its reply is lost
			default:
				t.Fatal("duplicate reservation transaction after commit")
			}
		default:
			t.Fatalf("unexpected operation %s", r.Header.Get("X-Amz-Target"))
		}
		return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	s := &Store{db: dynamodb.NewFromConfig(cfg), table: aws.String("ledger")}
	got, err := s.Reserve(t.Context(), b, 1)
	if err != nil || got == nil || got.Binding != b || got.Status != bucket.InFlight || writes != 2 {
		t.Fatalf("reservation %+v, writes %d, error %v", got, writes, err)
	}
}
