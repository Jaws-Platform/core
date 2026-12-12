package images

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"testing"

	"github.com/Jaws-Platform/core/internal/workload/bucket"
)

type ledger struct {
	bucket.Ledger
	row *bucket.Record
}

func (l *ledger) Lookup(context.Context, string, string, string) (*bucket.Record, error) {
	return l.row, nil
}
func (l *ledger) Reserve(_ context.Context, b bucket.Binding, limit int) (*bucket.Record, error) {
	if l.row == nil {
		if limit < 1 {
			return nil, errors.New("quota reached")
		}
		l.row = &bucket.Record{Binding: b, Status: bucket.InFlight}
	}
	return l.row, nil
}
func (l *ledger) Transition(_ context.Context, _ bucket.Binding, _, to string) error {
	l.row.Status = to
	return nil
}

type engine struct {
	fail  bool
	ready []bool
}

func (e *engine) Ensure(_ context.Context, p Plan, ready bool) (Output, error) {
	e.ready = append(e.ready, ready)
	if e.fail {
		return Output{}, errors.New("interrupted")
	}
	return Output{ARN: "arn:" + p.Binding.PhysicalName}, nil
}

func TestApplyReservesResumesAndRetains(t *testing.T) {
	ctx := t.Context()
	public, private, _ := ed25519.GenerateKey(nil)
	key := base64.StdEncoding.EncodeToString(public)
	plan := Plan{Format: Format, Action: "ensure", Limit: 1, NeedsApproval: true,
		Binding: bucket.Binding{ID: "0123456789abcdef0123456789abcdef", Project: "gateway", Kind: Kind, Name: "gateway", PhysicalName: "gateway"}}
	sign := func(p Plan) string {
		return base64.StdEncoding.EncodeToString(ed25519.Sign(private, []byte(p.Digest())))
	}
	store, tofu := &ledger{}, &engine{fail: true}

	if _, err := Apply(ctx, store, tofu, plan, plan, "", key); err == nil || store.row != nil {
		t.Fatalf("unsigned apply: %v, reserved %v", err, store.row)
	}
	changed := plan
	changed.Spec.KeepImages = 5
	if _, err := Apply(ctx, store, tofu, plan, changed, sign(plan), key); err == nil || store.row != nil {
		t.Fatalf("stale plan: %v", err)
	}
	if _, err := Apply(ctx, store, tofu, plan, plan, sign(plan), key); err == nil || store.row.Status != bucket.InFlight {
		t.Fatalf("interrupted apply: %v, %+v", err, store.row)
	}
	tofu.fail = false
	out, err := Apply(ctx, store, tofu, plan, plan, sign(plan), key)
	if err != nil || out.ARN != "arn:gateway" || store.row.Status != bucket.Ready {
		t.Fatalf("resumed apply: %v, %+v", err, store.row)
	}
	if _, err := Apply(ctx, store, tofu, plan, plan, sign(plan), key); err != nil || len(tofu.ready) != 3 || tofu.ready[1] || !tofu.ready[2] {
		t.Fatalf("repeat apply: %v, ready flags %v", err, tofu.ready)
	}

	other := plan
	other.Binding.ID = "ffffffffffffffffffffffffffffffff"
	if _, err := Apply(ctx, store, tofu, other, other, sign(other), key); err == nil {
		t.Fatal("applied over another binding")
	}
	retain := plan
	retain.Action = "retain"
	if _, err := Apply(ctx, store, tofu, retain, retain, sign(retain), key); err != nil || store.row.Status != bucket.Retained || len(tofu.ready) != 3 {
		t.Fatalf("retain: %v, %+v", err, store.row)
	}
	if _, err := Apply(ctx, store, tofu, plan, plan, sign(plan), key); err == nil {
		t.Fatal("applied a retained binding")
	}
}
