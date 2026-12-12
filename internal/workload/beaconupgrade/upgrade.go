// Package beaconupgrade replaces the images of an installed Beacon writer
// under the single-writer procedure: stop, prove the stop, clear the writer
// grant, start one task and verify it, returning to the earlier images when
// the replacement does not become healthy.
package beaconupgrade

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/Jaws-Platform/core/internal/artifact"
	"github.com/Jaws-Platform/core/internal/record"
)

const format = "jaws-beacon-upgrade/v1"

// Components are the two containers of the Beacon task, in report order.
var Components = []string{"beacon", "postgres"}

// Release names the published images of one Beacon tag by manifest digest.
type Release struct {
	Repository string             `json:"repository"`
	Tag        string             `json:"tag"`
	Archives   map[string]Archive `json:"archives"`
}

type Archive struct {
	Name     string `json:"name"`
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
	Manifest string `json:"manifest_digest"`
}

type Service struct {
	Definition                string
	Desired, Running, Pending int
}

type Container struct {
	Health, ImageDigest string
	ExitCode            *int
}

type Task struct {
	ARN, Definition, Status, Health string
	Containers                      map[string]Container
}

// Grant is the current version of the installation's writer grant.
type Grant struct {
	Task    string `json:"task"`
	Version string `json:"version"`
	ETag    string `json:"etag"`
}

// Runtime is the installed Beacon service and its writer grant.
type Runtime interface {
	Service(context.Context) (Service, error)
	// Images returns the digest-pinned image of each container in a task definition.
	Images(ctx context.Context, definition string) (map[string]string, error)
	// Tasks returns the service's running and pending tasks.
	Tasks(context.Context) ([]Task, error)
	// Task returns one task, including a recently stopped one.
	Task(ctx context.Context, arn string) (Task, bool, error)
	// CleanShutdown reports whether a stopped task's PostgreSQL logged a completed shutdown.
	CleanShutdown(context.Context, Task) (bool, error)
	Grant(context.Context) (*Grant, error)
	// ReleaseGrant removes exactly this grant version from view and keeps its history.
	ReleaseGrant(context.Context, Grant) error
	// Register returns a task definition equal to the source except for its images.
	Register(ctx context.Context, source string, images map[string]string) (string, error)
	Scale(ctx context.Context, definition string, desired int) error
}

// Registry copies released images into the installation's own repositories.
type Registry interface {
	// Mirror ensures each target image exists at its digest and is compatible
	// with the image it replaces. It changes nothing that is already present.
	Mirror(ctx context.Context, release Release, current, target map[string]string) error
}

type Plan struct {
	Format       string            `json:"format"`
	Service      string            `json:"service_arn"`
	Account      string            `json:"account"`
	Region       string            `json:"region"`
	Installation string            `json:"installation"`
	Release      Release           `json:"release"`
	Current      Current           `json:"current"`
	Target       map[string]string `json:"target_images"`
}

// Current is the healthy writer observed by the preview. It is the rollback target.
type Current struct {
	Definition string            `json:"task_definition"`
	Task       string            `json:"task"`
	Images     map[string]string `json:"images"`
	Grant      Grant             `json:"writer_grant"`
}

// Preview observes the healthy writer and saves a new plan to replace its images.
func Preview(ctx context.Context, plan Plan, rt Runtime, path string) (Plan, error) {
	service, err := rt.Service(ctx)
	if err != nil {
		return plan, err
	}
	images, err := rt.Images(ctx, service.Definition)
	if err != nil {
		return plan, err
	}
	writer, err := healthy(ctx, rt, service.Definition, images)
	if err != nil {
		return plan, err
	}
	if writer == nil {
		return plan, errors.New("the installation does not have exactly one healthy Beacon task holding the writer grant; an upgrade starts from a healthy writer")
	}
	plan.Format = format
	plan.Current = Current{service.Definition, writer.task.ARN, images, writer.grant}
	plan.Target = map[string]string{}
	for _, component := range Components {
		repository, _, pinned := cutDigest(images[component])
		if !pinned {
			return plan, fmt.Errorf("the installed %s image is not pinned by digest", component)
		}
		plan.Target[component] = repository + "@" + plan.Release.Archives[component].Manifest
	}
	if maps.Equal(plan.Target, images) {
		return plan, fmt.Errorf("the installation already runs Beacon %s", plan.Release.Tag)
	}
	return plan, record.WriteNew(path, plan)
}

// Digest is the SHA-256 an apply must be given for a saved plan.
func Digest(plan io.Reader) (string, error) { return artifact.Hash(plan) }

// Read loads a saved plan and checks it against the approved digest.
func Read(path, approvedDigest string) (Plan, error) {
	var plan Plan
	data, err := os.ReadFile(path)
	if err != nil {
		return plan, err
	}
	digest, err := artifact.Hash(bytes.NewReader(data))
	if err != nil || digest != approvedDigest {
		return plan, errors.New("saved upgrade plan differs from the approved SHA-256")
	}
	if err := record.Decode(data, &plan); err != nil {
		return plan, err
	}
	if plan.Format != format {
		return plan, errors.New("unsupported upgrade plan format")
	}
	return plan, nil
}

type Options struct {
	// AllowUncleanShutdown continues when the earlier PostgreSQL did not prove a clean stop.
	AllowUncleanShutdown bool
	Poll, StopTimeout    time.Duration
	StartTimeout         time.Duration
	// LogWait bounds the wait for PostgreSQL's shutdown line after its task stopped.
	LogWait time.Duration
	Log     func(format string, args ...any)
}

func (o *Options) defaults() {
	if o.Poll == 0 {
		o.Poll = 5 * time.Second
	}
	if o.StopTimeout == 0 {
		o.StopTimeout = 5 * time.Minute
	}
	if o.StartTimeout == 0 {
		o.StartTimeout = 8 * time.Minute
	}
	if o.LogWait == 0 {
		o.LogWait = time.Minute
	}
	if o.Log == nil {
		o.Log = func(string, ...any) {}
	}
}

// ErrRolledBack reports a failed upgrade after which the earlier writer is healthy again.
var ErrRolledBack = errors.New("the upgrade failed and the earlier images are running again")

type upgrade struct {
	plan Plan
	rt   Runtime
	opt  Options
}

// Apply moves the writer to the planned images. It can be repeated after an
// interruption: it continues from the state it observes.
func Apply(ctx context.Context, plan Plan, rt Runtime, registry Registry, opt Options) error {
	opt.defaults()
	u := upgrade{plan, rt, opt}
	service, err := rt.Service(ctx)
	if err != nil {
		return err
	}
	images, err := rt.Images(ctx, service.Definition)
	if err != nil {
		return err
	}
	writer, err := healthy(ctx, rt, service.Definition, images)
	if err != nil {
		return err
	}
	idle := service.Desired == 0 && service.Running == 0 && service.Pending == 0
	switch {
	case writer != nil && maps.Equal(images, plan.Target):
		opt.Log("The installation already runs Beacon %s on %s.", plan.Release.Tag, service.Definition)
		return nil
	case writer != nil && service.Definition == plan.Current.Definition && writer.task.ARN == plan.Current.Task:
	case idle:
		opt.Log("The service is stopped. Continuing the interrupted upgrade.")
	default:
		return errors.New("the installation changed since the preview; run a new preview")
	}

	// Everything before the stop is additive and leaves the writer serving.
	opt.Log("Copying Beacon %s images into the installation's repositories.", plan.Release.Tag)
	if err := registry.Mirror(ctx, plan.Release, plan.Current.Images, plan.Target); err != nil {
		return fmt.Errorf("the writer was not stopped: %w", err)
	}
	target, err := rt.Register(ctx, plan.Current.Definition, plan.Target)
	if err != nil {
		return fmt.Errorf("the writer was not stopped: %w", err)
	}
	opt.Log("Registered %s.", target)

	if !idle {
		opt.Log("Stopping %s.", plan.Current.Task)
		if err := rt.Scale(ctx, plan.Current.Definition, 0); err != nil {
			return err
		}
	}
	if err := u.release(ctx, opt.AllowUncleanShutdown); err != nil {
		return err
	}
	failure := u.start(ctx, target, plan.Target)
	if failure == nil {
		opt.Log("Beacon %s is healthy and holds the writer grant.", plan.Release.Tag)
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("interrupted; repeat the same apply to continue: %w", failure)
	}
	opt.Log("The new task did not become healthy: %v", failure)
	opt.Log("Returning to %s.", plan.Current.Definition)
	if err := rt.Scale(ctx, target, 0); err != nil {
		return errors.Join(failure, fmt.Errorf("rollback: %w", err))
	}
	// The failed task may have opened the database, so its stop is not required to be clean.
	if err := u.release(ctx, true); err != nil {
		return errors.Join(failure, fmt.Errorf("rollback stopped with the service at zero tasks: %w", err))
	}
	if err := u.start(ctx, plan.Current.Definition, plan.Current.Images); err != nil {
		return errors.Join(failure, fmt.Errorf("rollback did not restore a healthy writer: %w", err))
	}
	return fmt.Errorf("%w: %w", ErrRolledBack, failure)
}

// release waits for the service to hold no task, proves the grant holder
// stopped and removes the grant.
func (u upgrade) release(ctx context.Context, allowUnclean bool) error {
	err := u.wait(ctx, u.opt.StopTimeout, "the service still has a task", func() (bool, error) {
		service, err := u.rt.Service(ctx)
		if err != nil || service.Desired+service.Running+service.Pending != 0 {
			return false, err
		}
		tasks, err := u.rt.Tasks(ctx)
		return len(tasks) == 0, err
	})
	if err != nil {
		return err
	}
	grant, err := u.rt.Grant(ctx)
	if err != nil || grant == nil {
		return err
	}
	var holder Task
	err = u.wait(ctx, u.opt.StopTimeout, "the task holding the writer grant has not stopped", func() (bool, error) {
		task, found, err := u.rt.Task(ctx, grant.Task)
		if err != nil {
			return false, err
		}
		if !found {
			return false, fmt.Errorf("task %s holds the writer grant and can no longer be described, so its stop cannot be proven; verify it and clear the grant with the owner procedure", grant.Task)
		}
		holder = task
		return task.Status == "STOPPED", nil
	})
	if err != nil {
		return err
	}
	clean := false
	if code := holder.Containers["postgres"].ExitCode; code != nil && *code == 0 {
		// The log line can trail the task's stop.
		err := u.wait(ctx, u.opt.LogWait, "", func() (bool, error) { return u.rt.CleanShutdown(ctx, holder) })
		clean = err == nil
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	if !clean && !allowUnclean {
		return fmt.Errorf("task %s stopped without proof of a clean PostgreSQL shutdown; the service is at zero tasks and the writer grant is kept. Review its logs, then repeat the apply with --allow-unclean-shutdown to let PostgreSQL recover on start", grant.Task)
	}
	u.opt.Log("Task %s stopped (clean PostgreSQL shutdown: %t). Clearing its writer grant.", grant.Task, clean)
	return u.rt.ReleaseGrant(ctx, *grant)
}

func (u upgrade) start(ctx context.Context, definition string, images map[string]string) error {
	u.opt.Log("Starting one task on %s.", definition)
	if err := u.rt.Scale(ctx, definition, 1); err != nil {
		return err
	}
	return u.wait(ctx, u.opt.StartTimeout, "no healthy task holds the writer grant", func() (bool, error) {
		writer, err := healthy(ctx, u.rt, definition, images)
		if err != nil || writer != nil {
			return writer != nil, err
		}
		// A task that claimed the grant and stopped blocks every later start.
		grant, err := u.rt.Grant(ctx)
		if err != nil || grant == nil {
			return false, err
		}
		task, found, err := u.rt.Task(ctx, grant.Task)
		if err == nil && found && task.Status == "STOPPED" {
			err = fmt.Errorf("task %s claimed the writer grant and stopped", grant.Task)
		}
		return false, err
	})
}

func (u upgrade) wait(ctx context.Context, limit time.Duration, timeout string, check func() (bool, error)) error {
	deadline := time.Now().Add(limit)
	for {
		done, err := check()
		if err != nil || done {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s after %s", timeout, limit)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(u.opt.Poll):
		}
	}
}

type writer struct {
	task  Task
	grant Grant
}

// healthy returns the single running task when it serves the definition with
// the expected digests, both containers are healthy and it holds the grant.
func healthy(ctx context.Context, rt Runtime, definition string, images map[string]string) (*writer, error) {
	service, err := rt.Service(ctx)
	if err != nil || service.Definition != definition || service.Desired != 1 || service.Running != 1 || service.Pending != 0 {
		return nil, err
	}
	tasks, err := rt.Tasks(ctx)
	if err != nil || len(tasks) != 1 {
		return nil, err
	}
	task := tasks[0]
	if task.Status != "RUNNING" || task.Health != "HEALTHY" || task.Definition != definition ||
		!slices.Equal(slices.Sorted(maps.Keys(task.Containers)), Components) {
		return nil, nil
	}
	for _, component := range Components {
		_, digest, _ := cutDigest(images[component])
		if c := task.Containers[component]; c.Health != "HEALTHY" || c.ImageDigest != digest {
			return nil, nil
		}
	}
	grant, err := rt.Grant(ctx)
	if err != nil || grant == nil || grant.Task != task.ARN {
		return nil, err
	}
	return &writer{task, *grant}, nil
}

func cutDigest(image string) (repository, digest string, ok bool) {
	for i := len(image) - 1; i >= 0; i-- {
		if image[i] == '@' {
			return image[:i], image[i+1:], len(image[i+1:]) == 71 && image[i+1:i+8] == "sha256:"
		}
	}
	return image, "", false
}
