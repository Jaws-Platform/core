package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Jaws-Platform/contract/examples"
	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/provider/s3"
	"github.com/Jaws-Platform/core/internal/record"
	"github.com/Jaws-Platform/core/internal/workload/bucket"
	"github.com/Jaws-Platform/core/internal/workload/hosting"
)

type hostingCLILedger struct{ *fixtureLedger }

func (l hostingCLILedger) ReserveHosting(_ context.Context, p hosting.Plan) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	site, origin := p.Pair.Site, p.Pair.Origin
	siteKey := [3]string{site.Project, site.Kind, site.Name}
	originKey := [3]string{origin.Project, origin.Kind, origin.Name}
	currentSite, currentOrigin := l.rows[siteKey], l.rows[originKey]
	if currentSite.Binding == site && currentOrigin.Binding == origin {
		return nil
	}
	if currentSite.Binding.ID != "" {
		return errors.New("site already reserved")
	}
	if site.ReusedOrigin {
		previous := origin
		previous.HostingOwner = ""
		if currentOrigin.Binding != previous || currentOrigin.Status != bucket.Ready {
			return errors.New("origin must be ready under its original owner")
		}
	} else if currentOrigin.Binding.ID != "" {
		return errors.New("origin already reserved")
	}
	l.rows[siteKey] = bucket.Record{Binding: site, Status: bucket.InFlight}
	l.rows[originKey] = bucket.Record{Binding: origin, Status: bucket.InFlight}
	return nil
}
func (l hostingCLILedger) ReadyHosting(ctx context.Context, p hosting.Pair) error {
	if err := l.Transition(ctx, p.Site, bucket.InFlight, bucket.Ready); err != nil {
		return err
	}
	return l.Transition(ctx, p.Origin, bucket.InFlight, bucket.Ready)
}
func (l hostingCLILedger) RetainHosting(context.Context, hosting.Pair) error {
	return errors.New("unexpected retention")
}

type hostingCLIEngine struct{ interrupted bool }

func (*hostingCLIEngine) Probe(context.Context, hosting.Plan, bool) error { return nil }
func (e *hostingCLIEngine) Ensure(_ context.Context, p hosting.Plan, _ bool) (hosting.PublishBinding, error) {
	if e.interrupted {
		e.interrupted = false
		return hosting.PublishBinding{}, errors.New("simulated interrupted infrastructure apply")
	}
	b := p.Pair.Origin
	return hosting.PublishBinding{Site: p.Spec.Site, URL: p.Spec.URL, Bucket: b.PhysicalName, Prefix: p.Pair.Site.Prefix,
		Region: b.Region, Owner: b.Account, Distribution: "EXAMPLE", Managed: b.ID,
		Ownership: hosting.Ownership{Bucket: b.PhysicalName, Key: "jaws-state/ownership.json", Region: b.Region, Owner: b.Account}}, nil
}

func TestHostingCLIProvisionsWithoutBuildAndEmitsPublisherBinding(t *testing.T) {
	dir := t.TempDir()
	platformPath, projectPath := filepath.Join(dir, "platform.hcl"), filepath.Join(dir, "project.hcl")
	for name, path := range map[string]string{"platform.hcl": platformPath, "project.hcl": projectPath} {
		raw, err := fs.ReadFile(examples.Files(), "managed-static-site/"+name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	var op bucketOperator
	if err := record.Read("../../examples/managed-static-site/operator.json", &op); err != nil {
		t.Fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	op.ApprovalKey = base64.StdEncoding.EncodeToString(pub)
	operator, planPath := filepath.Join(dir, "operator.json"), filepath.Join(dir, "plan.json")
	output, approval := filepath.Join(dir, "publisher.json"), filepath.Join(dir, "approval")
	if err := record.WriteNew(operator, op); err != nil {
		t.Fatal(err)
	}
	const repo = "https://github.com/example-org/product-docs"
	flags := []string{"--platform", platformPath, "--project", projectPath, "--repository", repo,
		"--operator", operator, "--resource", "web", "--plan", planPath}
	ledger := hostingCLILedger{&fixtureLedger{rows: map[[3]string]bucket.Record{}}}
	engine := &hostingCLIEngine{interrupted: true}
	run := func(command string, extra ...string) error {
		return runHosting(t.Context(), append(append([]string{command}, flags...), extra...), io.Discard, io.Discard,
			func(context.Context, bucketOperator, string) (hosting.Ledger, hosting.Engine, error) {
				return ledger, engine, nil
			})
	}
	if err := run("preview"); err != nil {
		t.Fatal(err)
	}
	var plan hosting.Plan
	if err := record.Read(planPath, &plan); err != nil {
		t.Fatal(err)
	}
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(plan.Digest())))
	if err := os.WriteFile(approval, []byte(sig), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run("apply", "--signature", approval, "--binding-out", output); err == nil {
		t.Fatal("interrupted apply unexpectedly succeeded")
	}
	if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("premature publish binding: %v", err)
	}
	if err := run("apply", "--signature", approval, "--binding-out", output); err != nil {
		t.Fatal(err)
	}
	hub, err := config.LoadPlatform(platformPath)
	if err != nil {
		t.Fatal(err)
	}
	project, err := hub.LoadProject(projectPath, repo)
	if err != nil {
		t.Fatal(err)
	}
	logical, err := hub.ResolveSite(project, "publish")
	if err != nil {
		t.Fatal(err)
	}
	binding, err := s3.ReadBinding(output, logical)
	if err != nil || binding.Destination.Bucket != plan.Pair.Origin.PhysicalName || binding.Ownership == nil {
		t.Fatalf("verified publisher binding: %+v, %v", binding, err)
	}
}

func TestHostingCLIComposesAndReusesOrigin(t *testing.T) {
	for _, reuse := range []bool{false, true} {
		name := "new declared origin"
		if reuse {
			name = "ready declared origin"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			platformPath, projectPath := filepath.Join(dir, "platform.hcl"), filepath.Join(dir, "project.hcl")
			for name, path := range map[string]string{"composed-platform.hcl": platformPath, "composed-project.hcl": projectPath} {
				raw, err := fs.ReadFile(examples.Files(), "managed-static-site/"+name)
				if err != nil {
					t.Fatal(err)
				}
				data := string(raw)
				if reuse && name == "composed-platform.hcl" {
					data = strings.Replace(data, "max_per_project      = 2", "max_per_project      = 1", 1)
				}
				if err := os.WriteFile(path, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var op bucketOperator
			if err := record.Read("../../examples/managed-static-site/composed-operator.json", &op); err != nil {
				t.Fatal(err)
			}
			pub, priv, err := ed25519.GenerateKey(nil)
			if err != nil {
				t.Fatal(err)
			}
			op.ApprovalKey = base64.StdEncoding.EncodeToString(pub)
			op.OwnerKey = op.ApprovalKey
			operator, planPath := filepath.Join(dir, "operator.json"), filepath.Join(dir, "plan.json")
			output, approval := filepath.Join(dir, "publisher.json"), filepath.Join(dir, "approval")
			if err := record.WriteNew(operator, op); err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			ledger := hostingCLILedger{&fixtureLedger{rows: map[[3]string]bucket.Record{}}}
			var original bucket.Binding
			if reuse {
				target := op.Targets["docs"]["prod"]
				original = bucket.Binding{ID: "01010101010101010101010101010101", Project: "docs", Name: "content",
					Offering: "site-bucket", Kind: bucket.Kind, Environment: "prod", Account: target.Account, Region: target.Region,
					PhysicalName: "prior-content-bucket", Prefix: target.Prefix, ProvisionRole: target.ProvisionRole,
					DataRole: target.DataRole, RecoveryRole: target.RecoveryRole, StateBucket: op.StateBucket, StateRegion: op.StateRegion}
				original.StateKey = original.BackendKey()
				if _, err := ledger.Reserve(ctx, original, 1); err != nil {
					t.Fatal(err)
				}
				if err := ledger.Transition(ctx, original, bucket.InFlight, bucket.Ready); err != nil {
					t.Fatal(err)
				}
			}
			engine := &hostingCLIEngine{interrupted: true}
			const repo = "https://github.com/example-org/product-docs"
			flags := []string{"--platform", platformPath, "--project", projectPath, "--repository", repo,
				"--operator", operator, "--resource", "web", "--plan", planPath}
			run := func(command string, extra ...string) error {
				return runHosting(ctx, append(append([]string{command}, flags...), extra...), io.Discard, io.Discard,
					func(context.Context, bucketOperator, string) (hosting.Ledger, hosting.Engine, error) {
						return ledger, engine, nil
					})
			}
			if err := run("preview"); err != nil {
				t.Fatal(err)
			}
			var plan hosting.Plan
			if err := record.Read(planPath, &plan); err != nil {
				t.Fatal(err)
			}
			if plan.Pair.Origin.Name != "content" || plan.Pair.Site.OriginName != "content" ||
				plan.Pair.Origin.ID == plan.Pair.Site.ID || plan.Pair.Origin.StateKey != plan.Pair.Site.StateKey ||
				plan.Pair.Origin.Prefix != "assets/" || plan.Pair.Site.Prefix != "assets/web/" {
				t.Fatalf("invalid composed plan: %+v", plan.Pair)
			}
			if reuse && (plan.Action != "attach" || plan.Pair.Origin.ID != original.ID || plan.Pair.Origin.StateKey != original.StateKey) {
				t.Fatalf("attachment replaced existing origin: %+v", plan.Pair)
			}
			sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(plan.Digest())))
			if err := os.WriteFile(approval, []byte(sig), 0600); err != nil {
				t.Fatal(err)
			}
			args := []string{"--signature", approval, "--binding-out", output}
			if reuse {
				if err := run("apply", args...); err == nil || !strings.Contains(err.Error(), "owner approval") {
					t.Fatalf("attach without owner review: %v", err)
				}
				args = append(args, "--owner-signature", approval)
			}
			if err := run("apply", args...); err == nil || !strings.Contains(err.Error(), "interrupted") {
				t.Fatalf("want interruption after reservation, got %v", err)
			}
			origin, err := ledger.Lookup(ctx, "docs", bucket.Kind, "content")
			if err != nil || origin.Status != bucket.InFlight || origin.Binding != plan.Pair.Origin {
				t.Fatalf("origin reservation not held: %+v, %v", origin, err)
			}
			if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("interruption emitted a binding: %v", err)
			}
			if err := run("apply", args...); err != nil {
				t.Fatal(err)
			}
			if count, err := ledger.Usage(ctx, "docs", bucket.Kind); err != nil || count != 1 {
				t.Fatalf("origin counted twice: %d, %v", count, err)
			}
			binding, err := s3.ReadBinding(output, config.SiteBinding{Site: "product-docs", URL: "https://docs.example.com/", ManagedAccount: "333333333333"})
			if err != nil || binding.Destination.Bucket != plan.Pair.Origin.PhysicalName || binding.Destination.Prefix != "assets/web/" {
				t.Fatalf("unexpected publisher binding: %+v, %v", binding, err)
			}
		})
	}
}
