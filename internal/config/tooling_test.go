package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Jaws-Platform/contract/examples"
)

func TestToolingEnrollmentRequiresExplicitSelection(t *testing.T) {
	root := t.TempDir()
	if err := os.CopyFS(root, examples.Files()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "platform/platform.hcl")
	p, err := LoadPlatform(path)
	if err != nil {
		t.Fatal(err)
	}
	review, err := p.ToolingEnrollment()
	if p.legacyOperations() {
		if err == nil || !strings.Contains(err.Error(), "named service deployments") {
			t.Fatalf("expected unsupported legacy grants, got %v", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	project := review.Projects["forecast"]
	if len(review.Projects) != 1 || len(project.Deployments) != 2 || review.PolicyRevision != p.PolicyRevision || review.ToolingAccount != "111111111111" {
		t.Fatalf("unexpected enrollment: %+v", review)
	}
	stages := project.Deployments["release"].Stages
	if len(stages) != 2 || stages[0].AccountID != "222222222222" || stages[1].AccountID != "333333333333" ||
		len(stages[0].After) != 2 || stages[0].After[0].Test != "project.acceptance_test" ||
		stages[0].After[1].HealthyFor != "15m" || len(stages[1].Before) != 1 || stages[1].Before[0].Approval != "release-owner" {
		t.Fatalf("incomplete ordered review: %+v", stages)
	}
	// The review also preserves every field of an evaluation gate. Legacy
	// platform validation used to decode only the producer for this check.
	var evaluation gate
	const step = `{"verified_evaluation":{"producer":"models/test","baseline":"current-champion","reuse":"exact-match"}}`
	if err := json.Unmarshal([]byte(step), &evaluation); err != nil {
		t.Fatal(err)
	}
	pipe := p.Pipelines["api-release"]
	pipe.Stages[0].Before = []gate{evaluation}
	full, err := p.ToolingEnrollment()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(full.Projects["forecast"].Deployments["release"].Stages[0].Before)
	if err != nil || string(encoded) != "["+step+"]" {
		t.Fatalf("lost evaluation gate settings: %s (%v)", encoded, err)
	}
	// Both service deployments go away. A remaining job or bucket grant cannot
	// enroll a release worker on its own.
	delete(p.Onboarding, "forecast")
	if _, err := p.ToolingEnrollment(); err == nil || !strings.Contains(err.Error(), "no enrolled container-service") {
		t.Fatalf("expected empty enrollment denial, got %v", err)
	}
	p.Tooling = ""
	if _, err := p.ToolingEnrollment(); err == nil || !strings.Contains(err.Error(), "tooling_account") {
		t.Fatalf("expected an explicit tooling account, got %v", err)
	}
}
