// Package beaconinstall observes and changes an installed Beacon service on
// ECS, its writer grant in S3 and its private image repositories.
package beaconinstall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"

	"github.com/Jaws-Platform/core/internal/workload/beaconupgrade"
)

var installationName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)

type ecsAPI interface {
	DescribeServices(context.Context, *ecs.DescribeServicesInput, ...func(*ecs.Options)) (*ecs.DescribeServicesOutput, error)
	DescribeTaskDefinition(context.Context, *ecs.DescribeTaskDefinitionInput, ...func(*ecs.Options)) (*ecs.DescribeTaskDefinitionOutput, error)
	RegisterTaskDefinition(context.Context, *ecs.RegisterTaskDefinitionInput, ...func(*ecs.Options)) (*ecs.RegisterTaskDefinitionOutput, error)
	ListTasks(context.Context, *ecs.ListTasksInput, ...func(*ecs.Options)) (*ecs.ListTasksOutput, error)
	DescribeTasks(context.Context, *ecs.DescribeTasksInput, ...func(*ecs.Options)) (*ecs.DescribeTasksOutput, error)
	UpdateService(context.Context, *ecs.UpdateServiceInput, ...func(*ecs.Options)) (*ecs.UpdateServiceOutput, error)
}

type s3API interface {
	ListObjectVersions(context.Context, *s3.ListObjectVersionsInput, ...func(*s3.Options)) (*s3.ListObjectVersionsOutput, error)
	GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	DeleteObject(context.Context, *s3.DeleteObjectInput, ...func(*s3.Options)) (*s3.DeleteObjectOutput, error)
}

type logsAPI interface {
	FilterLogEvents(context.Context, *cloudwatchlogs.FilterLogEventsInput, ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.FilterLogEventsOutput, error)
}

// Runtime is one installation: its ECS service and the writer grant its
// PostgreSQL container claims.
type Runtime struct {
	Account, Installation string
	cluster, service      string
	ecs                   ecsAPI
	s3                    s3API
	logs                  logsAPI
	fenceBucket           string
}

// Caller returns the account of the loaded credentials.
func Caller(ctx context.Context, cfg aws.Config) (string, error) {
	id, err := sts.NewFromConfig(cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return "", fmt.Errorf("verify caller identity: %w", err)
	}
	return aws.ToString(id.Account), nil
}

// Open reads the installation name and writer grant bucket from the service's
// PostgreSQL container.
func Open(ctx context.Context, cfg aws.Config, account, cluster, service string) (*Runtime, error) {
	return open(ctx, account, cluster, service, ecs.NewFromConfig(cfg), s3.NewFromConfig(cfg), cloudwatchlogs.NewFromConfig(cfg))
}

func open(ctx context.Context, account, cluster, service string, e ecsAPI, s s3API, l logsAPI) (*Runtime, error) {
	r := &Runtime{Account: account, cluster: cluster, service: service, ecs: e, s3: s, logs: l}
	current, err := r.Service(ctx)
	if err != nil {
		return nil, err
	}
	definition, err := r.definition(ctx, current.Definition)
	if err != nil {
		return nil, err
	}
	env := map[string]string{}
	for _, c := range definition.ContainerDefinitions {
		if aws.ToString(c.Name) == "postgres" {
			for _, pair := range c.Environment {
				env[aws.ToString(pair.Name)] = aws.ToString(pair.Value)
			}
		}
	}
	r.Installation = env["BEACON_INSTALLATION"]
	if !installationName.MatchString(r.Installation) || env["BEACON_FENCE_BUCKET"] == "" {
		return nil, fmt.Errorf("the PostgreSQL container of %s does not declare its installation and writer grant bucket; this command upgrades the PostgreSQL runtime", current.Definition)
	}
	r.fenceBucket = env["BEACON_FENCE_BUCKET"]
	return r, nil
}

func (r *Runtime) Service(ctx context.Context) (beaconupgrade.Service, error) {
	out, err := r.ecs.DescribeServices(ctx, &ecs.DescribeServicesInput{Cluster: &r.cluster, Services: []string{r.service}})
	if err != nil {
		return beaconupgrade.Service{}, fmt.Errorf("describe Beacon service: %w", err)
	}
	if len(out.Services) != 1 || aws.ToString(out.Services[0].Status) != "ACTIVE" {
		return beaconupgrade.Service{}, fmt.Errorf("no active ECS service %q in cluster %q in this account and region", r.service, r.cluster)
	}
	s := out.Services[0]
	return beaconupgrade.Service{Definition: aws.ToString(s.TaskDefinition), Desired: int(s.DesiredCount), Running: int(s.RunningCount), Pending: int(s.PendingCount)}, nil
}

func (r *Runtime) definition(ctx context.Context, name string) (*ecstypes.TaskDefinition, error) {
	out, err := r.ecs.DescribeTaskDefinition(ctx, &ecs.DescribeTaskDefinitionInput{TaskDefinition: &name})
	if err != nil {
		return nil, fmt.Errorf("describe task definition %s: %w", name, err)
	}
	return out.TaskDefinition, nil
}

func images(definition *ecstypes.TaskDefinition) (map[string]string, error) {
	found := map[string]string{}
	for _, c := range definition.ContainerDefinitions {
		found[aws.ToString(c.Name)] = aws.ToString(c.Image)
	}
	if len(definition.ContainerDefinitions) != 2 || found["beacon"] == "" || found["postgres"] == "" {
		return nil, fmt.Errorf("task definition %s must have exactly the beacon and postgres containers", aws.ToString(definition.TaskDefinitionArn))
	}
	return found, nil
}

func (r *Runtime) Images(ctx context.Context, name string) (map[string]string, error) {
	definition, err := r.definition(ctx, name)
	if err != nil {
		return nil, err
	}
	return images(definition)
}

// Tasks returns every task of the service that has not reached STOPPED,
// including one that is still shutting down.
func (r *Runtime) Tasks(ctx context.Context) ([]beaconupgrade.Task, error) {
	var arns []string
	for _, status := range []ecstypes.DesiredStatus{ecstypes.DesiredStatusRunning, ecstypes.DesiredStatusStopped} {
		pages := ecs.NewListTasksPaginator(r.ecs, &ecs.ListTasksInput{Cluster: &r.cluster, ServiceName: &r.service, DesiredStatus: status})
		for pages.HasMorePages() {
			page, err := pages.NextPage(ctx)
			if err != nil {
				return nil, fmt.Errorf("list Beacon tasks: %w", err)
			}
			arns = append(arns, page.TaskArns...)
		}
	}
	var tasks []beaconupgrade.Task
	for chunk := range slices.Chunk(arns, 100) {
		out, err := r.ecs.DescribeTasks(ctx, &ecs.DescribeTasksInput{Cluster: &r.cluster, Tasks: chunk})
		if err != nil {
			return nil, fmt.Errorf("describe Beacon tasks: %w", err)
		}
		for _, task := range out.Tasks {
			if aws.ToString(task.LastStatus) != "STOPPED" {
				tasks = append(tasks, convert(task))
			}
		}
	}
	return tasks, nil
}

func (r *Runtime) Task(ctx context.Context, arn string) (beaconupgrade.Task, bool, error) {
	out, err := r.ecs.DescribeTasks(ctx, &ecs.DescribeTasksInput{Cluster: &r.cluster, Tasks: []string{arn}})
	if err != nil {
		return beaconupgrade.Task{}, false, fmt.Errorf("describe task %s: %w", arn, err)
	}
	if len(out.Tasks) != 1 || aws.ToString(out.Tasks[0].TaskArn) != arn {
		return beaconupgrade.Task{}, false, nil
	}
	return convert(out.Tasks[0]), true, nil
}

func convert(task ecstypes.Task) beaconupgrade.Task {
	result := beaconupgrade.Task{ARN: aws.ToString(task.TaskArn), Definition: aws.ToString(task.TaskDefinitionArn),
		Status: aws.ToString(task.LastStatus), Health: string(task.HealthStatus), Containers: map[string]beaconupgrade.Container{}}
	for _, c := range task.Containers {
		container := beaconupgrade.Container{Health: string(c.HealthStatus), ImageDigest: aws.ToString(c.ImageDigest)}
		if c.ExitCode != nil {
			code := int(*c.ExitCode)
			container.ExitCode = &code
		}
		result.Containers[aws.ToString(c.Name)] = container
	}
	return result
}

// What PostgreSQL logs first when a server starts, and last when it has shut down.
const (
	serverStarting = "starting PostgreSQL"
	serverShutDown = "database system is shut down"
)

// CleanShutdown reports whether the last thing the stopped task's PostgreSQL
// logged about itself is a completed shutdown. The shutdown line alone proves
// nothing: at every start the image starts and stops a temporary server before
// the one Beacon uses. A container without CloudWatch logs proves nothing either.
func (r *Runtime) CleanShutdown(ctx context.Context, task beaconupgrade.Task) (bool, error) {
	definition, err := r.definition(ctx, task.Definition)
	if err != nil {
		return false, err
	}
	for _, c := range definition.ContainerDefinitions {
		if aws.ToString(c.Name) != "postgres" || c.LogConfiguration == nil || c.LogConfiguration.LogDriver != ecstypes.LogDriverAwslogs {
			continue
		}
		options := c.LogConfiguration.Options
		stream := options["awslogs-stream-prefix"] + "/postgres/" + path.Base(task.ARN)
		// A page can be empty while more follow, so read them all.
		pages := cloudwatchlogs.NewFilterLogEventsPaginator(r.logs, &cloudwatchlogs.FilterLogEventsInput{LogGroupName: aws.String(options["awslogs-group"]),
			LogStreamNames: []string{stream}, FilterPattern: aws.String(fmt.Sprintf("?%q ?%q", serverStarting, serverShutDown))})
		clean, last := false, int64(0)
		for pages.HasMorePages() {
			page, err := pages.NextPage(ctx)
			if err != nil {
				var api smithy.APIError
				if errors.As(err, &api) && api.ErrorCode() == "ResourceNotFoundException" {
					return false, nil
				}
				return false, fmt.Errorf("read PostgreSQL shutdown log: %w", err)
			}
			for _, event := range page.Events {
				if at := aws.ToInt64(event.Timestamp); at >= last {
					clean, last = strings.Contains(aws.ToString(event.Message), serverShutDown), at
				}
			}
		}
		return clean, nil
	}
	return false, nil
}

func (r *Runtime) grantKey() string { return r.Installation + "/writer.json" }

// Grant returns the current writer grant, or nil when the latest version of
// the grant object is a delete marker or the object never existed.
func (r *Runtime) Grant(ctx context.Context) (*beaconupgrade.Grant, error) {
	key := r.grantKey()
	out, err := r.s3.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: &r.fenceBucket, Prefix: &key, ExpectedBucketOwner: &r.Account})
	if err != nil {
		return nil, fmt.Errorf("list writer grant versions: %w", err)
	}
	if aws.ToBool(out.IsTruncated) {
		return nil, errors.New("the writer grant has more versions than one listing returns")
	}
	for _, version := range out.Versions {
		if aws.ToString(version.Key) != key || !aws.ToBool(version.IsLatest) {
			continue
		}
		id := aws.ToString(version.VersionId)
		if id == "" || id == "null" {
			return nil, errors.New("the writer grant bucket must be versioned so a cleared grant keeps its history")
		}
		object, err := r.s3.GetObject(ctx, &s3.GetObjectInput{Bucket: &r.fenceBucket, Key: &key, VersionId: &id, ExpectedBucketOwner: &r.Account})
		if err != nil {
			return nil, fmt.Errorf("read writer grant: %w", err)
		}
		defer object.Body.Close()
		var body struct{ Installation, Task string }
		data, err := io.ReadAll(io.LimitReader(object.Body, 1<<16))
		if err != nil || json.Unmarshal(data, &body) != nil || body.Installation != r.Installation || body.Task == "" {
			return nil, errors.New("the writer grant is not a grant of this installation")
		}
		return &beaconupgrade.Grant{Task: body.Task, Version: id, ETag: aws.ToString(version.ETag)}, nil
	}
	return nil, nil
}

// ReleaseGrant adds a delete marker over exactly the observed grant version.
func (r *Runtime) ReleaseGrant(ctx context.Context, grant beaconupgrade.Grant) error {
	key := r.grantKey()
	_, err := r.s3.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &r.fenceBucket, Key: &key, IfMatch: &grant.ETag, ExpectedBucketOwner: &r.Account})
	if err != nil {
		return fmt.Errorf("clear writer grant s3://%s/%s (the service is at zero tasks; grant s3:DeleteObject on this key to the caller and repeat the apply): %w", r.fenceBucket, key, err)
	}
	current, err := r.Grant(ctx)
	if err != nil {
		return err
	}
	if current != nil {
		return errors.New("a writer grant is still current after clearing it")
	}
	return nil
}

// registration is the registrable form of a task definition. Every field of
// the SDK input is either copied here or listed in the test as not applicable.
func registration(d *ecstypes.TaskDefinition, tags []ecstypes.Tag) *ecs.RegisterTaskDefinitionInput {
	return &ecs.RegisterTaskDefinitionInput{
		Family: d.Family, ContainerDefinitions: d.ContainerDefinitions, Cpu: d.Cpu, Memory: d.Memory,
		EnableFaultInjection: d.EnableFaultInjection, EphemeralStorage: d.EphemeralStorage,
		ExecutionRoleArn: d.ExecutionRoleArn, TaskRoleArn: d.TaskRoleArn, InferenceAccelerators: d.InferenceAccelerators,
		IpcMode: d.IpcMode, NetworkMode: d.NetworkMode, PidMode: d.PidMode, PlacementConstraints: d.PlacementConstraints,
		ProxyConfiguration: d.ProxyConfiguration, RequiresCompatibilities: d.RequiresCompatibilities,
		RuntimePlatform: d.RuntimePlatform, TrustedExecutionConfiguration: d.TrustedExecutionConfiguration,
		Volumes: d.Volumes, Tags: tags,
	}
}

// Register returns a task definition in the source's family that differs
// from it only in the two images, creating a revision unless the family's
// latest one already matches.
func (r *Runtime) Register(ctx context.Context, source string, target map[string]string) (string, error) {
	out, err := r.ecs.DescribeTaskDefinition(ctx, &ecs.DescribeTaskDefinitionInput{TaskDefinition: &source, Include: []ecstypes.TaskDefinitionField{ecstypes.TaskDefinitionFieldTags}})
	if err != nil {
		return "", fmt.Errorf("describe task definition %s: %w", source, err)
	}
	if _, err := images(out.TaskDefinition); err != nil {
		return "", err
	}
	want := registration(out.TaskDefinition, out.Tags)
	if len(want.Tags) == 0 {
		want.Tags = nil // ECS rejects an empty tag list
	}
	want.ContainerDefinitions = slices.Clone(want.ContainerDefinitions)
	for i, c := range want.ContainerDefinitions {
		want.ContainerDefinitions[i].Image = aws.String(target[aws.ToString(c.Name)])
	}
	same := func(d *ecstypes.TaskDefinition) bool {
		got := registration(d, want.Tags)
		return d.Status == ecstypes.TaskDefinitionStatusActive && reflect.DeepEqual(comparable(got), comparable(want))
	}
	if latest, err := r.definition(ctx, aws.ToString(want.Family)); err == nil && same(latest) {
		return aws.ToString(latest.TaskDefinitionArn), nil
	}
	created, err := r.ecs.RegisterTaskDefinition(ctx, want)
	if err != nil {
		return "", fmt.Errorf("register task definition: %w", err)
	}
	if !same(created.TaskDefinition) {
		return "", fmt.Errorf("registered task definition %s differs from %s in more than its images", aws.ToString(created.TaskDefinition.TaskDefinitionArn), source)
	}
	return aws.ToString(created.TaskDefinition.TaskDefinitionArn), nil
}

// comparable is the input's JSON form with empty values dropped, so absent
// and empty lists compare equal.
func comparable(in *ecs.RegisterTaskDefinitionInput) any {
	data, _ := json.Marshal(in)
	var value any
	_ = json.Unmarshal(data, &value)
	return prune(value)
}

func prune(value any) any {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			if item = prune(item); item == nil {
				delete(v, key)
			} else {
				v[key] = item
			}
		}
		if len(v) == 0 {
			return nil
		}
	case []any:
		if len(v) == 0 {
			return nil
		}
		for i := range v {
			v[i] = prune(v[i])
		}
	case string:
		if v == "" {
			return nil
		}
	}
	return value
}

func (r *Runtime) Scale(ctx context.Context, definition string, desired int) error {
	_, err := r.ecs.UpdateService(ctx, &ecs.UpdateServiceInput{Cluster: &r.cluster, Service: &r.service,
		TaskDefinition: &definition, DesiredCount: aws.Int32(int32(desired))})
	if err != nil {
		return fmt.Errorf("update Beacon service to %d task(s) on %s: %w", desired, definition, err)
	}
	return nil
}

// repository splits a digest-pinned private ECR image of this account.
func repository(account, region, image string) (name, digest string, err error) {
	rest, ok := strings.CutPrefix(image, account+".dkr.ecr."+region+".amazonaws.com/")
	name, digest, pinned := strings.Cut(rest, "@")
	if !ok || !pinned || name == "" || !strings.HasPrefix(digest, "sha256:") {
		return "", "", fmt.Errorf("image %s is not pinned by digest in this account's private ECR in %s", image, region)
	}
	return name, digest, nil
}
