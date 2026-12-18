package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/Jaws-Platform/core/internal/config"
	awsworkforce "github.com/Jaws-Platform/core/internal/provider/workforce"
	"github.com/Jaws-Platform/core/internal/record"
	"github.com/Jaws-Platform/core/internal/workload/workforce"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
)

type workforceObserver func(context.Context, string, workforce.Binding, config.WorkforcePolicy) (workforce.Snapshot, error)

func runWorkforce(ctx context.Context, args []string, out, stderr io.Writer, observe workforceObserver) error {
	const usage = "usage: jaws-core workforce preview --platform FILE|DIR --owner-binding FILE --reader-aws-profile NAME [--expect-observation SHA256]"
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "help", "--help", "-h":
		fmt.Fprintln(out, usage)
		return nil
	case "preview":
	default:
		return errors.New(usage)
	}
	f := flag.NewFlagSet("workforce preview", flag.ContinueOnError)
	f.SetOutput(stderr)
	f.Usage = func() { fmt.Fprintln(stderr, usage); f.PrintDefaults() }
	platform := f.String("platform", "", platformHelp)
	path := f.String("owner-binding", "", "protected owner binding and ownership JSON")
	reader := f.String("reader-aws-profile", "", "explicit AWS profile for the bound read-only owner role")
	expected := f.String("expect-observation", "", "require the same AWS observation as a previous preview")
	if err := renamedFlag(args[1:], readerProfile); err != nil {
		return err
	}
	if err := f.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 || *platform == "" || *path == "" || *reader == "" {
		return errors.New(usage)
	}
	var binding workforce.Binding
	if err := record.Read(*path, &binding); err != nil {
		return fmt.Errorf("read protected workforce binding: %w", err)
	}
	if err := binding.Validate(); err != nil {
		return err
	}
	policy, err := config.LoadPlatform(*platform)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	actual, err := observe(ctx, *reader, binding, policy.WorkforcePolicy)
	if err != nil {
		return err
	}
	report, err := workforce.Preview(policy.WorkforcePolicy, policy.PolicyRevision, binding, actual, *expected)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(report)
}

func observeWorkforce(ctx context.Context, profile string, binding workforce.Binding, policy config.WorkforcePolicy) (workforce.Snapshot, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithSharedConfigProfile(profile), awsconfig.WithRegion(binding.Region))
	if err != nil {
		return workforce.Snapshot{}, fmt.Errorf("load workforce preview AWS profile: %w", err)
	}
	// Only use the SDK's AWS service endpoints for this private observation.
	cfg.BaseEndpoint = nil
	cfg.ConfigSources = nil
	return awsworkforce.Observe(ctx, cfg, binding, policy)
}
