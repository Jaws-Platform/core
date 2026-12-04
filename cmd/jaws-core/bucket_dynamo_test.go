package main

import (
	"testing"

	"github.com/Jaws-Platform/core/internal/provider/bucketledger"
	"github.com/Jaws-Platform/core/internal/record"
	"github.com/Jaws-Platform/core/internal/testutil/dynamotest"
)

// Run the same entry-point race against DynamoDB's transaction implementation.
func TestBucketLastSlotDynamoDBLocal(t *testing.T) {
	f := newBucketFixture(t)
	var op bucketOperator
	must(t, record.Read(f.operator, &op))
	cfg := dynamotest.Config(t, op.Table)
	var err error
	f.ledger, err = bucketledger.Open(t.Context(), cfg, op.Table)
	must(t, err)
	exerciseBucketLastSlot(t, f)
}
