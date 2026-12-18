// Command jaws runs JAWS Core and Beacon operator commands. The jaws-core
// invocation keeps the original Core command interface.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/imagecheck"
	"github.com/Jaws-Platform/core/internal/provider/local"
	"github.com/Jaws-Platform/core/internal/workload/site"
)

type targetOpener func(target, artifact, plan string, publish bool) (site.Target, error)

// Only workload destinations inherit placement. State and tooling can live in
// another region, and standalone projects retain their operator-selected region.
func checkApplicationRegion(expected, actual string) error {
	if expected != "" && actual != expected {
		return fmt.Errorf("protected target region %q differs from application region %q", actual, expected)
	}
	return nil
}

type options struct {
	platform, project, repository, deployment, artifact, target, inventory, plan, s3Binding string
	resume                                                                                  bool
}

const platformHelp = "trusted owner HCL file or repository root"
const projectHelp = "project HCL file or repository root"
const validateUsage = "usage: jaws-core validate --platform FILE|DIR [--project FILE|DIR ... | --print]\nSupply a trusted owner file or directory. Project defaults to the current directory unless --print is set."

func validate(args []string, out, stderr io.Writer) error {
	var path string
	var projects []string
	var print bool
	for i := 0; i < len(args); {
		name, value, inline := strings.Cut(args[i], "=")
		switch name {
		case "--print":
			if inline {
				return errors.New("--print takes no value")
			}
			print = true
			i++
		case "--platform":
			if path != "" || inline && value == "" {
				return errors.New("--platform requires one trusted path")
			}
			if inline {
				path = value
				i++
				continue
			}
			if i+1 >= len(args) || args[i+1] == "" {
				return errors.New("--platform requires a path")
			}
			path = args[i+1]
			i += 2
		case "--project":
			i++
			start := i
			if inline {
				if value == "" {
					return errors.New("--project requires a path")
				}
				projects = append(projects, value)
			}
			for i < len(args) && !strings.HasPrefix(args[i], "-") {
				projects = append(projects, args[i])
				i++
			}
			if !inline && i == start {
				return errors.New("--project requires one or more paths")
			}
		default:
			return fmt.Errorf("unexpected validate argument %q", args[i])
		}
	}
	if path == "" || len(projects) > 0 && print {
		return errors.New(validateUsage)
	}
	if !print && len(projects) == 0 {
		projects = []string{"."}
	}
	hub, err := config.ReviewPlatform(path, func(err error) {
		fmt.Fprintf(stderr, "contract upgrade warning: %v\n", err)
	})
	if err != nil {
		return err
	}
	if err := hub.BindManagement(os.Getenv("JAWS_VERIFIED_MANAGEMENT_ACCOUNT_ID")); err != nil {
		return err
	}
	if print {
		raw, err := hub.Normalized()
		if err != nil {
			return err
		}
		_, err = out.Write(raw)
		return err
	}
	for _, alias := range slices.Sorted(maps.Keys(hub.ApplicationsByAccount)) {
		if apps := hub.ApplicationsByAccount[alias]; len(apps) > 1 {
			fmt.Fprintf(out, "shared account %s: %s\n", alias, strings.Join(apps, ", "))
		}
	}
	reviewed, err := hub.Review(projects)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(reviewed)) {
		p := reviewed[name]
		var summary []string
		for _, op := range slices.Sorted(maps.Keys(p.Deployment)) {
			deployment := p.Deployment[op]
			line := "deployment " + op + " -> " + deployment.Pipeline
			if deployment.Service != "" {
				var route []string
				for _, stage := range hub.Pipelines[deployment.Pipeline].Stages {
					route = append(route, stage.Target)
				}
				line += " (service " + deployment.Service + ", route " + strings.Join(route, " -> ") + ")"
			}
			summary = append(summary, line)
		}
		for _, op := range slices.Sorted(maps.Keys(p.Job)) {
			summary = append(summary, "job "+op+" -> "+p.Job[op].Pipeline)
		}
		for _, name := range slices.Sorted(maps.Keys(p.Resource)) {
			summary = append(summary, "resource "+name+" -> "+p.Resource[name].Uses)
		}
		if len(summary) == 0 {
			summary = []string{"no delegated operations"}
		}
		if entry := hub.Projects[name]; entry.Application != "" {
			summary = append(summary, "application "+entry.Application)
			if region := hub.ProjectRegion(name); region != "" {
				summary = append(summary, "application region "+region)
			} else {
				summary = append(summary, "operator placement")
			}
			for _, stage := range entry.Targets {
				summary = append(summary, stage+" -> "+entry.Environments[stage])
			}
		}
		fmt.Fprintf(out, "%s: %s\n", name, strings.Join(summary, ", "))
		printPipelines(out, hub, p)
	}
	return nil
}

func siteOptions(command string, args []string, stderr io.Writer) (options, error) {
	var o options
	f := flag.NewFlagSet(command, flag.ContinueOnError)
	f.SetOutput(stderr)
	f.StringVar(&o.platform, "platform", "", platformHelp)
	f.StringVar(&o.project, "project", ".", projectHelp)
	f.StringVar(&o.repository, "repository", "", "full HTTPS repository URL from the platform project block")
	f.StringVar(&o.deployment, "deployment", "", "project deployment label")
	f.StringVar(&o.deployment, "workflow", "", "alias for --deployment")
	f.StringVar(&o.artifact, "artifact", "", "build artifact root")
	f.StringVar(&o.target, "target", "", "existing local site directory")
	f.StringVar(&o.plan, "plan", "", "reviewed plan file in the operator workspace")
	f.StringVar(&o.s3Binding, "s3-binding", "", "operator-owned S3 site binding")
	if command == "preview" {
		f.StringVar(&o.inventory, "inventory", "", "destination inventory JSON")
	} else {
		f.BoolVar(&o.resume, "resume", false, "resume this reviewed plan")
	}
	if err := f.Parse(args); err != nil {
		return o, err
	}
	if f.NArg() != 0 {
		return o, fmt.Errorf("unexpected positional arguments %q", f.Args())
	}
	if o.platform == "" || o.project == "" || o.repository == "" || o.deployment == "" || o.artifact == "" {
		return o, errors.New("supply --platform, --repository, --deployment and --artifact")
	}
	sources := 0
	for _, source := range []string{o.target, o.inventory, o.s3Binding} {
		if source != "" {
			sources++
		}
	}
	if sources != 1 {
		return o, errors.New("select exactly one destination with --inventory, --target or --s3-binding")
	}
	if o.inventory != "" && o.plan != "" {
		return o, errors.New("inventory previews cannot save a publish plan")
	}
	if (o.target != "" || command == "publish") && o.plan == "" {
		return o, errors.New("supply --plan for this destination and operation")
	}
	return o, nil
}

func runSite(command string, o options, out io.Writer, openTarget targetOpener) (int, error) {
	hub, err := loadWorkloadPlatform(o.platform)
	if err != nil {
		return 2, err
	}
	proj, err := hub.LoadProject(o.project, o.repository)
	if err != nil {
		return 2, err
	}
	b, err := hub.ResolveSite(proj, o.deployment)
	if err != nil {
		return 2, err
	}
	if b.ManagedAccount != "" && (o.s3Binding == "" || o.plan == "") {
		return 2, errors.New("managed hosting requires its verified --s3-binding and --plan")
	}
	if b.Private && (o.s3Binding == "" || o.plan == "") {
		return 2, errors.New("private-site requires an operator-owned --s3-binding and --plan")
	}
	build, err := local.OpenBuild(o.artifact, b.Directory)
	if err != nil {
		return 2, err
	}
	defer build.Close()
	req := site.Request{Binding: b, Deployment: o.deployment, Repository: o.repository}
	if o.s3Binding != "" {
		return runS3(command, o, req, build, hub, out)
	}
	var preview site.Preview
	location := ""
	if o.target != "" {
		ctx := context.Background()
		target, err := openTarget(o.target, o.artifact, o.plan, command == "publish")
		if err != nil {
			return 2, err
		}
		defer target.Close()
		identity := target.Identity()
		location = identity.Location
		var tracked *site.Ownership
		if len(b.Paths) > 0 {
			store, err := local.OpenOwnershipStore(identity, o.artifact, o.plan)
			if err != nil {
				return 2, err
			}
			tracked = &site.Ownership{Store: store, Target: site.OwnershipTarget{Local: &identity}}
		}
		if command == "publish" {
			count, err := site.Publish(ctx, req, build, target, tracked, o.plan, o.resume)
			if err != nil {
				return 2, err
			}
			fmt.Fprintf(out, "Verified local publication of %s/%s: %d file(s) changed\n", b.Project, o.deployment, count)
			return 0, nil
		}
		result, err := site.PreviewTarget(ctx, req, build, target, tracked, o.plan)
		if err != nil {
			return 2, err
		}
		preview = result
	} else {
		result, err := site.PreviewInventory(req, build, o.inventory)
		if err != nil {
			return 2, err
		}
		preview = result
	}
	return showPreview(out, preview, "Local", b, o.deployment, location)
}

func showPreview(out io.Writer, preview site.Preview, label string, b config.SiteBinding, deployment, location string) (int, error) {
	fmt.Fprintf(out, "%s preview of %s/%s at %s (%s)", label, b.Project, deployment, b.URL, b.Site)
	if location != "" {
		fmt.Fprintf(out, " in %s", location)
	}
	fmt.Fprintln(out)
	for _, c := range preview.Changes {
		fmt.Fprintf(out, "%s\t%s\n", c.Action, c.Key)
	}
	if preview.Blocked {
		if len(b.Paths) == 0 {
			fmt.Fprintln(out, "Blocked: the build contains keys outside the publisher's ownership.")
		} else {
			fmt.Fprintln(out, "Blocked: a file is outside the publisher's ownership, has no previous ownership record, or has changed since that record.")
		}
		return 1, nil
	}
	if preview.Removals {
		fmt.Fprintln(out, "Review proposed removals. These publisher-owned files are absent from the build.")
	}
	return 0, nil
}

func run(args []string, out, stderr io.Writer, openTarget targetOpener) int {
	usage := "usage: jaws-core {validate|template|enrollment|inputs|check|job|preview|publish|mirror|bucket|hosting|image|service|workforce|contacts} [options]"
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	command := args[0]
	var err error
	code := 0
	switch command {
	case "--version", "version":
		return runVersion(args[1:], out, stderr)
	case "--help", "-h", "help":
		printHelp(out, usage)
	case "validate":
		if len(args) == 2 && (args[1] == "--help" || args[1] == "-h") {
			fmt.Fprintln(out, validateUsage)
			return 0
		}
		err = validate(args[1:], out, stderr)
	case "template":
		err = runTemplate(args[1:], out)
	case "enrollment":
		err = runEnrollment(args[1:], out)
	case "inputs":
		err = runInputs(args[1:], out)
	case "check":
		code, err = runCheck(args[1:], out, imagecheck.CLI)
	case "job":
		err = runJob(args[1:], out, stderr)
	case "contacts":
		err = runContacts(context.Background(), args[1:], out, stderr, observeContacts)
	case "workforce":
		err = runWorkforce(context.Background(), args[1:], out, stderr, observeWorkforce)
	case "service":
		err = runService(args[1:], out, stderr)
	case "mirror":
		err = runMirror(context.Background(), args[1:], out, stderr)
	case "bucket":
		err = runBucket(context.Background(), args[1:], out, stderr, openBucketProviders)
	case "hosting":
		err = runHosting(context.Background(), args[1:], out, stderr, openHosting)
	case "image":
		err = runImage(context.Background(), args[1:], out, stderr, openImages)
	case "preview", "publish":
		var o options
		o, err = siteOptions(command, args[1:], stderr)
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		if err == nil {
			code, err = runSite(command, o, out, openTarget)
		}
	default:
		err = errors.New(usage)
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s rejected: %v\n", command, err)
		return 2
	}
	return code
}

func main() {
	args := os.Args[1:]
	if filepath.Base(os.Args[0]) == "jaws" {
		os.Exit(runJAWS(args, os.Stdout, os.Stderr))
	}
	os.Exit(run(args, os.Stdout, os.Stderr, local.OpenTarget))
}

func runJAWS(args []string, out, stderr io.Writer) int {
	const usage = `Usage: jaws <group> <subcommand> [options]

Groups:
  core       Validate declarations, preview or publish sites and mirrors, and manage infrastructure
  beacon     Submit, inspect, and cancel operations, or inspect a deployed Beacon service
  configure  Save the Beacon address and AWS profile that jaws beacon uses

Run jaws <group> --help for group commands.`
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	switch args[0] {
	case "--version", "version":
		return runVersion(args[1:], out, stderr)
	case "--help", "-h", "help":
		printHelp(out, usage)
		return 0
	case "core":
		return run(args[1:], out, stderr, local.OpenTarget)
	case "beacon":
		return runBeacon(args[1:], out, stderr, describeBeacon)
	case "configure":
		return runConfigure(args[1:], os.Stdin, out, stderr)
	default:
		fmt.Fprintf(stderr, "unknown command group %q\n%s\n", args[0], usage)
		return 2
	}
}

func loadWorkloadPlatform(path string) (*config.Platform, error) {
	p, err := config.LoadPlatform(path)
	if err != nil {
		return nil, err
	}
	if err = p.BindManagement(os.Getenv("JAWS_VERIFIED_MANAGEMENT_ACCOUNT_ID")); err != nil {
		return nil, err
	}
	return p, nil
}
