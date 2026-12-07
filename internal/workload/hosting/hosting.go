// Package hosting admits and reconciles public static sites and their dedicated origins.
package hosting

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Jaws-Platform/core/internal/workload/bucket"
)

const Kind = "static-site"

type Pair struct {
	Site, Origin bucket.Binding
}

type Ledger interface {
	bucket.Ledger
	ReserveHosting(context.Context, Plan) error
	ReadyHosting(context.Context, Pair) error
	RetainHosting(context.Context, Pair) error
}

type Ownership struct {
	Bucket string `json:"bucket"`
	Key    string `json:"key"`
	Region string `json:"region"`
	Owner  string `json:"expected_bucket_owner"`
}

// PublishBinding uses the Core publisher's existing operator-binding format.
type PublishBinding struct {
	Site         string    `json:"site"`
	URL          string    `json:"url"`
	Bucket       string    `json:"bucket"`
	Prefix       string    `json:"prefix"`
	Region       string    `json:"region"`
	Owner        string    `json:"expected_bucket_owner"`
	Distribution string    `json:"distribution_id"`
	Ownership    Ownership `json:"ownership_state"`
	Managed      string    `json:"managed_hosting,omitempty"`
}

// Spec is derived exclusively from owner declarations and protected operator
// inputs. Previous binds an adoption to the existing destination and record.
type Spec struct {
	Site, URL, Hostname, ZoneID, Certificate, DNSRole, ErrorPage string
	Previous                                                     PublishBinding
	Import                                                       ImportIdentity
}

type ImportIdentity struct {
	OACID, OACName, FunctionName, Deployment   string
	BucketTags, DistributionTags, SourceStates string // canonical JSON
}

type SourceState struct {
	Bucket  string `json:"bucket"`
	Key     string `json:"key"`
	Owner   string `json:"expected_bucket_owner"`
	Region  string `json:"region"`
	Version string `json:"version_id"`
}

func (s Spec) Digest() string {
	raw, _ := json.Marshal(s)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

type Plan struct {
	Format, Action, Repository, Policy, Table, ToolingAccount, Module string
	Pair                                                              Pair
	Spec                                                              Spec
	SiteLimit, OriginLimit                                            int
	NeedsApproval                                                     bool
}

func (p Plan) Digest() string {
	raw, _ := json.Marshal(p)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

type Engine interface {
	Probe(context.Context, Plan, bool) error
	Ensure(context.Context, Plan, bool) (PublishBinding, error)
}

// Apply receives a fresh resolution of the protected inputs. Both reservations
// and their readiness transitions are atomic. Interrupted AWS work holds both
// slots and may only resume with the same immutable pair.
func Apply(ctx context.Context, ledger Ledger, engine Engine, reviewed, current Plan, approval, approvalKey, owner, ownerKey string) (PublishBinding, error) {
	if reviewed != current || current.Format != "jaws.public-static-site.v1" {
		return PublishBinding{}, errors.New("reviewed hosting plan or governing policy changed; preview again")
	}
	if current.NeedsApproval {
		if err := bucket.VerifySignature(approvalKey, approval, current.Digest()); err != nil {
			return PublishBinding{}, fmt.Errorf("hosting approval required: %w", err)
		}
	}
	if current.Action == "adopt" || current.Action == "attach" {
		if err := bucket.VerifySignature(ownerKey, owner, current.Digest()); err != nil {
			return PublishBinding{}, fmt.Errorf("owner approval required for %s: %w", current.Action, err)
		}
	}
	if current.Action == "retain" {
		return PublishBinding{}, ledger.RetainHosting(ctx, current.Pair)
	}
	if current.Action != "ensure" && current.Action != "adopt" && current.Action != "attach" {
		return PublishBinding{}, fmt.Errorf("unknown hosting action %q", current.Action)
	}
	b := current.Pair.Site
	record, err := ledger.Lookup(ctx, b.Project, b.Kind, b.Name)
	if err != nil {
		return PublishBinding{}, err
	}
	if record != nil && (record.Binding != b || record.Status != bucket.InFlight && record.Status != bucket.Ready) {
		return PublishBinding{}, errors.New("hosting binding changed or was retained; review protected ownership")
	}
	ready := record != nil && record.Status == bucket.Ready
	if current.Pair.Site.ReusedOrigin && !ready && current.Action != "attach" {
		return PublishBinding{}, errors.New("complete the approved ready-origin attachment before ordinary hosting apply")
	}
	if !ready && current.Spec.Previous.Distribution != "" && current.Action != "adopt" {
		return PublishBinding{}, errors.New("complete protected adoption before ordinary hosting apply")
	}
	if err := engine.Probe(ctx, current, record != nil); err != nil {
		return PublishBinding{}, err
	}
	if err := ledger.ReserveHosting(ctx, current); err != nil {
		return PublishBinding{}, err
	}
	binding, err := engine.Ensure(ctx, current, ready)
	if err != nil {
		return PublishBinding{}, fmt.Errorf("hosting incomplete, both slots remain charged for %s: %w", b.ID, err)
	}
	if err := ledger.ReadyHosting(ctx, current.Pair); err != nil {
		return PublishBinding{}, err
	}
	return binding, nil
}
