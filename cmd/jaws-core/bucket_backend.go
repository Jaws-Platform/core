package main

import (
	"fmt"
	"path/filepath"
	"sync"

	"github.com/Jaws-Platform/core/internal/record"
	"github.com/Jaws-Platform/core/internal/workload/bucket"
)

type bucketBackend struct{ Bucket, Region, KMSKey string }

// v0.5.0 recorded the backend in the reviewed plan and the key identity in the ledger.
const legacyBucketModule = "56838243561869b8fc3c912b9349062fcdf77b62da066beb1901183b27160604"

// Only the protected operator selects these files. Resolve and read a legacy
// plan once so verification and execution see the same backend. Unrelated
// projects can still operate while an owner recovers a missing archive.
func (op *bucketOperator) bindLegacyPlans(operatorPath string) {
	op.operatorDir = filepath.Dir(operatorPath)
	op.loadLegacyPlan = make(map[string]func() (bucket.Plan, error), len(op.LegacyPlans))
	for id, path := range op.LegacyPlans {
		if !filepath.IsAbs(path) {
			path = filepath.Join(filepath.Dir(operatorPath), path)
		}
		op.loadLegacyPlan[id] = sync.OnceValues(func() (bucket.Plan, error) {
			var p bucket.Plan
			err := record.Read(path, &p)
			return p, err
		})
	}
}

func (op bucketOperator) recordedBackend(b bucket.Binding, tooling string) (bucketBackend, error) {
	if b.StateBucket != "" || b.StateRegion != "" || b.StateKMSKey != "" || b.StateKey != "" {
		if b.StateBucket == "" || b.StateRegion == "" || b.StateKey == "" {
			return bucketBackend{}, fmt.Errorf("incomplete state location on binding %s; reconcile the recorded backend", b.ID)
		}
		return bucketBackend{b.StateBucket, b.StateRegion, b.StateKMSKey}, nil
	}
	if b.ReaderRole != "" {
		return bucketBackend{}, fmt.Errorf("legacy binding %s cannot include a reader role", b.ID)
	}
	load := op.loadLegacyPlan[b.ID]
	if load == nil {
		return bucketBackend{}, fmt.Errorf("legacy binding %s requires its archived v0.5 ensure plan in the protected operator's legacy_plans", b.ID)
	}
	p, err := load()
	if err != nil {
		return bucketBackend{}, fmt.Errorf("read legacy plan for %s: %w", b.ID, err)
	}
	if p.Format != "jaws.private-bucket.v1" || p.Action != "ensure" || p.Module != legacyBucketModule || p.Binding != b ||
		p.ToolingAccount != tooling || p.Table != op.Table || p.StateBucket == "" || p.StateRegion == "" {
		return bucketBackend{}, fmt.Errorf("archived v0.5 ensure plan does not match the recorded binding, module, tooling account, table or backend for %s", b.ID)
	}
	return bucketBackend{p.StateBucket, p.StateRegion, p.StateKMSKey}, nil
}
