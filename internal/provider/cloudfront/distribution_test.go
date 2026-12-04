package cloudfront

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	cf "github.com/aws/aws-sdk-go-v2/service/cloudfront"
	"github.com/aws/aws-sdk-go-v2/service/cloudfront/types"
)

var bound = Binding{
	DistributionID: "EXAMPLE123", ExpectedOwner: "123456789012", URL: "https://docs.example.com/",
	Bucket: "example-sites", Prefix: "prod/", Region: "us-east-1",
}

func deployed() *types.Distribution {
	return &types.Distribution{
		Id: aws.String(bound.DistributionID), ARN: aws.String("arn:aws:cloudfront::123456789012:distribution/EXAMPLE123"), Status: aws.String("Deployed"),
		DistributionConfig: &types.DistributionConfig{
			Enabled: aws.Bool(true), Aliases: &types.Aliases{Quantity: aws.Int32(1), Items: []string{"docs.example.com"}},
			Origins: &types.Origins{Quantity: aws.Int32(1), Items: []types.Origin{{
				Id: aws.String("docs"), DomainName: aws.String("example-sites.s3.us-east-1.amazonaws.com"), OriginPath: aws.String("/prod"),
				OriginAccessControlId: aws.String("EXAMPLEOAC"), S3OriginConfig: &types.S3OriginConfig{OriginAccessIdentity: aws.String("")},
			}}},
			DefaultCacheBehavior: &types.DefaultCacheBehavior{TargetOriginId: aws.String("docs"),
				FunctionAssociations: &types.FunctionAssociations{Quantity: aws.Int32(1), Items: []types.FunctionAssociation{{EventType: types.EventTypeViewerRequest, FunctionARN: aws.String("arn:aws:cloudfront::123456789012:function/docs-rewrite")}}},
			},
		},
	}
}

type edge struct {
	t            *testing.T
	dist         *types.Distribution
	calls        []string
	references   map[string]string
	loseResponse bool
	status       string
}

func (s *edge) GetDistribution(ctx context.Context, in *cf.GetDistributionInput, _ ...func(*cf.Options)) (*cf.GetDistributionOutput, error) {
	s.t.Helper()
	if aws.ToString(in.Id) != bound.DistributionID {
		s.t.Fatalf("inspected unexpected distribution: %v", in)
	}
	if _, ok := ctx.Deadline(); !ok {
		s.t.Fatal("missing deadline")
	}
	s.calls = append(s.calls, "inspect")
	return &cf.GetDistributionOutput{Distribution: s.dist}, nil
}

func (s *edge) CreateInvalidation(ctx context.Context, in *cf.CreateInvalidationInput, _ ...func(*cf.Options)) (*cf.CreateInvalidationOutput, error) {
	s.t.Helper()
	if _, ok := ctx.Deadline(); !ok {
		s.t.Fatal("missing deadline")
	}
	batch := in.InvalidationBatch
	if aws.ToString(in.DistributionId) != bound.DistributionID || len(batch.Paths.Items) != 1 || batch.Paths.Items[0] != "/*" || aws.ToInt32(batch.Paths.Quantity) != 1 {
		s.t.Fatal("unexpected invalidate request")
	}
	s.calls = append(s.calls, "invalidate")
	ref := aws.ToString(batch.CallerReference)
	if s.references == nil {
		s.references = map[string]string{}
	}
	if _, ok := s.references[ref]; !ok {
		s.references[ref] = "invalidation-" + ref
	}
	if s.loseResponse {
		s.loseResponse = false
		return nil, errors.New("response lost")
	}
	return &cf.CreateInvalidationOutput{Invalidation: &types.Invalidation{Id: aws.String(s.references[ref]), InvalidationBatch: batch, Status: &s.status}}, nil
}

func TestVerifyRouting(t *testing.T) {
	cases := []struct {
		name   string
		change func(*types.Distribution)
	}{
		{"identity", func(d *types.Distribution) { d.Id = aws.String("OTHER") }},
		{"account", func(d *types.Distribution) {
			d.ARN = aws.String("arn:aws:cloudfront::999999999999:distribution/EXAMPLE123")
		}},
		{"deploying", func(d *types.Distribution) { d.Status = aws.String("InProgress") }},
		{"disabled", func(d *types.Distribution) { d.DistributionConfig.Enabled = aws.Bool(false) }},
		{"other alias", func(d *types.Distribution) { d.DistributionConfig.Aliases.Items[0] = "other.example.com" }},
		{"shared aliases", func(d *types.Distribution) {
			d.DistributionConfig.Aliases = &types.Aliases{Quantity: aws.Int32(2), Items: []string{"docs.example.com", "other.example.com"}}
		}},
		{"bucket", func(d *types.Distribution) {
			d.DistributionConfig.Origins.Items[0].DomainName = aws.String("other.s3.us-east-1.amazonaws.com")
		}},
		{"prefix", func(d *types.Distribution) { d.DistributionConfig.Origins.Items[0].OriginPath = aws.String("/dev") }},
		{"other target", func(d *types.Distribution) {
			d.DistributionConfig.DefaultCacheBehavior.TargetOriginId = aws.String("other")
		}},
		{"ordered paths", func(d *types.Distribution) {
			d.DistributionConfig.CacheBehaviors = &types.CacheBehaviors{Quantity: aws.Int32(1), Items: []types.CacheBehavior{{PathPattern: aws.String("/private/*")}}}
		}},
		{"failover", func(d *types.Distribution) {
			d.DistributionConfig.OriginGroups = &types.OriginGroups{Quantity: aws.Int32(1)}
		}},
		{"lambda rewrite", func(d *types.Distribution) {
			d.DistributionConfig.DefaultCacheBehavior.LambdaFunctionAssociations = &types.LambdaFunctionAssociations{Quantity: aws.Int32(1)}
		}},
		{"continuous deployment", func(d *types.Distribution) { d.DistributionConfig.ContinuousDeploymentPolicyId = aws.String("policy") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := &edge{t: t, dist: deployed()}
			tc.change(server.dist)
			dist := &Distribution{client: server, binding: bound}
			if _, err := dist.Refresh(t.Context(), "plan"); err == nil {
				t.Fatal("refreshed an unverified distribution")
			}
			if len(server.calls) != 1 || server.calls[0] != "inspect" {
				t.Fatalf("unexpected calls: %v", server.calls)
			}
		})
	}
}

func TestRefreshResumesLostResponse(t *testing.T) {
	server := &edge{t: t, dist: deployed(), loseResponse: true, status: "InProgress"}
	d := &Distribution{client: server, binding: bound}
	if err := d.verify(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Refresh(t.Context(), "release-1"); err == nil {
		t.Fatal("expected lost response")
	}
	pending, err := d.Refresh(t.Context(), "release-1")
	if err != nil || pending.Status != "InProgress" || pending.ID == "" {
		t.Fatalf("%+v %v", pending, err)
	}
	server.status = "Completed"
	done, err := d.Refresh(t.Context(), "release-1")
	if err != nil || done.ID != pending.ID || done.Status != "Completed" || len(server.references) != 1 {
		t.Fatalf("%+v %v references=%v", done, err, server.references)
	}
	next, err := d.Refresh(t.Context(), "release-2")
	if err != nil || next.ID == done.ID || len(server.references) != 2 {
		t.Fatalf("new plan reused old invalidation: %+v %v", next, err)
	}
}

func TestRootPrefix(t *testing.T) {
	server := &edge{t: t, dist: deployed()}
	server.dist.DistributionConfig.Origins.Items[0].OriginPath = nil
	b := bound
	b.Prefix = ""
	d := &Distribution{client: server, binding: b}
	if err := d.verify(t.Context()); err != nil {
		t.Fatal(err)
	}
	b.URL = "https://docs.example.com/subdir/"
	d.binding = b
	if err := d.verify(t.Context()); err == nil {
		t.Fatal("accepted path-scoped site")
	}
}
