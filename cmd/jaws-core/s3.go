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

func runS3(command string, o options, logical config.SiteBinding, build site.Build, out io.Writer) (int, error) {
	ctx := context.Background()
	if o.plan == "" {
		observation, location, err := s3.Observe(ctx, o.s3Binding, logical)
		if err != nil {
			return 2, err
		}
		preview, err := site.PreviewObservation(logical, build, observation)
		if err != nil {
			return 2, err
		}
		return showPreview(out, preview, "S3", logical, o.deployment, location)
	}
	if err := local.CheckPlanLocation(o.plan, o.artifact); err != nil {
		return 2, err
	}
	dest, err := s3.ReadBinding(o.s3Binding, logical)
	if err != nil {
		return 2, err
	}
	if dest.DistributionID == "" {
		return 2, fmt.Errorf("a reviewed S3 publish plan requires distribution_id in the operator binding")
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(dest.Region))
	if err != nil {
		return 2, err
	}
	dist, err := cloudfront.Verify(ctx, cfg, cloudfront.Binding{DistributionID: dest.DistributionID, ExpectedOwner: dest.Owner, URL: logical.URL, Bucket: dest.Bucket, Prefix: dest.Prefix, Region: dest.Region})
	if err != nil {
		return 2, err
	}
	target := s3.NewTarget(cfg, dest, logical)
	req := site.Request{Binding: logical, Deployment: o.deployment, Repository: o.repository}
	if command == "preview" {
		preview, err := site.PlanS3(ctx, req, build, dest, target, o.plan)
		if err != nil {
			return 2, err
		}
		return showPreview(out, preview, "S3", logical, o.deployment, "s3://"+dest.Bucket+"/"+dest.Prefix)
	}
	result, err := site.PublishS3(ctx, req, build, dest, target, o.plan, o.resume)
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
	return 0, nil
}
