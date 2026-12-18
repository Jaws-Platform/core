package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
)

const beaconECSStatusUsage = "usage: jaws beacon status --service-arn ARN"

const beaconUsage = `Usage: jaws beacon <command> [options]

  gpu <approve|submit|lookup|status|events|cancel|resume|fetch> --project NAME [options]
  submit --project NAME --request-id ID --digest sha256:HEX
         [--source-repository URI --deployment NAME --policy-revision REVISION [--evidence-digest sha256:HEX] [--pipeline FILE]]
  status --project NAME --operation-id ID [--json | --wait [--wait-for 45m] [--summary FILE]]
  cancel --project NAME --operation-id ID [--json]
  approve --project NAME --operation-id ID (--key-file FILE | --keychain NAME) [--expires-in 24h]
  retry  --project NAME --operation-id ID [--json]
  status --service-arn ARN
  upgrade preview --service-arn ARN --plan NEW_FILE [--release TAG]
  upgrade apply --plan FILE --plan-sha256 DIGEST

For releases, run jaws configure once, or set JAWS_BEACON_URL, and use an authorized AWS role.
Release commands also take --profile NAME and --beacon-url URL.
The local fixture also accepts a loopback URL and JAWS_BEACON_TOKEN.
GPU commands support private mTLS and the loopback fixture. Run jaws beacon gpu --help for details.`

// A long ECS service ARN pins the AWS partition, region, account and cluster.
var beaconServiceARN = regexp.MustCompile(`^arn:[a-z0-9-]+:ecs:[a-z0-9-]+:[0-9]{12}:service/[A-Za-z0-9_-]{1,255}/[A-Za-z0-9_-]{1,255}$`)

func runBeacon(args []string, out, stderr io.Writer, describe func(context.Context, string, *ecs.DescribeServicesInput) (*ecs.DescribeServicesOutput, error)) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, beaconUsage)
		return 2
	}
	var err error
	switch args[0] {
	case "--help", "-h", "help":
		fmt.Fprintln(out, beaconUsage)
		return 0
	case "status":
		err = beaconStatus(args[1:], out, stderr, describe)
	case "gpu":
		err = runGPU(args[1:], out, stderr)
	case "approve":
		return runBeaconApprove(args[1:], os.Stdin, out, stderr)
	case "upgrade":
		err = beaconUpgrade(context.Background(), args[1:], out, stderr, openBeaconUpgrade())
	case "submit", "cancel", "retry":
		err = beaconOperationCommand(args[0], args[1:], out, stderr)
	default:
		fmt.Fprintf(stderr, "unknown beacon command %q\n%s\n", args[0], beaconUsage)
		return 2
	}
	if err == nil || errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if errors.Is(err, errReleaseNotCompleted) {
		return 1
	}
	fmt.Fprintf(stderr, "beacon %s failed: %v\n", args[0], err)
	return 2
}

func beaconStatus(args []string, out, stderr io.Writer, describe func(context.Context, string, *ecs.DescribeServicesInput) (*ecs.DescribeServicesOutput, error)) error {
	f := flag.NewFlagSet("jaws beacon status", flag.ContinueOnError)
	f.SetOutput(stderr)
	service := f.String("service-arn", "", "long ECS service ARN of the deployed Beacon")
	project := f.String("project", "", "enrolled project of the operation")
	operationID := f.String("operation-id", "", "Beacon operation ID or legacy release ID")
	wait := f.Bool("wait", false, "follow a release until it ends or needs a person; exit 1 when it went wrong")
	waitFor := f.Duration("wait-for", 45*time.Minute, "how long to follow it")
	summary := f.String("summary", "", "Markdown file to append the result to")
	asJSON := f.Bool("json", false, "print Beacon's answer about a release as JSON")
	var flags beaconFlags
	flags.register(f)
	if err := f.Parse(args); err != nil {
		return err
	}
	var ecsStatus, operationStatus bool
	f.Visit(func(option *flag.Flag) {
		if option.Name == "service-arn" {
			ecsStatus = true
		} else {
			operationStatus = true
		}
	})
	if ecsStatus && operationStatus {
		return errors.New("use --service-arn or --project and --operation-id")
	}
	if operationStatus {
		if f.NArg() != 0 {
			return errors.New("beacon status takes no positional arguments")
		}
		switch {
		case !*wait && (*summary != "" || *waitFor != 45*time.Minute):
			return errors.New("--wait-for and --summary need --wait")
		case !*wait:
		case *asJSON:
			return errors.New("use --json or --wait")
		case *waitFor <= 0:
			return errors.New("--wait-for must be a positive duration")
		case !beaconLabel.MatchString(*project) || !beaconOperationID.MatchString(*operationID):
			return errors.New("--project and --operation-id must name one release")
		default:
			beacon, err := flags.connect()
			if err != nil {
				return err
			}
			return waitForRelease(beacon, *project, *operationID, *waitFor, *summary, out)
		}
		return runBeaconOperation("status", beaconOperationInput{project: *project, operationID: *operationID, beacon: flags, json: *asJSON}, out, stderr)
	}
	if f.NArg() != 0 || !beaconServiceARN.MatchString(*service) {
		return errors.New(beaconECSStatusUsage + " (requires a long ECS service ARN with cluster and service names)")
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
