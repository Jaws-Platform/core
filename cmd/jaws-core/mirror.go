package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/provider/gitblobs"
	"github.com/Jaws-Platform/core/internal/provider/local"
	"github.com/Jaws-Platform/core/internal/provider/s3"
	"github.com/Jaws-Platform/core/internal/workload/mirror"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
)

func runMirror(ctx context.Context, args []string, out, stderr io.Writer) error {
	const usage = "usage: jaws-core mirror {preview|apply} [options]"
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprintln(out, usage)
		return nil
	}
	if len(args) == 0 || (args[0] != "preview" && args[0] != "apply") {
		return errors.New(usage)
	}
	flags := flag.NewFlagSet("mirror "+args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	platform := flags.String("platform", "", "owner platform HCL file")
	project := flags.String("project", "", "reviewed project HCL file")
	repository := flags.String("repository", "", "full enrolled HTTPS repository URL")
	job := flags.String("job", "", "enrolled mirror job label")
	source := flags.String("source", "", "trusted checkout of the enrolled repository")
	commit := flags.String("commit", "", "full source commit ID")
	binding := flags.String("s3-binding", "", "owner mirror S3 binding file")
	plan := flags.String("plan", "", "reviewed plan file outside the source checkout")
	var digest string
	var resume bool
	apply := args[0] == "apply"
	if apply {
		flags.StringVar(&digest, "plan-sha256", "", "approved SHA-256 of the saved plan")
		flags.BoolVar(&resume, "resume", false, "resume an interrupted apply of this exact plan")
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || *platform == "" || *project == "" || *repository == "" || *job == "" || *source == "" || *commit == "" || *binding == "" || *plan == "" || (apply && digest == "") {
		return fmt.Errorf("supply --platform, --project, --repository, --job, --source, --commit, --s3-binding and --plan, plus --plan-sha256 for apply")
	}
	if err := local.CheckRecordLocation(*plan, "plan", *source); err != nil {
		return err
	}
	hub, err := config.LoadPlatform(*platform)
	if err != nil {
		return err
	}
	proj, err := hub.LoadProject(*project, *repository)
	if err != nil {
		return err
	}
	logical, err := hub.ResolveMirror(proj, *job)
	if err != nil {
		return err
	}
	dest, err := s3.ReadMirrorBinding(*binding, logical.Destination)
	if err != nil {
		return err
	}
	if err := hub.CheckProjectTarget(proj.Name, dest.Owner, dest.Region); err != nil {
		return err
	}
	files, err := gitblobs.Open(ctx, *source, *commit, logical.Paths)
	if err != nil {
		return err
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(dest.Region))
	if err != nil {
		return err
	}
	request := mirror.Request{Binding: logical, Commit: *commit, Destination: dest}
	target := s3.NewMirrorTarget(cfg, dest, logical.Paths)
	if apply {
		changed, err := mirror.ApplyS3(ctx, request, files, target, *plan, digest, resume)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Verified mirror %s/%s at %s: %d file(s) changed, 0 removals\n", logical.Project, logical.Job, *commit, changed)
		return nil
	}
	preview, err := mirror.PreviewS3(ctx, request, files, target, *plan)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Mirror preview of %s/%s at %s: %d add, %d update, %d unchanged, %d retained within selected paths, 0 removals\n",
		logical.Project, logical.Job, *commit, preview.Added, preview.Updated, preview.Unchanged, preview.Retained)
	return nil
}
