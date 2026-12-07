package main

import (
	"context"
	"fmt"
	"io"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/provider/cloudfront"
	"github.com/Jaws-Platform/core/internal/provider/local"
	"github.com/Jaws-Platform/core/internal/provider/s3"
	"github.com/Jaws-Platform/core/internal/workload/site"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
)

func runS3(command string, o options, req site.Request, build site.Build, hub *config.Platform, out io.Writer) (int, error) {
	ctx := context.Background()
	logical := req.Binding
	binding, err := s3.ReadBinding(o.s3Binding, logical)
	if err != nil {
		return 2, err
	}
	dest := binding.Destination
	if err := hub.CheckProjectTarget(logical.Project, dest.Owner, dest.Region); err != nil {
		return 2, err
	}
	if o.plan != "" {
		if err := local.CheckRecordLocation(o.plan, "plan", o.artifact); err != nil {
			return 2, err
		}
		if dest.DistributionID == "" {
			return 2, fmt.Errorf("a reviewed S3 publish plan requires distribution_id in the operator binding")
		}
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(dest.Region))
	if err != nil {
		return 2, err
	}
	var tracked *site.Ownership
	if binding.Ownership != nil {
		store, err := s3.OpenOwnershipStore(ctx, cfg, *binding.Ownership)
		if err != nil {
			return 2, err
		}
		// Edge reviews can be updated while the same publisher retains the origin.
		origin := dest
		origin.PrivateEdgeETag = ""
		tracked = &site.Ownership{Store: store, Target: site.OwnershipTarget{S3: &origin}}
	}
	location := "s3://" + dest.Bucket + "/" + dest.Prefix
	if o.plan == "" {
		preview, err := site.PreviewObservation(ctx, req, build, tracked, func(keys []string) (site.Observation, error) {
			return s3.Observe(ctx, cfg, dest, keys)
		})
		if err != nil {
			return 2, err
		}
		return showPreview(out, preview, "S3", logical, o.deployment, location)
	}
	dist, err := cloudfront.Verify(ctx, cfg, cloudfront.Binding{
		DistributionID: dest.DistributionID, ExpectedOwner: dest.Owner, URL: logical.URL,
		Bucket: dest.Bucket, Prefix: dest.Prefix, Region: dest.Region,
		PrivateEdgeETag: dest.PrivateEdgeETag, MirrorRoutes: logical.Mirrors, RequireOAC: logical.ManagedAccount != "",
	})
	if err != nil {
		return 2, err
	}
	target := s3.NewTarget(cfg, dest)
	if command == "preview" {
		preview, err := site.PlanS3(ctx, req, build, dest, target, tracked, o.plan)
		if err != nil {
			return 2, err
		}
		return showPreview(out, preview, "S3", logical, o.deployment, location)
	}
	result, err := site.PublishS3(ctx, req, build, dest, target, tracked, o.plan, o.resume)
	if err != nil {
		return 2, err
	}
	fmt.Fprintf(out, "Verified S3 origin for %s/%s: %d file(s) changed in this invocation\n", logical.Project, o.deployment, result.Changed)
	if result.RefreshID != "" {
		refresh, err := dist.Refresh(ctx, result.RefreshID)
		if err != nil {
			return 2, fmt.Errorf("origin verified, cache refresh unconfirmed: %w; retry the same plan with --resume", err)
		}
		fmt.Fprintf(out, "CloudFront distribution %s, invalidation %s: %s\n", dest.DistributionID, refresh.ID, refresh.Status)
	}
	if err := result.RecordOwnership(ctx); err != nil {
		return 2, err
	}
	return 0, nil
}
