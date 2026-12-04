package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Jaws-Platform/core/internal/record"
	"github.com/Jaws-Platform/core/internal/workload/bucket"
)

// An owner signs this separate record after draining writers. A transfer receipt
// identifies the receiving custodian of a completed, out-of-band handoff.
type capacityRelease struct {
	Format      string        `json:"format"`
	Record      bucket.Record `json:"record"`
	Table       string        `json:"provisioning_table"`
	Repository  string        `json:"repository"`
	Policy      string        `json:"policy_revision"`
	Disposition string        `json:"disposition"`
	Recipient   string        `json:"recipient,omitempty"`
}

func (v capacityRelease) digest() string {
	data, _ := json.Marshal(v)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (r bucketRequest) release(ctx context.Context, command string, out io.Writer) error {
	if _, declared := r.project.Resource[r.o.name]; declared {
		return errors.New("remove the declaration and drain active writers before releasing capacity")
	}
	existing, err := r.ledger.Lookup(ctx, r.project.Name, bucket.Kind, r.o.name)
	if err != nil {
		return err
	}
	if existing == nil {
		return errors.New("no charged binding")
	}
	receipt := capacityRelease{Format: "jaws.owner-capacity-release.v1", Record: *existing, Table: r.op.Table, Repository: r.o.repo, Policy: r.hub.PolicyRevision, Disposition: r.o.disposition, Recipient: r.o.recipient}
	var saved capacityRelease
	if command == "release" {
		if err := record.Read(r.o.plan, &saved); err != nil {
			return err
		}
		receipt.Disposition = saved.Disposition
		receipt.Recipient = saved.Recipient
		if saved != receipt {
			return errors.New("owner receipt is stale; review the recorded binding and policy again")
		}
	}
	switch receipt.Disposition {
	case "absent":
		if receipt.Recipient != "" {
			return errors.New("an absence check has no recipient")
		}
	case "transferred":
		if existing.Status != bucket.Retained || strings.TrimSpace(receipt.Recipient) == "" || receipt.Recipient == r.project.Name {
			return errors.New("record a completed transfer of the retained bucket to a different owner")
		}
	default:
		return errors.New("select --disposition absent or transferred")
	}
	if command == "review-release" {
		if err := saveBucketPlan(r.o.plan, receipt); err != nil {
			return err
		}
		fmt.Fprintf(out, "Owner release SHA-256 %s\n", receipt.digest())
		return emitJSON(out, receipt)
	}
	sig, err := readSignature(r.o.signature)
	if err != nil {
		return err
	}
	if err := bucket.VerifySignature(r.op.OwnerKey, sig, receipt.digest()); err != nil {
		return fmt.Errorf("owner authorization required: %w", err)
	}
	if receipt.Disposition == "absent" {
		if err := r.engine.VerifyAbsent(ctx, existing.Binding); err != nil {
			return fmt.Errorf("absence unverified; slot retained: %w", err)
		}
	}
	if err := r.ledger.Release(ctx, existing.Binding, existing.Status); err != nil {
		return err
	}
	fmt.Fprintf(out, "Released one slot for %s, owner receipt %s\n", existing.Binding.ID, receipt.digest())
	return nil
}
