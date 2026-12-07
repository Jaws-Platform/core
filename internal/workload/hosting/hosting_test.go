package hosting

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"testing"

	"github.com/Jaws-Platform/core/internal/workload/bucket"
)

type simulatedLedger struct {
	bucket.Ledger
	row     *bucket.Record
	charges int
}

func (s *simulatedLedger) Lookup(context.Context, string, string, string) (*bucket.Record, error) {
	return s.row, nil
}
func (s *simulatedLedger) ReserveHosting(_ context.Context, p Plan) error {
	if s.row == nil {
		s.row = &bucket.Record{Binding: p.Pair.Site, Status: bucket.InFlight}
		s.charges += 2
	}
	return nil
}
func (s *simulatedLedger) ReadyHosting(_ context.Context, _ Pair) error {
	s.row.Status = bucket.Ready
	return nil
}
func (s *simulatedLedger) RetainHosting(_ context.Context, _ Pair) error {
	s.row.Status = bucket.Retained
	return nil
}

type simulatedHosting struct {
	fail     bool
	attempts int
}

func (*simulatedHosting) Probe(context.Context, Plan, bool) error { return nil }
func (s *simulatedHosting) Ensure(context.Context, Plan, bool) (PublishBinding, error) {
	s.attempts++
	if s.fail {
		return PublishBinding{}, errors.New("interrupted after origin")
	}
	return PublishBinding{Distribution: "EXAMPLE"}, nil
}

func TestHostingApprovalAndRetry(t *testing.T) {
	p := Plan{Format: "jaws.public-static-site.v1", Action: "ensure", NeedsApproval: true}
	p.Pair.Site = bucket.Binding{ID: "reviewed", Name: "web", Kind: Kind, Project: "docs"}
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	key := base64.StdEncoding.EncodeToString(public)
	sign := func(plan Plan) string {
		return base64.StdEncoding.EncodeToString(ed25519.Sign(private, []byte(plan.Digest())))
	}
	ledger, engine := &simulatedLedger{}, &simulatedHosting{fail: true}
	if _, err := Apply(t.Context(), ledger, engine, p, p, "", key, "", ""); err == nil || ledger.charges != 0 {
		t.Fatal("admitted before approval")
	}
	changed := p
	changed.Policy = "new"
	if _, err := Apply(t.Context(), ledger, engine, p, changed, sign(p), key, "", ""); err == nil || ledger.charges != 0 {
		t.Fatal("accepted stale review")
	}
	if binding, err := Apply(t.Context(), ledger, engine, p, p, sign(p), key, "", ""); err == nil ||
		ledger.row.Status != bucket.InFlight || ledger.charges != 2 || binding.Distribution != "" {
		t.Fatalf("interrupted apply issued access or lost reservations: %+v, %v", binding, err)
	}
	engine.fail = false
	if binding, err := Apply(t.Context(), ledger, engine, p, p, sign(p), key, "", ""); err != nil ||
		ledger.row.Status != bucket.Ready || ledger.charges != 2 || binding.Distribution != "EXAMPLE" {
		t.Fatalf("retry failed to publish exact binding: %+v, %v", binding, err)
	}
}

func TestHostingAdoptionRequiresDistinctOwnerReview(t *testing.T) {
	p := Plan{Format: "jaws.public-static-site.v1", Action: "adopt"}
	p.Spec.Previous.Distribution = "EXISTING"
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	key := base64.StdEncoding.EncodeToString(public)
	signature := base64.StdEncoding.EncodeToString(ed25519.Sign(private, []byte(p.Digest())))
	ledger, engine := &simulatedLedger{}, &simulatedHosting{}
	fresh := p
	fresh.Action = "ensure"
	if _, err := Apply(t.Context(), ledger, engine, fresh, fresh, "", "", "", key); err == nil || engine.attempts != 0 {
		t.Fatal("ordinary apply adopted")
	}
	if _, err := Apply(t.Context(), ledger, engine, p, p, signature, key, "", key); err == nil || ledger.charges != 0 {
		t.Fatal("ordinary approval authorized adoption")
	}
	if _, err := Apply(t.Context(), ledger, engine, p, p, "", "", signature, key); err != nil || engine.attempts != 1 {
		t.Fatalf("owner-authorized adoption: %v", err)
	}
}
