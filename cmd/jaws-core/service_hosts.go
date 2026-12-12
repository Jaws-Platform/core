package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/provider/servicehost"
	"github.com/Jaws-Platform/core/internal/record"
)

const verifyHostsUsage = "usage: jaws-core service verify-hosts --platform FILE --bindings FILE"

type serviceHost struct {
	account, service, region, role, instance string
}

// Preserve case at the operator boundary, including the field names.
type hostFields map[string]string
type accountHosts map[string]hostFields // service name to its binding
type hostInventory map[string]map[string]accountHosts

func enrolledHosts(review config.ToolingReview, inventory hostInventory) ([]serviceHost, error) {
	targets, ok := inventory["targets"]
	if !ok || len(inventory) != 1 {
		return nil, errors.New("host bindings require a single targets object")
	}
	expected := map[string]map[string]bool{}
	for _, project := range review.Projects {
		for _, deploy := range project.Deployments {
			for _, stage := range deploy.Stages {
				if host, ok := targets[stage.AccountID][deploy.Service]; ok {
					if err := checkApplicationRegion(project.Region, host["region"]); err != nil {
						return nil, fmt.Errorf("host binding %s/%s: %w", stage.AccountID, deploy.Service, err)
					}
				}
				if expected[stage.AccountID] == nil {
					expected[stage.AccountID] = make(map[string]bool)
				}
				expected[stage.AccountID][deploy.Service] = true
			}
		}
	}
	accounts := slices.Sorted(maps.Keys(expected))
	if !slices.Equal(accounts, slices.Sorted(maps.Keys(targets))) {
		return nil, fmt.Errorf("host bindings must cover exactly the enrolled workload accounts %v", accounts)
	}
	var hosts []serviceHost
	type instanceKey struct{ account, region, instance string }
	owners := map[instanceKey]string{}
	for _, account := range accounts {
		services := slices.Sorted(maps.Keys(expected[account]))
		if !slices.Equal(services, slices.Sorted(maps.Keys(targets[account]))) {
			return nil, fmt.Errorf("host bindings for account %s must cover exactly the services %v", account, services)
		}
		for _, service := range services {
			fields := targets[account][service]
			if !slices.Equal(slices.Sorted(maps.Keys(fields)), []string{"inspect_role", "instance_id", "region"}) {
				return nil, fmt.Errorf("host binding %s/%s requires region, inspect_role and instance_id", account, service)
			}
			host := serviceHost{account, service, fields["region"], fields["inspect_role"], fields["instance_id"]}
			if err := servicehost.ValidateBinding(host.account, host.region, host.role, host.instance); err != nil {
				return nil, fmt.Errorf("host binding %s/%s: %w", account, service, err)
			}
			key := instanceKey{account, host.region, host.instance}
			if previous, ok := owners[key]; ok {
				return nil, fmt.Errorf("services %q and %q select the same dedicated host %s in %s/%s", previous, service, host.instance, account, host.region)
			}
			owners[key] = service
			hosts = append(hosts, host)
		}
	}
	return hosts, nil
}

type hostObserver interface {
	Verify(ctx context.Context, account, region, roleARN, instanceID string) (string, error)
}

type openHostObserver func(ctx context.Context, toolingAccount, region string) (hostObserver, error)

func verifyServiceHosts(ctx context.Context, args []string, out io.Writer) error {
	return inspectServiceHosts(ctx, args, out, func(ctx context.Context, account, region string) (hostObserver, error) {
		return servicehost.New(ctx, account, region)
	})
}

func inspectServiceHosts(ctx context.Context, args []string, out io.Writer, open openHostObserver) error {
	flags := flag.NewFlagSet("service verify-hosts", flag.ContinueOnError)
	flags.SetOutput(out)
	platform := flags.String("platform", "", "owner platform HCL entry file")
	bindings := flags.String("bindings", "", "owner host bindings JSON")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *platform == "" || *bindings == "" || flags.NArg() != 0 {
		return errors.New(verifyHostsUsage)
	}
	hub, err := loadWorkloadPlatform(*platform)
	if err != nil {
		return err
	}
	review, err := hub.ToolingEnrollment()
	if err != nil {
		return err
	}
	var inventory hostInventory
	if err := record.Read(*bindings, &inventory); err != nil {
		return fmt.Errorf("read service host bindings: %w", err)
	}
	hosts, err := enrolledHosts(review, inventory)
	if err != nil {
		return err
	}
	if len(hosts) == 0 {
		return errors.New("the platform must enroll at least one service host")
	}
	observer, err := open(ctx, review.ToolingAccount, hosts[0].region)
	if err != nil {
		return fmt.Errorf("verify tooling identity: %w", err)
	}
	var problems []error
	for _, host := range hosts {
		if ctx.Err() != nil {
			return errors.Join(append(problems, ctx.Err())...)
		}
		arn, err := observer.Verify(ctx, host.account, host.region, host.role, host.instance)
		if err != nil {
			problems = append(problems, fmt.Errorf("inspect %s/%s: %w", host.account, host.service, err))
			continue
		}
		fmt.Fprintf(out, "Observed %s on %s (running, Linux, SSM online)\n", host.service, arn)
	}
	if err := errors.Join(problems...); err != nil {
		return err
	}
	fmt.Fprintf(out, "Verified %d service hosts for policy %s. This observation grants no release or replacement authority.\n", len(hosts), review.PolicyRevision)
	return nil
}
