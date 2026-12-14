package config

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	templates "github.com/Jaws-Platform/contract/pipeline"

	"github.com/Jaws-Platform/core/internal/record"
)

const (
	maxDeploySeconds = 86400
	// Lambda allows a function 4 KB for all of its variables together.
	maxWorkerEnrollment = 3500
)

var (
	enrolledRole       = regexp.MustCompile(`^role/([A-Za-z0-9_+=,.@-]+/)*[A-Za-z0-9_+=,.@-]{1,64}$`)
	enrolledInstance   = regexp.MustCompile(`^i-([0-9a-f]{8}|[0-9a-f]{17})$`)
	enrolledRepository = regexp.MustCompile(`^[a-z0-9]+([._/-][a-z0-9]+)*$`)
	documentName       = regexp.MustCompile(`^[A-Za-z0-9_.-]{3,128}$`)
	documentVersion    = regexp.MustCompile(`^[1-9][0-9]{0,8}$`)
	documentHash       = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ReleaseEnrollment configures Beacon and the Worker for one deployment.
type ReleaseEnrollment struct {
	Beacon BeaconEntry `json:"beacon"`
	// The exact bytes of the Worker's configuration, which Beacon's digest covers.
	Worker string `json:"worker_enrollment"`
}

// BeaconEntry is a deployment's entry in BEACON_RELEASES without worker_arn.
// The Worker's version exists only once its configuration is installed.
type BeaconEntry struct {
	Pipeline         string             `json:"pipeline"`
	Template         templates.Template `json:"template"`
	EnrollmentDigest string             `json:"enrollment_digest"`
	DeploySeconds    map[string]int64   `json:"deploy_seconds"`
}

// releaseTarget is what only the owner's private list of targets knows about a
// stage. The account, region and approver come from the owner's files.
type releaseTarget struct {
	Role          string       `json:"role"`
	Instance      string       `json:"instance"`
	Repository    string       `json:"repository"`
	DeploySeconds int64        `json:"deploy_seconds"`
	Observe       ssmDocument  `json:"observe"`
	Apply         ssmDocument  `json:"apply"`
	Check         *ssmDocument `json:"check"`
}

type ssmDocument struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

// workerEnrollment is jaws.enrollment/1, which the Worker defines in its
// docs/releases.md and checks again when it starts.
type workerEnrollment struct {
	Schema     string        `json:"schema"`
	Project    string        `json:"project"`
	Deployment string        `json:"deployment"`
	Region     string        `json:"region"`
	Stages     []workerStage `json:"stages"`
}

type workerStage struct {
	Name       string          `json:"name"`
	Account    string          `json:"account"`
	Role       string          `json:"role"`
	Instance   string          `json:"instance"`
	Repository string          `json:"repository"`
	Observe    ssmDocument     `json:"observe"`
	Apply      ssmDocument     `json:"apply"`
	Check      *ssmDocument    `json:"check,omitempty"`
	Approver   *workerApprover `json:"approver,omitempty"`
}

type workerApprover struct {
	Name      string `json:"name"`
	PublicKey string `json:"public_key"`
}

// ReleaseEnrollments joins the owner's files with a private list of targets,
// keyed by project, deployment and stage, for each deployment in that list.
func (p *Platform) ReleaseEnrollments(path string) (map[string]map[string]ReleaseEnrollment, error) {
	var listed map[string]map[string]map[string]releaseTarget
	if err := record.Read(path, &listed); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	enrolled := map[string]map[string]ReleaseEnrollment{}
	hosts := map[string]bool{}
	var findings []error
	for _, project := range slices.Sorted(maps.Keys(listed)) {
		entry, ok := p.Projects[project]
		at := path + ": " + project
		if !ok {
			findings = append(findings, fmt.Errorf("%s: the platform has no such project", at))
			continue
		}
		for _, deployment := range slices.Sorted(maps.Keys(listed[project])) {
			at := at + "." + deployment
			binding, ok := entry.Deployments[deployment]
			pipe := p.Pipelines[binding.Pipeline]
			switch {
			case !ok:
				findings = append(findings, fmt.Errorf("%s: the platform has no such deployment", at))
				continue
			case pipe.Template == nil:
				findings = append(findings, fmt.Errorf("%s: %q is not a service pipeline written as a template", at, binding.Pipeline))
				continue
			}
			if err := p.checkRoute(p.projectPath(project), entry, pipe); err != nil {
				findings = append(findings, err)
				continue
			}
			one, problems := p.releaseEnrollment(at, project, deployment, pipe.Template, listed[project][deployment], hosts)
			findings = append(findings, problems...)
			if enrolled[project] == nil {
				enrolled[project] = map[string]ReleaseEnrollment{}
			}
			one.Beacon.Pipeline = binding.Pipeline
			enrolled[project][deployment] = one
		}
	}
	if len(findings) == 0 && len(enrolled) == 0 {
		return nil, fmt.Errorf("%s: no deployment", path)
	}
	return enrolled, errors.Join(findings...)
}

func (p *Platform) releaseEnrollment(at, project, deployment string, t *templates.Template, targets map[string]releaseTarget, hosts map[string]bool) (ReleaseEnrollment, []error) {
	var findings []error
	add := func(field, format string, args ...any) {
		findings = append(findings, fmt.Errorf("%s: %s", field, fmt.Sprintf(format, args...)))
	}
	worker := workerEnrollment{Schema: "jaws.enrollment/1", Project: project, Deployment: deployment, Region: p.ProjectRegion(project)}
	limits := map[string]int64{}
	for _, stage := range t.Stages {
		target, ok := targets[stage.Name]
		field := at + "." + stage.Name
		if !ok {
			add(field, "missing")
			continue
		}
		for _, problem := range target.problems(stage.Check != nil) {
			add(field+"."+problem.Field, "%s", problem.Message)
		}
		if hosts[target.Instance] {
			add(field+".instance", "another stage has this host")
		}
		hosts[target.Instance] = true
		limits[stage.Name] = target.DeploySeconds
		account := p.Accounts[p.Projects[project].Environments[stage.Name]].ID
		one := workerStage{Name: stage.Name, Account: account, Role: target.Role, Instance: target.Instance,
			Repository: account + ".dkr.ecr." + worker.Region + ".amazonaws.com/" + target.Repository,
			Observe:    target.Observe, Apply: target.Apply, Check: target.Check}
		switch who := approverNames(stage.Approval); len(who) {
		case 0:
		case 1:
			one.Approver = &workerApprover{who[0], p.Approvers[who[0]].PublicKey}
		default:
			add(field, "the template lets a project choose the approver, and the Worker holds one key for each stage")
		}
		worker.Stages = append(worker.Stages, one)
	}
	for _, name := range slices.Sorted(maps.Keys(targets)) {
		if !slices.ContainsFunc(t.Stages, func(s templates.TemplateStage) bool { return s.Name == name }) {
			add(at+"."+name, "the template has no such stage")
		}
	}
	raw, err := json.Marshal(worker)
	if err != nil {
		return ReleaseEnrollment{}, append(findings, err)
	}
	if len(raw) > maxWorkerEnrollment {
		add(at, "the Worker's configuration has %d bytes, and at most %d fit in its environment; shorten the names", len(raw), maxWorkerEnrollment)
	}
	return ReleaseEnrollment{Worker: string(raw), Beacon: BeaconEntry{
		Template: *t, EnrollmentDigest: fmt.Sprintf("sha256:%x", sha256.Sum256(raw)), DeploySeconds: limits,
	}}, findings
}

func (t releaseTarget) problems(checked bool) []templates.Problem {
	var found []templates.Problem
	add := func(field, message string) { found = append(found, templates.Problem{Field: field, Message: message}) }
	if !enrolledRole.MatchString(t.Role) {
		add("role", `expected "role/" and a name`)
	}
	if !enrolledInstance.MatchString(t.Instance) {
		add("instance", "expected an EC2 instance ID")
	}
	if !enrolledRepository.MatchString(t.Repository) || strings.Contains(t.Repository, ".dkr.ecr.") {
		add("repository", "expected the repository's name, without its registry")
	}
	if t.DeploySeconds < 1 || t.DeploySeconds > maxDeploySeconds {
		add("deploy_seconds", fmt.Sprintf("expected 1 to %d", maxDeploySeconds))
	}
	switch {
	case checked && t.Check == nil:
		add("check", "missing, and the template has a check in this stage")
	case !checked && t.Check != nil:
		add("check", "the template has no check in this stage")
	}
	used := map[string]bool{}
	for _, step := range []struct {
		name     string
		document *ssmDocument
	}{{"observe", &t.Observe}, {"apply", &t.Apply}, {"check", t.Check}} {
		d := step.document
		switch {
		case d == nil:
			continue
		case !documentName.MatchString(d.Name) || !documentVersion.MatchString(d.Version) || !documentHash.MatchString(d.SHA256):
			add(step.name, "expected a document's name, numeric version and SHA-256")
		case used[d.Name]:
			add(step.name, "another step uses this document")
		}
		used[d.Name] = true
	}
	return found
}
