package main

import (
	"context"
	"errors"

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
	return ledger, awsBucketEngine{engine: engine, operator: op, tooling: tooling}, nil
}

// Existing bindings select the embedded root until the protected operator adds
// the exact digest for that binding. New reservations also record their pin so
// editing target defaults cannot redirect an interrupted or existing bucket.
func (op bucketOperator) registryModule(b bucket.Binding) (string, error) {
	digest, qualified := op.QualifiedModules[b.ID]
	if !qualified {
		digest = b.InitialModule
	}
	if b.ReaderRole != "" && (b.InitialModule != bucketengine.RegistryDigest || digest != bucketengine.RegistryDigest) {
		return "", errors.New("reader_role requires a new bucket with the reviewed reader-capable registry module")
	}
	if digest == "" && !qualified {
		return "", nil
	}
	if digest != bucketengine.RegistryDigest && digest != bucketengine.LegacyRegistryDigest {
		return "", errors.New("bucket module selection requires a reviewed registry digest supported by this Core release")
	}
	return digest, nil
}

func (op bucketOperator) setModulePin(p *bucket.Plan, b bucket.Binding) error {
	if b.AdoptedConfig != "" {
		p.Module = bucketengine.AdoptedModuleDigest()
		if b.InitialModule != p.Module || b.ReaderRole != "" {
			return errors.New("adopted bucket module pin requires review")
		}
		return nil
	}
	registry, err := op.registryModule(b)
	if err != nil {
		return err
	}
	switch registry {
	case bucketengine.RegistryDigest:
		p.Module, p.ModuleSource = registry, bucketengine.RegistrySource
		p.ModuleVersion, p.ModuleCommit = bucketengine.RegistryVersion, bucketengine.RegistryCommit
	case bucketengine.LegacyRegistryDigest:
		p.Module, p.ModuleSource = registry, bucketengine.RegistrySource
		p.ModuleVersion, p.ModuleCommit = bucketengine.LegacyRegistryVersion, bucketengine.LegacyRegistryCommit
	}
	return nil
}

type awsBucketEngine struct {
	engine   *bucketengine.Engine
	operator bucketOperator
	tooling  string
}

func intent(b bucket.Binding) bucketengine.Intent {
	return bucketengine.Intent{BindingID: b.ID, PhysicalName: b.PhysicalName, Account: b.Account, Region: b.Region,
		ProvisionRole: b.ProvisionRole, DataRole: b.DataRole, ReaderRole: b.ReaderRole, RecoveryRole: b.RecoveryRole,
		Prefix: b.Prefix, StateKey: b.BackendKey()}
}
func (e awsBucketEngine) backend(b bucket.Binding) (*bucketengine.Engine, error) {
	backend, err := e.operator.recordedBackend(b, e.tooling)
	if err != nil {
		return nil, err
	}
	if b.AdoptedConfig != "" {
		control, err := e.operator.adoptedConfig(b)
		if err != nil {
			return nil, err
		}
		engine, err := e.engine.WithBackend(backend.Bucket, backend.Region, backend.KMSKey, "")
		if err != nil {
			return nil, err
		}
		return engine.WithAdopted(control)
	}
	registry, err := e.operator.registryModule(b)
	if err != nil {
		return nil, err
	}
	return e.engine.WithBackend(backend.Bucket, backend.Region, backend.KMSKey, registry)
}

func (e awsBucketEngine) NameTaken(ctx context.Context, b bucket.Binding) (bool, error) {
	// A fresh name probe precedes the reservation and its final state key.
	// Select the same reviewed module as apply before validating the roles.
	if b.StateBucket == "" {
		digest, err := e.operator.registryModule(b)
		if err != nil {
			return false, err
		}
		engine, err := e.engine.WithBackend(e.operator.StateBucket, e.operator.StateRegion, e.operator.StateKMSKey, digest)
		if err != nil {
			return false, err
		}
		return engine.NameTaken(ctx, intent(b))
	}
	engine, err := e.backend(b)
	if err != nil {
		return false, err
	}
	return engine.NameTaken(ctx, intent(b))
}

func (e awsBucketEngine) Preflight(ctx context.Context, b bucket.Binding) error {
	engine, err := e.backend(b)
	if err != nil {
		return err
	}
	return engine.Preflight(ctx, intent(b))
}

func (e awsBucketEngine) PreflightNew(_ context.Context, b bucket.Binding) error {
	return bucketengine.CheckCreateRegion(b.Region)
}

func (e awsBucketEngine) Ensure(ctx context.Context, b bucket.Binding, ready bool) error {
	engine, err := e.backend(b)
	if err != nil {
		return err
	}
	err = engine.Ensure(ctx, intent(b), ready)
	if errors.Is(err, bucketengine.ErrNameTaken) {
		return bucket.ErrNameTaken
	}
	return err
}

func (e awsBucketEngine) VerifyAbsent(ctx context.Context, b bucket.Binding) error {
	engine, err := e.backend(b)
	if err != nil {
		return err
	}
	return engine.VerifyAbsent(ctx, intent(b))
}
func (e awsBucketEngine) VerifyConflict(ctx context.Context, b bucket.Binding) error {
	engine, err := e.backend(b)
	if err != nil {
		return err
	}
	return engine.VerifyConflict(ctx, intent(b))
}
