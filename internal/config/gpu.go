package config

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Jaws-Platform/core/internal/artifact"
)

type computeProfile struct {
	Instance   string `json:"instance_type"`
	Market     string `json:"market"`
	Hours      int64  `json:"max_hours"`
	GPUSeconds int64  `json:"max_gpu_seconds"`
	Retries    *int64 `json:"max_retries"`
	Recovery   string `json:"recovery"`
}

type gpuPipeline struct {
	Environment   string
	Submission    []string `json:"submission_inputs"`
	Optional      []string `json:"optional_submission_inputs"`
	Checkpoints   string
	Qualification string `json:"qualification_job"`
	Issuer        string `json:"restore_issuer"`
	WallSeconds   int64  `json:"max_wall_seconds"`
	GPUSeconds    int64  `json:"max_gpu_seconds"`
}

type approvers struct{ Users, Groups []string }

type gpuAccess struct {
	Slots    int64     `json:"max_concurrent_gpu_jobs"`
	Window   string    `json:"gpu_approval_window"`
	Training approvers `json:"training_approvers"`
	Recovery approvers `json:"manual_recovery_approvers"`
}

func (a approvers) empty() bool { return len(a.Users)+len(a.Groups) == 0 }

var durationPattern = regexp.MustCompile(`^[1-9][0-9]*[smh]$`)

func gpuSeconds(raw string) (int64, error) {
	d, err := time.ParseDuration(raw)
	if err != nil || !durationPattern.MatchString(raw) || d <= 0 {
		return 0, fmt.Errorf("expected a positive whole number of seconds, minutes or hours")
	}
	return int64(d / time.Second), nil
}

func (p *Platform) checkGPUJob(field string, entry projectBinding, job pipeline) error {
	if entry.Environments[job.Environment] == "" {
		return p.problem(field, "GPU environment %q is outside project placement", job.Environment)
	}
	if entry.Slots <= 0 || entry.Training.empty() || len(entry.ImageSources) == 0 {
		return p.problem(field, "GPU jobs require max_concurrent_gpu_jobs, training_approvers and image_sources")
	}
	if _, err := gpuSeconds(entry.Window); err != nil {
		return p.problem(field, "gpu_approval_window: %v", err)
	}
	if job.Workload == "restore-qualification" {
		profile := p.Profiles[job.Profile]
		if profile.GPUSeconds == 0 || profile.Hours > math.MaxInt64/3600 || job.WallSeconds > profile.Hours*3600 || job.GPUSeconds > profile.GPUSeconds {
			return p.problem(field, "qualification exceeds GPU profile limits")
		}
		return p.checkGPUStorage(field, job.Writes)
	}
	for _, name := range job.Profiles {
		profile := p.Profiles[name]
		if profile.GPUSeconds == 0 || profile.Hours > math.MaxInt64/3600 || profile.Retries != nil && *profile.Retries == math.MaxInt64 {
			return p.problem(field, "profile %q lacks usable GPU limits", name)
		}
	}
	qual := p.Pipelines[entry.Jobs[job.Qualification].Pipeline]
	if qual.Workload != "restore-qualification" || qual.Environment != job.Environment {
		return p.problem(field, "provide an enrolled restore-qualification job %q in %q", job.Qualification, job.Environment)
	}
	return p.checkGPUStorage(field, job.Reads, job.Writes, []string{job.Checkpoints}, qual.Writes)
}

func (p *Platform) checkGPUStorage(field string, groups ...[]string) error {
	for i, group := range groups {
		for _, key := range group {
			if err := artifact.ValidateKey(key); err != nil {
				return p.problem(field, "GPU storage: %v", err)
			}
			for _, prior := range groups[:i] {
				for _, other := range prior {
					if strings.HasPrefix(key+"/", other+"/") || strings.HasPrefix(other+"/", key+"/") {
						return p.problem(field, "GPU storage scopes overlap: %q and %q", key, other)
					}
				}
			}
		}
	}
	return nil
}

// GPURequest contains optional CLI values by presence. In particular, zero
// Spot retries is a real selection and is distinct from an omitted flag.
type GPURequest struct {
	Job, ImageDigest, Profile, Snapshot, Config string
	Limits                                      map[string]string
}

type GPULimit struct {
	Ceiling   int64  `json:"ceiling"`
	Requested *int64 `json:"requested"`
	Effective int64  `json:"effective"`
}

type GPUPreview struct {
	Project              string         `json:"project"`
	Repository           string         `json:"repository"`
	Policy               string         `json:"policy_sha256"`
	ProjectRevision      string         `json:"project_sha256"`
	Job                  string         `json:"job"`
	Workload             string         `json:"workload"`
	Inputs               map[string]any `json:"inputs"`
	Environment          string         `json:"environment"`
	Account              string         `json:"account"`
	Region               string         `json:"region"`
	Profile              string         `json:"profile"`
	Instance             string         `json:"instance_type"`
	Market               string         `json:"market"`
	Recovery             string         `json:"recovery"`
	Wall                 GPULimit       `json:"wall_seconds"`
	GPU                  GPULimit       `json:"gpu_seconds"`
	Retries              *GPULimit      `json:"spot_retries,omitempty"`
	Slots                int64          `json:"project_gpu_job_limit"`
	ApprovalSeconds      int64          `json:"approval_window_seconds"`
	Image                string         `json:"image_digest"`
	Snapshot             string         `json:"snapshot,omitempty"`
	Config               string         `json:"config,omitempty"`
	Qualification        string         `json:"qualification_job,omitempty"`
	QualificationProfile string         `json:"qualification_profile,omitempty"`
	Checkpoints          string         `json:"checkpoints,omitempty"`
	Scratch              string         `json:"qualification_storage,omitempty"`
	Blockers             []string       `json:"blockers"`
}

var imagePattern = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
var retryPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)

func limit(req GPURequest, name string, max int64) (GPULimit, error) {
	l := GPULimit{Ceiling: max, Effective: max}
	raw, ok := req.Limits[name]
	if !ok {
		return l, nil
	}
	var value int64
	var err error
	if name == "retries" {
		if !retryPattern.MatchString(raw) {
			return l, fmt.Errorf("retries must be a nonnegative integer")
		}
		value, err = strconv.ParseInt(raw, 10, 64)
	} else {
		value, err = gpuSeconds(raw)
	}
	if err != nil {
		return l, fmt.Errorf("%s: %w", name, err)
	}
	if value > max {
		return l, fmt.Errorf("%s exceeds profile ceiling %d", name, max)
	}
	l.Requested = &value
	l.Effective = value
	return l, nil
}

// PreviewGPU resolves offline policy only. It never issues execution authority.
func (p *Platform) PreviewGPU(proj *Project, req GPURequest) (GPUPreview, error) {
	var v GPUPreview
	op, ok := proj.Job[req.Job]
	pipe := p.Pipelines[op.Pipeline]
	if !ok || p.Projects[proj.Name].Jobs[req.Job].Pipeline != op.Pipeline || pipe.Environment == "" || (pipe.Workload != "gpu-training" && pipe.Workload != "restore-qualification") {
		return v, fmt.Errorf("job %q is not enrolled for managed GPU execution", req.Job)
	}
	entry := p.Projects[proj.Name]
	if !imagePattern.MatchString(req.ImageDigest) {
		return v, fmt.Errorf("expected immutable sha256: image digest")
	}
	for k := range req.Limits {
		if !slices.Contains(pipe.Optional, k) {
			return v, fmt.Errorf("%s is not delegated for this job", k)
		}
	}
	window, err := gpuSeconds(entry.Window)
	if err != nil {
		return v, err
	}
	v = GPUPreview{
		Project: proj.Name, Repository: entry.Repository,
		Policy: p.PolicyRevision, ProjectRevision: proj.revision,
		Job: req.Job, Workload: pipe.Workload, Inputs: op.Inputs,
		Environment: pipe.Environment, Account: entry.Environments[pipe.Environment], Region: p.Applications[entry.Application].Region,
		Slots: entry.Slots, ApprovalSeconds: window,
		Image: req.ImageDigest, Blockers: []string{"image_and_placement_unverified", "pricing_unverified", "human_approval_required"},
	}
	if pipe.Workload == "restore-qualification" {
		if req.Profile != "" || req.Config != "" || req.Snapshot != "" {
			return v, fmt.Errorf("qualification accepts only the image digest")
		}
		v.Profile = pipe.Profile
		v.Scratch = pipe.Writes[0]
		v.Recovery = "stop-on-interruption"
		v.Wall = GPULimit{Ceiling: pipe.WallSeconds, Effective: pipe.WallSeconds}
		v.GPU = GPULimit{Ceiling: pipe.GPUSeconds, Effective: pipe.GPUSeconds}
	} else {
		if !slices.Contains(pipe.Profiles, req.Profile) {
			return v, fmt.Errorf("compute profile %q is not allowed", req.Profile)
		}
		if strings.TrimSpace(req.Snapshot) == "" || !strings.HasPrefix(req.Config, "experiments/") || artifact.ValidateKey(req.Config) != nil {
			return v, fmt.Errorf("training needs a snapshot and a config under experiments/")
		}
		if _, ok := proj.Job[pipe.Qualification]; !ok {
			return v, fmt.Errorf("missing qualification job %q", pipe.Qualification)
		}
		v.Profile = req.Profile
		v.Snapshot = req.Snapshot
		v.Config = req.Config
		v.Checkpoints = pipe.Checkpoints
		v.Qualification = pipe.Qualification
		v.QualificationProfile = p.Pipelines[entry.Jobs[pipe.Qualification].Pipeline].Profile
		v.Blockers = append(v.Blockers, "snapshot_unverified", "trainer_schema_unverified", "restore_proof_unverified")
		profile := p.Profiles[req.Profile]
		v.Recovery = profile.Recovery
		if v.Wall, err = limit(req, "wall_time", profile.Hours*3600); err != nil {
			return v, err
		}
		if v.GPU, err = limit(req, "gpu_time", profile.GPUSeconds); err != nil {
			return v, err
		}
		if profile.Market == "spot" {
			retries, err := limit(req, "retries", *profile.Retries)
			if err != nil {
				return v, err
			}
			v.Retries = &retries
		} else if _, specified := req.Limits["retries"]; specified {
			return v, fmt.Errorf("retries are only valid on Spot")
		} else if entry.Recovery.empty() {
			v.Blockers = append(v.Blockers, "manual_recovery_approver_missing")
		}
	}
	profile := p.Profiles[v.Profile]
	v.Instance = profile.Instance
	v.Market = profile.Market
	return v, nil
}
