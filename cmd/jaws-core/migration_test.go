package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestComparePreviousOperationSelections(t *testing.T) {
	f := newFixture(t)
	if !namedOperationsFixture(t, f.platform) {
		t.Skip("comparison requires the proposed platform schema")
	}
	for _, version := range []string{"0.5.0", "0.6.0"} {
		t.Run(version, func(t *testing.T) {
			f := newFixture(t)
			header := fmt.Sprintf("contract_version = %q\n", version)
			oldSite := header + `project = "docs"
deployment "publish" {
  uses = "public-site"
  inputs = {directory = "site"}
}
`
			write(t, f.project, oldSite)
			aligned := []string{"validate", "--platform", f.platform, "--project", f.project}
			checkCLI(t, 2, aligned, `project "docs" uses `+version, `deployment.publish: previous uses "public-site"; proposed pipeline "public-site" (pipeline matches)`)

			// Match by project, kind and exact operation name. The file basename is irrelevant.
			second := filepath.Join(f.root, "old-service.hcl")
			oldService := header + `project = "forecast"
deployment "release" { uses = "previous-service" }
deployment "retired" { uses = "previous-service" }
deployment "train" { uses = "previous-service" }
`
			write(t, second, oldService)
			orphan := filepath.Join(f.root, "missing.hcl")
			write(t, orphan, strings.Replace(oldSite, `project = "docs"`, `project = "unknown"`, 1))
			args := append(aligned, second, orphan)
			report := checkCLI(t, 2, args,
				`project "docs" uses `+version, `project "forecast" uses `+version, `project "unknown" uses `+version,
				`deployment.release: previous uses "previous-service"; proposed pipeline "api-release", service "forecast-api" (pipeline changed)`,
				`deployment.retired: previous uses "previous-service"; missing proposed deployment binding`,
				`deployment.train: previous uses "previous-service"; kind changed to job with pipeline "model-training"`,
				`onboarding.forecast.deployments.release-status: new deployment binding`,
				`"unknown" has no proposed enrollment`)
			if checkCLI(t, 2, args) != report || read(t, f.project) != oldSite || read(t, second) != oldService {
				t.Fatal("comparison changed inputs or reordered its findings")
			}
			checkCLI(t, 2, append(aligned, f.project), `duplicate project "docs"`)
			checkCLI(t, 2, f.local("preview"), "preview rejected:")
			if _, err := os.Stat(f.plan); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("mixed-version preview wrote a plan: %v", err)
			}
			if got := read(t, f.target+"/index.html"); got != "old page" {
				t.Fatalf("changed served bytes to %q", got)
			}
		})
	}
}
