package imagecheck

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"time"
	"unicode/utf8"
)

// The limits a build check runs under. Contract docs/image-check.md publishes them.
const (
	Budget       = 45 * time.Second
	tmpfs        = "/tmp:rw,mode=1777,size=64m"
	memory       = "2g"
	processes    = "256"
	outputLimit  = 6144
	resultLimit  = 7680
	tailLimit    = 4096
	dockerBudget = 30 * time.Second
)

// Reasons a check can fail.
const (
	ExitNonzero    = "exit_nonzero"
	Timeout        = "timeout"
	MissingLabel   = "missing_label"
	MalformedLabel = "malformed_label"
)

// Result is the record a build check leaves, for a pass or a failure.
type Result struct {
	Schema        string          `json:"schema"`
	Context       string          `json:"context"`
	ImageDigest   string          `json:"image_digest"`
	Label         string          `json:"label"`
	ArgvSHA256    *string         `json:"argv_sha256"`
	Outcome       string          `json:"outcome"`
	Reason        *string         `json:"reason"`
	ExitCode      *int            `json:"exit_code"`
	DurationMS    *int64          `json:"duration_ms"`
	NetworkMode   string          `json:"network_mode"`
	Details       json.RawMessage `json:"details"`
	DetailsSHA256 *string         `json:"details_sha256"`
}

// Passed reports whether the check passed.
func (r *Result) Passed() bool { return r.Outcome == "passed" }

func (r *Result) fail(reason string) {
	r.Outcome, r.Reason = "failed", &reason
}

// Encode returns the compact record that is stored and hashed.
func (r *Result) Encode() ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(r); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// keepDetails stores the output when it is one JSON object that fits. It never
// changes the verdict.
func (r *Result) keepDetails(output []byte, truncated bool) error {
	r.DetailsSHA256 = digest(output)
	var compact bytes.Buffer
	trimmed := bytes.TrimSpace(output)
	if truncated || !bytes.HasPrefix(trimmed, []byte("{")) || !utf8.Valid(trimmed) || json.Compact(&compact, trimmed) != nil {
		return nil
	}
	r.Details = compact.Bytes()
	record, err := r.Encode()
	if err != nil {
		return err
	}
	if len(record) > resultLimit {
		r.Details = nil
	}
	return nil
}

// Report adds what a person needs to diagnose a failure. The caller must treat
// Command and Stderr as untrusted text. Neither belongs in the stored record.
type Report struct {
	Result
	Command   string // the label value as stored
	Problem   string // why the label was refused
	Stderr    string // the last part of the command's standard error
	OutOfMem  bool
	Truncated bool // standard error was longer than Stderr
}

// Docker runs one docker command. Tests replace it.
type Docker func(ctx context.Context, stdout, stderr io.Writer, args ...string) error

// CLI runs the docker executable on PATH.
func CLI(ctx context.Context, stdout, stderr io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.WaitDelay = 5 * time.Second
	return cmd.Run()
}

// Run checks a loaded image. It returns an error only when the check could not
// be carried out; a failed check is a report.
func Run(ctx context.Context, docker Docker, image, imageDigest string) (*Report, error) {
	return run(ctx, docker, image, imageDigest, Budget)
}

func run(ctx context.Context, docker Docker, image, imageDigest string, budget time.Duration) (*Report, error) {
	query := func(args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, dockerBudget)
		defer cancel()
		var out, diag bytes.Buffer
		if err := docker(ctx, &out, &diag, args...); err != nil {
			return nil, fmt.Errorf("docker %s failed: %w: %s", args[0], err, oneLine(diag.String()))
		}
		return out.Bytes(), nil
	}
	raw, err := query("image", "inspect", image)
	if err != nil {
		return nil, err
	}
	var images []struct {
		ID     string `json:"Id"`
		Config struct {
			Labels map[string]string
		}
	}
	if err := json.Unmarshal(raw, &images); err != nil || len(images) != 1 || images[0].ID == "" {
		return nil, errors.New("docker returned an unexpected image description")
	}
	r := &Report{Result: Result{Schema: "jaws.check-result/1", Context: "build", ImageDigest: imageDigest,
		Label: Label, Outcome: "passed", NetworkMode: "none"}}
	value, ok := images[0].Config.Labels[Label]
	if !ok {
		r.fail(MissingLabel)
		return r, nil
	}
	r.Command, r.ArgvSHA256 = value, digest([]byte(value))
	argv, err := ParseLabel(value)
	if err != nil {
		r.Problem = err.Error()
		r.fail(MalformedLabel)
		return r, nil
	}

	suffix := make([]byte, 8)
	if _, err := rand.Read(suffix); err != nil {
		return nil, err
	}
	name := "jaws-check-" + hex.EncodeToString(suffix)
	create := append([]string{"create", "--name", name, "--pull", "never", "--network", "none", "--log-driver", "none",
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--tmpfs", tmpfs, "--memory", memory,
		"--memory-swap", memory, "--pids-limit", processes, "--env", "JAWS_CHECK=build",
		"--entrypoint=" + argv[0], "--", images[0].ID}, argv[1:]...)
	defer func() {
		// Remove the container even after a timeout or an interrupt, with its volumes.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dockerBudget)
		defer cancel()
		_ = docker(ctx, io.Discard, io.Discard, "rm", "--force", "--volumes", name)
	}()
	if _, err := query(create...); err != nil {
		return nil, err
	}

	var stdout head
	var stderr tail
	limited, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	began := time.Now()
	startErr := docker(limited, &stdout, &stderr, "start", "--attach", name)
	elapsed := time.Since(began).Milliseconds()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.DurationMS = &elapsed
	r.Stderr, r.Truncated = stderr.String(), stderr.dropped
	if startErr != nil && limited.Err() != nil {
		r.fail(Timeout)
		return r, r.keepDetails(stdout.kept, stdout.dropped)
	}
	raw, err = query("container", "inspect", name)
	if err != nil {
		return nil, err
	}
	var containers []struct {
		State struct {
			Status    string
			ExitCode  int
			OOMKilled bool
			Error     string
		}
	}
	if err := json.Unmarshal(raw, &containers); err != nil || len(containers) != 1 {
		return nil, errors.New("docker returned an unexpected container description")
	}
	state := containers[0].State
	// A command that cannot start leaves the container created, with an error.
	if state.Status != "exited" && state.Error == "" {
		return nil, fmt.Errorf("the check container is %q after its command ended", state.Status)
	}
	r.ExitCode, r.OutOfMem = &state.ExitCode, state.OOMKilled
	if state.ExitCode != 0 || state.Error != "" {
		r.fail(ExitNonzero)
	} else if startErr != nil {
		return nil, fmt.Errorf("docker start failed: %w", startErr)
	}
	return r, r.keepDetails(stdout.kept, stdout.dropped)
}

// head keeps the first outputLimit bytes and drains the rest.
type head struct {
	kept    []byte
	dropped bool
}

func (h *head) Write(p []byte) (int, error) {
	room := min(outputLimit-len(h.kept), len(p))
	h.kept = append(h.kept, p[:room]...)
	h.dropped = h.dropped || room < len(p)
	return len(p), nil
}

// tail keeps the last tailLimit bytes.
type tail struct {
	kept    []byte
	dropped bool
}

func (t *tail) Write(p []byte) (int, error) {
	t.kept = append(t.kept, p...)
	if extra := len(t.kept) - tailLimit; extra > 0 {
		t.kept = append(t.kept[:0], t.kept[extra:]...)
		t.dropped = true
	}
	return len(p), nil
}

func (t *tail) String() string { return string(t.kept) }
