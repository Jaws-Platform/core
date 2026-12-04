// Package dynamotest binds an isolated DynamoDB Local table for integration tests.
package dynamotest

import (
	"bytes"
	"context"
	"hash/crc32"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

type emulator struct {
	table, arn, localARN string
}

func response(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

// Local lacks PITR and ARN-addressed transactions. Emulate only the bootstrap
// metadata and translate the table address. The emulator executes every read,
// query, update and transaction, including their original condition expressions.
func (e emulator) Do(r *http.Request) (*http.Response, error) {
	method := r.Header.Get("X-Amz-Target")
	switch method {
	case "DynamoDB_20120810.DescribeContinuousBackups":
		return response(`{"ContinuousBackupsDescription":{"PointInTimeRecoveryDescription":{"PointInTimeRecoveryStatus":"ENABLED"}}}`), nil
	case "DynamoDB_20120810.DescribeTimeToLive":
		return response(`{"TimeToLiveDescription":{"TimeToLiveStatus":"DISABLED"}}`), nil
	}
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	_ = r.Body.Close()
	b = bytes.ReplaceAll(b, []byte(strconv.Quote(e.arn)), []byte(strconv.Quote(e.table)))
	r.Body = io.NopCloser(bytes.NewReader(b))
	r.ContentLength = int64(len(b))
	resp, err := http.DefaultClient.Do(r)
	if err != nil || method != "DynamoDB_20120810.DescribeTable" {
		return resp, err
	}
	defer resp.Body.Close()
	b, err = io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	b = bytes.ReplaceAll(b, []byte(strconv.Quote(e.localARN)), []byte(strconv.Quote(e.arn)))
	resp.Body = io.NopCloser(bytes.NewReader(b))
	resp.ContentLength = int64(len(b))
	resp.Header.Set("x-amz-crc32", strconv.FormatUint(uint64(crc32.ChecksumIEEE(b)), 10))
	return resp, nil
}

func Config(t *testing.T, tableARN string) aws.Config {
	t.Helper()
	endpoint := os.Getenv("JAWS_DYNAMODB_LOCAL")
	if endpoint == "" {
		t.Skip("set JAWS_DYNAMODB_LOCAL to a loopback DynamoDB Local URL")
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "http" || !net.ParseIP(u.Hostname()).IsLoopback() {
		t.Fatal("test requires a loopback HTTP endpoint")
	}
	a, err := arn.Parse(tableARN)
	if err != nil {
		t.Fatal(err)
	}
	cfg := aws.Config{Region: a.Region, BaseEndpoint: aws.String(endpoint), Credentials: credentials.NewStaticCredentialsProvider("testing", "testing", "")}
	client := dynamodb.NewFromConfig(cfg)
	name := "bucket-ledger-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	out, err := client.CreateTable(t.Context(), &dynamodb.CreateTableInput{
		TableName: aws.String(name), BillingMode: types.BillingModePayPerRequest,
		AttributeDefinitions: []types.AttributeDefinition{
			{AttributeName: aws.String("pk"), AttributeType: types.ScalarAttributeTypeS},
			{AttributeName: aws.String("sk"), AttributeType: types.ScalarAttributeTypeS},
		},
		KeySchema: []types.KeySchemaElement{
			{AttributeName: aws.String("pk"), KeyType: types.KeyTypeHash},
			{AttributeName: aws.String("sk"), KeyType: types.KeyTypeRange},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, err := client.DeleteTable(context.Background(), &dynamodb.DeleteTableInput{TableName: aws.String(name)})
		if err != nil {
			t.Error(err)
		}
	})
	cfg.HTTPClient = emulator{table: name, arn: tableARN, localARN: aws.ToString(out.TableDescription.TableArn)}
	return cfg
}
