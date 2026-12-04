package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Jaws-Platform/core/internal/record"
	"github.com/Jaws-Platform/core/internal/workload/bucket"
)

func setReportsNamePrefix(t *testing.T, f *bucketFixture, prefix string) {
	t.Helper()
	path := filepath.Join(f.root, "platform/registries/onboarding.hcl")
	replace(t, path, `onboarding "reports" {`, `onboarding "reports" {`+"\n  name_prefix = \""+prefix+"\"")
}

func TestBucketProjectNameAcrossTargets(t *testing.T) {
	for project, want := range map[string]string{"reports": "results", "cost-reports": "finance-results"} {
		for _, env := range []string{"dev", "prod"} {
			t.Run(project+"/"+env, func(t *testing.T) {
				f := newBucketFixture(t)
				f.project = filepath.Join(f.root, "projects", project+".hcl")
				f.repository = "https://git.example.org/teams/" + project
				if env != "prod" {
					replace(t, f.project, `"prod"`, `"dev"`)
				}
				path, p := f.preview(t, "results")
				b := p.Binding
				if b.PhysicalName != want || b.StateKey != "jaws/private-bucket/"+want+"/"+b.ID+".tfstate" || b.StateBucket != p.StateBucket || b.StateRegion != p.StateRegion ||
					b.Prefix != "uploads/" || b.DataRole != "arn:aws:iam::"+b.Account+":role/"+project+"-"+env+"-data" {
					t.Fatalf("unexpected resource or access binding: %+v", b)
				}
				_, err := f.call("apply", "results", path, "--signature", f.sign(t, p))
				must(t, err)
				usage, err := f.ledger.Usage(t.Context(), project, bucket.Kind)
				must(t, err)
				if len(f.engine.buckets) != 1 || !f.engine.buckets[want].ready || usage != 1 {
					t.Fatal("apply did not use the reviewed physical name")
				}
			})
		}
	}
}

func TestBucketAvailabilityAndApproval(t *testing.T) {
	const base = "finance-results"
	const fallback = "finance-results-333333333333"
	f := newBucketFixture(t)
	setReportsNamePrefix(t, f, "finance")
	path, original := f.preview(t, "results")
	// Another account wins the exact name after preview.
	f.engine.buckets[base] = &simulatedBucket{}
	f.engine.probes = nil
	f.requireApprovalHold(t, path, f.sign(t, original), "preview again")
	if !slices.Equal(f.engine.probes, []string{base}) {
		t.Fatalf("apply probed a replacement name: %v", f.engine.probes)
	}
	f.engine.probes = nil
	path, p := f.preview(t, "results")
	if p.Binding.PhysicalName != fallback || !slices.Equal(f.engine.probes, []string{base, fallback}) || f.usage(t) != 0 {
		t.Fatalf("fallback plan %+v, probes %v", p.Binding, f.engine.probes)
	}
	f.requireApprovalHold(t, path, f.sign(t, original), "approval required")
	f.engine.buckets[fallback] = &simulatedBucket{}
	f.requireApprovalHold(t, path, f.sign(t, p), "preview again")
	if _, err := f.call("preview", "results", ""); err == nil || !strings.Contains(err.Error(), "select another permitted name") {
		t.Fatalf("two taken candidates: %v", err)
	}
	delete(f.engine.buckets, fallback)
	delete(f.engine.buckets, base)
	f.engine.probes = nil
	_, err := f.call("apply", "results", path, "--signature", f.sign(t, p))
	must(t, err)
	if !slices.Equal(f.engine.probes, []string{fallback}) || f.engine.buckets[base] != nil || !f.engine.buckets[fallback].ready {
		t.Fatal("apply reselected a now-free base instead of the reviewed fallback")
	}
}

func TestBucketReviewedNameMustMatchGrant(t *testing.T) {
	f := newBucketFixture(t)
	_, p := f.preview(t, "results")
	for _, name := range []string{"", "results-111111111111", "someone-elses-bucket"} {
		p.Binding.PhysicalName = name
		path := filepath.Join(t.TempDir(), "unusable.json")
		must(t, saveBucketPlan(path, p))
		f.engine.probes = nil
		f.requireApprovalHold(t, path, f.sign(t, p), "preview again")
		if len(f.engine.probes) != 0 {
			t.Fatalf("probed a name outside policy: %v", f.engine.probes)
		}
	}
}

func TestBucketAvailabilityHolds(t *testing.T) {
	for _, onFallback := range []bool{false, true} {
		f := newBucketFixture(t)
		setReportsNamePrefix(t, f, "finance")
		base := "finance-results"
		wantProbes := []string{base}
		uncertain := base
		if onFallback {
			f.engine.buckets[base] = &simulatedBucket{}
			uncertain += "-333333333333"
			wantProbes = append(wantProbes, uncertain)
		}
		f.engine.probeErrors = map[string]error{uncertain: errors.New("access denied")}
		_, err := f.call("preview", "results", filepath.Join(f.root, "hold.json"))
		if err == nil || !strings.Contains(err.Error(), "inconclusive") || !slices.Equal(f.engine.probes, wantProbes) || f.usage(t) != 0 {
			t.Fatalf("inconclusive probe %q: %v, probes %v", uncertain, err, f.engine.probes)
		}
	}
	f := newBucketFixture(t)
	prefix := strings.Repeat("a", 45)
	setReportsNamePrefix(t, f, prefix)
	base := prefix + "-results"
	f.engine.buckets[base] = &simulatedBucket{}
	_, err := f.call("preview", "results", "")
	if err == nil || !strings.Contains(err.Error(), "63") || !slices.Equal(f.engine.probes, []string{base}) {
		t.Fatalf("overlong account fallback: %v, probes %v", err, f.engine.probes)
	}
}

func TestBucketNewPreflightHold(t *testing.T) {
	f := newBucketFixture(t)
	path, p := f.preview(t, "results")
	f.engine.newPreflightError = errors.New("cannot guarantee exclusive creation")
	_, err := f.call("apply", "results", path, "--signature", f.sign(t, p))
	if !errors.Is(err, f.engine.newPreflightError) || f.usage(t) != 0 || f.engine.ensures != 0 {
		t.Fatalf("creation guard did not stop new reservation: %v", err)
	}
}

func TestBucketRecordedLocationAfterOperatorChange(t *testing.T) {
	f := newBucketFixture(t)
	path, p := f.preview(t, "results")
	_, err := f.call("apply", "results", path, "--signature", f.sign(t, p))
	must(t, err)
	replace(t, f.operator, p.StateBucket, "next-tooling-state")
	setReportsNamePrefix(t, f, "finance")
	f.engine.probes = nil
	_, retry := f.preview(t, "results")
	if retry.Binding != p.Binding || retry.StateBucket != p.StateBucket || len(f.engine.probes) != 0 {
		t.Fatalf("re-planned existing bucket at a new backend: %+v", retry)
	}
	replace(t, f.project, `"results"`, `"archive"`)
	_, next := f.preview(t, "archive")
	if next.Binding.StateBucket != "next-tooling-state" || next.Binding.PhysicalName != "finance-archive" {
		t.Fatalf("new reservation did not use current settings: %+v", next)
	}
}

func TestBucketLegacyBindingSurvivesUpgrade(t *testing.T) {
	// A v0.5 ledger row had no backend fields. The archived ensure plan
	// selects its original state bucket; its stored physical name selects both
	// its state key and the native S3 lock file. Never reconstruct the name.
	const raw = `{"id":"00112233445566778899aabbccddeeff","project":"reports","kind":"s3-bucket","name":"results","offering":"private-bucket","environment":"prod","account":"333333333333","bucket":"jaws-00112233445566778899aabbccddeeff0011223344556677","region":"us-east-1","provision_role":"arn:aws:iam::333333333333:role/example-provision","data_role":"arn:aws:iam::333333333333:role/reports-prod-data","recovery_role":"arn:aws:iam::111111111111:role/example-recovery","prefix":"uploads/"}`
	for _, phase := range []string{bucket.Ready, bucket.InFlight} {
		t.Run(phase, func(t *testing.T) {
			f := newBucketFixture(t)
			// Model the original protected owner binding for this installed bucket.
			var op bucketOperator
			must(t, record.Read(f.operator, &op))
			var legacy bucket.Binding
			must(t, json.Unmarshal([]byte(raw), &legacy))
			original := bucket.Plan{
				Format: "jaws.private-bucket.v1", Action: "ensure", Module: legacyBucketModule, Binding: legacy, Table: op.Table, ToolingAccount: "111111111111",
				StateBucket: op.StateBucket, StateRegion: op.StateRegion, StateKMSKey: op.StateKMSKey,
			}
			archive := filepath.Join(f.root, "v0.5-results.json")
			must(t, saveBucketPlan(archive, original))
			op.LegacyPlans = map[string]string{legacy.ID: archive}
			op.StateBucket = "new-tooling-state"
			target := op.Targets["reports"]["prod"]
			target.Region = "us-east-1"
			op.Targets["reports"]["prod"] = target
			updated, err := json.Marshal(op)
			must(t, err)
			write(t, f.operator, string(updated))
			encoded, err := json.Marshal(legacy)
			must(t, err)
			if string(encoded) != raw {
				t.Fatal("legacy binding serialization no longer matches DynamoDB's conditional write")
			}
			f.ledger.(*fixtureLedger).rows[[3]string{"reports", bucket.Kind, "results"}] = bucket.Record{Binding: legacy, Status: phase}
			versions := map[string]string{"v1": "first", "v2": "second"}
			state := &simulatedBucket{binding: legacy, ready: phase == bucket.Ready, versions: versions}
			f.engine.buckets[legacy.PhysicalName] = state
			setReportsNamePrefix(t, f, "finance")
			path, p := f.preview(t, "results")
			if p.Binding != legacy || p.StateBucket != original.StateBucket || p.StateRegion != original.StateRegion || p.Binding.BackendKey() != "jaws/private-bucket/"+legacy.PhysicalName+"/"+legacy.ID+".tfstate" {
				t.Fatalf("upgrade changed original storage location: %+v", p.Binding)
			}
			_, err = f.call("apply", "results", path, "--signature", f.sign(t, p))
			must(t, err)
			if len(f.engine.probes) != 0 || !state.ready || f.usage(t) != 1 {
				t.Fatal("retry selected a new allocation")
			}
			replace(t, f.project, `"results"`, `"archive"`)
			keepPath, keep := f.preview(t, "results")
			_, err = f.call("apply", "results", keepPath, "--signature", f.sign(t, keep))
			must(t, err)
			if keep.Binding != legacy || state.versions["v2"] != "second" || state.versions["v1"] != "first" || state.binding.RecoveryRole != legacy.RecoveryRole {
				t.Fatal("retention changed legacy data or access")
			}
			releasePath := filepath.Join(f.root, "release-legacy.json")
			_, err = f.call("review-release", "results", releasePath, "--disposition", "absent")
			must(t, err)
			var receipt capacityRelease
			must(t, record.Read(releasePath, &receipt))
			if receipt.StateBucket != original.StateBucket || receipt.StateRegion != original.StateRegion || receipt.StateKey != legacy.BackendKey() {
				t.Fatalf("owner receipt lost original state and lock location: %+v", receipt)
			}
			original.StateBucket = "different-archive-state"
			raw, err := json.Marshal(original)
			must(t, err)
			write(t, archive, string(raw))
			_, err = f.call("release", "results", releasePath)
			if err == nil || !strings.Contains(err.Error(), "stale") || f.usage(t) != 1 {
				t.Fatalf("changed archived backend authorized release: %v", err)
			}
			path, next := f.preview(t, "archive")
			if next.Binding.PhysicalName != "finance-archive" || next.Binding.ID == legacy.ID {
				t.Fatalf("replacement allocation: %+v", next)
			}
			_, err = f.call("apply", "archive", path, "--signature", f.sign(t, next))
			must(t, err)
			reg := filepath.Join(f.root, "platform/registries/onboarding.hcl")
			replace(t, reg, "\n  name_prefix = \"finance\"", "")
			_, preserved := f.preview(t, "archive")
			if preserved.Binding != next.Binding || f.usage(t) != 2 {
				t.Fatal("prefix removal renamed the newer allocation")
			}
		})
	}
}

func TestBucketDefinitiveCreateConflict(t *testing.T) {
	f := newBucketFixture(t)
	var op bucketOperator
	must(t, record.Read(f.operator, &op))
	op.OwnerKey = base64.StdEncoding.EncodeToString(f.signer.Public().(ed25519.PublicKey))
	raw, err := json.Marshal(op)
	must(t, err)
	write(t, f.operator, string(raw))
	path, p := f.preview(t, "results")
	f.engine.createError = bucket.ErrNameTaken
	_, err = f.call("apply", "results", path, "--signature", f.sign(t, p))
	if !errors.Is(err, bucket.ErrNameTaken) || f.usage(t) != 1 {
		t.Fatalf("lost conflict evidence or released a live writer: %v", err)
	}
	rec, err := f.ledger.Lookup(context.Background(), "reports", bucket.Kind, "results")
	must(t, err)
	if rec.Status != bucket.NameConflict || rec.Binding != p.Binding {
		t.Fatalf("wrong conflict record: %+v", rec)
	}
	_, err = f.call("preview", "results", "")
	if err == nil || !strings.Contains(err.Error(), "owner release") {
		t.Fatalf("unreconciled conflict admitted: %v", err)
	}
	f.engine.buckets["results"] = &simulatedBucket{}
	receiptPath := filepath.Join(f.root, "collision.json")
	_, err = f.call("review-release", "results", receiptPath, "--disposition", "collision")
	must(t, err)
	var receipt capacityRelease
	must(t, record.Read(receiptPath, &receipt))
	sig := filepath.Join(f.root, "owner-signature")
	write(t, sig, base64.StdEncoding.EncodeToString(ed25519.Sign(f.signer, []byte(receipt.digest()))))
	_, err = f.call("release", "results", receiptPath, "--signature", sig)
	must(t, err)
	path, next := f.preview(t, "results")
	if next.Binding.PhysicalName != "results-333333333333" || next.Binding.ID == p.Binding.ID || f.usage(t) != 0 {
		t.Fatalf("fresh preview after conflict: %+v", next)
	}
	f.engine.createError = nil
	f.requireApprovalHoldAfterCreate(t, path, f.sign(t, p))
	_, err = f.call("apply", "results", path, "--signature", f.sign(t, next))
	must(t, err)
}

func (f *bucketFixture) requireApprovalHoldAfterCreate(t *testing.T, path, sig string) {
	t.Helper()
	ensures := f.engine.ensures
	_, err := f.call("apply", "results", path, "--signature", sig)
	if err == nil || !strings.Contains(err.Error(), "approval required") || f.usage(t) != 0 || f.engine.ensures != ensures {
		t.Fatalf("old approval replayed: %v", err)
	}
}

func TestBucketLegacyUnexecutedPlanRequiresNewReview(t *testing.T) {
	f := newBucketFixture(t)
	_, p := f.preview(t, "results")
	p.Binding.PhysicalName = "jaws-00112233445566778899aabbccddeeff0011223344556677"
	p.Binding.StateKey, p.Binding.StateRegion, p.Binding.StateBucket = "", "", ""
	path := filepath.Join(f.root, "legacy-proposal.json")
	must(t, saveBucketPlan(path, p))
	f.requireApprovalHold(t, path, f.sign(t, p), "preview again")
}

func TestBucketOwnerCollisionEvidence(t *testing.T) {
	f := newBucketFixture(t)
	var op bucketOperator
	must(t, record.Read(f.operator, &op))
	op.OwnerKey = base64.StdEncoding.EncodeToString(f.signer.Public().(ed25519.PublicKey))
	raw, err := json.Marshal(op)
	must(t, err)
	write(t, f.operator, string(raw))

	path, p := f.preview(t, "results")
	f.engine.interrupt = true
	_, err = f.call("apply", "results", path, "--signature", f.sign(t, p))
	if err == nil || f.usage(t) != 1 {
		t.Fatalf("missing interrupted reservation: %v", err)
	}
	receiptPath := filepath.Join(f.root, "reconcile.json")
	_, err = f.call("review-release", "results", receiptPath, "--disposition", "collision")
	must(t, err)
	var receipt capacityRelease
	must(t, record.Read(receiptPath, &receipt))
	sig := filepath.Join(f.root, "owner-signature")
	write(t, sig, base64.StdEncoding.EncodeToString(ed25519.Sign(f.signer, []byte(receipt.digest()))))
	release := func() error {
		_, err := f.call("release", "results", receiptPath, "--signature", sig)
		return err
	}
	// Even a signed owner receipt does not authorize discarding a possibly
	// successful create. Unknown availability, managed ownership and absence
	// each fail the independent collision checks.
	f.engine.probeErrors = map[string]error{"results": errors.New("forbidden")}
	if err := release(); err == nil || f.usage(t) != 1 {
		t.Fatalf("released on ambiguous availability: %v", err)
	}
	delete(f.engine.probeErrors, "results")
	if err := release(); err == nil || f.usage(t) != 1 {
		t.Fatalf("released owned resource: %v", err)
	}
	delete(f.engine.buckets, "results")
	if err := release(); err == nil || f.usage(t) != 1 {
		t.Fatalf("released without a collision: %v", err)
	}
	f.engine.buckets["results"] = &simulatedBucket{}
	must(t, release())
	if f.usage(t) != 0 {
		t.Fatal("independent evidence of foreign ownership failed to release the slot")
	}
}
