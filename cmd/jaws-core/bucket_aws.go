package main

import (
	"context"

	"github.com/Jaws-Platform/core/internal/provider/bucketengine"
	"github.com/Jaws-Platform/core/internal/provider/bucketledger"
	"github.com/Jaws-Platform/core/internal/workload/bucket"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
)

const (
	tofuVersion     = bucketengine.Version
	providerVersion = bucketengine.ProviderVersion
	moduleDigest    = bucketengine.ModuleDigest
)

func openBucketProviders(ctx context.Context, op bucketOperator, tooling string) (bucket.Ledger, bucket.Engine, error) {
	engine, err := bucketengine.New(bucketengine.Config{TofuPath: op.TofuArchive, StateBucket: op.StateBucket, StateRegion: op.StateRegion, ToolingAccount: tooling, StateKMSKey: op.StateKMSKey})
	if err != nil {
		return nil, nil, err
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(op.StateRegion))
	if err != nil {
		return nil, nil, err
	}
	ledger, err := bucketledger.Open(ctx, cfg, op.Table)
	if err != nil {
		return nil, nil, err
	}
	return ledger, awsBucketEngine{engine}, nil
}

type awsBucketEngine struct{ engine *bucketengine.Engine }

func intent(b bucket.Binding) bucketengine.Intent {
	return bucketengine.Intent{BindingID: b.ID, PhysicalName: b.PhysicalName, Account: b.Account, Region: b.Region, ProvisionRole: b.ProvisionRole, DataRole: b.DataRole, RecoveryRole: b.RecoveryRole, Prefix: b.Prefix}
}
func (e awsBucketEngine) Preflight(ctx context.Context, b bucket.Binding) error {
	return e.engine.Preflight(ctx, intent(b))
}
func (e awsBucketEngine) Ensure(ctx context.Context, b bucket.Binding, ready bool) error {
	return e.engine.Ensure(ctx, intent(b), ready)
}
func (e awsBucketEngine) VerifyAbsent(ctx context.Context, b bucket.Binding) error {
	return e.engine.VerifyAbsent(ctx, intent(b))
}
