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
	"testing"

	"github.com/Jaws-Platform/contract/examples"
	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/provider/s3"
	"github.com/Jaws-Platform/core/internal/record"
	"github.com/Jaws-Platform/core/internal/workload/bucket"
	"github.com/Jaws-Platform/core/internal/workload/hosting"
)

type hostingCLILedger struct{ *fixtureLedger }

func (l hostingCLILedger) ReserveHosting(ctx context.Context, p hosting.Plan) error {
	if _, err := l.Reserve(ctx, p.Pair.Site, p.SiteLimit); err != nil {
		return err
	}
	_, err := l.Reserve(ctx, p.Pair.Origin, p.OriginLimit)
	return err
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
	return hosting.PublishBinding{Site: p.Spec.Site, URL: p.Spec.URL, Bucket: b.PhysicalName, Prefix: b.Prefix,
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
