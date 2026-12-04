package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/provider/releasetooling"
	"github.com/Jaws-Platform/core/internal/record"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

//go:embed service-operator.schema.json
var serviceOperatorSchema []byte

const prepareUsage = "usage: jaws-core service prepare-tooling --platform FILE --operator FILE --out NEW_DIR"

func runService(args []string, out, stderr io.Writer) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprintln(out, prepareUsage)
		fmt.Fprintln(out, verifyHostsUsage)
		fmt.Fprintln(out, onboardingModuleUsage)
		fmt.Fprintln(out, prepareOnboardingUsage)
		fmt.Fprintln(out, onboardingPreflightUsage)
		fmt.Fprintln(out, mirrorWorkerUsage)
		return nil
	}
	if len(args) > 0 {
		ctx := context.Background()
		switch args[0] {
		case "verify-hosts":
			return verifyServiceHosts(ctx, args[1:], out)
		case "onboarding-module-digest":
			return onboardingModuleDigest(args[1:], out, stderr)
		case "prepare-onboarding":
			return prepareToolingOnboarding(ctx, args[1:], out, stderr, releasetooling.OnboardingSpec.VerifyWorkerMirror)
		case "onboarding-preflight":
			return preflightToolingOnboarding(ctx, args[1:], out, stderr, releasetooling.OnboardingSpec.Preflight)
		case "mirror-worker":
			return mirrorToolingWorker(ctx, args[1:], out, stderr, releasetooling.OnboardingSpec.EnsureWorkerMirror)
		}
	}
	if len(args) < 1 || args[0] != "prepare-tooling" {
		return errors.New(strings.Join([]string{prepareUsage, verifyHostsUsage, onboardingModuleUsage, prepareOnboardingUsage, onboardingPreflightUsage, mirrorWorkerUsage}, "\n"))
	}
	flags := flag.NewFlagSet("service prepare-tooling", flag.ContinueOnError)
	flags.SetOutput(stderr)
	platform := flags.String("platform", "", "platform HCL entry file")
	operator := flags.String("operator", "", "owner tooling settings JSON")
	dir := flags.String("out", "", "new private directory for the review and OpenTofu module")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *platform == "" || *operator == "" || *dir == "" || flags.NArg() != 0 {
		return errors.New(prepareUsage)
	}
	hub, err := config.LoadPlatform(*platform)
	if err != nil {
		return fmt.Errorf("validate platform for contract 0.7.0 tooling preparation: %w", err)
	}
	review, err := hub.ToolingEnrollment()
	if err != nil {
		return err
	}
	var variables map[string]any
	if err := record.Read(*operator, &variables); err != nil {
		return fmt.Errorf("read tooling operator settings: %w", err)
	}
	if err := validateServiceOperator(variables, review.Projects); err != nil {
		return err
	}
	variables["tooling_account"] = review.ToolingAccount
	if err := releasetooling.Prepare(*dir, variables, review); err != nil {
		return err
	}
	fmt.Fprintf(out, "Prepared release tooling for account %s and %d project worker(s) in %s. Installed identities remain unverified.\n", review.ToolingAccount, len(review.Projects), *dir)
	return nil
}

func validateServiceOperator(variables map[string]any, enrolled map[string]config.ReleaseProject) error {
	resource, err := jsonschema.UnmarshalJSON(bytes.NewReader(serviceOperatorSchema))
	if err != nil {
		return err
	}
	c := jsonschema.NewCompiler()
	const name = "service-operator.schema.json"
	if err := c.AddResource(name, resource); err != nil {
		return err
	}
	schema, err := c.Compile(name)
	if err != nil {
		return err
	}
	if err := schema.Validate(variables); err != nil {
		return fmt.Errorf("invalid tooling operator settings: %w", err)
	}

	// The schema fully validates public Beacon references. Private ECR also
	// needs a repository length check and a regional check for Lambda.
	for _, key := range []string{"beacon_image", "worker_image"} {
		host, path, _ := strings.Cut(variables[key].(string), "/")
		if host == "public.ecr.aws" {
			continue
		}
		repo, _, _ := strings.Cut(path, "@")
		if len(repo) < 2 || len(repo) > 256 {
			return fmt.Errorf("%s repository name must contain 2 to 256 characters", key)
		}
		imageRegion := strings.Split(host, ".")[3]
		region := variables["region"].(string)
		if key == "worker_image" && imageRegion != region {
			return errors.New("worker_image must use an ECR repository in the Lambda function's region")
		}
	}
	projects := variables["projects"].(map[string]any)
	expected := slices.Sorted(maps.Keys(enrolled))
	if !slices.Equal(expected, slices.Sorted(maps.Keys(projects))) {
		return fmt.Errorf("projects must bind exactly the enrolled release projects: %s", strings.Join(expected, ", "))
	}
	// IAM role names are account-wide and case-insensitive.
	beacon := strings.ToLower(variables["beacon_role_name"].(string))
	exec := strings.ToLower(variables["task_execution_role_name"].(string))
	if beacon == exec {
		return errors.New("Beacon and task execution require distinct role names")
	}
	roles := map[string]bool{beacon: true, exec: true}
	functions := map[string]bool{}
	for _, project := range expected {
		if len(project) > 2048 {
			return fmt.Errorf("project %q exceeds the 2048-byte DynamoDB partition key limit", project)
		}
		worker := projects[project].(map[string]any)
		if prefix := enrolled[project].NamePrefix; prefix != "" {
			for _, field := range []string{"function_name", "role_name"} {
				base, ok := strings.CutPrefix(worker[field].(string), prefix+"-")
				if !ok || base == "" {
					return fmt.Errorf("projects.%s.%s requires a name after the enrolled prefix %q", project, field, prefix+"-")
				}
			}
		}
		role := strings.ToLower(worker["role_name"].(string))
		function := worker["function_name"].(string)
		if roles[role] || functions[function] {
			return fmt.Errorf("projects.%s must have a distinct worker role and function name", project)
		}
		roles[role] = true
		functions[function] = true
	}
	return nil
}
