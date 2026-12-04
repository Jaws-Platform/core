// Package cloudfront verifies the configured route for a dedicated static site
// and refreshes its cache after publication. The platform operator controls
// distribution configuration and its viewer-request rewrite functions.
package cloudfront

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	cf "github.com/aws/aws-sdk-go-v2/service/cloudfront"
	"github.com/aws/aws-sdk-go-v2/service/cloudfront/types"
)

// Binding joins the authorized S3 site to the platform's CloudFront distribution.
type Binding struct {
	DistributionID, ExpectedOwner, URL, Bucket, Prefix, Region string
}

type controlPlane interface {
	GetDistribution(context.Context, *cf.GetDistributionInput, ...func(*cf.Options)) (*cf.GetDistributionOutput, error)
	CreateInvalidation(context.Context, *cf.CreateInvalidationInput, ...func(*cf.Options)) (*cf.CreateInvalidationOutput, error)
}

type Distribution struct {
	client  controlPlane
	binding Binding
}

// Verify checks the live distribution before the caller can publish to the origin.
func Verify(ctx context.Context, cfg aws.Config, binding Binding) (*Distribution, error) {
	d := &Distribution{client: cf.NewFromConfig(cfg), binding: binding}
	if err := d.verify(ctx); err != nil {
		return nil, err
	}
	return d, nil
}

func (d *Distribution) verify(ctx context.Context) error {
	b := d.binding
	u, err := url.Parse(b.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.Host != u.Hostname() || u.User != nil || (u.EscapedPath() != "" && u.EscapedPath() != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return errors.New("CloudFront site URL must identify an HTTPS site root")
	}
	if b.DistributionID == "" || b.ExpectedOwner == "" || b.Bucket == "" || b.Region == "" {
		return errors.New("CloudFront verification requires a distribution ID, bucket owner, bucket and region")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := d.client.GetDistribution(ctx, &cf.GetDistributionInput{Id: &b.DistributionID})
	if err != nil {
		return fmt.Errorf("inspect CloudFront distribution %s: %w", b.DistributionID, err)
	}
	if resp == nil || resp.Distribution == nil || resp.Distribution.DistributionConfig == nil {
		return errors.New("incomplete CloudFront distribution response")
	}
	dist := resp.Distribution
	partition, suffix := "aws", "amazonaws.com"
	if strings.HasPrefix(b.Region, "cn-") {
		partition, suffix = "aws-cn", "amazonaws.com.cn"
	}
	expectedARN := fmt.Sprintf("arn:%s:cloudfront::%s:distribution/%s", partition, b.ExpectedOwner, b.DistributionID)
	if aws.ToString(dist.ARN) != expectedARN || aws.ToString(dist.Id) != b.DistributionID {
		return errors.New("CloudFront distribution identity disagrees with the operator binding")
	}
	config := dist.DistributionConfig
	if !aws.ToBool(config.Enabled) || aws.ToString(dist.Status) != "Deployed" {
		return errors.New("CloudFront distribution must be enabled and deployed")
	}
	if config.Aliases == nil || aws.ToInt32(config.Aliases.Quantity) != 1 || len(config.Aliases.Items) != 1 || !strings.EqualFold(config.Aliases.Items[0], u.Hostname()) {
		return errors.New("CloudFront distribution must be dedicated to the bound site alias")
	}
	if aws.ToBool(config.Staging) || aws.ToString(config.ContinuousDeploymentPolicyId) != "" || config.TenantConfig != nil || (config.ConnectionMode != "" && config.ConnectionMode != types.ConnectionModeDirect) {
		return errors.New("CloudFront binding requires a single production distribution")
	}
	if config.CacheBehaviors != nil && (len(config.CacheBehaviors.Items) != 0 || aws.ToInt32(config.CacheBehaviors.Quantity) != 0) {
		return errors.New("CloudFront binding requires a single default cache behavior")
	}
	if config.OriginGroups != nil && (len(config.OriginGroups.Items) != 0 || aws.ToInt32(config.OriginGroups.Quantity) != 0) {
		return errors.New("CloudFront origin failover is unsupported for this site binding")
	}
	if config.Origins == nil || aws.ToInt32(config.Origins.Quantity) != 1 || len(config.Origins.Items) != 1 || config.DefaultCacheBehavior == nil {
		return errors.New("CloudFront binding requires a single origin and default cache behavior")
	}
	origin := config.Origins.Items[0]
	if aws.ToString(origin.Id) == "" || aws.ToString(origin.Id) != aws.ToString(config.DefaultCacheBehavior.TargetOriginId) {
		return errors.New("CloudFront default cache behavior must target the bound origin")
	}
	domain := b.Bucket + ".s3." + b.Region + "." + suffix
	originPath := ""
	if b.Prefix != "" {
		originPath = "/" + strings.TrimSuffix(b.Prefix, "/")
	}
	if !strings.EqualFold(aws.ToString(origin.DomainName), domain) || aws.ToString(origin.OriginPath) != originPath || origin.CustomOriginConfig != nil || origin.VpcOriginConfig != nil {
		return fmt.Errorf("CloudFront origin must match %s%s", domain, originPath)
	}
	if lambdas := config.DefaultCacheBehavior.LambdaFunctionAssociations; lambdas != nil && (aws.ToInt32(lambdas.Quantity) != 0 || len(lambdas.Items) != 0) {
		return errors.New("CloudFront Lambda@Edge associations are unsupported for this site binding")
	}
	// The operator must trust any installed CloudFront Functions (including the
	// V1 index.html rewrite). Checking a configured origin does not audit custom
	// edge code or ensure that bad operator configuration cannot redirect traffic.
	return nil
}

type Invalidation struct{ ID, Status string }

// Refresh submits one wildcard invalidation. Reusing the plan ID after a lost
// response returns the same invalidation. The returned status is CloudFront's
// current state; this bounded call does not wait for propagation.
func (d *Distribution) Refresh(ctx context.Context, planID string) (Invalidation, error) {
	if planID == "" {
		return Invalidation{}, errors.New("CloudFront refresh requires the saved plan ID")
	}
	if err := d.verify(ctx); err != nil {
		return Invalidation{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	reference := "jaws-core-" + planID
	resp, err := d.client.CreateInvalidation(ctx, &cf.CreateInvalidationInput{
		DistributionId:    &d.binding.DistributionID,
		InvalidationBatch: &types.InvalidationBatch{CallerReference: &reference, Paths: &types.Paths{Quantity: aws.Int32(1), Items: []string{"/*"}}},
	})
	if err != nil {
		return Invalidation{}, fmt.Errorf("refresh CloudFront distribution %s: %w", d.binding.DistributionID, err)
	}
	if resp == nil || resp.Invalidation == nil {
		return Invalidation{}, errors.New("missing CloudFront invalidation receipt")
	}
	i := resp.Invalidation
	batch := i.InvalidationBatch
	if aws.ToString(i.Id) == "" || batch == nil || aws.ToString(batch.CallerReference) != reference || batch.Paths == nil || aws.ToInt32(batch.Paths.Quantity) != 1 || len(batch.Paths.Items) != 1 || batch.Paths.Items[0] != "/*" {
		return Invalidation{}, errors.New("CloudFront invalidation receipt disagrees with the saved plan")
	}
	status := aws.ToString(i.Status)
	if status != "InProgress" && status != "Completed" {
		return Invalidation{}, fmt.Errorf("unexpected CloudFront invalidation status %q", status)
	}
	return Invalidation{ID: *i.Id, Status: status}, nil
}
