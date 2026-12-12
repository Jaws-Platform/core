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
	"os"
	"regexp"
	"strings"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/provider/bucketengine"
	"github.com/Jaws-Platform/core/internal/provider/bucketledger"
	"github.com/Jaws-Platform/core/internal/provider/s3"
	"github.com/Jaws-Platform/core/internal/record"
	"github.com/Jaws-Platform/core/internal/workload/bucket"
	"github.com/Jaws-Platform/core/internal/workload/hosting"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
)

type hostingTarget struct {
	bucketTarget
	DNSRole     string           `json:"dns_role"`
	Certificate string           `json:"certificate_arn"`
	Adoption    *hostingAdoption `json:"adoption,omitempty"`
}

type hostingAdoption struct {
	ID               string                `json:"id"`
	ExistingBinding  string                `json:"existing_binding"`
	OACID            string                `json:"oac_id"`
	OACName          string                `json:"oac_name"`
	Function         string                `json:"viewer_function"`
	BucketTags       map[string]string     `json:"bucket_tags"`
	DistributionTags map[string]string     `json:"distribution_tags"`
	SourceStates     []hosting.SourceState `json:"retired_source_states"`
}

type hostingOptions struct {
	platform, project, repo, resource, operator, plan, output, approval, owner string
}

type hostingOpen func(context.Context, bucketOperator, string) (hosting.Ledger, hosting.Engine, error)

func openHosting(ctx context.Context, op bucketOperator, tooling string) (hosting.Ledger, hosting.Engine, error) {
	engine, err := bucketengine.NewHosting(bucketengine.Config{
		TofuPath: op.TofuArchive, StateBucket: op.StateBucket, StateRegion: op.StateRegion, StateKMSKey: op.StateKMSKey, ToolingAccount: tooling,
	})
	if err != nil {
		return nil, nil, err
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(op.StateRegion))
	if err != nil {
		return nil, nil, err
	}
	ledger, err := bucketledger.Open(ctx, cfg, op.Table)
	return ledger, engine, err
}

func (op bucketOperator) checkHostingRoles() error {
	roles := map[string]string{}
	privileged := map[string]bool{}
	for project, environments := range op.HostingTargets {
		for env, t := range environments {
			owner := project + "/" + env
			if previous := roles[t.DataRole]; previous != "" && previous != owner {
				return fmt.Errorf("publisher role shared between %q and %q", previous, owner)
			}
			roles[t.DataRole] = owner
			privileged[t.ProvisionRole], privileged[t.RecoveryRole], privileged[t.DNSRole] = true, true, true
		}
	}
	for _, environments := range op.Targets {
		for _, t := range environments {
			for _, role := range []string{t.ProvisionRole, t.RecoveryRole, t.DataRole, t.ReaderRole} {
				if role != "" {
					privileged[role] = true
				}
			}
		}
	}
	for role := range roles {
		if privileged[role] {
			return errors.New("publisher role must be separate from provisioning, DNS and recovery roles")
		}
	}
	return nil
}

func runHosting(ctx context.Context, args []string, out, stderr io.Writer, open hostingOpen) error {
	if len(args) == 0 {
		return errors.New("usage: jaws-core hosting {preview|apply|preview-adoption|adopt|digest} [options]")
	}
	command := args[0]
	var o hostingOptions
	f := flag.NewFlagSet("hosting "+command, flag.ContinueOnError)
	f.SetOutput(stderr)
	f.StringVar(&o.plan, "plan", "", "protected review record")
	if command != "digest" {
		f.StringVar(&o.platform, "platform", "", "protected platform HCL")
		f.StringVar(&o.project, "project", "", "project HCL")
		f.StringVar(&o.repo, "repository", "", "authenticated repository URL")
		f.StringVar(&o.operator, "operator", "", "protected hosting operator bindings JSON")
		f.StringVar(&o.resource, "resource", "", "logical site resource label")
	}
	switch command {
	case "digest", "preview", "preview-adoption":
	case "apply", "adopt":
		f.StringVar(&o.output, "binding-out", "", "new protected S3 publisher binding path")
		f.StringVar(&o.approval, "signature", "", "approval signature when either grant requires review")
		f.StringVar(&o.owner, "owner-signature", "", "owner signature for an adoption or ready-origin attachment")
	default:
		return fmt.Errorf("unknown hosting command %q", command)
	}
	if err := f.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 || o.plan == "" {
		return errors.New("supply a protected --plan path")
	}
	var reviewed hosting.Plan
	if command == "digest" || command == "apply" || command == "adopt" {
		if err := record.Read(o.plan, &reviewed); err != nil {
			return err
		}
		if reviewed.Format != "jaws.public-static-site.v1" || !noncePattern.MatchString(reviewed.Pair.Site.ID) {
			return errors.New("invalid reviewed hosting plan")
		}
	}
	if command == "digest" {
		_, err := fmt.Fprintln(out, reviewed.Digest())
		return err
	}
	if o.platform == "" || o.project == "" || o.repo == "" || o.operator == "" || o.resource == "" {
		return errors.New("supply --platform, --project, --repository, --operator and --resource")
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
		return fmt.Errorf("read protected hosting operator binding: %w", err)
	}
	if err := op.checkHostingRoles(); err != nil {
		return err
	}
	tooling := hub.Accounts[hub.Tooling].ID
	table, err := arn.Parse(op.Table)
	if err != nil || table.Partition != "aws" || table.Service != "dynamodb" || table.Region == "" ||
		tooling == "" || table.AccountID != tooling {
		return errors.New("supply the shared S3 provisioning ledger in the enrolled tooling account")
	}
	ledger, engine, err := open(ctx, op, tooling)
	if err != nil {
		return err
	}
	adopt := command == "preview-adoption" || command == "adopt"
	current, existing, err := hostingPlan(ctx, hub, proj, op, o, ledger, reviewed, adopt)
	if err != nil {
		return err
	}
	if command == "preview" || command == "preview-adoption" {
		if err := previewHosting(ctx, ledger, engine, current, existing); err != nil {
			return err
		}
		if err := record.WriteNew(o.plan, current); err != nil {
			return err
		}
		_, err := fmt.Fprintf(out, "%s %s, plan SHA-256 %s\n", current.Action, o.resource, current.Digest())
		return err
	}
	if current.Action != "retain" {
		if o.output == "" {
			return errors.New("supply --binding-out for the verified publisher destination")
		}
		if _, err := os.Lstat(o.output); !errors.Is(err, os.ErrNotExist) {
			return errors.New("binding output path must be new")
		}
	}
	approval, err := readSignature(o.approval)
	if err != nil {
		return err
	}
	owner, err := readSignature(o.owner)
	if err != nil {
		return err
	}
	binding, err := hosting.Apply(ctx, ledger, engine, reviewed, current, approval, op.ApprovalKey, owner, op.OwnerKey)
	if err != nil {
		return err
	}
	if current.Action == "retain" {
		_, err := fmt.Fprintln(out, "Retained the site, origin and both occupied slots")
		return err
	}
	if err := record.WriteNew(o.output, binding); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Verified publisher binding for %s at %s\n", current.Spec.Site, current.Spec.URL)
	return err
}

func previewHosting(ctx context.Context, ledger hosting.Ledger, engine hosting.Engine, p hosting.Plan, existing *bucket.Record) error {
	if p.Action == "retain" {
		return nil
	}
	if existing == nil {
		for i, b := range []bucket.Binding{p.Pair.Site, p.Pair.Origin} {
			if i == 1 && p.Pair.Site.ReusedOrigin {
				continue
			}
			limit := []int{p.SiteLimit, p.OriginLimit}[i]
			count, err := ledger.Usage(ctx, b.Project, b.Kind)
			if err != nil {
				return err
			}
			if count >= limit {
				return fmt.Errorf("%s quota reached: %d occupied, limit %d", b.Kind, count, limit)
			}
		}
	}
	if err := engine.Probe(ctx, p, existing != nil); err != nil {
		return err
	}
	if p.Action == "adopt" {
		// Ensure cannot run apply with a prior distribution; it verifies an
		// already prepared backend and exact live identities using a zero plan.
		_, err := engine.Ensure(ctx, p, true)
		return err
	}
	return nil
}

func hostingPlan(ctx context.Context, hub *config.Platform, proj *config.Project, op bucketOperator, o hostingOptions, ledger hosting.Ledger, reviewed hosting.Plan, adopt bool) (hosting.Plan, *bucket.Record, error) {
	p := hosting.Plan{Format: "jaws.public-static-site.v1", Action: "ensure", Repository: o.repo,
		Policy: hub.PolicyRevision, Table: op.Table, ToolingAccount: hub.Accounts[hub.Tooling].ID, Module: bucketengine.HostingDigest()}
	existing, err := ledger.Lookup(ctx, proj.Name, hosting.Kind, o.resource)
	if err != nil {
		return p, nil, err
	}
	if _, declared := proj.Resource[o.resource]; !declared {
		if adopt || existing == nil {
			return p, nil, errors.New("select a declared site or a recorded binding for retention")
		}
		originName := existing.Binding.OriginName
		if originName == "" {
			originName = o.resource
		}
		origin, err := ledger.Lookup(ctx, proj.Name, bucket.Kind, originName)
		if err != nil {
			return p, nil, err
		}
		if origin == nil || origin.Binding.HostingOwner != existing.Binding.ID {
			return p, nil, errors.New("paired state requires owner reconciliation")
		}
		p.Action, p.Pair = "retain", hosting.Pair{Site: existing.Binding, Origin: origin.Binding}
		p.NeedsApproval = hub.HostingApprovalRequired(proj.Name, existing.Binding.Environment)
		return p, existing, nil
	}
	g, err := hub.ResolveHosting(proj, o.resource)
	if err != nil {
		return p, nil, err
	}
	origin, err := ledger.Lookup(ctx, proj.Name, bucket.Kind, g.Origin.Name)
	if err != nil {
		return p, nil, err
	}
	if existing != nil && (origin == nil || existing.Binding.ID != origin.Binding.HostingOwner) ||
		existing == nil && origin != nil && (!g.ExplicitOrigin || origin.Status != bucket.Ready || origin.Binding.HostingOwner != "") {
		return p, nil, errors.New("origin already belongs to another request or paired state requires reconciliation")
	}
	t, ok := op.HostingTargets[proj.Name][g.Hosting.Environment]
	if !ok {
		return p, nil, errors.New("missing protected hosting target for project and environment")
	}
	if err := checkApplicationRegion(g.Hosting.Region, t.Region); err != nil {
		return p, nil, err
	}
	// Adopted whole-bucket sites use an empty prefix; fresh origins always
	// separate publish keys from protected publisher history.
	if t.Adoption != nil && t.Prefix == "" {
		t.Prefix = "site/"
	}
	if err := t.validate(g.Hosting.AccountID, p.ToolingAccount); err != nil {
		return p, nil, err
	}
	dns := roleAccount(t.DNSRole)
	if dns != t.Account && dns != p.ToolingAccount {
		return p, nil, errors.New("DNS role must belong to the target or enrolled tooling account")
	}
	cert, err := arn.Parse(t.Certificate)
	if err != nil || cert.Partition != "aws" || cert.Region != "us-east-1" || cert.Service != "acm" ||
		cert.AccountID != t.Account || !certificateID.MatchString(cert.Resource) {
		return p, nil, errors.New("select an approved us-east-1 ACM certificate in the distribution account")
	}
	if t.Adoption == nil && strings.HasPrefix(t.Prefix, "jaws-state/") {
		return p, nil, errors.New("publish prefix overlaps the protected hosting history namespace")
	}
	if t.ReaderRole != "" || t.NewBucketModule != "" {
		return p, nil, errors.New("hosting uses its pinned infrastructure and dedicated publisher identity")
	}
	p.Spec = hosting.Spec{Site: g.Site, URL: g.URL, Hostname: g.Hostname, ZoneID: g.ZoneID,
		Certificate: t.Certificate, DNSRole: t.DNSRole, ErrorPage: g.ErrorPage}
	p.SiteLimit, p.OriginLimit = g.Hosting.MaxPerProject, g.Origin.MaxPerProject
	p.NeedsApproval = g.Hosting.ApprovalRequired || g.Origin.ApprovalRequired
	b := bucket.Binding{Project: proj.Name, Name: o.resource, PhysicalName: o.resource,
		Account: t.Account, Region: t.Region, Environment: g.Hosting.Environment, Prefix: t.Prefix, ProvisionRole: t.ProvisionRole,
		DataRole: t.DataRole, RecoveryRole: t.RecoveryRole, StateBucket: op.StateBucket, StateRegion: op.StateRegion,
		StateKMSKey: op.StateKMSKey, InitialModule: p.Module}
	if g.Origin.NamePrefix != "" {
		b.PhysicalName = g.Origin.NamePrefix + "-" + b.PhysicalName
	}
	if g.ExplicitOrigin && (t.Adoption != nil || adopt) {
		return p, nil, errors.New("existing-site adoption uses its established origin; a declared origin is for composition")
	}
	if t.Adoption != nil {
		if adopt {
			p.Action = "adopt"
		} else if existing == nil || existing.Status != bucket.Ready {
			return p, nil, errors.New("protected adoption required before ordinary hosting apply")
		}
		if err := bindHostingAdoption(&p, &b, *t.Adoption, g.Deployment); err != nil {
			return p, nil, err
		}
	} else if adopt {
		return p, nil, errors.New("supply protected adoption settings")
	}
	if existing != nil {
		if b.ID != "" && b.ID != existing.Binding.ID {
			return p, nil, errors.New("adoption ID disagrees with previously recorded ownership")
		}
		e := existing.Binding
		b.ID, b.PhysicalName, b.StateKey = e.ID, e.PhysicalName, e.StateKey
		b.StateBucket, b.StateRegion, b.StateKMSKey = e.StateBucket, e.StateRegion, e.StateKMSKey
	} else if b.ID == "" {
		b.ID = reviewed.Pair.Site.ID
		if b.ID == "" {
			b.ID = hostingNonce()
		}
	}
	if existing == nil && t.Adoption == nil && g.Origin.NamePrefix == "" {
		b.PhysicalName = "jaws-site-" + b.Account + "-" + b.ID
	}
	if b.StateKey == "" {
		b.StateKey = "jaws/public-static-site/" + b.PhysicalName + "/" + b.ID + ".tfstate"
	}
	b.HostingOwner = b.ID
	p.Pair = hosting.Pair{Site: b, Origin: b}
	p.Pair.Origin.Kind, p.Pair.Origin.Offering = bucket.Kind, g.Origin.Offering
	p.Pair.Site.Kind, p.Pair.Site.Offering = hosting.Kind, g.Hosting.Offering
	if g.ExplicitOrigin {
		if err := configureExplicitHostingOrigin(&p, g, op, origin, existing, reviewed); err != nil {
			return p, nil, err
		}
	}
	if !noncePattern.MatchString(p.Pair.Site.ID) || !noncePattern.MatchString(p.Pair.Origin.ID) ||
		bucket.ValidateName(p.Pair.Origin.PhysicalName) != nil || p.Pair.Origin.PhysicalName == p.Pair.Origin.StateBucket {
		return p, nil, errors.New("hosting requires valid binding IDs and a dedicated origin bucket name")
	}
	p.Pair.Site.AdoptedConfig = p.Spec.Digest() // immutable hosting configuration, including adoption evidence
	if existing != nil && (existing.Binding != p.Pair.Site || origin.Binding != p.Pair.Origin || existing.Status == bucket.Retained) {
		return p, nil, errors.New("logical site has an existing or retained binding with different authority; reconcile the recorded ownership")
	}
	return p, existing, nil
}

func hostingNonce() string {
	var nonce [16]byte
	rand.Read(nonce[:])
	return hex.EncodeToString(nonce[:])
}

func configureExplicitHostingOrigin(p *hosting.Plan, g config.HostingGrant, op bucketOperator, origin, existing *bucket.Record, reviewed hosting.Plan) error {
	site := &p.Pair.Site
	target, ok := op.Targets[site.Project][site.Environment]
	if !ok {
		return errors.New("the declared origin requires its protected standalone bucket target")
	}
	if err := target.validate(site.Account, p.ToolingAccount); err != nil {
		return err
	}
	if target.Region != site.Region || target.ProvisionRole != site.ProvisionRole || target.RecoveryRole != site.RecoveryRole ||
		target.DataRole == site.DataRole || target.ReaderRole != "" || target.NewBucketModule != "" {
		return errors.New("origin and hosting require the same managed account, region, provisioning and recovery roles, distinct data roles, and an embedded-root bucket")
	}
	if site.Prefix == target.Prefix || !strings.HasPrefix(site.Prefix, target.Prefix) || strings.HasPrefix(target.Prefix, "jaws-state/") {
		return errors.New("the dedicated publish prefix must be a subdirectory of the standalone data prefix outside publishing history")
	}
	originBinding := bucket.Binding{
		Project: site.Project, Name: g.Origin.Name, Kind: bucket.Kind, Offering: g.Origin.Offering,
		Environment: site.Environment, Account: site.Account, Region: site.Region, ProvisionRole: site.ProvisionRole,
		RecoveryRole: site.RecoveryRole, DataRole: target.DataRole, Prefix: target.Prefix, PhysicalName: g.Origin.Name,
		StateBucket: site.StateBucket, StateRegion: site.StateRegion, StateKMSKey: site.StateKMSKey,
	}
	if g.Origin.NamePrefix != "" {
		originBinding.PhysicalName = g.Origin.NamePrefix + "-" + originBinding.PhysicalName
	}
	if origin != nil {
		stored := origin.Binding
		originBinding.ID, originBinding.PhysicalName = stored.ID, stored.PhysicalName
		originBinding.StateKey, originBinding.StateBucket = stored.StateKey, stored.StateBucket
		originBinding.StateKMSKey, originBinding.StateRegion = stored.StateKMSKey, stored.StateRegion
		originBinding.HostingOwner = stored.HostingOwner
		if stored != originBinding || op.QualifiedModules[stored.ID] != "" || stored.StateBucket == "" ||
			stored.StateKey != "jaws/private-bucket/"+stored.PhysicalName+"/"+stored.ID+".tfstate" {
			return errors.New("recorded origin is incompatible with the dedicated hosting attachment or came from another module")
		}
		site.ReusedOrigin = existing == nil || existing.Binding.ReusedOrigin
		if site.ReusedOrigin && (existing == nil || existing.Status != bucket.Ready || reviewed.Action == "attach") {
			p.Action = "attach"
		}
	} else {
		originBinding.ID = reviewed.Pair.Origin.ID
		if originBinding.ID == "" {
			originBinding.ID = hostingNonce()
		}
		if g.Origin.NamePrefix == "" {
			originBinding.PhysicalName = "jaws-site-" + originBinding.Account + "-" + originBinding.ID
		}
		originBinding.StateKey = originBinding.BackendKey()
	}
	originBinding.HostingOwner = site.ID
	site.OriginName, site.PhysicalName = originBinding.Name, originBinding.PhysicalName
	site.StateKey, site.StateBucket = originBinding.StateKey, originBinding.StateBucket
	site.StateKMSKey, site.StateRegion = originBinding.StateKMSKey, originBinding.StateRegion
	p.Pair.Origin = originBinding
	return nil
}

var (
	certificateID = regexp.MustCompile(`^certificate/[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$`)
	edgeID        = regexp.MustCompile(`^[A-Z0-9]+$`)
	edgeName      = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
)

func bindHostingAdoption(p *hosting.Plan, b *bucket.Binding, a hostingAdoption, deployment string) error {
	if deployment == "" {
		return errors.New("adoption requires the named public publisher that owns the existing history")
	}
	if !noncePattern.MatchString(a.ID) || !edgeID.MatchString(a.OACID) || !edgeName.MatchString(a.OACName) ||
		!edgeName.MatchString(a.Function) || a.BucketTags["JAWSBinding"] != "" || len(a.SourceStates) == 0 {
		return errors.New("adoption requires exact legacy identities, ownership ID and retired source state")
	}
	previous, err := s3.ReadBinding(a.ExistingBinding, config.SiteBinding{Site: p.Spec.Site, URL: p.Spec.URL})
	if err != nil {
		return err
	}
	d := previous.Destination
	if previous.Ownership == nil || !edgeID.MatchString(d.DistributionID) || d.Owner != b.Account || d.Region != b.Region ||
		(d.Prefix != "" && !safePrefix.MatchString(d.Prefix)) {
		return errors.New("adoption requires the reviewed live deployment account, region, origin and ownership history")
	}
	state := previous.Ownership
	p.Spec.Previous = hosting.PublishBinding{Site: p.Spec.Site, URL: p.Spec.URL, Bucket: d.Bucket, Prefix: d.Prefix, Region: d.Region,
		Owner: d.Owner, Distribution: d.DistributionID, Ownership: hosting.Ownership{Bucket: state.Bucket, Key: state.Key, Region: state.Region, Owner: state.Owner}}
	b.ID, b.PhysicalName, b.Prefix = a.ID, d.Bucket, d.Prefix
	bucketTags, _ := json.Marshal(a.BucketTags)
	distTags, _ := json.Marshal(a.DistributionTags)
	sources, _ := json.Marshal(a.SourceStates)
	p.Spec.Import = hosting.ImportIdentity{OACID: a.OACID, OACName: a.OACName, FunctionName: a.Function,
		Deployment: deployment, BucketTags: string(bucketTags), DistributionTags: string(distTags), SourceStates: string(sources)}
	return nil
}
