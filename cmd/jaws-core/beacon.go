package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
)

const beaconUsage = "usage: jaws beacon status --service-arn ARN"

// A long ECS service ARN pins the AWS partition, region, account and cluster.
var beaconServiceARN = regexp.MustCompile(`^arn:[a-z0-9-]+:ecs:[a-z0-9-]+:[0-9]{12}:service/[A-Za-z0-9_-]{1,255}/[A-Za-z0-9_-]{1,255}$`)

func runBeacon(args []string, out, stderr io.Writer, describe func(context.Context, string, *ecs.DescribeServicesInput) (*ecs.DescribeServicesOutput, error)) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, beaconUsage)
		return 2
	}
	switch args[0] {
	case "--help", "-h", "help":
		fmt.Fprintln(out, beaconUsage)
		return 0
	case "status":
		if err := beaconStatus(args[1:], out, stderr, describe); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			fmt.Fprintf(stderr, "beacon status failed: %v\n", err)
			return 2
		}
		return 0
	default:
		fmt.Fprintf(stderr, "unknown beacon command %q\n%s\n", args[0], beaconUsage)
		return 2
	}
}

func beaconStatus(args []string, out, stderr io.Writer, describe func(context.Context, string, *ecs.DescribeServicesInput) (*ecs.DescribeServicesOutput, error)) error {
	f := flag.NewFlagSet("jaws beacon status", flag.ContinueOnError)
	f.SetOutput(stderr)
	service := f.String("service-arn", "", "long ECS service ARN of the deployed Beacon")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || !beaconServiceARN.MatchString(*service) {
		return errors.New(beaconUsage + " (requires a long ECS service ARN with cluster and service names)")
	}
	cluster, err := arn.Parse(*service)
	if err != nil {
		return err
	}
	clusterName, _, _ := strings.Cut(strings.TrimPrefix(cluster.Resource, "service/"), "/")
	cluster.Resource = "cluster/" + clusterName
	clusterARN := cluster.String()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	result, err := describe(ctx, cluster.Region, &ecs.DescribeServicesInput{
		Cluster:  aws.String(clusterARN),
		Services: []string{*service},
	})
	if err != nil {
		return fmt.Errorf("describe ECS service: %w", err)
	}
	if len(result.Failures) != 0 {
		return fmt.Errorf("ECS could not describe %s: %s", *service, aws.ToString(result.Failures[0].Reason))
	}
	if len(result.Services) != 1 || aws.ToString(result.Services[0].ServiceArn) != *service || aws.ToString(result.Services[0].ClusterArn) != clusterARN {
		return fmt.Errorf("ECS did not return the requested service %s in %s", *service, clusterARN)
	}
	s := result.Services[0]
	fmt.Fprintf(out, "%s\nStatus: %s\nTasks: %d desired, %d running, %d pending\nTask definition: %s\n",
		*service, aws.ToString(s.Status), s.DesiredCount, s.RunningCount, s.PendingCount, aws.ToString(s.TaskDefinition))
	return nil
}

func describeBeacon(ctx context.Context, region string, input *ecs.DescribeServicesInput) (*ecs.DescribeServicesOutput, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("load AWS configuration: %w", err)
	}
	return ecs.NewFromConfig(cfg).DescribeServices(ctx, input)
}
