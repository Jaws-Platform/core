package bucket

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"testing"
)

type adoptionFixture struct {
	// The fixture implements only the ledger calls used by adoption.
	Ledger
	versions map[string]AdoptionVersion
	held     map[string]bool
	record   *Record
	calls    []string
	failOnce string
}

func (f *adoptionFixture) Lock(_ context.Context, key string) (func(context.Context) error, error) {
	if f.held[key] {
		return nil, errors.New("held")
	}
	f.held[key] = true
	return func(context.Context) error { delete(f.held, key); return nil }, nil
}

func (f *adoptionFixture) Read(_ context.Context, key string) (AdoptionVersion, error) {
	if !f.held[key] {
		return AdoptionVersion{}, errors.New("read without a lock")
	}
	return f.versions[key], nil
}

func (f *adoptionFixture) Write(_ context.Context, key string, data []byte, prior AdoptionVersion) (AdoptionVersion, error) {
	if f.record == nil || f.record.Status != InFlight || !f.held[key] || f.versions[key] != prior {
		return AdoptionVersion{}, errors.New("unsafe state write")
	}
	f.calls = append(f.calls, key)
	next := AdoptionVersion{Version: "new-" + key, ETag: "new", SHA: adoptionHash(data)}
	f.versions[key] = next
	if f.failOnce == key {
		f.failOnce = ""
		return AdoptionVersion{}, errors.New("response lost after S3 accepted the write")
	}
	return next, nil
}

func (f *adoptionFixture) Lookup(context.Context, string, string, string) (*Record, error) {
	return f.record, nil
}

func (f *adoptionFixture) Reserve(_ context.Context, b Binding, limit int) (*Record, error) {
	if f.record != nil || limit != 1 || len(f.held) != 2 {
		return nil, errors.New("unexpected reservation")
	}
	f.calls = append(f.calls, "reserve")
	f.record = &Record{Binding: b, Status: InFlight}
	return f.record, nil
}

func (f *adoptionFixture) Transition(_ context.Context, b Binding, from, to string) error {
	if f.record.Binding != b || f.record.Status != from || len(f.held) != 2 {
		return errors.New("unsafe transition")
	}
	f.calls = append(f.calls, to)
	f.record.Status = to
	return nil
}

func adoptionHash(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func TestAdoptStateOnly(t *testing.T) {
	oldBytes, newBytes := []byte("remaining"), []byte("adopted")
	b := Binding{Project: "example", Kind: Kind, Name: "positions", StateKey: "new"}
	p := AdoptionPlan{Binding: b, SourceKey: "old", SourceVersion: "initial",
		SourceSHA: adoptionHash([]byte("original")), RemainingSHA: adoptionHash(oldBytes),
		AdoptedSHA: adoptionHash(newBytes), Limit: 1}
	fixture := func() *adoptionFixture {
		return &adoptionFixture{
			held: make(map[string]bool),
			versions: map[string]AdoptionVersion{
				"old": {Version: "initial", ETag: "original", SHA: p.SourceSHA},
			},
		}
	}
	for _, interruption := range []string{"", "new", "old"} {
		t.Run("retry-"+interruption, func(t *testing.T) {
			f := fixture()
			f.failOnce = interruption
			r, err := Adopt(t.Context(), f, f, p, oldBytes, newBytes)
			if interruption != "" {
				if err == nil || f.record.Status != InFlight || len(f.held) != 0 {
					t.Fatalf("partial operation was not recoverable: %+v %v", f, err)
				}
				r, err = Adopt(t.Context(), f, f, p, oldBytes, newBytes)
			}
			if err != nil || r.Status != Ready || !slices.Equal(f.calls, []string{"reserve", "new", "old", Ready}) {
				t.Fatalf("unexpected handoff outcome: %+v %v", f, err)
			}
			if _, err := Adopt(t.Context(), f, f, p, oldBytes, newBytes); err != nil || len(f.calls) != 4 {
				t.Fatalf("completed replay mutated state: %+v %v", f, err)
			}
		})
	}
	t.Run("new reader", func(t *testing.T) {
		f := fixture()
		changed := p
		changed.Binding.ReaderRole = "arn:aws:iam::333333333333:role/reader"
		if _, err := Adopt(t.Context(), f, f, changed, oldBytes, newBytes); err == nil || len(f.calls) != 0 {
			t.Fatalf("adoption modified reader access: %+v %v", f, err)
		}
	})
	t.Run("foreign target", func(t *testing.T) {
		f := fixture()
		f.versions["new"] = AdoptionVersion{Version: "another", ETag: "another", SHA: "another"}
		if _, err := Adopt(t.Context(), f, f, p, oldBytes, newBytes); err == nil || len(f.calls) != 0 {
			t.Fatalf("foreign state was not protected: %+v %v", f, err)
		}
	})
	t.Run("changed source version", func(t *testing.T) {
		f := fixture()
		f.versions["old"] = AdoptionVersion{Version: "later", ETag: "original", SHA: p.SourceSHA}
		if _, err := Adopt(t.Context(), f, f, p, oldBytes, newBytes); err == nil || len(f.calls) != 0 {
			t.Fatalf("changed version was not protected: %+v %v", f, err)
		}
	})
	t.Run("target locked by another writer", func(t *testing.T) {
		f := fixture()
		f.held["new"] = true
		if _, err := Adopt(t.Context(), f, f, p, oldBytes, newBytes); err == nil || len(f.calls) != 0 || !f.held["new"] || f.held["old"] {
			t.Fatalf("foreign lock was not protected: %+v %v", f, err)
		}
	})
}
