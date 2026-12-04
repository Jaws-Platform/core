package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/ecs/types"
)

func TestBeaconStatus(t *testing.T) {
	const service = "arn:aws:ecs:us-east-2:111122223333:service/tooling/beacon"
	const cluster = "arn:aws:ecs:us-east-2:111122223333:cluster/tooling"
	const task = "arn:aws:ecs:us-east-2:111122223333:task-definition/beacon:1"
	args := []string{"status", "--service-arn", service}
	var out, stderr bytes.Buffer
	describe := func(_ context.Context, region string, input *ecs.DescribeServicesInput) (*ecs.DescribeServicesOutput, error) {
		if region != "us-east-2" || aws.ToString(input.Cluster) != cluster || len(input.Services) != 1 || input.Services[0] != service {
			t.Fatalf("unexpected ECS request in %s: %+v", region, input)
		}
		return &ecs.DescribeServicesOutput{Services: []types.Service{{
			ServiceArn: aws.String(service), ClusterArn: aws.String(cluster), Status: aws.String("ACTIVE"),
			DesiredCount: 2, RunningCount: 1, PendingCount: 1, TaskDefinition: aws.String(task),
		}}}, nil
	}
	if code := runBeacon(args, &out, &stderr, describe); code != 0 || stderr.Len() != 0 {
		t.Fatalf("status=%d stderr=%s", code, &stderr)
	}
	want := service + "\nStatus: ACTIVE\nTasks: 2 desired, 1 running, 1 pending\nTask definition: " + task + "\n"
	if out.String() != want {
		t.Fatalf("status output = %q, want %q", &out, want)
	}
	for _, result := range []*ecs.DescribeServicesOutput{
		{Failures: []types.Failure{{Reason: aws.String("MISSING")}}},
		{Services: []types.Service{{ServiceArn: aws.String(service), ClusterArn: aws.String(cluster + "-other")}}},
	} {
		out.Reset()
		stderr.Reset()
		code := runBeacon(args, &out, &stderr, func(context.Context, string, *ecs.DescribeServicesInput) (*ecs.DescribeServicesOutput, error) {
			return result, nil
		})
		if code != 2 || out.Len() != 0 || !strings.Contains(stderr.String(), "beacon status failed") {
			t.Fatalf("status=%d stdout=%s stderr=%s", code, &out, &stderr)
		}
	}
}

func TestBeaconRejectsUnscopedTarget(t *testing.T) {
	var out, stderr bytes.Buffer
	code := runBeacon([]string{"status", "--service-arn", "arn:aws:ecs:us-east-2:111122223333:service/beacon"}, &out, &stderr,
		func(context.Context, string, *ecs.DescribeServicesInput) (*ecs.DescribeServicesOutput, error) {
			t.Fatal("invalid ARN must not reach ECS")
			return nil, nil
		})
	if code != 2 || !strings.Contains(stderr.String(), "requires a long ECS service ARN") {
		t.Fatalf("status=%d stderr=%s", code, &stderr)
	}
}
