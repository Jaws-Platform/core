// Package bucketledger stores quota counters and bucket ownership in the customer's tooling account.
package bucketledger

import (
	"context"
	"fmt"
	"regexp"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

var tableResource = regexp.MustCompile("^table/[A-Za-z0-9_.-]{3,255}$")

type Store struct {
	db    *dynamodb.Client
	table *string
}

// Open binds an existing, customer-bootstrapped ledger. All operations use its
// full ARN so a same-named table in another account cannot accept writes.
func Open(ctx context.Context, cfg aws.Config, tableARN string) (*Store, error) {
	a, err := arn.Parse(tableARN)
	if err != nil || a.Service != "dynamodb" || a.AccountID == "" || a.Region == "" || !tableResource.MatchString(a.Resource) {
		return nil, fmt.Errorf("expected a DynamoDB table ARN")
	}
	cfg.Region = a.Region
	s := &Store{db: dynamodb.NewFromConfig(cfg), table: aws.String(tableARN)}
	describe, err := s.db.DescribeTable(ctx, &dynamodb.DescribeTableInput{TableName: s.table})
	if err != nil {
		return nil, fmt.Errorf("inspect provisioning table: %w", err)
	}
	t := describe.Table
	if t == nil || aws.ToString(t.TableArn) != tableARN || t.TableStatus != types.TableStatusActive ||
		len(t.Replicas) != 0 || aws.ToString(t.GlobalTableVersion) != "" {
		return nil, fmt.Errorf("expected an active, single-region provisioning table at %s", tableARN)
	}
	if !validKeys(t) {
		return nil, fmt.Errorf("provisioning table must have string partition key pk and string sort key sk")
	}
	backup, err := s.db.DescribeContinuousBackups(ctx, &dynamodb.DescribeContinuousBackupsInput{TableName: s.table})
	if err != nil {
		return nil, fmt.Errorf("inspect provisioning table backups: %w", err)
	}
	desc := backup.ContinuousBackupsDescription
	if desc == nil || desc.PointInTimeRecoveryDescription == nil ||
		desc.PointInTimeRecoveryDescription.PointInTimeRecoveryStatus != types.PointInTimeRecoveryStatusEnabled {
		return nil, fmt.Errorf("provisioning table requires enabled point-in-time recovery")
	}
	ttl, err := s.db.DescribeTimeToLive(ctx, &dynamodb.DescribeTimeToLiveInput{TableName: s.table})
	if err != nil {
		return nil, fmt.Errorf("inspect provisioning table TTL: %w", err)
	}
	if ttl.TimeToLiveDescription == nil || ttl.TimeToLiveDescription.TimeToLiveStatus != types.TimeToLiveStatusDisabled {
		return nil, fmt.Errorf("provisioning table requires disabled record expiry")
	}
	return s, nil
}

func validKeys(t *types.TableDescription) bool {
	keys := map[string]types.KeyType{}
	for _, k := range t.KeySchema {
		keys[aws.ToString(k.AttributeName)] = k.KeyType
	}
	attrs := map[string]types.ScalarAttributeType{}
	for _, a := range t.AttributeDefinitions {
		attrs[aws.ToString(a.AttributeName)] = a.AttributeType
	}
	return len(t.KeySchema) == 2 && keys["pk"] == types.KeyTypeHash && keys["sk"] == types.KeyTypeRange &&
		attrs["pk"] == types.ScalarAttributeTypeS && attrs["sk"] == types.ScalarAttributeTypeS
}
