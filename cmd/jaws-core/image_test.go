package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Jaws-Platform/contract/examples"
	"github.com/Jaws-Platform/core/internal/record"
	"github.com/Jaws-Platform/core/internal/workload/bucket"
	"github.com/Jaws-Platform/core/internal/workload/images"
)

type imageCLIEngine struct {
	interrupted bool
	plans       []images.Plan
}

func (e *imageCLIEngine) Ensure(_ context.Context, p images.Plan, _ bool) (images.Output, error) {
	if e.interrupted {
		e.interrupted = false
		return images.Output{}, errors.New("simulated interrupted infrastructure apply")
	}
	e.plans = append(e.plans, p)
	b := p.Binding
	return images.Output{Kind: b.Kind, Project: b.Project, Name: b.Name, ARN: "arn:example:" + b.PhysicalName, Subject: p.Spec.Subject}, nil
}

func TestImageCLIProvisionsRepositoriesThenTheirPublisher(t *testing.T) {
	root := t.TempDir()
	must(t, os.CopyFS(root, examples.Files()))
	project := filepath.Join(root, "images/requests/gateway.hcl")
	declaration, err := os.ReadFile(project)
	must(t, err)
	must(t, os.WriteFile(project, []byte(strings.Replace(string(declaration),
		`repository = "gateway"`, `repository = ["gateway", "gateway-builds"]`, 1)), 0600))
	ledger := &fixtureLedger{rows: map[[3]string]bucket.Record{}}
	engine := &imageCLIEngine{interrupted: true}
	run := func(command, selector, label, plan string, extra ...string) error {
		args := append([]string{command, "--platform", filepath.Join(root, "images/platform.hcl"), "--project", project,
			"--repository", "https://github.com/example/gateway", "--operator", "../../examples/image-repository/operator.json",
			selector, label, "--plan", filepath.Join(root, plan)}, extra...)
		return runImage(t.Context(), args, io.Discard, io.Discard,
			func(context.Context, bucketOperator, string) (bucket.Ledger, images.Engine, error) {
				return ledger, engine, nil
			})
	}
	out := func(name string) string { return filepath.Join(root, name) }

	if err := run("preview", "--job", "publish", "early.json"); err == nil || !strings.Contains(err.Error(), `apply image repository "gateway"`) {
		t.Fatalf("publisher before repositories: %v", err)
	}

	must(t, run("preview", "--resource", "gateway", "public.json"))
	if err := run("apply", "--resource", "gateway", "public.json", "--binding-out", out("public-out.json")); err == nil {
		t.Fatal("interrupted apply reported success")
	}
	// The interrupted apply keeps its reservation and resumes with the same plan.
	must(t, run("apply", "--resource", "gateway", "public.json", "--binding-out", out("public-out.json")))
	must(t, run("preview", "--resource", "gateway-builds", "private.json"))
	must(t, run("apply", "--resource", "gateway-builds", "private.json", "--binding-out", out("private-out.json")))

	public, private := engine.plans[0], engine.plans[1]
	if b := public.Binding; !public.Spec.Public || b.Region != "us-east-1" || b.PhysicalName != "gateway" || b.Account != "444444444444" ||
		b.StateKey != "jaws/image-repository/gateway/"+b.ID+".tfstate" || public.Limit != 2 {
		t.Fatalf("public repository plan: %+v", public)
	}
	if private.Spec.Public || private.Spec.KeepImages != 20 || private.Binding.PhysicalName != "gateway-builds" {
		t.Fatalf("private repository plan: %+v", private)
	}

	must(t, run("preview", "--job", "publish", "publisher.json"))
	must(t, run("apply", "--job", "publish", "publisher.json", "--binding-out", out("publisher-out.json")))
	publisher := engine.plans[2]
	if b, s := publisher.Binding, publisher.Spec; b.Kind != images.PublisherKind || b.PhysicalName != "jaws-publish-gateway-publish" ||
		s.Subject != "repo:example@1001/gateway@2002:environment:publish" ||
		s.PublicTargets != "arn:aws:ecr-public::444444444444:repository/gateway" ||
		s.PrivateTargets != "arn:aws:ecr:us-east-1:444444444444:repository/gateway-builds" {
		t.Fatalf("publisher plan: %+v", publisher)
	}
	var binding images.Output
	must(t, record.Read(out("publisher-out.json"), &binding))
	if binding.ARN != "arn:example:jaws-publish-gateway-publish" || binding.Subject != publisher.Spec.Subject {
		t.Fatalf("publisher binding: %+v", binding)
	}
	for key, row := range ledger.rows {
		if row.Status != bucket.Ready {
			t.Fatalf("%v is %s", key, row.Status)
		}
	}

	// A third repository is outside the grant's names and its quota of two.
	if err := run("preview", "--resource", "extra", "extra.json"); err == nil {
		t.Fatal("previewed an undeclared repository")
	}
	// A removed declaration retains the repository and its slot.
	removed := strings.Replace(string(declaration),
		"resource \"gateway-builds\" {\n  uses        = \"private-image\"\n  environment = \"prod\"\n  keep_images = 20\n}\n", "", 1)
	if removed == string(declaration) {
		t.Fatal("example no longer declares gateway-builds as expected")
	}
	must(t, os.WriteFile(project, []byte(removed), 0600))
	must(t, run("preview", "--resource", "gateway-builds", "retain.json"))
	must(t, run("apply", "--resource", "gateway-builds", "retain.json"))
	if row := ledger.rows[[3]string{"gateway", images.Kind, "gateway-builds"}]; row.Status != bucket.Retained {
		t.Fatalf("removed repository is %s", row.Status)
	}
	// The publisher no longer matches the job: its reviewed plan is stale.
	if err := run("apply", "--job", "publish", "publisher.json", "--binding-out", out("stale.json")); err == nil {
		t.Fatal("applied a publisher plan after its targets changed")
	}
}

// An owner with one account keeps tooling state and its image repositories there.
func TestImageCLIWithToolingInTheWorkloadAccount(t *testing.T) {
	root := t.TempDir()
	must(t, os.CopyFS(root, examples.Files()))
	edit := func(name string, pairs ...string) string {
		path := filepath.Join(root, name)
		data, err := os.ReadFile(path)
		must(t, err)
		must(t, os.WriteFile(path, []byte(strings.NewReplacer(pairs...).Replace(string(data))), 0600))
		return path
	}
	platform := edit("images/platform.hcl", `"tools"`, `"production"`)
	edit("images/registries/accounts.hcl", `account "tools" {
  aws_account_id = "111111111111"
  environment    = environment.automation
}`, "")
	operator, err := os.ReadFile("../../examples/image-repository/operator.json")
	must(t, err)
	operatorPath := filepath.Join(root, "operator.json")
	must(t, os.WriteFile(operatorPath, []byte(strings.Replace(string(operator), "us-west-2:111111111111:table", "us-west-2:444444444444:table", 1)), 0600))
	engine := &imageCLIEngine{}
	must(t, runImage(t.Context(), []string{"preview", "--platform", platform, "--project", filepath.Join(root, "images/requests/gateway.hcl"),
		"--repository", "https://github.com/example/gateway", "--operator", operatorPath, "--resource", "gateway", "--plan", filepath.Join(root, "plan.json")},
		io.Discard, io.Discard, func(_ context.Context, _ bucketOperator, tooling string) (bucket.Ledger, images.Engine, error) {
			if tooling != "444444444444" {
				t.Errorf("tooling account %s", tooling)
			}
			return &fixtureLedger{rows: map[[3]string]bucket.Record{}}, engine, nil
		}))
	var plan images.Plan
	must(t, record.Read(filepath.Join(root, "plan.json"), &plan))
	if plan.ToolingAccount != "444444444444" || plan.Binding.Account != "444444444444" {
		t.Fatalf("plan tooling %s, target %s", plan.ToolingAccount, plan.Binding.Account)
	}
}

func TestGithubSubject(t *testing.T) {
	for _, tc := range []struct {
		repository, owner, id, environment, want string
	}{
		{"https://github.com/example/gateway", "", "", "publish", "repo:example/gateway:environment:publish"},
		{"https://github.com/example/gateway", "1", "2", "publish", "repo:example@1/gateway@2:environment:publish"},
		{"https://github.com/example/gateway", "1", "", "publish", ""},
		{"https://github.com/example/gateway", "", "", "", ""},
		{"https://gitlab.com/example/gateway", "", "", "publish", ""},
		{"https://github.com/example/*", "", "", "publish", ""},
	} {
		got, err := githubSubject(tc.repository, imageTarget{GithubOwnerID: tc.owner, GithubRepositoryID: tc.id}, tc.environment)
		if got != tc.want || (err == nil) != (tc.want != "") {
			t.Errorf("%+v: %q, %v", tc, got, err)
		}
	}
}
