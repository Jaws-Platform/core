package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Jaws-Platform/contract/examples"
	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/workload/bucket"
)

const reportsRepository = "https://git.example.org/teams/reports"

type simulatedBucket struct {
	binding  bucket.Binding
	ready    bool
	versions map[string]string
}

// The simulated create receipt is independent of access readiness.
type simulatedBucketEngine struct {
	mu                  sync.Mutex
	buckets             map[string]*simulatedBucket
	probeErrors         map[string]error
	probes              []string
	newPreflightError   error
	createError         error
	interrupt           bool
	ensures, preflights int
}

func (s *simulatedBucketEngine) NameTaken(_ context.Context, b bucket.Binding) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.probes = append(s.probes, b.PhysicalName)
	return s.buckets[b.PhysicalName] != nil, s.probeErrors[b.PhysicalName]
}

func (s *simulatedBucketEngine) PreflightNew(context.Context, bucket.Binding) error {
	return s.newPreflightError
}

func (s *simulatedBucketEngine) Preflight(context.Context, bucket.Binding) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.preflights++
	return nil
}

func (s *simulatedBucketEngine) Ensure(_ context.Context, b bucket.Binding, ready bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensures++
	if s.createError != nil {
		return s.createError
	}
	state := s.buckets[b.PhysicalName]
	if state == nil {
		if ready {
			return errors.New("expected an existing bucket")
		}
		state = &simulatedBucket{binding: b, versions: map[string]string{}}
		s.buckets[b.PhysicalName] = state
		if s.interrupt {
			s.interrupt = false
			return errors.New("lost create response")
		}
	}
	if state.binding != b {
		return errors.New("ownership ambiguous; owner reconciliation required")
	}
	state.ready = true
	return nil
}

func (s *simulatedBucketEngine) VerifyConflict(_ context.Context, b bucket.Binding) error {
	if state := s.buckets[b.PhysicalName]; state != nil && state.binding.ID == b.ID {
		return errors.New("managed bucket exists")
	}
	return nil
}

func (s *simulatedBucketEngine) VerifyAbsent(_ context.Context, b bucket.Binding) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.buckets[b.PhysicalName] != nil {
		return errors.New("bucket still exists")
	}
	return nil
}

type fixtureLedger struct {
	mu   sync.Mutex
	rows map[[3]string]bucket.Record
}

func (s *fixtureLedger) Lookup(_ context.Context, project, kind, name string) (*bucket.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.rows[[3]string{project, kind, name}]
	if !ok {
		return nil, nil
	}
	return &r, nil
}

func (s *fixtureLedger) List(_ context.Context, project, kind string) ([]bucket.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var rows []bucket.Record
	for key, r := range s.rows {
		if key[0] == project && key[1] == kind {
			rows = append(rows, r)
		}
	}
	return rows, nil
}

func (s *fixtureLedger) Usage(ctx context.Context, project, kind string) (int, error) {
	rows, err := s.List(ctx, project, kind)
	return len(rows), err
}

func (s *fixtureLedger) Reserve(_ context.Context, b bucket.Binding, limit int) (*bucket.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := [3]string{b.Project, b.Kind, b.Name}
	if r, ok := s.rows[key]; ok {
		return &r, nil
	}
	occupied := 0
	for k := range s.rows {
		if k[0] == b.Project && k[1] == b.Kind {
			occupied++
		}
	}
	if occupied >= limit {
		return nil, fmt.Errorf("quota: %d occupied, limit %d", occupied, limit)
	}
	r := bucket.Record{Binding: b, Status: bucket.InFlight}
	s.rows[key] = r
	return &r, nil
}

func (s *fixtureLedger) Transition(_ context.Context, b bucket.Binding, from, to string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := [3]string{b.Project, b.Kind, b.Name}
	r := s.rows[key]
	if r.Binding != b || r.Status != from {
		return errors.New("changed binding")
	}
	r.Status = to
	s.rows[key] = r
	return nil
}

func (s *fixtureLedger) Release(_ context.Context, b bucket.Binding, from string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := [3]string{b.Project, b.Kind, b.Name}
	r := s.rows[key]
	if r.Binding != b || r.Status != from {
		return errors.New("changed binding")
	}
	delete(s.rows, key)
	return nil
}

type bucketFixture struct {
	root, platform, project, operator, repository string
	signer                                        ed25519.PrivateKey
	ledger                                        bucket.Ledger
	engine                                        *simulatedBucketEngine
}

func newBucketFixture(t *testing.T) *bucketFixture {
	t.Helper()
	root := t.TempDir()
	must(t, os.CopyFS(root, examples.Files()))
	public, private, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	f := &bucketFixture{
		root: root, platform: filepath.Join(root, "platform/platform.hcl"), project: filepath.Join(root, "projects/reports.hcl"),
		operator: filepath.Join(root, "operator.json"), repository: reportsRepository, signer: private,
		ledger: &fixtureLedger{rows: map[[3]string]bucket.Record{}},
		engine: &simulatedBucketEngine{buckets: map[string]*simulatedBucket{}},
	}
	var op bucketOperator
	must(t, json.Unmarshal([]byte(read(t, "../../examples/private-bucket/operator.json")), &op))
	op.ApprovalKey = base64.StdEncoding.EncodeToString(public)
	data, err := json.Marshal(op)
	must(t, err)
	write(t, f.operator, string(data))
	return f
}

func (f *bucketFixture) call(command, name, plan string, flags ...string) (string, error) {
	args := []string{command, "--platform", f.platform, "--project", f.project, "--repository", f.repository, "--operator", f.operator}
	if name != "" {
		args = append(args, "--resource", name)
	}
	if plan != "" {
		args = append(args, "--plan", plan)
	}
	var out bytes.Buffer
	open := func(context.Context, bucketOperator, string) (bucket.Ledger, bucket.Engine, error) {
		return f.ledger, f.engine, nil
	}
	err := runBucket(context.Background(), append(args, flags...), &out, io.Discard, open)
	return out.String(), err
}

func (f *bucketFixture) preview(t *testing.T, name string) (string, bucket.Plan) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "reviewed.json")
	_, err := f.call("preview", name, path)
	must(t, err)
	var p bucket.Plan
	must(t, json.Unmarshal([]byte(read(t, path)), &p))
	return path, p
}

func (f *bucketFixture) sign(t *testing.T, p bucket.Plan) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "signature")
	sig := ed25519.Sign(f.signer, []byte(p.Digest()))
	write(t, path, base64.StdEncoding.EncodeToString(sig))
	return path
}

func (f *bucketFixture) usage(t *testing.T) int {
	t.Helper()
	n, err := f.ledger.Usage(context.Background(), "reports", bucket.Kind)
	must(t, err)
	return n
}

func (f *bucketFixture) requireApprovalHold(t *testing.T, path, sig, want string) {
	t.Helper()
	_, err := f.call("apply", "results", path, "--signature", sig)
	if err == nil || !strings.Contains(err.Error(), want) || f.usage(t) != 0 || f.engine.preflights != 0 || f.engine.ensures != 0 {
		t.Fatalf("expected %q before reservation or provisioning, got %v", want, err)
	}
}

func TestBucketGrantEntryPoints(t *testing.T) {
	for _, tc := range []struct{ name, field string }{
		{"absent-grant", "infrastructure_grants"}, {"environment", "environments"}, {"name", "allowed_names"}, {"versioning", "versioning"}, {"offering", "infrastructure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBucketFixture(t)
			if tc.name == "offering" {
				types := filepath.Join(f.root, "platform/registries/infrastructure.hcl")
				src := read(t, types)
				write(t, types, src+"\n"+strings.Replace(src, "private-bucket", "other-bucket", 1))
				replace(t, f.project, "private-bucket", "other-bucket")
			} else {
				f.project = filepath.Join(f.root, "rejected/bucket-"+tc.name+".hcl")
			}
			if tc.name == "absent-grant" {
				f.repository = "https://git.example.com/engineering/ml/forecast-service"
			}
			path := filepath.Join(f.root, "denied.json")
			for _, command := range []string{"preview", "apply"} {
				_, err := f.call(command, "results", path)
				if err == nil || !strings.Contains(err.Error(), tc.field) {
					t.Fatalf("%s: expected denial identifying %s, got %v", command, tc.field, err)
				}
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) || f.usage(t) != 0 || f.engine.preflights != 0 {
				t.Fatal("denied declaration produced a plan, reservation or engine call")
			}
		})
	}
}

func TestBucketProtectedApproval(t *testing.T) {
	f := newBucketFixture(t)
	path, p := f.preview(t, "results")
	if !p.NeedsApproval || p.Binding.Environment != "prod" || p.Binding.Account != "333333333333" {
		t.Fatalf("unexpected prod plan: %+v", p)
	}
	f.requireApprovalHold(t, path, "", "approval required")
	sig := f.sign(t, p)

	// A changed access scope changes the reviewed operation even with the same HCL.
	write(t, f.operator, strings.ReplaceAll(read(t, f.operator), "uploads/", "incoming/"))
	f.requireApprovalHold(t, path, sig, "preview again")
	path, p = f.preview(t, "results")
	f.requireApprovalHold(t, path, sig, "approval required")
	sig = f.sign(t, p)

	// Change a registry while keeping the reviewed declaration and platform entry file intact.
	replace(t, filepath.Join(f.root, "platform/registries/projects.hcl"), "max_per_project      = 2", "max_per_project      = 3")
	f.requireApprovalHold(t, path, sig, "preview again")
	path, p = f.preview(t, "results")
	f.requireApprovalHold(t, path, sig, "approval required")
	_, err := f.call("apply", "results", path, "--signature", f.sign(t, p))
	must(t, err)
	if f.usage(t) != 1 || len(f.engine.buckets) != 1 || !f.engine.buckets[p.Binding.PhysicalName].ready {
		t.Fatal("fresh approval did not yield one ready binding")
	}
}

func TestBucketLastSlotAndReenrollment(t *testing.T) {
	exerciseBucketLastSlot(t, newBucketFixture(t))
}

func exerciseBucketLastSlot(t *testing.T, f *bucketFixture) {
	t.Helper()
	reg := filepath.Join(f.root, "platform/registries/projects.hcl")
	offerings := filepath.Join(f.root, "platform/registries/infrastructure.hcl")
	src := read(t, offerings)
	write(t, offerings, src+"\n"+strings.Replace(src, "private-bucket", "other-bucket", 1))
	replace(t, reg, "[\"private-bucket\"]", "[\"private-bucket\", \"other-bucket\"]")
	replace(t, reg, "[\"results\", \"archive\"]", "[\"results\", \"archive\", \"past\"]")

	// Occupy the first slot and retain it by removing its declaration.
	original := read(t, f.project)
	write(t, f.project, strings.NewReplacer("\"results\"", "\"past\"", "\"prod\"", "\"dev\"").Replace(original))
	first, _ := f.preview(t, "past")
	_, err := f.call("apply", "past", first)
	must(t, err)
	write(t, f.project, original+"\nresource \"archive\" {\n  uses = \"other-bucket\"\n  environment = \"dev\"\n}\n")
	retain, _ := f.preview(t, "past")
	_, err = f.call("apply", "past", retain)
	must(t, err)

	// The enrollments share a project identity across repository and policy revisions.
	f.repository = "https://git.example.org/new-team/reports"
	replace(t, reg, reportsRepository, f.repository)
	if f.usage(t) != 1 {
		t.Fatal("re-enrollment lost retained usage")
	}
	prod, p := f.preview(t, "results")
	dev, d := f.preview(t, "archive")
	if p.Binding.Environment == d.Binding.Environment || p.Binding.Offering == d.Binding.Offering || !p.NeedsApproval || d.NeedsApproval || f.usage(t) != 1 {
		t.Fatal("requests must preview independently across targets using the same final slot")
	}

	sig := f.sign(t, p)
	start := make(chan struct{})
	results := make(chan error, 2)
	go func() { <-start; _, err := f.call("apply", "results", prod, "--signature", sig); results <- err }()
	go func() { <-start; _, err := f.call("apply", "archive", dev); results <- err }()
	close(start)
	successes := 0
	for range 2 {
		if err := <-results; err == nil {
			successes++
		} else if !strings.Contains(err.Error(), "2 occupied") {
			t.Fatal(err)
		}
	}
	if successes != 1 || f.usage(t) != 2 || len(f.engine.buckets) != 2 {
		t.Fatalf("expected one winning apply and one retained slot; wins %d usage %d buckets %d", successes, f.usage(t), len(f.engine.buckets))
	}
}

func TestBucketZeroPausesNewCreation(t *testing.T) {
	f := newBucketFixture(t)
	replace(t, f.project, "\"prod\"", "\"dev\"")
	reg := filepath.Join(f.root, "platform/registries/projects.hcl")
	path, previous := f.preview(t, "results")
	replace(t, reg, "max_per_project      = 2", "max_per_project      = 0")
	_, err := f.call("apply", "results", path)
	if err == nil {
		t.Fatal("stale nonzero grant admitted")
	}
	_, err = f.call("preview", "results", filepath.Join(f.root, "zero-plan.json"))
	if err == nil || !strings.Contains(err.Error(), "limit 0") || f.usage(t) != 0 || f.engine.ensures != 0 {
		t.Fatalf("zero limit admitted create: %v", err)
	}
	// A caller submitting current inputs directly still cannot reserve against a zero ceiling.
	current, err := config.LoadPlatform(f.platform)
	must(t, err)
	previous.Limit, previous.Policy = 0, current.PolicyRevision
	matching := filepath.Join(f.root, "matching.json")
	must(t, saveBucketPlan(matching, previous))
	_, err = f.call("apply", "results", matching)
	if err == nil || !strings.Contains(err.Error(), "limit 0") || f.usage(t) != 0 || f.engine.ensures != 0 {
		t.Fatalf("trusted apply failed to enforce zero limit: %v", err)
	}
}

func TestBucketInterruptedCreateAndReconciliation(t *testing.T) {
	for _, ambiguous := range []bool{false, true} {
		name := "proven ownership"
		if ambiguous {
			name = "ambiguous ownership"
		}
		t.Run(name, func(t *testing.T) {
			f := newBucketFixture(t)
			replace(t, f.project, "\"prod\"", "\"dev\"")
			path, p := f.preview(t, "results")
			f.engine.interrupt = true
			_, err := f.call("apply", "results", path)
			if err == nil || !strings.Contains(err.Error(), "lost create response") {
				t.Fatalf("expected interrupted create, got %v", err)
			}
			state := f.engine.buckets[p.Binding.PhysicalName]
			before, err := f.ledger.Lookup(context.Background(), "reports", bucket.Kind, "results")
			must(t, err)
			if state == nil || state.ready || before == nil || before.Status != bucket.InFlight || before.Binding != p.Binding || state.binding != p.Binding || f.usage(t) != 1 {
				t.Fatal("failed create lost reservation or marked access ready")
			}
			if ambiguous {
				// A matching physical name with missing create attribution cannot be adopted.
				state.binding.ID = ""
			}
			_, err = f.call("apply", "results", path)
			if ambiguous {
				if err == nil || !strings.Contains(err.Error(), "reconciliation") || state.ready {
					t.Fatalf("expected a hold for ambiguous ownership, got %v", err)
				}
			} else {
				must(t, err)
				out, err := f.call("apply", "results", path)
				must(t, err)
				if !strings.Contains(out, p.Binding.PhysicalName) || !strings.Contains(out, p.Binding.DataRole) || !strings.Contains(out, p.Binding.Prefix) || !state.ready {
					t.Fatalf("incomplete readiness receipt: %s", out)
				}
			}
			after, err := f.ledger.Lookup(context.Background(), "reports", bucket.Kind, "results")
			must(t, err)
			status := bucket.Ready
			if ambiguous {
				status = bucket.InFlight
			}
			if after == nil || after.Binding != before.Binding || after.Status != status || len(f.engine.buckets) != 1 || f.usage(t) != 1 {
				t.Fatal("retry changed reservation, physical identity or quota")
			}
		})
	}
}

func TestBucketRetainOnRename(t *testing.T) {
	f := newBucketFixture(t)
	replace(t, f.project, "\"prod\"", "\"dev\"")
	path, p := f.preview(t, "results")
	_, err := f.call("apply", "results", path)
	must(t, err)
	state := f.engine.buckets[p.Binding.PhysicalName]
	state.versions["version-1"] = "first contents"
	state.versions["version-2"] = "second contents"
	calls := f.engine.ensures
	replace(t, f.project, "\"results\"", "\"archive\"")
	inventory, err := f.call("preview", "", "")
	must(t, err)
	if !strings.Contains(inventory, "retain\tresults") || !strings.Contains(inventory, "1 occupied") || !strings.Contains(inventory, "requested\tarchive") {
		t.Fatalf("unexpected rename preview: %s", inventory)
	}
	retention, keep := f.preview(t, "results")
	if keep.Action != "retain" || keep.Binding != p.Binding {
		t.Fatal("removal proposed a different binding")
	}
	_, err = f.call("apply", "results", retention)
	must(t, err)
	_, err = f.call("apply", "results", retention)
	must(t, err)
	r, err := f.ledger.Lookup(context.Background(), "reports", bucket.Kind, "results")
	must(t, err)
	if r.Status != bucket.Retained || f.usage(t) != 1 || len(f.engine.buckets) != 1 || f.engine.ensures != calls ||
		r.Binding.RecoveryRole != p.Binding.RecoveryRole || state.binding != r.Binding || !state.ready ||
		state.versions["version-1"] != "first contents" || state.versions["version-2"] != "second contents" {
		t.Fatal("retention changed versions, recovery access, managed binding or slot")
	}
	_, next := f.preview(t, "archive")
	if next.Binding.ID == p.Binding.ID || next.Binding.PhysicalName == p.Binding.PhysicalName {
		t.Fatal("rename adopted retained bucket")
	}
	// Reintroducing the old name requires explicit owner reconciliation.
	replace(t, f.project, "\"archive\"", "\"results\"")
	_, err = f.call("apply", "results", path)
	if err == nil || !strings.Contains(err.Error(), "reconciliation") {
		t.Fatalf("expected retained name to block adoption, got %v", err)
	}
}
