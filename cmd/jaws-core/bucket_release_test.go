package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/record"
	"github.com/Jaws-Platform/core/internal/workload/bucket"
)

type releaseLedger struct {
	bucket.Ledger
	stored   *bucket.Record
	released bool
}

func (s *releaseLedger) Lookup(context.Context, string, string, string) (*bucket.Record, error) {
	return s.stored, nil
}
func (s *releaseLedger) Release(_ context.Context, b bucket.Binding, status string) error {
	if b != s.stored.Binding || status != s.stored.Status {
		return errors.New("changed binding")
	}
	s.released = true
	return nil
}

type absenceObserver struct {
	bucket.Engine
	present bool
	reads   int
}

func (o *absenceObserver) VerifyAbsent(context.Context, bucket.Binding) error {
	o.reads++
	if o.present {
		return errors.New("still present")
	}
	return nil
}

func TestOwnerCapacityRelease(t *testing.T) {
	for _, mode := range []string{"absent", "transferred"} {
		t.Run(mode, func(t *testing.T) {
			pub, private, err := ed25519.GenerateKey(rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			ctx := context.Background()
			l := &releaseLedger{stored: &bucket.Record{Binding: bucket.Binding{ID: "first", Name: "results", Project: "reports", StateBucket: "tooling-state", StateRegion: "us-west-2", StateKey: "archived/results.tfstate"}, Status: bucket.Retained}}
			e := &absenceObserver{present: true}
			req := bucketRequest{hub: &config.Platform{PolicyRevision: "a"}, project: &config.Project{Name: "reports"}, ledger: l, engine: e, op: bucketOperator{OwnerKey: base64.StdEncoding.EncodeToString(pub)}, o: bucketOptions{name: "results", plan: filepath.Join(dir, "release.json"), disposition: mode}}
			if mode == "transferred" {
				req.o.recipient = "archive-owner"
			}
			run := func(command string) error { return req.release(ctx, command, io.Discard) }
			if err := run("review-release"); err != nil {
				t.Fatal(err)
			}
			if err := run("release"); err == nil || l.released || e.reads != 0 {
				t.Fatal("unsigned release proceeded")
			}
			var receipt capacityRelease
			if err := record.Read(req.o.plan, &receipt); err != nil {
				t.Fatal(err)
			}
			req.o.signature = filepath.Join(dir, "signature")
			sig := ed25519.Sign(private, []byte(receipt.digest()))
			if err := os.WriteFile(req.o.signature, []byte(base64.StdEncoding.EncodeToString(sig)), 0600); err != nil {
				t.Fatal(err)
			}
			l.stored.Binding.ID = "another generation"
			if err := run("release"); err == nil || l.released {
				t.Fatal("accepted stale receipt")
			}
			l.stored.Binding.ID = "first"
			if mode == "absent" {
				if err := run("release"); err == nil || l.released {
					t.Fatal("released a present bucket")
				}
				e.present = false
			}
			if err := run("release"); err != nil || !l.released {
				t.Fatalf("release failed: %v", err)
			}
			if mode == "transferred" && e.reads != 0 {
				t.Fatal("transfer called the storage engine")
			}
		})
	}
}

func TestProtectedBucketRoleSeparation(t *testing.T) {
	op := bucketOperator{Targets: map[string]map[string]bucketTarget{"one": {"dev": {DataRole: "role-a", ProvisionRole: "provision", RecoveryRole: "recovery"}}, "two": {"prod": {DataRole: "role-b", ProvisionRole: "provision", RecoveryRole: "recovery"}}}}
	if err := op.checkDataRoles(); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"role-a", "recovery", "provision"} {
		target := op.Targets["two"]["prod"]
		target.DataRole = role
		op.Targets["two"]["prod"] = target
		if err := op.checkDataRoles(); err == nil {
			t.Fatalf("allowed cross-project or privileged data role %q", role)
		}
	}
}
