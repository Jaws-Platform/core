package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/provider/bucketengine"
	"github.com/Jaws-Platform/core/internal/record"
	"github.com/Jaws-Platform/core/internal/workload/bucket"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
)

func (t bucketTarget) validateAdopted(account, tooling string) error {
	recovery := roleAccount(t.RecoveryRole)
	if t.DataRole != "" || t.ReaderRole != "" || t.Account != account || roleAccount(t.ProvisionRole) != account ||
		(recovery != account && recovery != tooling) || t.ProvisionRole == t.RecoveryRole ||
		!safePrefix.MatchString(t.Prefix) || !regionName.MatchString(t.Region) {
		return errors.New("invalid existing bucket provisioning, recovery, or prefix binding")
	}
	return nil
}

func (op bucketOperator) adoptedConfig(b bucket.Binding) (bucketengine.AdoptedConfig, error) {
	var c bucketengine.AdoptedConfig
	file := op.AdoptedConfigs[b.ID]
	if file == "" {
		return c, errors.New("missing protected adopted bucket controls")
	}
	if !filepath.IsAbs(file) {
		file = filepath.Join(op.operatorDir, file)
	}
	if err := record.Read(file, &c); err != nil {
		return c, err
	}
	if c.Digest() != b.AdoptedConfig {
		return c, errors.New("adopted bucket controls differ from the recorded binding")
	}
	return c, nil
}

func runBucketAdopt(ctx context.Context, command string, args []string, out, stderr io.Writer, open bucketOpener) error {
	f := flag.NewFlagSet("bucket "+command, flag.ContinueOnError)
	f.SetOutput(stderr)
	planFile := f.String("plan", "", "protected adoption plan JSON")
	var platform, project, repository, operator, sigFile *string
	if command != "adoption-digest" {
		platform = f.String("platform", "", "protected platform HCL")
		project = f.String("project", "", "project HCL")
		repository = f.String("repository", "", "authenticated repository URL")
		operator = f.String("operator", "", "protected operator bindings JSON")
	}
	if command == "adopt" {
		sigFile = f.String("signature", "", "protected owner Ed25519 signature")
	}
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 || *planFile == "" {
		return errors.New("supply a protected adoption --plan")
	}
	var p bucket.AdoptionPlan
	if err := record.Read(*planFile, &p); err != nil {
		return err
	}
	if command == "adoption-digest" {
		fmt.Fprintln(out, p.Digest())
		return nil
	}
	if *platform == "" || *project == "" || *repository == "" || *operator == "" {
		return errors.New("supply --platform, --project, --repository and --operator")
	}
	hub, err := loadWorkloadPlatform(*platform)
	if err != nil {
		return err
	}
	proj, err := hub.LoadProject(*project, *repository)
	if err != nil {
		return err
	}
	grant, err := hub.ResolveBucket(proj, p.Binding.Name)
	if err != nil {
		return err
	}
	var op bucketOperator
	if err := record.Read(*operator, &op); err != nil {
		return err
	}
	op.bindLegacyPlans(*operator)
	if err := op.checkDataRoles(); err != nil {
		return err
	}
	if err := checkAdoptionEnrollment(p, grant, op, *repository); err != nil {
		return err
	}
	if _, err := op.adoptedConfig(p.Binding); err != nil {
		return err
	}
	remaining, adopted, err := adoptionFiles(p, filepath.Dir(*planFile))
	if err != nil {
		return err
	}
	var hold bucketengine.LegacyWriterHold
	if err := record.Read(filepath.Join(filepath.Dir(*planFile), "legacy-writer-hold.json"), &hold); err != nil {
		return err
	}
	if hold.SourceKey != p.SourceKey || hold.SourceVersion != p.SourceVersion ||
		roleAccount(hold.WriterRole) != p.ToolingAccount || !adoptionSHA.MatchString(hold.PolicySHA) {
		return errors.New("legacy writer hold does not identify the approved source state")
	}
	if command == "adopt-check" {
		fmt.Fprintln(out, p.Digest())
		return nil
	}

	signature, err := readSignature(*sigFile)
	if err != nil {
		return err
	}
	if err := p.CheckApproval(op.OwnerKey, signature, time.Now()); err != nil {
		return err
	}
	expires, _ := time.Parse(time.RFC3339, p.Expires)
	ctx, cancel := context.WithDeadline(ctx, expires)
	defer cancel()
	store, backend, err := open(ctx, op, p.ToolingAccount)
	if err != nil {
		return err
	}
	e, ok := backend.(awsBucketEngine)
	if !ok {
		return errors.New("adoption requires the enrolled AWS backend")
	}
	engine, err := e.backend(p.Binding)
	if err != nil {
		return err
	}
	state, err := engine.OpenAdoptionBackend(ctx, intent(p.Binding))
	if err != nil {
		return err
	}
	if err := state.VerifyLegacyWriterHold(ctx, hold); err != nil {
		return err
	}
	adoptedRecord, err := bucket.Adopt(ctx, store, state, p, remaining, adopted)
	if err != nil {
		return err
	}

	if err := engine.Ensure(ctx, intent(p.Binding), true); err != nil {
		return fmt.Errorf("the ownership record is ready; post-adoption verification needs operator reconciliation: %w", err)
	}
	return emitJSON(out, adoptedRecord)
}

var adoptionSHA = regexp.MustCompile(`^[0-9a-f]{64}$`)

func checkAdoptionEnrollment(p bucket.AdoptionPlan, g config.BucketGrant, op bucketOperator, repository string) error {
	b := p.Binding
	t := op.Targets[g.Project][g.Environment]
	if err := checkApplicationRegion(g.Region, t.Region); err != nil {
		return err
	}
	if err := t.validateAdopted(g.AccountID, g.ToolingAccountID); err != nil {
		return err
	}
	physical := g.Name
	if g.NamePrefix != "" {
		physical = g.NamePrefix + "-" + g.Name
	}
	want := bucket.Binding{ID: b.ID, Project: g.Project, Kind: g.Kind, Name: g.Name,
		Offering: g.Offering, Environment: g.Environment, Account: t.Account, PhysicalName: physical,
		Region: t.Region, ProvisionRole: t.ProvisionRole, RecoveryRole: t.RecoveryRole, Prefix: t.Prefix,
		StateBucket: op.StateBucket, StateRegion: op.StateRegion, StateKMSKey: op.StateKMSKey,
		StateKey:      path.Join("jaws/private-bucket", physical, b.ID+".tfstate"),
		InitialModule: bucketengine.AdoptedModuleDigest(), AdoptedConfig: b.AdoptedConfig}
	table, err := arn.Parse(op.Table)
	if err != nil || table.Partition != "aws" || table.Service != "dynamodb" || table.AccountID != g.ToolingAccountID ||
		p.Format != bucket.AdoptionFormat || !noncePattern.MatchString(b.ID) || b != want || !g.ApprovalRequired ||
		p.Repository != repository || p.PolicyRevision != g.PolicyRevision || p.ToolingAccount != g.ToolingAccountID ||
		p.Table != op.Table || p.Limit != g.MaxPerProject || p.Limit < 1 || p.SourceKey == "" || p.SourceKey == b.StateKey ||
		p.SourceVersion == "" || strings.HasPrefix(p.SourceKey, "jaws/private-bucket/") {
		return errors.New("adoption plan differs from the protected production enrollment")
	}
	for _, digest := range []string{p.SourceSHA, p.AdoptedSHA, p.RemainingSHA, p.ReviewSHA, p.LegacyWriterHoldSHA, b.AdoptedConfig} {
		if !adoptionSHA.MatchString(digest) {
			return errors.New("the adoption pins require SHA-256 digests")
		}
	}
	return nil
}

func adoptionFiles(p bucket.AdoptionPlan, dir string) ([]byte, []byte, error) {
	files := make(map[string][]byte)
	for _, name := range []string{"source.tfstate", "normalized-source.tfstate", "remaining.tfstate", "adopted.tfstate",
		"adopted-plan.json", "remaining-plan.json", "legacy-writer-hold.json"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, nil, err
		}
		files[name] = data
	}
	remaining, adopted := files["remaining.tfstate"], files["adopted.tfstate"]
	for name, digest := range map[string]string{"source.tfstate": p.SourceSHA, "remaining.tfstate": p.RemainingSHA,
		"adopted.tfstate": p.AdoptedSHA, "legacy-writer-hold.json": p.LegacyWriterHoldSHA} {
		if adoptionDigest(files[name]) != digest {
			return nil, nil, fmt.Errorf("%s differs from the signed adoption plan", name)
		}
	}
	normalized := files["normalized-source.tfstate"]
	review, err := bucketengine.ReviewAdoption(p.Binding.PhysicalName, adoptionDigest(normalized), normalized,
		files["adopted-plan.json"], files["remaining-plan.json"])
	if err != nil {
		return nil, nil, err
	}
	reviewed, err := json.Marshal(review)
	if err != nil || adoptionDigest(reviewed) != p.ReviewSHA {
		return nil, nil, errors.New("native plan review differs from the signed adoption plan")
	}
	err = bucketengine.CheckAdoptionPayloads(review, files["source.tfstate"], remaining, adopted,
		files["adopted-plan.json"], files["remaining-plan.json"])
	return remaining, adopted, err
}

func adoptionDigest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }
