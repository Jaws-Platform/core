package beaconupgrade

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	oldDefinition = "arn:aws:ecs:us-east-1:111122223333:task-definition/tooling:1"
	newDefinition = "arn:aws:ecs:us-east-1:111122223333:task-definition/tooling:2"
	registry      = "111122223333.dkr.ecr.us-east-1.amazonaws.com/tooling/"
)

func digest(char string) string { return "sha256:" + strings.Repeat(char, 64) }

var (
	oldImages = map[string]string{"beacon": registry + "beacon@" + digest("a"), "postgres": registry + "postgres@" + digest("b")}
	newImages = map[string]string{"beacon": registry + "beacon@" + digest("c"), "postgres": registry + "postgres@" + digest("d")}
	release   = Release{Repository: "Jaws-Platform/beacon", Tag: "v9.9.9", Archives: map[string]Archive{
		"beacon":   {Name: "jaws-beacon-linux-arm64.oci.tar", SHA256: digest("1"), Size: 1, Manifest: digest("c")},
		"postgres": {Name: "jaws-postgres-linux-arm64.oci.tar", SHA256: digest("2"), Size: 1, Manifest: digest("d")},
	}}
)

// installation simulates the ECS service, its tasks and the writer grant.
type installation struct {
	service     Service
	definitions map[string]map[string]string
	tasks       map[string]*Task
	grant       *Grant
	sequence    int
	broken      map[string]bool // definitions whose task claims the grant and exits
	exit        int             // PostgreSQL exit code of a stopped healthy task
	logged      bool
	events      []string
	mirrorErr   error
}

func newInstallation() *installation {
	i := &installation{definitions: map[string]map[string]string{oldDefinition: oldImages}, tasks: map[string]*Task{},
		broken: map[string]bool{}, logged: true}
	i.Scale(context.Background(), oldDefinition, 1)
	i.events = nil
	return i
}

func (i *installation) Service(context.Context) (Service, error) { return i.service, nil }
func (i *installation) Images(_ context.Context, definition string) (map[string]string, error) {
	return i.definitions[definition], nil
}
func (i *installation) Tasks(context.Context) ([]Task, error) {
	var live []Task
	for _, task := range i.tasks {
		if task.Status != "STOPPED" {
			live = append(live, *task)
		}
	}
	return live, nil
}
func (i *installation) Task(_ context.Context, arn string) (Task, bool, error) {
	if task, ok := i.tasks[arn]; ok {
		return *task, true, nil
	}
	return Task{}, false, nil
}
func (i *installation) CleanShutdown(context.Context, Task) (bool, error) { return i.logged, nil }
func (i *installation) Grant(context.Context) (*Grant, error)             { return i.grant, nil }
func (i *installation) ReleaseGrant(_ context.Context, grant Grant) error {
	if i.grant == nil || *i.grant != grant || i.tasks[grant.Task].Status != "STOPPED" {
		return errors.New("released a grant that is not the stopped holder's")
	}
	i.grant = nil
	i.events = append(i.events, "release")
	return nil
}
func (i *installation) Register(_ context.Context, source string, images map[string]string) (string, error) {
	if source != oldDefinition {
		return "", errors.New("unexpected source")
	}
	i.definitions[newDefinition] = images
	i.events = append(i.events, "register")
	return newDefinition, nil
}
func (i *installation) Mirror(_ context.Context, _ Release, current, target map[string]string) error {
	if !maps.Equal(current, oldImages) || !maps.Equal(target, newImages) {
		return errors.New("unexpected images")
	}
	i.events = append(i.events, "mirror")
	return i.mirrorErr
}
func (i *installation) Scale(_ context.Context, definition string, desired int) error {
	i.events = append(i.events, fmt.Sprintf("scale %s %d", definition[len(definition)-1:], desired))
	i.service = Service{Definition: definition, Desired: desired}
	for _, task := range i.tasks {
		if task.Status == "RUNNING" {
			task.Status = "STOPPED"
			task.Containers = map[string]Container{"postgres": {ExitCode: &i.exit}}
		}
	}
	if desired == 0 {
		return nil
	}
	i.sequence++
	task := &Task{ARN: fmt.Sprintf("arn:aws:ecs:us-east-1:111122223333:task/tooling/%d", i.sequence), Definition: definition, Status: "STOPPED"}
	i.tasks[task.ARN] = task
	if i.grant != nil { // PostgreSQL loses the conditional claim and exits.
		return nil
	}
	i.grant = &Grant{Task: task.ARN, Version: fmt.Sprint("v", i.sequence), ETag: fmt.Sprint("e", i.sequence)}
	if i.broken[definition] {
		return nil
	}
	task.Status, task.Health, task.Containers = "RUNNING", "HEALTHY", map[string]Container{}
	for name, image := range i.definitions[definition] {
		_, pin, _ := cutDigest(image)
		task.Containers[name] = Container{Health: "HEALTHY", ImageDigest: pin}
	}
	i.service.Running = 1
	return nil
}

var quick = Options{Poll: time.Millisecond, StopTimeout: 50 * time.Millisecond, StartTimeout: 50 * time.Millisecond, LogWait: 5 * time.Millisecond}

func preview(t *testing.T, i *installation) Plan {
	t.Helper()
	path := filepath.Join(t.TempDir(), "plan.json")
	plan, err := Preview(context.Background(), Plan{Account: "111122223333", Region: "us-east-1", Installation: "tooling", Release: release}, i, path)
	if err != nil {
		t.Fatal(err)
	}
	file, _ := os.Open(path)
	defer file.Close()
	sum, _ := Digest(file)
	read, err := Read(path, sum)
	if err != nil || !maps.Equal(read.Target, newImages) || read.Current.Task != plan.Current.Task {
		t.Fatalf("saved plan = %+v, %v", read, err)
	}
	if _, err := Read(path, digest("0")); err == nil {
		t.Fatal("a plan with another digest was accepted")
	}
	return read
}

func (i *installation) serving(t *testing.T, definition string) {
	t.Helper()
	writer, err := healthy(context.Background(), i, definition, i.definitions[definition])
	if err != nil || writer == nil {
		t.Fatalf("no healthy writer on %s: service %+v grant %+v events %v", definition, i.service, i.grant, i.events)
	}
}

func TestApplyMovesTheWriter(t *testing.T) {
	i := newInstallation()
	plan := preview(t, i)
	if err := Apply(context.Background(), plan, i, i, quick); err != nil {
		t.Fatal(err)
	}
	i.serving(t, newDefinition)
	want := "mirror,register,scale 1 0,release,scale 2 1"
	if got := strings.Join(i.events, ","); got != want {
		t.Fatalf("events = %s, want %s", got, want)
	}
	i.events = nil
	if err := Apply(context.Background(), plan, i, i, quick); err != nil || len(i.events) != 0 {
		t.Fatalf("repeat apply changed the installation: %v %v", err, i.events)
	}
}

func TestApplyReturnsToTheEarlierImages(t *testing.T) {
	i := newInstallation()
	plan := preview(t, i)
	i.broken[newDefinition] = true
	err := Apply(context.Background(), plan, i, i, quick)
	if !errors.Is(err, ErrRolledBack) {
		t.Fatalf("err = %v", err)
	}
	i.serving(t, oldDefinition)
	want := "mirror,register,scale 1 0,release,scale 2 1,scale 2 0,release,scale 1 1"
	if got := strings.Join(i.events, ","); got != want {
		t.Fatalf("events = %s, want %s", got, want)
	}
}

func TestApplyKeepsTheGrantAfterAnUncleanStop(t *testing.T) {
	for name, damage := range map[string]func(*installation){
		"exit code":   func(i *installation) { i.exit = 137 },
		"missing log": func(i *installation) { i.logged = false },
	} {
		t.Run(name, func(t *testing.T) {
			i := newInstallation()
			plan := preview(t, i)
			damage(i)
			options := quick
			err := Apply(context.Background(), plan, i, i, options)
			if err == nil || !strings.Contains(err.Error(), "--allow-unclean-shutdown") || i.grant == nil || i.service.Desired != 0 {
				t.Fatalf("err = %v, grant %+v, service %+v", err, i.grant, i.service)
			}
			// The repeat continues from the stopped service.
			options.AllowUncleanShutdown = true
			if err := Apply(context.Background(), plan, i, i, options); err != nil {
				t.Fatal(err)
			}
			i.serving(t, newDefinition)
		})
	}
}

func TestApplyLeavesTheWriterWhenItCannotPrepare(t *testing.T) {
	i := newInstallation()
	plan := preview(t, i)
	i.mirrorErr = errors.New("PostgreSQL 19 replaces PostgreSQL 15")
	if err := Apply(context.Background(), plan, i, i, quick); err == nil || !strings.Contains(err.Error(), "the writer was not stopped") {
		t.Fatalf("err = %v", err)
	}
	i.serving(t, oldDefinition)

	// A task replaced after the preview is not the reviewed writer.
	i.mirrorErr = nil
	i.Scale(context.Background(), oldDefinition, 0)
	i.grant = nil
	i.Scale(context.Background(), oldDefinition, 1)
	i.events = nil
	if err := Apply(context.Background(), plan, i, i, quick); err == nil || !strings.Contains(err.Error(), "new preview") || len(i.events) != 0 {
		t.Fatalf("err = %v, events %v", err, i.events)
	}
}

func TestPreviewNeedsAHealthyWriterOnOtherImages(t *testing.T) {
	i := newInstallation()
	plan := preview(t, i)
	if err := Apply(context.Background(), plan, i, i, quick); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "plan.json")
	if _, err := Preview(context.Background(), Plan{Release: release}, i, path); err == nil || !strings.Contains(err.Error(), "already runs") {
		t.Fatalf("err = %v", err)
	}
	i.Scale(context.Background(), newDefinition, 0)
	if _, err := Preview(context.Background(), Plan{Release: release}, i, path); err == nil || !strings.Contains(err.Error(), "healthy") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("a refused preview saved a plan")
	}
}
