package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws/arn"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"

	"github.com/Jaws-Platform/core/internal/provider/beaconinstall"
	"github.com/Jaws-Platform/core/internal/workload/beaconupgrade"
)

const beaconUpgradeUsage = `usage: jaws beacon upgrade preview --service-arn ARN --plan NEW_FILE [--release TAG]
       jaws beacon upgrade apply --plan FILE --plan-sha256 DIGEST [--allow-unclean-shutdown]`

// beaconInstallation is the deployed service an upgrade works on.
type beaconInstallation struct {
	account, region, name string
	runtime               beaconupgrade.Runtime
	registry              beaconupgrade.Registry
}

type beaconUpgradeProviders struct {
	resolve func(ctx context.Context, tag string) (beaconupgrade.Release, error)
	open    func(ctx context.Context, service arn.ARN, log func(string, ...any)) (beaconInstallation, error)
}

func openBeaconUpgrade() beaconUpgradeProviders {
	github := beaconinstall.NewGitHub()
	return beaconUpgradeProviders{resolve: github.Resolve, open: func(ctx context.Context, service arn.ARN, log func(string, ...any)) (beaconInstallation, error) {
		source, err := beaconImageSource(github, os.Getenv(beaconinstall.PublicRegistryVariable), log)
		if err != nil {
			return beaconInstallation{}, err
		}
		cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(service.Region))
		if err != nil {
			return beaconInstallation{}, fmt.Errorf("load AWS configuration: %w", err)
		}
		account, err := beaconinstall.Caller(ctx, cfg)
		if err != nil {
			return beaconInstallation{}, err
		}
		if account != service.AccountID {
			return beaconInstallation{}, fmt.Errorf("the AWS credentials are for account %s, and the Beacon service is in %s", account, service.AccountID)
		}
		cluster, name, _ := strings.Cut(strings.TrimPrefix(service.Resource, "service/"), "/")
		runtime, err := beaconinstall.Open(ctx, cfg, account, cluster, name)
		if err != nil {
			return beaconInstallation{}, err
		}
		return beaconInstallation{account, service.Region, runtime.Installation, runtime, beaconinstall.NewRegistry(cfg, account, source, log)}, nil
	}}
}

// beaconImageSource reads images from JAWS's ECR Public registry when one is
// named, falling back to the release archives, and from the archives otherwise.
func beaconImageSource(github *beaconinstall.GitHub, registry string, log func(string, ...any)) (interface {
	Fetch(context.Context, string, beaconupgrade.Archive) (string, error)
}, error) {
	if registry == "" {
		return github, nil
	}
	public, err := beaconinstall.NewPublic(registry)
	if err != nil {
		return nil, err
	}
	return beaconinstall.Fallback{First: public, Second: github, Log: log}, nil
}

func beaconUpgrade(ctx context.Context, args []string, out, stderr io.Writer, providers beaconUpgradeProviders) error {
	if len(args) == 0 || (args[0] != "preview" && args[0] != "apply") {
		return errors.New(beaconUpgradeUsage)
	}
	apply := args[0] == "apply"
	f := flag.NewFlagSet("jaws beacon upgrade "+args[0], flag.ContinueOnError)
	f.SetOutput(stderr)
	path := f.String("plan", "", "upgrade plan file")
	var service, tag, digest string
	var unclean bool
	if apply {
		f.StringVar(&digest, "plan-sha256", "", "SHA-256 of the plan, as the preview printed it")
		f.BoolVar(&unclean, "allow-unclean-shutdown", false, "continue when the earlier PostgreSQL did not prove a clean stop")
	} else {
		f.StringVar(&service, "service-arn", "", "long ECS service ARN of the deployed Beacon")
		f.StringVar(&tag, "release", "", "Beacon release tag (default: the latest release)")
	}
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if f.NArg() != 0 || *path == "" || (apply && digest == "") || (!apply && !beaconServiceARN.MatchString(service)) {
		return errors.New(beaconUpgradeUsage)
	}
	log := func(format string, args ...any) { fmt.Fprintf(out, format+"\n", args...) }
	if !apply {
		release, err := providers.resolve(ctx, tag)
		if err != nil {
			return err
		}
		parsed, _ := arn.Parse(service)
		installed, err := providers.open(ctx, parsed, log)
		if err != nil {
			return err
		}
		plan, err := beaconupgrade.Preview(ctx, beaconupgrade.Plan{Service: service, Account: installed.account, Region: installed.region,
			Installation: installed.name, Release: release}, installed.runtime, *path)
		if err != nil {
			return err
		}
		saved, err := os.Open(*path)
		if err != nil {
			return err
		}
		defer saved.Close()
		digest, err := beaconupgrade.Digest(saved)
		if err != nil {
			return err
		}
		log("Beacon upgrade to %s for installation %s (account %s, %s)", release.Tag, plan.Installation, plan.Account, plan.Region)
		for _, component := range beaconupgrade.Components {
			log("  %-8s %s\n        -> %s", component, plan.Current.Images[component], plan.Target[component])
		}
		log("  writer   %s on %s", plan.Current.Task, plan.Current.Definition)
		log("\nNothing changed. Applying copies the images, then stops Beacon for a few minutes while the writer moves.")
		log("If the new task does not become healthy, the apply returns to the current images.")
		log("\n  jaws beacon upgrade apply --plan %s --plan-sha256 %s", *path, digest)
		return nil
	}
	plan, err := beaconupgrade.Read(*path, digest)
	if err != nil {
		return err
	}
	parsed, err := arn.Parse(plan.Service)
	if err != nil {
		return err
	}
	installed, err := providers.open(ctx, parsed, log)
	if err != nil {
		return err
	}
	if installed.account != plan.Account || installed.region != plan.Region || installed.name != plan.Installation {
		return errors.New("the plan is for a different installation")
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	err = beaconupgrade.Apply(ctx, plan, installed.runtime, installed.registry, beaconupgrade.Options{AllowUncleanShutdown: unclean, Log: log})
	if err != nil {
		return err
	}
	log("\nRecord these images in the installation's Tooling variables so its next plan matches:")
	for _, component := range beaconupgrade.Components {
		log("  %-8s %s", component, plan.Target[component])
	}
	log("To return to the earlier version, preview and apply an upgrade to its release tag.")
	return nil
}
