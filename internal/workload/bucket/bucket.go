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
	InFlight     = "in-flight"
	Ready        = "ready"
	Retained     = "retained"
	NameConflict = "name-conflict"
	Kind         = "s3-bucket"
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
	ReaderRole    string `json:"reader_role,omitempty"`
	RecoveryRole  string `json:"recovery_role"`
	Prefix        string `json:"prefix"`
	StateBucket   string `json:"state_bucket,omitempty"`
	StateRegion   string `json:"state_region,omitempty"`
	StateKMSKey   string `json:"state_kms_key,omitempty"`
	StateKey      string `json:"state_key,omitempty"`
	InitialModule string `json:"initial_module_sha256,omitempty"`
	AdoptedConfig string `json:"adopted_config_sha256,omitempty"`
	// HostingOwner marks an origin reserved by a coupled hosting operation.
	HostingOwner string `json:"hosting_owner,omitempty"`
	// The hosting record points to its separately declared origin and records
	// whether it took over a previously ready provider state.
	OriginName   string `json:"origin_name,omitempty"`
	ReusedOrigin bool   `json:"reused_origin,omitempty"`
}

// BackendKey resolves the original v0.5 layout for bindings recorded before
// the ledger stored an explicit location. The S3 backend locks key + ".tflock".
func (b Binding) BackendKey() string {
	if b.StateKey != "" {
		return b.StateKey
	}
	return "jaws/private-bucket/" + b.PhysicalName + "/" + b.ID + ".tfstate"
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
	NameTaken(context.Context, Binding) (bool, error)
	PreflightNew(context.Context, Binding) error
	Preflight(context.Context, Binding) error
	Ensure(context.Context, Binding, bool) error
	VerifyAbsent(context.Context, Binding) error
	VerifyConflict(context.Context, Binding) error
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
	ModuleSource   string   `json:"module_source,omitempty"`
	ModuleVersion  string   `json:"module_version,omitempty"`
	ModuleCommit   string   `json:"module_commit,omitempty"`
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

// ErrNameTaken means the provider definitively rejected this bucket create.
// An admitted attempt must still be reconciled with any concurrent writer.
var ErrNameTaken = errors.New("reviewed name is taken; reconcile the reservation and preview again")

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
	if b.HostingOwner != "" {
		return nil, errors.New("this bucket is owned by a static site")
	}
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
		existing, err := store.Lookup(ctx, b.Project, b.Kind, b.Name)
		if err != nil {
			return nil, err
		}
		if b.AdoptedConfig != "" && (existing == nil || existing.Status != Ready || existing.Binding != b) {
			return nil, errors.New("adopted bucket must complete the owner-approved handoff before ordinary apply")
		}
		if existing == nil {
			if err := engine.PreflightNew(ctx, b); err != nil {
				return nil, err
			}
		}
		rec, err := store.Reserve(ctx, b, current.Limit)
		if err != nil {
			return nil, err
		}
		if rec.Binding != b || (rec.Status != InFlight && rec.Status != Ready) {
			return nil, errors.New("binding changed or retained; review the recorded owner")
		}
		if err := engine.Ensure(ctx, b, rec.Status == Ready); err != nil {
			if errors.Is(err, ErrNameTaken) && rec.Status == InFlight {
				if holdErr := store.Transition(ctx, b, InFlight, NameConflict); holdErr != nil {
					return nil, errors.Join(err, holdErr)
				}
				return nil, fmt.Errorf("%w (binding %s); drain writers and review owner release for collision", err, b.ID)
			}
			return nil, fmt.Errorf("provisioning incomplete, reservation %s remains charged: %w", b.ID, err)
		}
		if b.AdoptedConfig != "" && rec.Status == Ready {
			return rec, nil
		}
		if err := store.Transition(ctx, b, rec.Status, Ready); err != nil {
			return nil, err
		}
		return &Record{b, Ready}, nil
	default:
		return nil, fmt.Errorf("unsupported bucket action %q", current.Action)
	}
}
