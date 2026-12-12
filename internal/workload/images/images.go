// Package images admits image repositories and the roles that publish to them.
package images

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Jaws-Platform/core/internal/workload/bucket"
)

const (
	Kind          = "image-repository"
	PublisherKind = "image-publisher"
	Format        = "jaws.image-repository.v1"
)

// Spec is what the reviewed operation creates. A repository uses Public and
// KeepImages. A publisher uses Subject and the target repository ARNs, which
// are comma-separated so that a plan stays comparable.
type Spec struct {
	Public         bool   `json:"public,omitempty"`
	KeepImages     int    `json:"keep_images,omitempty"`
	Subject        string `json:"github_subject,omitempty"`
	PrivateTargets string `json:"private_repositories,omitempty"`
	PublicTargets  string `json:"public_repositories,omitempty"`
}

type Plan struct {
	Format         string         `json:"format"`
	Action         string         `json:"action"`
	Repository     string         `json:"repository"`
	Policy         string         `json:"policy_revision"`
	Table          string         `json:"provisioning_table"`
	ToolingAccount string         `json:"tooling_account"`
	Module         string         `json:"module_sha256"`
	Binding        bucket.Binding `json:"binding"`
	Spec           Spec           `json:"spec"`
	Limit          int            `json:"max_per_project"`
	NeedsApproval  bool           `json:"approval_required"`
}

func (p Plan) Digest() string {
	raw, _ := json.Marshal(p)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

// Output is the non-secret binding a project's workflow reads. A repository
// has a URI and its registry. A publisher has the role to assume.
type Output struct {
	Kind     string `json:"kind"`
	Project  string `json:"project"`
	Name     string `json:"name"`
	ARN      string `json:"arn"`
	URI      string `json:"uri,omitempty"`
	Registry string `json:"registry,omitempty"`
	Subject  string `json:"github_subject,omitempty"`
}

type Engine interface {
	Ensure(context.Context, Plan, bool) (Output, error)
}

// Apply receives a fresh resolution of the protected inputs. The reservation
// precedes the first provider write, and an interrupted apply keeps its slot
// and resumes only with the same binding.
func Apply(ctx context.Context, ledger bucket.Ledger, engine Engine, reviewed, current Plan, signature, key string) (Output, error) {
	if reviewed != current || current.Format != Format {
		return Output{}, errors.New("reviewed plan or governing policy changed; preview again")
	}
	if current.NeedsApproval {
		if err := bucket.VerifySignature(key, signature, current.Digest()); err != nil {
			return Output{}, fmt.Errorf("approval required: %w", err)
		}
	}
	b := current.Binding
	switch current.Action {
	case "retain":
		existing, err := ledger.Lookup(ctx, b.Project, b.Kind, b.Name)
		if err != nil {
			return Output{}, err
		}
		if existing == nil || existing.Binding != b {
			return Output{}, errors.New("binding changed before retention")
		}
		if existing.Status == bucket.Retained {
			return Output{}, nil
		}
		if existing.Status != bucket.Ready {
			return Output{}, errors.New("incomplete provisioning; slot held for owner reconciliation")
		}
		return Output{}, ledger.Transition(ctx, b, bucket.Ready, bucket.Retained)
	case "ensure":
		record, err := ledger.Reserve(ctx, b, current.Limit)
		if err != nil {
			return Output{}, err
		}
		if record.Binding != b || record.Status != bucket.InFlight && record.Status != bucket.Ready {
			return Output{}, errors.New("binding changed or retained; review the recorded owner")
		}
		out, err := engine.Ensure(ctx, current, record.Status == bucket.Ready)
		if err != nil {
			return Output{}, fmt.Errorf("provisioning incomplete, reservation %s remains charged: %w", b.ID, err)
		}
		return out, ledger.Transition(ctx, b, record.Status, bucket.Ready)
	}
	return Output{}, fmt.Errorf("unsupported image action %q", current.Action)
}
