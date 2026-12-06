package bucket

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// AdoptionPlan binds a reviewed transfer to two state keys, a protected
// enrollment, the existing bucket policy, and the exact bytes to write.
type AdoptionPlan struct {
	Format              string  `json:"format"`
	Binding             Binding `json:"binding"`
	Repository          string  `json:"repository"`
	PolicyRevision      string  `json:"policy_revision"`
	ToolingAccount      string  `json:"tooling_account"`
	Table               string  `json:"provisioning_table"`
	Limit               int     `json:"max_per_project"`
	SourceKey           string  `json:"source_key"`
	SourceVersion       string  `json:"source_version"`
	SourceSHA           string  `json:"source_sha256"`
	RemainingSHA        string  `json:"remaining_sha256"`
	AdoptedSHA          string  `json:"adopted_sha256"`
	ReviewSHA           string  `json:"review_sha256"`
	LegacyWriterHoldSHA string  `json:"legacy_writer_hold_sha256"`
	Expires             string  `json:"expires_utc"`
}

const AdoptionFormat = "jaws.private-bucket-adoption.v1"

func (p AdoptionPlan) Digest() string {
	data, _ := json.Marshal(p)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (p AdoptionPlan) CheckApproval(key, signature string, now time.Time) error {
	expires, err := time.Parse(time.RFC3339, p.Expires)
	if err != nil || !now.Before(expires) {
		return errors.New("adoption approval is expired or missing a deadline")
	}
	if p.Format != AdoptionFormat || p.Binding.AdoptedConfig == "" || p.Binding.ReaderRole != "" ||
		p.Limit < 1 || p.SourceKey == "" || p.SourceVersion == "" || p.SourceKey == p.Binding.BackendKey() {
		return errors.New("invalid adopted bucket plan")
	}
	return VerifySignature(key, signature, p.Digest())
}

// AdoptionVersion identifies the exact bytes observed at a state key.
type AdoptionVersion struct {
	Version, ETag, SHA string
}

type AdoptionState interface {
	Lock(context.Context, string) (func(context.Context) error, error)
	Read(context.Context, string) (AdoptionVersion, error)
	Write(context.Context, string, []byte, AdoptionVersion) (AdoptionVersion, error)
}

// Adopt changes only ownership records and the two protected state objects.
// The caller has verified the native split, live bucket and owner signature.
func Adopt(ctx context.Context, store Ledger, state AdoptionState, p AdoptionPlan, remaining, adopted []byte) (result *Record, failure error) {
	if p.Binding.ReaderRole != "" {
		return nil, errors.New("adoption preserves the existing policy and cannot add a reader role")
	}
	if fmt.Sprintf("%x", sha256.Sum256(remaining)) != p.RemainingSHA || fmt.Sprintf("%x", sha256.Sum256(adopted)) != p.AdoptedSHA {
		return nil, errors.New("state payloads differ from the approved handoff")
	}
	b := p.Binding
	// The source lock precedes the destination lock for every transfer.
	unlockSource, err := state.Lock(ctx, p.SourceKey)
	if err != nil {
		return nil, err
	}
	defer func() { failure = errors.Join(failure, releaseAdoptionLock(ctx, unlockSource)) }()
	unlockTarget, err := state.Lock(ctx, b.BackendKey())
	if err != nil {
		return nil, err
	}
	defer func() { failure = errors.Join(failure, releaseAdoptionLock(ctx, unlockTarget)) }()

	source, err := state.Read(ctx, p.SourceKey)
	if err != nil {
		return nil, err
	}
	target, err := state.Read(ctx, b.BackendKey())
	if err != nil {
		return nil, err
	}
	original := source.Version == p.SourceVersion && source.SHA == p.SourceSHA
	transferred := source.Version != "" && source.SHA == p.RemainingSHA
	if (!original && !transferred) || (target.Version != "" && target.SHA != p.AdoptedSHA) {
		return nil, errors.New("backend state changed outside the approved handoff")
	}
	rec, err := store.Lookup(ctx, b.Project, b.Kind, b.Name)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		if !original || target.Version != "" {
			return nil, errors.New("pre-existing transfer state has no matching ownership reservation")
		}
		rec, err = store.Reserve(ctx, b, p.Limit)
		if err != nil {
			return nil, err
		}
	}
	if rec == nil || rec.Binding != b || (rec.Status != InFlight && rec.Status != Ready) {
		return nil, errors.New("adoption matches no eligible ownership reservation")
	}
	if rec.Status == Ready {
		if !transferred || target.SHA != p.AdoptedSHA {
			return nil, errors.New("ready binding differs from the completed transfer")
		}
		return rec, nil
	}
	if transferred && target.Version == "" {
		return nil, errors.New("source state was withdrawn without the reviewed target state")
	}
	if target.Version == "" {
		target, err = state.Write(ctx, b.BackendKey(), adopted, target)
		if err != nil {
			return nil, err
		}
		if target.Version == "" || target.SHA != p.AdoptedSHA {
			return nil, errors.New("adopted state did not read back at the approved digest")
		}
	}
	if original {
		source, err = state.Write(ctx, p.SourceKey, remaining, source)
		if err != nil {
			return nil, err
		}
		if source.Version == "" || source.SHA != p.RemainingSHA {
			return nil, errors.New("remaining state did not read back at the approved digest")
		}
	}
	for _, item := range []struct {
		key  string
		want AdoptionVersion
	}{{b.BackendKey(), target}, {p.SourceKey, source}} {
		current, err := state.Read(ctx, item.key)
		if err != nil {
			return nil, err
		}
		if current != item.want {
			return nil, errors.New("a state version changed before the ownership registration")
		}
	}
	if err := store.Transition(ctx, b, InFlight, Ready); err != nil {
		return nil, err
	}
	return &Record{Binding: b, Status: Ready}, nil
}

func releaseAdoptionLock(ctx context.Context, release func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	return release(ctx)
}
