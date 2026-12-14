package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/Jaws-Platform/contract/gpu"
	"github.com/Jaws-Platform/core/internal/config"
)

// Produce a reviewable, unsigned policy. Only a separately provisioned
// enrollment issuer can authorize its use. Never accept project-supplied
// principals, placements or pricing when resolving a submission.
func gpuEnrollment(args []string, out, stderr io.Writer) error {
	fs := flag.NewFlagSet("job enrollment", flag.ContinueOnError)
	fs.SetOutput(stderr)
	opts := map[string]string{}
	required := []string{"platform", "project", "repository", "job", "bindings"}
	for _, k := range append(required, "installed") {
		help := "required once"
		if k == "installed" {
			help = "optional file containing the signed installation inventory"
		}
		fs.Func(k, help, func(s string) error {
			if opts[k] != "" || strings.TrimSpace(s) == "" {
				return fmt.Errorf("expected one --%s", k)
			}
			opts[k] = s
			return nil
		})
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 || slices.ContainsFunc(required, func(k string) bool { return opts[k] == "" }) {
		return errors.New("expected --platform, --project, --repository, --job and --bindings")
	}
	platform, err := config.LoadPlatform(opts["platform"])
	if err != nil {
		return err
	}
	project, err := platform.LoadProject(opts["project"], opts["repository"])
	if err != nil {
		return err
	}
	data, err := os.ReadFile(opts["bindings"])
	if err != nil {
		return err
	}
	var p gpu.Policy
	if err = gpu.Decode(data, &p); err != nil {
		return err
	}
	if err = compileGPU(platform, project, opts["project"], opts["job"], &p); err != nil {
		return err
	}
	if err = checkPlacements(p, opts["installed"]); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(p)
}

func compileGPU(platform *config.Platform, project *config.Project, dir, train string, p *gpu.Policy) error {
	entry := platform.Projects[project.Name]
	pipe := platform.Pipelines[entry.Jobs[train].Pipeline]
	t := p.Binding.Trainer
	if pipe.Workload != "gpu-training" || len(pipe.Profiles) == 0 || len(p.Profiles) != len(pipe.Profiles) ||
		len(p.Files) == 0 || !slices.Contains(entry.ImageSources, t.Source) {
		return errors.New("missing GPU training enrollment or extraneous placement")
	}
	var commit, example string
	for path, expected := range p.Files {
		if !gpu.Path(path) || !strings.HasPrefix(path, "experiments/") {
			return errors.New("invalid experiment path")
		}
		rev, _, raw, err := readExperiment(dir, path)
		if err != nil {
			return err
		}
		if commit != "" && commit != rev || expected != "" && expected != gpu.Sum(raw) {
			return errors.New("inconsistent experiment revision")
		}
		commit, example = rev, path
		p.Files[path] = gpu.Sum(raw)
	}
	var v config.GPUPreview
	for _, name := range pipe.Profiles {
		var err error
		v, err = platform.PreviewGPU(project, config.GPURequest{Job: train, ImageDigest: t.Image, Profile: name, Snapshot: p.Dataset.ID, Config: example})
		if err != nil {
			return err
		}
		a := p.Profiles[name]
		if err = fillProfile(&a, v, t); err != nil {
			return err
		}
		p.Profiles[name] = a
	}
	q, err := platform.PreviewGPU(project, config.GPURequest{Job: v.Qualification, ImageDigest: t.Image})
	if err != nil {
		return err
	}
	if q.Workload != "restore-qualification" || q.Profile != v.QualificationProfile || q.Environment != v.Environment ||
		q.Account != v.Account || q.Inputs["fixture"] != t.Fixture || q.Inputs["restore_test"] != t.Test ||
		v.Inputs["entrypoint"] != t.Entry || v.Inputs["dataset"] != p.Dataset.Dataset {
		return errors.New("trainer or restore test outside owner policy")
	}
	if err = fillProfile(&p.TestProfile, q, t); err != nil {
		return err
	}
	b := p.Binding
	output, _ := v.Inputs["output"].(string)
	p.Binding = gpu.Binding{Project: v.Project, Repository: v.Repository, ProjectRevision: v.ProjectRevision, Policy: v.Policy, Commit: commit,
		Environment: v.Environment, Region: v.Region, Account: v.Account, Train: train, Qualify: q.Job, Assigned: q.Profile,
		Issuer: platform.Pipelines[entry.Jobs[q.Job].Pipeline].Issuer, Optional: pipe.Optional, Window: v.ApprovalSeconds,
		Output: output, Checkpoints: v.Checkpoints, Scratch: q.Scratch, Trainer: t, Bucket: b.Bucket, Margin: b.Margin, Minimum: b.Minimum}
	for id, alias := range platform.AccountByID {
		if alias == v.Account {
			p.Binding.AccountID = id
		}
	}
	p.Slots = int(v.Slots)
	p.Approvers = gpu.Access{Users: entry.Training.Users, Groups: entry.Training.Groups}
	p.Reviewers = gpu.Access{Users: entry.Recovery.Users, Groups: entry.Recovery.Groups}
	_, err = p.Resolve(gpu.Selection{Job: q.Job}, nil, p.Prices[q.Profile].At)
	return err
}

func fillProfile(a *gpu.Profile, v config.GPUPreview, t gpu.Trainer) error {
	if a.Name != v.Profile || a.Instance != v.Instance || a.Market != v.Market || a.Runtime != t.Runtime || a.Image != t.Image || len(a.Environments) == 0 || a.NativeAttempts != 1 {
		return fmt.Errorf("unmatched physical placement for %s", v.Profile)
	}
	for _, env := range a.Environments {
		if env != "ec2/"+v.Market+"/"+v.Instance {
			return errors.New("mixed capacity")
		}
	}
	a.Wall, a.Compute, a.Retries = v.Wall.Ceiling, v.GPU.Ceiling, nil
	if v.Retries != nil {
		a.Retries = &v.Retries.Ceiling
	}
	return nil
}
