package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/provider/bucketengine"
	"github.com/Jaws-Platform/core/internal/provider/bucketledger"
	"github.com/Jaws-Platform/core/internal/record"
	"github.com/Jaws-Platform/core/internal/workload/bucket"
	"github.com/Jaws-Platform/core/internal/workload/images"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
)

// imageTarget is the protected physical destination for one project's image
// repositories and publish roles in one environment. With both GitHub IDs the
// role trusts the repository's immutable OIDC subject, otherwise its name.
type imageTarget struct {
	Account            string `json:"account"`
	Region             string `json:"region"`
	ProvisionRole      string `json:"provision_role"`
	GithubOwnerID      string `json:"github_owner_id,omitempty"`
	GithubRepositoryID string `json:"github_repository_id,omitempty"`
}

// A project has few publish jobs, and the contract sets no quota on them.
const publisherLimit = 100

var (
	githubRepository = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9][A-Za-z0-9-]*)/([A-Za-z0-9._-]+)$`)
	githubID         = regexp.MustCompile(`^[0-9]+$`)
	publisherRole    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

type imageOptions struct {
	platform, project, repo, operator, resource, job, plan, signature, output string
}

type imageOpen func(context.Context, bucketOperator, string) (bucket.Ledger, images.Engine, error)

func openImages(ctx context.Context, op bucketOperator, tooling string) (bucket.Ledger, images.Engine, error) {
	engine, err := bucketengine.NewImage(bucketengine.Config{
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

func runImage(ctx context.Context, args []string, out, stderr io.Writer, open imageOpen) error {
	if len(args) == 0 {
		return errors.New("usage: jaws-core image {preview|apply|digest} [options]")
	}
	command := args[0]
	var o imageOptions
	f := flag.NewFlagSet("image "+command, flag.ContinueOnError)
	f.SetOutput(stderr)
	f.StringVar(&o.plan, "plan", "", "protected review record")
	if command != "digest" {
		f.StringVar(&o.platform, "platform", "", "protected platform HCL")
		f.StringVar(&o.project, "project", "", "project HCL")
		f.StringVar(&o.repo, "repository", "", "authenticated repository URL")
		f.StringVar(&o.operator, "operator", "", "protected operator bindings JSON")
		f.StringVar(&o.resource, "resource", "", "image repository resource label")
		f.StringVar(&o.job, "job", "", "publish-image job whose publish role to manage")
	}
	switch command {
	case "digest", "preview":
	case "apply":
		f.StringVar(&o.output, "binding-out", "", "new file for the repository or publisher binding")
		f.StringVar(&o.signature, "signature", "", "approval signature when the grant requires review")
	default:
		return fmt.Errorf("unknown image command %q", command)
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
	var reviewed images.Plan
	if command != "preview" {
		if err := record.Read(o.plan, &reviewed); err != nil {
			return err
		}
		if reviewed.Format != images.Format || !noncePattern.MatchString(reviewed.Binding.ID) {
			return errors.New("invalid reviewed image plan")
		}
	}
	if command == "digest" {
		_, err := fmt.Fprintln(out, reviewed.Digest())
		return err
	}
	if o.platform == "" || o.project == "" || o.repo == "" || o.operator == "" || (o.resource == "") == (o.job == "") {
		return errors.New("supply --platform, --project, --repository, --operator and either --resource or --job")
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
	tooling := hub.Accounts[hub.Tooling].ID
	table, err := arn.Parse(op.Table)
	if err != nil || table.Partition != "aws" || table.Service != "dynamodb" || table.Region == "" ||
		tooling == "" || table.AccountID != tooling || !strings.HasPrefix(table.Resource, "table/") {
		return errors.New("bind a provisioning table in the enrolled tooling account")
	}
	if op.StateBucket == "" || op.StateRegion == "" || op.TofuArchive == "" {
		return errors.New("supply the protected state bucket, region and OpenTofu archive")
	}
	ledger, engine, err := open(ctx, op, tooling)
	if err != nil {
		return err
	}
	current, existing, err := imagePlan(ctx, hub, proj, op, o, ledger, reviewed)
	if err != nil {
		return err
	}
	b := current.Binding
	if command == "preview" {
		if existing == nil {
			count, err := ledger.Usage(ctx, b.Project, b.Kind)
			if err != nil {
				return err
			}
			if count >= current.Limit {
				return fmt.Errorf("%s quota reached: %d occupied, limit %d", b.Kind, count, current.Limit)
			}
		}
		if err := record.WriteNew(o.plan, current); err != nil {
			return err
		}
		_, err := fmt.Fprintf(out, "%s %s %s as %s, plan SHA-256 %s\n", current.Action, b.Kind, b.Name, b.PhysicalName, current.Digest())
		return err
	}
	if current.Action != "retain" {
		if o.output == "" {
			return errors.New("supply --binding-out for the repository or publisher binding")
		}
		if _, err := os.Lstat(o.output); !errors.Is(err, os.ErrNotExist) {
			return errors.New("binding output path must be new")
		}
	}
	signature, err := readSignature(o.signature)
	if err != nil {
		return err
	}
	binding, err := images.Apply(ctx, ledger, engine, reviewed, current, signature, op.ApprovalKey)
	if err != nil {
		return err
	}
	if current.Action == "retain" {
		_, err := fmt.Fprintf(out, "Retained %s %s and its occupied slot\n", b.Kind, b.PhysicalName)
		return err
	}
	if err := record.WriteNew(o.output, binding); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Ready: %s %s\n", b.Kind, binding.ARN)
	return err
}

// imagePlan resolves the declaration against the owner's policy, the
// protected target and the ledger. An existing binding keeps its identity,
// name and state location.
func imagePlan(ctx context.Context, hub *config.Platform, proj *config.Project, op bucketOperator, o imageOptions, ledger bucket.Ledger, reviewed images.Plan) (images.Plan, *bucket.Record, error) {
	p := images.Plan{Format: images.Format, Action: "ensure", Repository: o.repo, Policy: hub.PolicyRevision,
		Table: op.Table, ToolingAccount: hub.Accounts[hub.Tooling].ID, Module: bucketengine.ImageDigest()}
	b := bucket.Binding{Project: proj.Name, Kind: images.Kind, Name: o.resource,
		StateBucket: op.StateBucket, StateRegion: op.StateRegion, StateKMSKey: op.StateKMSKey}
	if o.job != "" {
		b.Kind, b.Name = images.PublisherKind, o.job
	}
	existing, err := ledger.Lookup(ctx, b.Project, b.Kind, b.Name)
	if err != nil {
		return p, nil, err
	}
	retain := func() (images.Plan, *bucket.Record, error) {
		if existing == nil {
			return p, nil, fmt.Errorf("no declaration or managed binding named %q", b.Name)
		}
		p.Action, p.Binding = "retain", existing.Binding
		p.NeedsApproval = hub.ImageApprovalRequired(b.Project, existing.Binding.Environment)
		return p, existing, nil
	}
	var approvedAccount, applicationRegion, githubEnvironment string
	if o.job == "" {
		if _, declared := proj.Resource[b.Name]; !declared {
			return retain()
		}
		grant, err := hub.ResolveImageRepository(proj, b.Name)
		if err != nil {
			return p, nil, err
		}
		b.Offering, b.Environment, b.PhysicalName, approvedAccount = grant.Offering, grant.Environment, b.Name, grant.AccountID
		if grant.NamePrefix != "" {
			b.PhysicalName = grant.NamePrefix + "-" + b.Name
		}
		if grant.Public {
			b.Region = "us-east-1" // the only region with ECR Public
		} else {
			applicationRegion = grant.Region
		}
		p.Spec = images.Spec{Public: grant.Public, KeepImages: grant.KeepImages}
		p.Limit, p.NeedsApproval = grant.MaxPerProject, grant.ApprovalRequired
	} else {
		publishers, err := hub.ImagePublishers(proj)
		if err != nil {
			return p, nil, err
		}
		at := slices.IndexFunc(publishers, func(pub config.ImagePublisher) bool { return pub.Job == b.Name })
		if at < 0 {
			return retain()
		}
		pub := publishers[at]
		githubEnvironment = pub.GithubEnvironment
		b.Offering, b.Environment, approvedAccount = pub.Pipeline, pub.Targets[0].Environment, pub.Targets[0].AccountID
		b.PhysicalName = "jaws-publish-" + b.Project + "-" + b.Name
		if !publisherRole.MatchString(b.PhysicalName) {
			return p, nil, fmt.Errorf("publish role name %q exceeds 64 characters; shorten the job label", b.PhysicalName)
		}
		var private, public []string
		for _, target := range pub.Targets {
			if target.Environment != b.Environment || target.AccountID != approvedAccount {
				return p, nil, errors.New("a publish job pushes to repositories in one environment")
			}
			repo, err := ledger.Lookup(ctx, b.Project, images.Kind, target.Name)
			if err != nil {
				return p, nil, err
			}
			if repo == nil || repo.Status != bucket.Ready || repo.Binding.Account != approvedAccount {
				return p, nil, fmt.Errorf("apply image repository %q before its publisher", target.Name)
			}
			r := repo.Binding
			if target.Public {
				public = append(public, "arn:aws:ecr-public::"+r.Account+":repository/"+r.PhysicalName)
			} else {
				private = append(private, "arn:aws:ecr:"+r.Region+":"+r.Account+":repository/"+r.PhysicalName)
			}
			p.NeedsApproval = p.NeedsApproval || target.ApprovalRequired
		}
		slices.Sort(private)
		slices.Sort(public)
		p.Spec.PrivateTargets, p.Spec.PublicTargets = strings.Join(private, ","), strings.Join(public, ",")
		p.Limit = publisherLimit
	}
	t, ok := op.ImageTargets[b.Project][b.Environment]
	if !ok {
		return p, nil, errors.New("missing protected image target for project and environment")
	}
	if t.Account != approvedAccount || roleAccount(t.ProvisionRole) != t.Account || !regionName.MatchString(t.Region) {
		return p, nil, errors.New("image target account, region and provisioning role must match the enrolled account")
	}
	if err := checkApplicationRegion(applicationRegion, t.Region); err != nil {
		return p, nil, err
	}
	b.Account, b.ProvisionRole = t.Account, t.ProvisionRole
	if b.Region == "" {
		b.Region = t.Region
	}
	if o.job != "" {
		if p.Spec.Subject, err = githubSubject(hub.Projects[b.Project].Repository, t, githubEnvironment); err != nil {
			return p, nil, err
		}
	}
	if existing != nil {
		e := existing.Binding
		b.ID, b.PhysicalName, b.StateKey = e.ID, e.PhysicalName, e.StateKey
		b.StateBucket, b.StateRegion, b.StateKMSKey = e.StateBucket, e.StateRegion, e.StateKMSKey
	} else {
		if b.ID = reviewed.Binding.ID; b.ID == "" {
			b.ID = hostingNonce()
		}
		b.StateKey = "jaws/" + b.Kind + "/" + b.PhysicalName + "/" + b.ID + ".tfstate"
	}
	p.Binding = b
	if existing != nil && (existing.Binding != b || existing.Status == bucket.Retained) {
		return p, nil, errors.New("this name has an existing or retained binding with different authority; reconcile the recorded ownership")
	}
	return p, existing, nil
}

// githubSubject is the OIDC subject of the enrolled repository's runs in one
// GitHub environment. A name can change hands and an ID cannot, so the
// immutable form is used whenever the protected target gives both IDs.
func githubSubject(repository string, t imageTarget, environment string) (string, error) {
	parts := githubRepository.FindStringSubmatch(repository)
	if parts == nil || environment == "" {
		return "", errors.New("a publish role needs a github.com repository and the pipeline's GitHub environment")
	}
	owner, name := parts[1], parts[2]
	switch {
	case t.GithubOwnerID == "" && t.GithubRepositoryID == "":
	case githubID.MatchString(t.GithubOwnerID) && githubID.MatchString(t.GithubRepositoryID):
		owner, name = owner+"@"+t.GithubOwnerID, name+"@"+t.GithubRepositoryID
	default:
		return "", errors.New("supply both github_owner_id and github_repository_id, or neither")
	}
	return "repo:" + owner + "/" + name + ":environment:" + environment, nil
}
