package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/record"
	"github.com/Jaws-Platform/core/internal/workload/bucket"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
)

// The trusted executor selects this binding, the platform checkout and the
// authenticated repository URL. Project inputs can supply only the project HCL.
type bucketOperator struct {
	QualifiedModules map[string]string `json:"qualified_modules,omitempty"`
	LegacyPlans      map[string]string `json:"legacy_plans,omitempty"`
	AdoptedConfigs   map[string]string `json:"adopted_configs,omitempty"`
	operatorDir      string
	// The planner and engine share one snapshot per invoked operation.
	loadLegacyPlan map[string]func() (bucket.Plan, error)
	StateKMSKey    string                              `json:"state_kms_key,omitempty"`
	StateBucket    string                              `json:"state_bucket"`
	StateRegion    string                              `json:"state_region"`
	Table          string                              `json:"provisioning_table"`
	TofuArchive    string                              `json:"tofu_archive"`
	ApprovalKey    string                              `json:"approval_public_key"`
	OwnerKey       string                              `json:"owner_public_key"`
	Targets        map[string]map[string]bucketTarget  `json:"targets"`
	HostingTargets map[string]map[string]hostingTarget `json:"hosting_targets,omitempty"`
	ImageTargets   map[string]map[string]imageTarget   `json:"image_targets,omitempty"`
}

type bucketTarget struct {
	NewBucketModule string `json:"new_bucket_module_sha256,omitempty"`
	Account         string `json:"account"`
	Region          string `json:"region"`
	ProvisionRole   string `json:"provision_role"`
	DataRole        string `json:"data_role"`
	ReaderRole      string `json:"reader_role,omitempty"`
	RecoveryRole    string `json:"recovery_role"`
	Prefix          string `json:"prefix"`
}

var (
	safePrefix   = regexp.MustCompile(`^([A-Za-z0-9_-][A-Za-z0-9._-]*/)+$`)
	roleResource = regexp.MustCompile(`^role/([A-Za-z0-9+=,.@_-]+/)*[A-Za-z0-9+=,.@_-]+$`)
	regionName   = regexp.MustCompile(`^[a-z]{2}(-[a-z0-9]+)+-[0-9]+$`)
	noncePattern = regexp.MustCompile(`^[a-f0-9]{32}$`)
)

func roleAccount(value string) string {
	a, err := arn.Parse(value)
	if err != nil || a.Partition != "aws" || a.Service != "iam" || a.Region != "" || !roleResource.MatchString(a.Resource) {
		return ""
	}
	return a.AccountID
}

func (t bucketTarget) validate(account, tooling string) error {
	recovery := roleAccount(t.RecoveryRole)
	if t.Account != account || roleAccount(t.ProvisionRole) != account || roleAccount(t.DataRole) != account ||
		(t.ReaderRole != "" && roleAccount(t.ReaderRole) != account) || (recovery != account && recovery != tooling) {
		return errors.New("target roles must belong to the enrolled account; recovery can also use the tooling account")
	}
	if t.ProvisionRole == t.DataRole || t.ProvisionRole == t.RecoveryRole || t.DataRole == t.RecoveryRole ||
		(t.ReaderRole != "" && (t.ReaderRole == t.DataRole || t.ReaderRole == t.ProvisionRole || t.ReaderRole == t.RecoveryRole)) {
		return errors.New("provisioning, data, reader and recovery require distinct roles")
	}
	if !safePrefix.MatchString(t.Prefix) || !regionName.MatchString(t.Region) {
		return errors.New("invalid target prefix or region")
	}
	return nil
}

// Each workload identity belongs to one project and one access level, even
// when the operator serves multiple projects in the same account.
func (op bucketOperator) checkDataRoles() error {
	type owner struct{ project, access string }
	workloads := map[string]owner{}
	privileged := map[string]bool{}
	for project, targets := range op.Targets {
		for _, t := range targets {
			privileged[t.ProvisionRole] = true
			privileged[t.RecoveryRole] = true
			for access, role := range map[string]string{"data": t.DataRole, "reader": t.ReaderRole} {
				if role == "" {
					continue
				}
				next := owner{project, access}
				if previous, exists := workloads[role]; exists && previous != next {
					return fmt.Errorf("workload role shared by %q (%s) and %q (%s)", previous.project, previous.access, project, access)
				}
				workloads[role] = next
			}
		}
	}
	for role, use := range workloads {
		if privileged[role] {
			return fmt.Errorf("%s role %q also has a provisioning or recovery binding", use.access, role)
		}
	}
	return nil
}

type bucketOptions struct{ platform, project, repo, operator, name, plan, signature, disposition, recipient string }
type bucketOpener func(context.Context, bucketOperator, string) (bucket.Ledger, bucket.Engine, error)

type bucketRequest struct {
	hub     *config.Platform
	project *config.Project
	op      bucketOperator
	o       bucketOptions
	ledger  bucket.Ledger
	engine  bucket.Engine
}

func runBucket(ctx context.Context, args []string, out, stderr io.Writer, open bucketOpener) error {
	if len(args) == 0 {
		return errors.New("usage: jaws-core bucket {bootstrap|preview|digest|apply|adopt-check|adoption-digest|adopt|review-adoption|review-release|release} [options]")
	}
	command := args[0]
	if command == "adoption-digest" || command == "adopt-check" || command == "adopt" {
		return runBucketAdopt(ctx, command, args[1:], out, stderr, open)
	}
	if command == "review-adoption" {
		return reviewBucketAdoption(args[1:], out, stderr)
	}
	if command == "digest" {
		return reviewedDigest(args[1:], out, stderr)
	}
	var o bucketOptions
	f := flag.NewFlagSet("bucket "+command, flag.ContinueOnError)
	f.SetOutput(stderr)
	f.StringVar(&o.platform, "platform", "", "protected platform HCL")
	f.StringVar(&o.project, "project", "", "project HCL")
	f.StringVar(&o.repo, "repository", "", "authenticated repository URL")
	f.StringVar(&o.operator, "operator", "", "protected operator bindings JSON")
	f.StringVar(&o.name, "resource", "", "case-sensitive logical resource name")
	f.StringVar(&o.plan, "plan", "", "reviewed operation file")
	switch command {
	case "apply", "release":
		f.StringVar(&o.signature, "signature", "", "base64 Ed25519 signature file from protected reviewer")
	case "review-release":
		f.StringVar(&o.disposition, "disposition", "", "absent, transferred or collision")
		f.StringVar(&o.recipient, "recipient", "", "new owner of a completed transfer")
	case "preview", "bootstrap":
	default:
		return fmt.Errorf("unknown bucket command %q", command)
	}
	if err := f.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 || o.platform == "" || o.project == "" || o.repo == "" || o.operator == "" {
		return errors.New("supply --platform, --project, --repository and --operator")
	}
	if command == "bootstrap" && (o.name == "" || o.plan != "") {
		return errors.New("bootstrap requires --resource for a declared target")
	}
	if command != "bootstrap" && (command != "preview" || o.plan != "") {
		if o.plan == "" || o.name == "" {
			return errors.New("supply --resource and --plan for a reviewed operation")
		}
	}
	hub, err := loadWorkloadPlatform(o.platform)
	if err != nil {
		return err
	}
	proj, err := hub.LoadProject(o.project, o.repo)
	if err != nil {
		return err
	}
	var op bucketOperator
	if err := record.Read(o.operator, &op); err != nil {
		return fmt.Errorf("read protected operator binding: %w", err)
	}
	op.bindLegacyPlans(o.operator)
	if err := op.checkDataRoles(); err != nil {
		return err
	}
	tooling := hub.Accounts[hub.Tooling].ID
	table, err := arn.Parse(op.Table)
	if err != nil || table.Partition != "aws" || table.Service != "dynamodb" || table.Region == "" || table.AccountID != tooling || tooling == "" || !strings.HasPrefix(table.Resource, "table/") {
		return errors.New("bind a provisioning table in the enrolled tooling account")
	}
	if op.StateBucket == "" || op.StateRegion == "" || op.TofuArchive == "" {
		return errors.New("supply the protected state bucket, region and OpenTofu archive")
	}
	ledger, engine, err := open(ctx, op, tooling)
	if err != nil {
		return err
	}
	req := bucketRequest{hub, proj, op, o, ledger, engine}
	if command == "bootstrap" {
		p, _, err := req.plan(ctx, bucket.Plan{})
		if err != nil {
			return err
		}
		if p.Action != "ensure" {
			return errors.New("select a declared bucket for bootstrap")
		}
		if err := engine.Preflight(ctx, p.Binding); err != nil {
			return err
		}
		fmt.Fprintf(out, "Verified tooling stores and target provisioning identity for %s/%s\n", proj.Name, o.name)
		return nil
	}
	if command == "release" || command == "review-release" {
		return req.release(ctx, command, out)
	}
	return req.operate(ctx, command, out)
}

func (r bucketRequest) operate(ctx context.Context, command string, out io.Writer) error {
	usage, err := r.ledger.Usage(ctx, r.project.Name, bucket.Kind)
	if err != nil {
		return err
	}
	limit := r.hub.BucketLimit(r.project.Name)
	fmt.Fprintf(out, "%s/%s: %d occupied, limit %d\n", r.project.Name, bucket.Kind, usage, limit)
	if r.o.name == "" {
		records, err := r.ledger.List(ctx, r.project.Name, bucket.Kind)
		if err != nil {
			return err
		}
		for _, name := range slices.Sorted(maps.Keys(r.project.Resource)) {
			if _, err := r.hub.ResolveBucket(r.project, name); err == nil {
				fmt.Fprintf(out, "requested\t%s\n", name)
			}
		}
		for _, rec := range records {
			if _, declared := r.project.Resource[rec.Binding.Name]; !declared && rec.Binding.HostingOwner == "" {
				fmt.Fprintf(out, "retain\t%s\t%s\t%s\n", rec.Binding.Name, rec.Status, rec.Binding.PhysicalName)
			}
		}
		return nil
	}
	var reviewed bucket.Plan
	if command == "apply" {
		if err := record.Read(r.o.plan, &reviewed); err != nil {
			return err
		}
		if reviewed.Format != "jaws.private-bucket.v1" || reviewed.Binding.PhysicalName == "" || !noncePattern.MatchString(reviewed.Binding.ID) {
			return errors.New("invalid reviewed bucket plan; preview again")
		}
	}
	current, exists, err := r.plan(ctx, reviewed)
	if err != nil {
		return err
	}
	if command == "preview" {
		if !exists && usage >= limit {
			return fmt.Errorf("project quota exhausted: %d occupied, limit %d", usage, limit)
		}
		if r.o.plan != "" {
			if err := saveBucketPlan(r.o.plan, current); err != nil {
				return err
			}
		}
		fmt.Fprintf(out, "%s %s, plan SHA-256 %s\n", current.Action, current.Binding.Name, current.Digest())
		return emitJSON(out, current)
	}
	sig, err := readSignature(r.o.signature)
	if err != nil {
		return err
	}
	result, err := bucket.Apply(ctx, r.ledger, r.engine, reviewed, current, sig, r.op.ApprovalKey)
	if err != nil {
		return err
	}
	return emitJSON(out, result)
}

func (r bucketRequest) plan(ctx context.Context, reviewed bucket.Plan) (bucket.Plan, bool, error) {
	project, name := r.project.Name, r.o.name
	existing, err := r.ledger.Lookup(ctx, project, bucket.Kind, name)
	if err != nil {
		return bucket.Plan{}, false, err
	}
	tooling := r.hub.Accounts[r.hub.Tooling].ID
	p := bucket.Plan{
		Format: "jaws.private-bucket.v1", Repository: r.o.repo, Policy: r.hub.PolicyRevision,
		Limit: r.hub.BucketLimit(project), ToolingAccount: tooling, StateRegion: r.op.StateRegion,
		StateBucket: r.op.StateBucket, StateKMSKey: r.op.StateKMSKey, Table: r.op.Table,
		Engine: tofuVersion, Provider: providerVersion, Module: moduleDigest,
		Settings: bucket.Settings{Visibility: "private", Versioning: true, OnRemoval: "retain", Encryption: "AES256"},
	}
	if existing != nil && existing.Binding.HostingOwner != "" {
		return p, true, errors.New("this origin is owned by a static site; use hosting")
	}
	if existing != nil && existing.Status == bucket.NameConflict {
		return p, true, errors.New("recorded S3 name collision; drain writers, review owner release for collision, then preview again")
	}
	if existing != nil {
		if err := r.op.setModulePin(&p, existing.Binding); err != nil {
			return p, true, err
		}
		location, err := r.op.recordedBackend(existing.Binding, tooling)
		if err != nil {
			return p, true, err
		}
		p.StateBucket, p.StateRegion, p.StateKMSKey = location.Bucket, location.Region, location.KMSKey
	}
	if _, declared := r.project.Resource[name]; !declared {
		if existing == nil {
			return p, false, fmt.Errorf("no declaration or managed binding named %q", name)
		}
		p.Action = "retain"
		p.Binding = existing.Binding
		p.NeedsApproval = r.hub.BucketApprovalRequired(project, existing.Binding.Environment)
		return p, true, nil
	}
	grant, err := r.hub.ResolveBucket(r.project, name)
	if err != nil {
		return p, false, err
	}
	t := r.op.Targets[project][grant.Environment]
	if err := checkApplicationRegion(grant.Region, t.Region); err != nil {
		return p, false, err
	}
	if existing != nil && existing.Binding.AdoptedConfig != "" {
		if err := t.validateAdopted(grant.AccountID, tooling); err != nil {
			return p, false, err
		}
	} else if err := t.validate(grant.AccountID, tooling); err != nil {
		return p, false, err
	}
	p.Action = "ensure"
	p.NeedsApproval = grant.ApprovalRequired

	id := reviewed.Binding.ID
	if existing != nil {
		id = existing.Binding.ID
	} else if id == "" {
		var nonce [16]byte
		rand.Read(nonce[:])
		id = hex.EncodeToString(nonce[:])
	}
	if !noncePattern.MatchString(id) {
		return p, false, errors.New("invalid reviewed binding ID")
	}
	p.Binding = bucket.Binding{
		ID: id, Project: project, Kind: bucket.Kind, Name: name, Offering: grant.Offering, Environment: grant.Environment,
		Account: t.Account, Region: t.Region,
		ProvisionRole: t.ProvisionRole, DataRole: t.DataRole, ReaderRole: t.ReaderRole, RecoveryRole: t.RecoveryRole, Prefix: t.Prefix,
	}
	if existing != nil {
		// Re-evaluate the grant and target authority above. A change in the
		// naming convention never changes this generation's identity or access.
		b := existing.Binding
		p.Binding.InitialModule = b.InitialModule
		p.Binding.AdoptedConfig = b.AdoptedConfig
		p.Binding.PhysicalName = b.PhysicalName
		p.Binding.StateBucket, p.Binding.StateRegion = b.StateBucket, b.StateRegion
		p.Binding.StateKMSKey, p.Binding.StateKey = b.StateKMSKey, b.StateKey
		if p.Binding != b || existing.Status == bucket.Retained {
			return p, true, errors.New("logical name has an existing or retained binding; owner reconciliation required")
		}
		return p, true, nil
	}

	if _, qualified := r.op.QualifiedModules[id]; qualified {
		return p, false, errors.New("qualified module selection refers to a generation missing from the provisioning ledger")
	}
	p.Binding.InitialModule = t.NewBucketModule
	if err := r.op.setModulePin(&p, p.Binding); err != nil {
		return p, false, err
	}
	base := name
	if grant.NamePrefix != "" {
		base = grant.NamePrefix + "-" + name
	}
	physical, err := bucket.SelectName(ctx, r.engine, p.Binding, base, reviewed.Binding.PhysicalName)
	if err != nil {
		return p, false, err
	}
	p.Binding.PhysicalName = physical
	p.Binding.StateBucket, p.Binding.StateRegion = p.StateBucket, p.StateRegion
	p.Binding.StateKMSKey = p.StateKMSKey
	p.Binding.StateKey = p.Binding.BackendKey()
	return p, false, nil
}

func readSignature(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	data, err := os.ReadFile(path)
	return strings.TrimSpace(string(data)), err
}
func emitJSON(out io.Writer, value any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(value)
}
func saveBucketPlan(path string, value any) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	return errors.Join(emitJSON(f, value), f.Close())
}

// Reviewers reproduce the signed message from the exact file they inspected.
func reviewedDigest(args []string, out, stderr io.Writer) error {
	f := flag.NewFlagSet("bucket digest", flag.ContinueOnError)
	f.SetOutput(stderr)
	path := f.String("plan", "", "reviewed operation file")
	owner := f.Bool("owner-release", false, "read an owner capacity release receipt")
	if err := f.Parse(args); err != nil {
		return err
	}
	if *path == "" || f.NArg() != 0 {
		return errors.New("supply --plan")
	}
	var digest string
	if *owner {
		var p capacityRelease
		if err := record.Read(*path, &p); err != nil {
			return err
		}
		if p.Format != "jaws.owner-capacity-release.v1" {
			return errors.New("unknown capacity release format")
		}
		digest = p.digest()
	} else {
		var p bucket.Plan
		if err := record.Read(*path, &p); err != nil {
			return err
		}
		if p.Format != "jaws.private-bucket.v1" {
			return errors.New("unknown private-bucket plan format")
		}
		digest = p.Digest()
	}
	_, err := io.WriteString(out, digest)
	return err
}
