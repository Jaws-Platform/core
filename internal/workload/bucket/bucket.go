// Package bucket governs admission and lifecycle for the private-bucket offering.
package bucket

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

const (
	InFlight = "in-flight"
	Ready    = "ready"
	Retained = "retained"
	Kind     = "s3-bucket"
)

// Binding is the immutable identity recorded before the first provider write.
type Binding struct {
	ID            string `json:"id"`
	Project       string `json:"project"`
	Kind          string `json:"kind"`
	Name          string `json:"name"`
	Offering      string `json:"offering"`
	Environment   string `json:"environment"`
	Account       string `json:"account"`
	PhysicalName  string `json:"bucket"`
	Region        string `json:"region"`
	ProvisionRole string `json:"provision_role"`
	DataRole      string `json:"data_role"`
	RecoveryRole  string `json:"recovery_role"`
	Prefix        string `json:"prefix"`
}

type Record struct {
	Binding Binding `json:"binding"`
	Status  string  `json:"status"`
}

type Ledger interface {
	Lookup(context.Context, string, string, string) (*Record, error)
	List(context.Context, string, string) ([]Record, error)
	Usage(context.Context, string, string) (int, error)
	Reserve(context.Context, Binding, int) (*Record, error)
	Transition(context.Context, Binding, string, string) error
	Release(context.Context, Binding, string) error
}

type Engine interface {
	Preflight(context.Context, Binding) error
	Ensure(context.Context, Binding, bool) error
	VerifyAbsent(context.Context, Binding) error
}

type Settings struct {
	Visibility string `json:"visibility"`
	Versioning bool   `json:"versioning"`
	OnRemoval  string `json:"on_removal"`
	Encryption string `json:"encryption"`
}

// Plan contains only the reviewed operation. Quota availability is sampled again
// in the reservation transaction. Neither preview nor signature holds a slot.
type Plan struct {
	Settings       Settings `json:"settings"`
	StateKMSKey    string   `json:"state_kms_key,omitempty"`
	Format         string   `json:"format"`
	Action         string   `json:"action"`
	Binding        Binding  `json:"binding"`
	Repository     string   `json:"repository"`
	Policy         string   `json:"policy_revision"`
	Limit          int      `json:"max_per_project"`
	NeedsApproval  bool     `json:"approval_required"`
	ToolingAccount string   `json:"tooling_account"`
	StateRegion    string   `json:"state_region"`
	StateBucket    string   `json:"state_bucket"`
	Table          string   `json:"provisioning_table"`
	Engine         string   `json:"opentofu_version"`
	Provider       string   `json:"aws_provider_version"`
	Module         string   `json:"module_sha256"`
}

func (p Plan) Digest() string {
	data, _ := json.Marshal(p) // all fields have scalar JSON representations
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// The protected signer signs the digest's ASCII bytes, without a trailing newline.
func VerifySignature(key, signature, message string) error {
	public, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(public) != ed25519.PublicKeySize {
		return errors.New("invalid protected Ed25519 public key")
	}
	sig, err := base64.StdEncoding.DecodeString(signature)
	if err != nil || !ed25519.Verify(public, []byte(message), sig) {
		return errors.New("protected signature does not match the reviewed operation")
	}
	return nil
}

func Apply(ctx context.Context, store Ledger, engine Engine, reviewed, current Plan, signature, key string) (*Record, error) {
	if reviewed != current {
		return nil, errors.New("reviewed plan or governing policy changed; preview again")
	}
	if current.NeedsApproval {
		if err := VerifySignature(key, signature, current.Digest()); err != nil {
			return nil, fmt.Errorf("approval required: %w", err)
		}
	}
	b := current.Binding
	switch current.Action {
	case "retain":
		// An interrupted create remains charged until it is safely reconciled. A
		// retention apply never hands an absent declaration to OpenTofu.
		existing, err := store.Lookup(ctx, b.Project, b.Kind, b.Name)
		if err != nil {
			return nil, err
		}
		if existing == nil || existing.Binding != b {
			return nil, errors.New("binding changed before retention")
		}
		if existing.Status == Retained {
			return existing, nil
		}
		if existing.Status != Ready {
			return nil, errors.New("incomplete provisioning; slot held for owner reconciliation")
		}
		if err := store.Transition(ctx, b, Ready, Retained); err != nil {
			return nil, err
		}
		return &Record{b, Retained}, nil
	case "ensure":
		if err := engine.Preflight(ctx, b); err != nil {
			return nil, err
		}
		rec, err := store.Reserve(ctx, b, current.Limit)
		if err != nil {
			return nil, err
		}
		if rec.Binding != b || (rec.Status != InFlight && rec.Status != Ready) {
			return nil, errors.New("binding changed or retained; review the recorded owner")
		}
		if err := engine.Ensure(ctx, b, rec.Status == Ready); err != nil {
			return nil, fmt.Errorf("provisioning incomplete, reservation %s remains charged: %w", b.ID, err)
		}
		if err := store.Transition(ctx, b, rec.Status, Ready); err != nil {
			return nil, err
		}
		return &Record{b, Ready}, nil
	default:
		return nil, fmt.Errorf("unsupported bucket action %q", current.Action)
	}
}
