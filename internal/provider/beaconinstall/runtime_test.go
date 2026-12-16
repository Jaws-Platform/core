package beaconinstall

import (
	"context"
	"errors"
	"io"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	logstypes "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/Jaws-Platform/core/internal/workload/beaconupgrade"
)

const (
	account  = "111122223333"
	registry = account + ".dkr.ecr.us-east-1.amazonaws.com/"
	family   = "arn:aws:ecs:us-east-1:111122223333:task-definition/tooling:"
	taskARN  = "arn:aws:ecs:us-east-1:111122223333:task/tooling/0123456789abcdef"
)

func pin(char string) string { return "sha256:" + strings.Repeat(char, 64) }

type fakeECS struct {
	ecsAPI
	definitions []*ecstypes.TaskDefinition // revision n is at index n-1
	service     ecstypes.Service
	tasks       []ecstypes.Task
	registered  int
	tags        []ecstypes.Tag
}

func definition(revision int32, beacon, postgres string) *ecstypes.TaskDefinition {
	logs := &ecstypes.LogConfiguration{LogDriver: ecstypes.LogDriverAwslogs, Options: map[string]string{"awslogs-group": "/aws/ecs/tooling", "awslogs-stream-prefix": "beacon"}}
	return &ecstypes.TaskDefinition{
		TaskDefinitionArn: aws.String(family + string(rune('0'+revision))), Family: aws.String("tooling"), Revision: revision,
		Status: ecstypes.TaskDefinitionStatusActive, Cpu: aws.String("256"), Memory: aws.String("1024"),
		NetworkMode: ecstypes.NetworkModeAwsvpc, RequiresCompatibilities: []ecstypes.Compatibility{ecstypes.CompatibilityFargate},
		TaskRoleArn: aws.String("arn:aws:iam::111122223333:role/tooling-beacon-task"), ExecutionRoleArn: aws.String("arn:aws:iam::111122223333:role/tooling-task-execution"),
		RuntimePlatform: &ecstypes.RuntimePlatform{CpuArchitecture: ecstypes.CPUArchitectureArm64, OperatingSystemFamily: ecstypes.OSFamilyLinux},
		Volumes: []ecstypes.Volume{{Name: aws.String("postgres"), S3filesVolumeConfiguration: &ecstypes.S3FilesVolumeConfiguration{
			FileSystemArn: aws.String("arn:aws:s3files:us-east-1:111122223333:file-system/fs-1"), AccessPointArn: aws.String("arn:aws:s3files:us-east-1:111122223333:file-system/fs-1/access-point/fsap-1")}}},
		ContainerDefinitions: []ecstypes.ContainerDefinition{
			{Name: aws.String("postgres"), Image: &postgres, LogConfiguration: logs, StopTimeout: aws.Int32(120), Environment: []ecstypes.KeyValuePair{
				{Name: aws.String("BEACON_INSTALLATION"), Value: aws.String("tooling")}, {Name: aws.String("BEACON_FENCE_BUCKET"), Value: aws.String("fence")}}},
			{Name: aws.String("beacon"), Image: &beacon, LogConfiguration: logs, Environment: []ecstypes.KeyValuePair{{Name: aws.String("BEACON_MODE"), Value: aws.String("private-api-paused")}}},
		},
	}
}

func (f *fakeECS) DescribeServices(_ context.Context, in *ecs.DescribeServicesInput, _ ...func(*ecs.Options)) (*ecs.DescribeServicesOutput, error) {
	if aws.ToString(in.Cluster) != "tooling" || !slices.Equal(in.Services, []string{"beacon"}) {
		return &ecs.DescribeServicesOutput{}, nil
	}
	return &ecs.DescribeServicesOutput{Services: []ecstypes.Service{f.service}}, nil
}

func (f *fakeECS) DescribeTaskDefinition(_ context.Context, in *ecs.DescribeTaskDefinitionInput, _ ...func(*ecs.Options)) (*ecs.DescribeTaskDefinitionOutput, error) {
	name := aws.ToString(in.TaskDefinition)
	if name == "tooling" {
		return &ecs.DescribeTaskDefinitionOutput{TaskDefinition: f.definitions[len(f.definitions)-1]}, nil
	}
	for _, d := range f.definitions {
		if aws.ToString(d.TaskDefinitionArn) == name {
			return &ecs.DescribeTaskDefinitionOutput{TaskDefinition: d, Tags: f.tags}, nil
		}
	}
	return nil, errors.New("unknown task definition")
}

func (f *fakeECS) RegisterTaskDefinition(_ context.Context, in *ecs.RegisterTaskDefinitionInput, _ ...func(*ecs.Options)) (*ecs.RegisterTaskDefinitionOutput, error) {
	if in.Tags != nil && len(in.Tags) == 0 {
		return nil, errors.New("ClientException: Tags can not be empty")
	}
	f.registered++
	created := *f.definitions[0]
	created.Revision = int32(len(f.definitions) + 1)
	created.TaskDefinitionArn = aws.String(family + string(rune('0'+created.Revision)))
	created.ContainerDefinitions, created.Volumes, created.Cpu = in.ContainerDefinitions, in.Volumes, in.Cpu
	f.definitions = append(f.definitions, &created)
	return &ecs.RegisterTaskDefinitionOutput{TaskDefinition: &created}, nil
}

func (f *fakeECS) ListTasks(_ context.Context, in *ecs.ListTasksInput, _ ...func(*ecs.Options)) (*ecs.ListTasksOutput, error) {
	out := &ecs.ListTasksOutput{}
	for _, task := range f.tasks {
		if task.DesiredStatus == nil || aws.ToString(task.DesiredStatus) == string(in.DesiredStatus) {
			out.TaskArns = append(out.TaskArns, aws.ToString(task.TaskArn))
		}
	}
	return out, nil
}

func (f *fakeECS) DescribeTasks(_ context.Context, in *ecs.DescribeTasksInput, _ ...func(*ecs.Options)) (*ecs.DescribeTasksOutput, error) {
	out := &ecs.DescribeTasksOutput{}
	for _, task := range f.tasks {
		if slices.Contains(in.Tasks, aws.ToString(task.TaskArn)) {
			out.Tasks = append(out.Tasks, task)
		}
	}
	return out, nil
}

func (f *fakeECS) UpdateService(_ context.Context, in *ecs.UpdateServiceInput, _ ...func(*ecs.Options)) (*ecs.UpdateServiceOutput, error) {
	f.service.TaskDefinition, f.service.DesiredCount = in.TaskDefinition, aws.ToInt32(in.DesiredCount)
	return &ecs.UpdateServiceOutput{}, nil
}

type fakeS3 struct {
	versions []s3types.ObjectVersion
	body     string
	deleted  *s3.DeleteObjectInput
}

func (f *fakeS3) ListObjectVersions(context.Context, *s3.ListObjectVersionsInput, ...func(*s3.Options)) (*s3.ListObjectVersionsOutput, error) {
	return &s3.ListObjectVersionsOutput{Versions: f.versions}, nil
}
func (f *fakeS3) GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	return &s3.GetObjectOutput{Body: io.NopCloser(strings.NewReader(f.body))}, nil
}
func (f *fakeS3) DeleteObject(_ context.Context, in *s3.DeleteObjectInput, _ ...func(*s3.Options)) (*s3.DeleteObjectOutput, error) {
	f.deleted = in
	for i := range f.versions {
		f.versions[i].IsLatest = aws.Bool(false) // a delete marker is now latest
	}
	return &s3.DeleteObjectOutput{}, nil
}

// fakeLogs answers a filter of ?"phrase" terms as CloudWatch does. Each element
// of pages is one answer, and an answer can be empty while more follow.
type fakeLogs struct {
	input *cloudwatchlogs.FilterLogEventsInput
	pages [][]string
}

func (f *fakeLogs) FilterLogEvents(_ context.Context, in *cloudwatchlogs.FilterLogEventsInput, _ ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.FilterLogEventsOutput, error) {
	f.input = in
	page, _ := strconv.Atoi(aws.ToString(in.NextToken))
	out := &cloudwatchlogs.FilterLogEventsOutput{}
	if page+1 < len(f.pages) {
		out.NextToken = aws.String(strconv.Itoa(page + 1))
	}
	for i, line := range f.pages[page] {
		for _, term := range regexp.MustCompile(`"([^"]+)"`).FindAllStringSubmatch(aws.ToString(in.FilterPattern), -1) {
			if strings.Contains(line, term[1]) {
				out.Events = append(out.Events, logstypes.FilteredLogEvent{Message: aws.String(line), Timestamp: aws.Int64(int64(page*1000 + i))})
				break
			}
		}
	}
	return out, nil
}

// The lines of a real Beacon task. Its PostgreSQL image starts a temporary
// server, stops it, and only then starts the one that Beacon uses.
var (
	setupServer = []string{
		"[36] LOG:  starting PostgreSQL 15.20 (Debian 15.20-1.pgdg13+1) on aarch64-unknown-linux-gnu",
		"[39] LOG:  database system was shut down at 2026-12-15 02:10:51 UTC",
		"[36] LOG:  database system is ready to accept connections",
		"[36] LOG:  received fast shutdown request",
		"[36] LOG:  database system is shut down",
	}
	serverStart = []string{
		"[1] LOG:  starting PostgreSQL 15.20 (Debian 15.20-1.pgdg13+1) on aarch64-unknown-linux-gnu",
		"[67] LOG:  database system was shut down at 2026-12-15 02:23:49 UTC",
		"[1] LOG:  database system is ready to accept connections",
	}
	serverStop = []string{
		"[1] LOG:  received fast shutdown request",
		"[1] LOG:  database system is shut down",
	}
)

func installed(t *testing.T) (*Runtime, *fakeECS, *fakeS3, *fakeLogs) {
	t.Helper()
	e := &fakeECS{definitions: []*ecstypes.TaskDefinition{definition(1, registry+"tooling/beacon@"+pin("a"), registry+"tooling/postgres@"+pin("b"))},
		service: ecstypes.Service{Status: aws.String("ACTIVE"), TaskDefinition: aws.String(family + "1"), DesiredCount: 1, RunningCount: 1}}
	s := &fakeS3{body: `{"installation": "tooling", "task": "` + taskARN + `"}`, versions: []s3types.ObjectVersion{
		{Key: aws.String("tooling/writer.json.bak"), IsLatest: aws.Bool(true), VersionId: aws.String("other")},
		{Key: aws.String("tooling/writer.json"), IsLatest: aws.Bool(false), VersionId: aws.String("v1"), ETag: aws.String(`"old"`)},
		{Key: aws.String("tooling/writer.json"), IsLatest: aws.Bool(true), VersionId: aws.String("v2"), ETag: aws.String(`"current"`)},
	}}
	l := &fakeLogs{pages: [][]string{slices.Concat(setupServer, serverStart, serverStop)}}
	r, err := open(context.Background(), account, "tooling", "beacon", e, s, l)
	if err != nil {
		t.Fatal(err)
	}
	return r, e, s, l
}

func TestRuntimeReadsAndClearsTheWriterGrant(t *testing.T) {
	r, _, s, _ := installed(t)
	ctx := context.Background()
	if r.Installation != "tooling" {
		t.Fatalf("installation = %q", r.Installation)
	}
	grant, err := r.Grant(ctx)
	if err != nil || *grant != (beaconupgrade.Grant{Task: taskARN, Version: "v2", ETag: `"current"`}) {
		t.Fatalf("grant = %+v, %v", grant, err)
	}
	if err := r.ReleaseGrant(ctx, *grant); err != nil {
		t.Fatal(err)
	}
	d := s.deleted
	if aws.ToString(d.Bucket) != "fence" || aws.ToString(d.Key) != "tooling/writer.json" || aws.ToString(d.IfMatch) != `"current"` ||
		aws.ToString(d.ExpectedBucketOwner) != account || d.VersionId != nil {
		t.Fatalf("delete = %+v", d)
	}
	// An unversioned bucket would lose the grant's history.
	s.versions = []s3types.ObjectVersion{{Key: aws.String("tooling/writer.json"), IsLatest: aws.Bool(true), VersionId: aws.String("null")}}
	if _, err := r.Grant(ctx); err == nil || !strings.Contains(err.Error(), "versioned") {
		t.Fatalf("err = %v", err)
	}
	s.versions[0].VersionId = aws.String("v3")
	s.body = `{"installation": "another", "task": "x"}`
	if _, err := r.Grant(ctx); err == nil {
		t.Fatal("accepted another installation's grant")
	}
}

func TestRuntimeRegistersOnlyAnImageChange(t *testing.T) {
	r, e, _, _ := installed(t)
	ctx := context.Background()
	target := map[string]string{"beacon": registry + "tooling/beacon@" + pin("c"), "postgres": registry + "tooling/postgres@" + pin("d")}
	e.tags = []ecstypes.Tag{} // as ECS describes an untagged definition
	arn, err := r.Register(ctx, family+"1", target)
	if err != nil || arn != family+"2" {
		t.Fatalf("registered %q, %v", arn, err)
	}
	created := e.definitions[1]
	if got, _ := images(created); !reflect.DeepEqual(got, target) {
		t.Fatalf("images = %v", got)
	}
	if created.Volumes[0].S3filesVolumeConfiguration == nil || aws.ToInt32(created.ContainerDefinitions[0].StopTimeout) != 120 ||
		aws.ToString(e.definitions[0].ContainerDefinitions[0].Image) != registry+"tooling/postgres@"+pin("b") {
		t.Fatal("the registration lost a setting or changed its source")
	}
	// A repeat finds the matching latest revision.
	if again, err := r.Register(ctx, family+"1", target); err != nil || again != arn || e.registered != 1 {
		t.Fatalf("repeat registered %q, %v (%d registrations)", again, err, e.registered)
	}
	if err := r.Scale(ctx, arn, 0); err != nil || aws.ToString(e.service.TaskDefinition) != arn || e.service.DesiredCount != 0 {
		t.Fatalf("service = %+v, %v", e.service, err)
	}
}

// A field added to the SDK's registration input must be copied from the
// source definition or named here, or an upgrade would silently drop it.
func TestRegistrationCopiesEveryField(t *testing.T) {
	source := reflect.ValueOf(ecstypes.TaskDefinition{})
	fields := reflect.TypeOf(ecs.RegisterTaskDefinitionInput{})
	filled := &ecstypes.TaskDefinition{}
	value := reflect.ValueOf(filled).Elem()
	for i := range value.NumField() {
		if field := value.Field(i); field.CanSet() {
			switch field.Kind() {
			case reflect.Pointer:
				field.Set(reflect.New(field.Type().Elem()))
			case reflect.Slice:
				field.Set(reflect.MakeSlice(field.Type(), 1, 1))
			case reflect.String:
				field.SetString("x")
			}
		}
	}
	got := reflect.ValueOf(*registration(filled, []ecstypes.Tag{{}}))
	for i := range fields.NumField() {
		name := fields.Field(i).Name
		if !fields.Field(i).IsExported() {
			continue
		}
		if !source.FieldByName(name).IsValid() && name != "Tags" {
			t.Errorf("registration input field %s has no source in the task definition", name)
		}
		if got.Field(i).IsZero() {
			t.Errorf("registration does not copy %s", name)
		}
	}
}

func TestRuntimeObservesTasksAndShutdown(t *testing.T) {
	r, e, _, l := installed(t)
	ctx := context.Background()
	exit := int32(0)
	e.tasks = []ecstypes.Task{
		{TaskArn: aws.String(taskARN), TaskDefinitionArn: aws.String(family + "1"), LastStatus: aws.String("DEPROVISIONING"), DesiredStatus: aws.String("STOPPED"),
			Containers: []ecstypes.Container{{Name: aws.String("postgres"), ExitCode: &exit}}},
		{TaskArn: aws.String(taskARN + "0"), LastStatus: aws.String("STOPPED"), DesiredStatus: aws.String("STOPPED")},
	}
	tasks, err := r.Tasks(ctx)
	if err != nil || len(tasks) != 1 || tasks[0].ARN != taskARN || *tasks[0].Containers["postgres"].ExitCode != 0 {
		t.Fatalf("tasks = %+v, %v", tasks, err)
	}
	if _, found, _ := r.Task(ctx, taskARN+"9"); found {
		t.Fatal("found a task ECS did not return")
	}
	clean, err := r.CleanShutdown(ctx, tasks[0])
	if err != nil || !clean || aws.ToString(l.input.LogGroupName) != "/aws/ecs/tooling" ||
		!slices.Equal(l.input.LogStreamNames, []string{"beacon/postgres/0123456789abcdef"}) {
		t.Fatalf("clean = %t, %v, input %+v", clean, err, l.input)
	}
	if _, err := open(ctx, account, "tooling", "other", e, nil, nil); err == nil {
		t.Fatal("opened a service that does not exist")
	}
}

func TestCleanShutdownIsTheServersOwn(t *testing.T) {
	for name, test := range map[string]struct {
		pages [][]string
		clean bool
	}{
		"the server shut down":                    {[][]string{slices.Concat(setupServer, serverStart, serverStop)}, true},
		"only the temporary server shut down":     {[][]string{slices.Concat(setupServer, serverStart)}, false},
		"the server stopped before it was ready":  {[][]string{slices.Concat(setupServer, serverStart[:1])}, false},
		"the server only received the request":    {[][]string{slices.Concat(setupServer, serverStart, serverStop[:1])}, false},
		"the shutdown follows an empty page":      {[][]string{slices.Concat(setupServer, serverStart), {}, serverStop}, true},
		"the server's start is on the later page": {[][]string{setupServer, {}, serverStart}, false},
		"no lines": {[][]string{{}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			r, _, _, l := installed(t)
			l.pages = test.pages
			clean, err := r.CleanShutdown(context.Background(), beaconupgrade.Task{ARN: taskARN, Definition: family + "1"})
			if err != nil || clean != test.clean {
				t.Fatalf("clean = %t, %v, want %t", clean, err, test.clean)
			}
		})
	}
}
