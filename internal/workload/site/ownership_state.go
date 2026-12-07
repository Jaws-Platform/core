package site

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"

	"github.com/Jaws-Platform/core/internal/artifact"
	"github.com/Jaws-Platform/core/internal/record"
)

// OwnershipStore reads and conditionally replaces one protected site record.
// A blank revision represents a record that does not exist yet.
type OwnershipStore interface {
	Location() string
	Read(ctx context.Context) (data []byte, revision string, err error)
	Write(ctx context.Context, data []byte, previousRevision string) (revision string, err error)
}

type OwnershipTarget struct {
	Local *Destination   `json:"local,omitempty"`
	S3    *S3Destination `json:"s3,omitempty"`
}

type Ownership struct {
	Store  OwnershipStore
	Target OwnershipTarget
}

type ownershipRecord struct {
	Format     string             `json:"format"`
	Repository string             `json:"repository"`
	Deployment string             `json:"deployment"`
	Site       string             `json:"site"`
	Target     OwnershipTarget    `json:"target"`
	Files      artifact.Inventory `json:"files"`
	LastPlan   string             `json:"last_plan,omitempty"`
	Pending    *ownershipClaim    `json:"pending,omitempty"`
}

type ownershipClaim struct {
	Plan     string `json:"plan"`
	Revision string `json:"previous_revision"`
}

type ownershipReview struct {
	Store    string             `json:"store"`
	Revision string             `json:"revision"`
	Files    artifact.Inventory `json:"files"`
}

func (r *ownershipReview) previousFiles() artifact.Inventory {
	if r == nil {
		return nil
	}
	return r.Files
}

const ownershipFormat = "jaws-site-ownership/v1"

func (o *Ownership) load(ctx context.Context, req Request) (ownershipRecord, string, error) {
	want := ownershipRecord{
		Format: ownershipFormat, Repository: req.Repository, Deployment: req.Deployment,
		Site: req.Binding.Site, Target: o.Target, Files: artifact.Inventory{},
	}
	raw, revision, err := o.Store.Read(ctx)
	if err != nil {
		return ownershipRecord{}, "", fmt.Errorf("read site ownership record: %w", err)
	}
	if raw == nil && revision == "" {
		return want, "", nil
	}
	var saved ownershipRecord
	if err := record.Decode(raw, &saved); err != nil {
		return ownershipRecord{}, "", fmt.Errorf("decode site ownership record: %w", err)
	}
	if revision == "" || saved.Format != want.Format || saved.Repository != want.Repository ||
		saved.Deployment != want.Deployment || saved.Site != want.Site || !reflect.DeepEqual(saved.Target, want.Target) {
		return ownershipRecord{}, "", fmt.Errorf("ownership record does not match this site, repository, deployment or destination")
	}
	if err := saved.Files.Validate(); err != nil {
		return ownershipRecord{}, "", fmt.Errorf("invalid ownership record: %w", err)
	}
	return saved, revision, nil
}

// VerifyHandoff requires the existing publisher's most recent record and
// rejects an unfinished publish. It only reads the versioned history.
func (o *Ownership) VerifyHandoff(ctx context.Context, req Request) error {
	saved, revision, err := o.load(ctx, req)
	if err != nil {
		return err
	}
	if revision == "" {
		return fmt.Errorf("handoff requires an existing publisher ownership record")
	}
	if saved.Pending != nil {
		return fmt.Errorf("finish the pending publication on its original plan before adoption")
	}
	return nil
}

func (o *Ownership) review(ctx context.Context, req Request) (*ownershipReview, error) {
	if o == nil {
		if len(req.Binding.Paths) > 0 {
			return nil, fmt.Errorf("this site's publish scope requires a protected ownership store")
		}
		return nil, nil
	}
	saved, revision, err := o.load(ctx, req)
	if err != nil {
		return nil, err
	}
	if saved.Pending != nil {
		return nil, fmt.Errorf("site has an unfinished publication; resume the original plan before previewing")
	}
	return &ownershipReview{Store: o.Store.Location(), Revision: revision, Files: saved.Files}, nil
}

type ownershipUpdate struct {
	store    OwnershipStore
	record   ownershipRecord
	revision string
	before   *ownershipReview
	plan     string
	build    artifact.Inventory
	complete bool
}

func (o *Ownership) prepare(ctx context.Context, req Request, review *ownershipReview, plan any, build artifact.Inventory, resume bool) (*ownershipUpdate, error) {
	if o == nil && review == nil && len(req.Binding.Paths) == 0 {
		return nil, nil
	}
	if o == nil || review == nil || o.Store.Location() != review.Store {
		return nil, fmt.Errorf("ownership store changed; create a fresh preview")
	}
	if err := review.Files.Validate(); err != nil {
		return nil, fmt.Errorf("invalid previous ownership in plan: %w", err)
	}
	data, err := json.Marshal(plan)
	if err != nil {
		return nil, err
	}
	planID := fmt.Sprintf("%x", sha256.Sum256(data))
	saved, revision, err := o.load(ctx, req)
	if err != nil {
		return nil, err
	}
	update := &ownershipUpdate{store: o.Store, record: saved, revision: revision, before: review, plan: planID, build: build}
	switch {
	case saved.Pending != nil:
		if !resume || saved.Pending.Plan != planID || saved.Pending.Revision != review.Revision || !maps.Equal(saved.Files, review.Files) {
			return nil, fmt.Errorf("site has an unfinished publication; resume the original plan")
		}
	case resume && saved.LastPlan == planID && maps.Equal(saved.Files, build):
		update.complete = true
	case revision != review.Revision || !maps.Equal(saved.Files, review.Files):
		return nil, fmt.Errorf("ownership record changed since preview; create a fresh plan")
	}
	return update, nil
}

func (u *ownershipUpdate) completed() bool { return u != nil && u.complete }

func (u *ownershipUpdate) claim(ctx context.Context) error {
	if u == nil || u.record.Pending != nil {
		return nil
	}
	// Claim only after verifying the plan and origin. Another plan cannot claim
	// the prior revision while this release is updating objects.
	u.record.Pending = &ownershipClaim{Plan: u.plan, Revision: u.before.Revision}
	revision, err := u.write(ctx)
	if err != nil {
		return fmt.Errorf("claim site publication: %w", err)
	}
	u.revision = revision
	return nil
}

func (u *ownershipUpdate) finish(ctx context.Context) error {
	if u == nil || u.complete {
		return nil
	}
	u.record.Files = u.build
	u.record.LastPlan = u.plan
	u.record.Pending = nil
	if _, err := u.write(ctx); err != nil {
		return fmt.Errorf("origin verified but ownership record not confirmed: %w; retry the same plan with --resume", err)
	}
	return nil
}

func (u *ownershipUpdate) write(ctx context.Context) (string, error) {
	raw, err := json.Marshal(u.record)
	if err != nil {
		return "", err
	}
	return u.store.Write(ctx, raw, u.revision)
}
