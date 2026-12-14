package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"

	templates "github.com/Jaws-Platform/contract/pipeline"
)

// beaconRelease is a release that Beacon runs through the stages of its
// pipeline. Beacon's docs/releases.md explains its states.
type beaconRelease struct {
	Project        string               `json:"project"`
	OperationID    string               `json:"operation_id"`
	RequestID      string               `json:"request_id"`
	Digest         string               `json:"digest"`
	Status         string               `json:"status"`
	Deployment     string               `json:"deployment"`
	Reason         string               `json:"reason"` // empty for null
	Stage          string               `json:"stage"`
	Step           string               `json:"step"`
	Pipeline       templates.Resolved   `json:"pipeline"`
	PipelineDigest string               `json:"pipeline_digest"`
	Enrollment     string               `json:"enrollment"`
	Stages         []beaconReleaseStage `json:"stages"`
	Actions        []string             `json:"actions"`
	Publication    *beaconPublication   `json:"publication"`
}

type beaconReleaseStage struct {
	Name             string       `json:"name"`
	State            string       `json:"state"`
	Attempt          string       `json:"attempt"`
	ReplacesImage    string       `json:"replaces_image"`
	ReplacesRevision string       `json:"replaces_revision"`
	WasStopped       bool         `json:"was_stopped"`
	HealthySeconds   *int64       `json:"healthy_seconds"`
	Host             *releaseHost `json:"host"`
}

type releaseHost struct {
	State   string `json:"state"`
	Image   string `json:"image"`
	Outcome string `json:"outcome"`
}

var (
	releaseStatuses = []string{"running", "waiting", "held", "completed", "failed", "cancelled", "superseded"}
	releaseWord     = regexp.MustCompile(`^[a-z][a-z_-]{0,63}$`)
	releaseSteps    = []string{"prepare", "approval", "deploy", "check", "healthy", "restore"}
)

// decodeRelease reads an answer about one release. It returns nil for an
// operation that is not a release. Everything that is printed later has been
// checked here, so that no answer can write to the terminal freely.
func decodeRelease(data []byte, project string) (*beaconRelease, error) {
	var kind struct {
		Stages json.RawMessage `json:"stages"`
	}
	if json.Unmarshal(data, &kind) != nil || kind.Stages == nil {
		return nil, nil
	}
	var r beaconRelease
	invalid := errors.New("invalid Beacon release response")
	if json.Unmarshal(data, &r) != nil || r.Project != project || !beaconLabel.MatchString(r.Deployment) || !beaconOperationID.MatchString(r.OperationID) || !beaconDigest.MatchString(r.Digest) ||
		!slices.Contains(releaseStatuses, r.Status) || !slices.Contains(releaseSteps, r.Step) || r.Reason != "" && !releaseWord.MatchString(r.Reason) ||
		len(r.Stages) != len(r.Pipeline.Stages) || r.current() == nil {
		return nil, invalid
	}
	for i, stage := range r.Stages {
		steps := r.Pipeline.Stages[i]
		if stage.Name != steps.Name || !beaconLabel.MatchString(stage.Name) || !slices.Contains([]string{"pending", "active", "passed", "ended"}, stage.State) ||
			steps.Approval != "" && !beaconLabel.MatchString(steps.Approval) || steps.Check != "" && steps.Check != "image" {
			return nil, invalid
		}
		if _, timed := templates.Seconds(steps.HealthyFor); !timed && steps.HealthyFor != "" {
			return nil, invalid
		}
		if h := stage.Host; h != nil && (!releaseWord.MatchString(h.State) || h.Image != "" && !beaconDigest.MatchString(h.Image) || h.Outcome != "" && !releaseWord.MatchString(h.Outcome)) {
			return nil, invalid
		}
	}
	return &r, nil
}

// current is the stage that the release is in, or ended in.
func (r *beaconRelease) current() *beaconReleaseStage {
	for i := range r.Stages {
		if r.Stages[i].Name == r.Stage {
			return &r.Stages[i]
		}
	}
	return nil
}

// table shows the release by stage and step, the current step in brackets.
func (r *beaconRelease) table(out io.Writer) error {
	fmt.Fprintf(out, "%s %s %s: %s\nimage %s\n\n", r.Project, r.Deployment, r.OperationID, r.Status, r.Digest)
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "STAGE\tSTATE\tSTEPS")
	for i := range r.Stages {
		fmt.Fprintf(table, "%s\t%s\t%s\n", r.Stages[i].Name, r.state(i), strings.Join(r.steps(i), ", "))
	}
	return table.Flush()
}

// write shows the table, and says in words why the release stands where it does.
func (r *beaconRelease) write(out io.Writer) error {
	if err := r.table(out); err != nil {
		return err
	}
	if words := r.explain(); words != "" {
		fmt.Fprintf(out, "\n%s\n", words)
	}
	if host := r.current().Host; r.Status == "held" && host != nil {
		fmt.Fprintf(out, "The host of %s last answered: %s", r.Stage, host.State)
		if host.Image != "" {
			fmt.Fprintf(out, ", image %s", host.Image)
		}
		if host.Outcome != "" {
			fmt.Fprintf(out, ", outcome %s", host.Outcome)
		}
		fmt.Fprintln(out, ".")
	}
	return nil
}

// state is how a stage stands. The current one stands as the release does.
func (r *beaconRelease) state(i int) string {
	if s := r.Stages[i].State; s == "pending" || s == "passed" {
		return s
	}
	return r.Status
}

func (r *beaconRelease) steps(i int) []string {
	stage, values := r.Stages[i], r.Pipeline.Stages[i]
	now := ""
	if stage.State == "active" || stage.State == "ended" {
		now = r.Step
	}
	var steps []string
	add := func(name, text string) {
		if name == now {
			text = "[" + text + "]"
		}
		steps = append(steps, text)
	}
	if now == "prepare" {
		add("prepare", "prepare")
	}
	if values.Approval != "" {
		add("approval", "approval "+values.Approval)
	}
	add("deploy", "deploy")
	if values.Check != "" {
		add("check", "check "+values.Check)
	}
	if values.HealthyFor != "" {
		text := "healthy for " + values.HealthyFor
		if now == "healthy" && stage.HealthySeconds != nil {
			text += fmt.Sprintf(", %d s so far", *stage.HealthySeconds)
		}
		add("healthy", text)
	}
	if now == "restore" {
		add("restore", "restore")
	}
	return steps
}

// What %s is replaced by is the stage.
var (
	releaseCauses = map[string]string{
		"not_ready":           "The new container never became ready in %s.",
		"deploy_failed":       "The deploy to %s failed before anything was replaced.",
		"check_failed":        "The image's check failed in %s.",
		"container_stopped":   "The new container stopped in %s.",
		"container_restarted": "The new container restarted in %s.",
		"cancelled":           "A person cancelled it in %s.",
	}
	releaseWaits = map[string]string{
		"approval_required": "%s needs an approval.",
		"target_changed":    "The host of %s changed before the deploy, so it needs a new approval.",
		"approval_invalid":  "The Worker refused the last approval of %s: the approver's key did not sign it.",
		"approval_expired":  "The last approval of %s expired before the deploy began.",
		"approval_mismatch": "The Worker refused the last approval of %s: it is for something else.",
	}
	releaseHolds = map[string]string{
		"unobserved":            "The host of %s gave no usable answer for 10 minutes. Retry asks again. Cancel closes the release and leaves the host as it is.",
		"image_missing":         "The image did not reach the registry of %s within an hour. Retry looks again.",
		"deploy_time_limit":     "The host of %s did not settle in time. Retry keeps waiting. Cancel works only if the host never began.",
		"target_down":           "Nothing runs in %s. Retry restores the image it ran before. Cancel leaves it as it is.",
		"restore_failed":        "The host of %s could not begin a restore, so the rejected image still runs. Retry restores again. Cancel leaves it as it is.",
		"target_changed":        "Someone else changed the host of %s after the deploy. Retry looks again. Cancel leaves it as it is.",
		"earlier_stage_changed": "The stage before %s no longer runs this image, or fails its check. Retry asks again.",
		"enrollment_changed":    "The owner changed the enrollment while %s was in progress. Only cancel is left.",
		"approval_invalid":      "The Worker wants an approval for %s that the template does not have. Correct the enrollment.",
		"approval_expired":      "The Worker wants an approval for %s that the template does not have. Correct the enrollment.",
		"approval_mismatch":     "The Worker wants an approval for %s that the template does not have. Correct the enrollment.",
	}
)

// explain adds what to do to the reason.
func (r *beaconRelease) explain() string {
	if words := r.reason(); r.Status != "waiting" || words == "" {
		return words
	}
	return r.reason() + " Use jaws beacon approve."
}

func (r *beaconRelease) reason() string {
	words := map[string]map[string]string{"waiting": releaseWaits, "held": releaseHolds, "failed": releaseCauses, "cancelled": releaseCauses, "running": releaseCauses}[r.Status][r.Reason]
	restoring := r.Status == "running" && r.Step == "restore"
	switch {
	case r.Status == "superseded":
		return "A newer release took its place."
	case r.Reason == "":
		return ""
	case r.Status == "running" && r.Reason == "target_changed":
		return fmt.Sprintf("The host of %s changed, so this stage begins again.", r.Stage)
	case words == "":
		return "Reason: " + r.Reason + "."
	}
	words = fmt.Sprintf(words, r.Stage)
	switch {
	case restoring:
		words += " The stage goes back to what it ran before."
	case r.Status == "failed" && r.current().WasStopped:
		words += " Nothing ran in the stage before this release."
	case r.Status == "failed":
		words += " The stage runs what it ran before."
	}
	return words
}

// runs reports whether Beacon admitted this pipeline.
func (r *beaconRelease) runs(p templates.Project) bool {
	return r.Pipeline.Pipeline == p.Pipeline && slices.Equal(r.Pipeline.Stages, p.Stages) &&
		(r.Pipeline.Build == nil) == (p.Build == nil) && (p.Build == nil || *r.Pipeline.Build == *p.Build)
}

// beaconRefusal is an answer that is not a success.
type beaconRefusal struct {
	status int
	text   string
}

func (e *beaconRefusal) Error() string { return e.text }

// beaconFailure puts a refusal in words. Codes come from Beacon's docs.
func beaconFailure(status int, data []byte) error {
	var failure struct {
		Code        string `json:"error"`
		OperationID string `json:"operation_id"`
		Status      string `json:"status"`
		Step        string `json:"step"`
		Field       string `json:"field"`
		Problems    []struct {
			Field   string `json:"field"`
			Message string `json:"message"`
		} `json:"problems"`
	}
	if json.Unmarshal(data, &failure) != nil || !beaconErrorCode.MatchString(failure.Code) {
		return &beaconRefusal{status, fmt.Sprintf("Beacon returned HTTP %d", status)}
	}
	text := fmt.Sprintf("Beacon returned HTTP %d (%s)", status, failure.Code)
	switch {
	case failure.Code == "release_open" && beaconOperationID.MatchString(failure.OperationID) &&
		slices.Contains(releaseStatuses, failure.Status) && slices.Contains(releaseSteps, failure.Step):
		text += fmt.Sprintf(": release %s is %s at its %s step. Finish or cancel it first", failure.OperationID, failure.Status, failure.Step)
	case failure.Code == "pipeline_does_not_fit":
		for _, problem := range failure.Problems {
			text += "\n  " + printable(problem.Field+": "+problem.Message)
		}
	case failure.Code == "approval_mismatch" && releaseWord.MatchString(failure.Field):
		text += fmt.Sprintf(": the approval's %s is not the release's. It changed since; look again", failure.Field)
	}
	return &beaconRefusal{status, text}
}

// printable keeps an answer from writing anything but text.
func printable(text string) string {
	return strings.Map(func(c rune) rune {
		if c < ' ' || c > '~' {
			return '?'
		}
		return c
	}, text)
}
