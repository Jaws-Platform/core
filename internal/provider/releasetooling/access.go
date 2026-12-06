package releasetooling

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

type PreflightReceipt struct {
	Phase        string    `json:"phase"`
	AccountID    string    `json:"account_id"`
	Region       string    `json:"region"`
	ProviderARN  string    `json:"provider_arn"`
	StateARN     string    `json:"state_arn,omitempty"`
	StateBucket  string    `json:"state_bucket,omitempty"`
	StateKey     string    `json:"state_key,omitempty"`
	StateLockKey string    `json:"state_lock_key,omitempty"`
	CheckedAt    time.Time `json:"checked_at"`
}

// Preflight authenticates the reviewed identities and reads the protected
// backend controls without acquiring a state lock or modifying AWS.
func (s OnboardingSpec) Preflight(ctx context.Context, phase string) (PreflightReceipt, error) {
	if err := s.Validate(); err != nil {
		return PreflightReceipt{}, err
	}
	receipt := PreflightReceipt{Phase: phase, AccountID: s.AccountID, Region: s.Region}
	var err error
	switch phase {
	case "bootstrap":
		expected, _ := s.Bootstrap["bootstrap_role_arn"].(string)
		_, receipt.ProviderARN, err = s.verifiedConfig(ctx, phase, expected)
	case "foundation", "runtime":
		_, receipt.ProviderARN, err = s.verifiedConfig(ctx, phase, s.RoleARNs[phase])
		if err != nil {
			return PreflightReceipt{}, err
		}
		roots, _ := s.Bootstrap["roots"].(map[string]any)
		section, _ := roots[phase].(map[string]any)
		writer, _ := section["writer_role_name"].(string)
		if !roleNamePattern.MatchString(writer) {
			return PreflightReceipt{}, errors.New("backend preflight requires the exact writer role name from bootstrap")
		}
		expected := "arn:aws:iam::" + s.AccountID + ":role/" + writer
		var cfg aws.Config
		cfg, receipt.StateARN, err = s.verifiedConfig(ctx, phase+"_state", expected)
		if err != nil {
			return PreflightReceipt{}, err
		}
		receipt.StateBucket, receipt.StateKey, err = s.state(phase)
		if err != nil {
			return PreflightReceipt{}, err
		}
		receipt.StateLockKey = receipt.StateKey + ".tflock"
		err = s.verifyStateBucket(ctx, cfg, receipt.StateBucket, receipt.StateKey, receipt.StateLockKey)
	default:
		return PreflightReceipt{}, fmt.Errorf("unknown onboarding phase %q", phase)
	}
	if err != nil {
		return PreflightReceipt{}, err
	}
	receipt.CheckedAt = time.Now().UTC()
	return receipt, nil
}

func (s OnboardingSpec) verifiedConfig(ctx context.Context, profileKey, expectedRole string) (aws.Config, string, error) {
	profile, err := s.Profile(profileKey)
	if err != nil {
		return aws.Config{}, "", err
	}
	if !principalPattern.MatchString(expectedRole) || !strings.HasPrefix(expectedRole, "arn:aws:iam::"+s.AccountID+":role/") {
		return aws.Config{}, "", fmt.Errorf("the %s profile requires an exact Tooling role ARN", profileKey)
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(s.Region), awsconfig.WithSharedConfigProfile(profile))
	if err != nil {
		return aws.Config{}, "", err
	}
	client := sts.NewFromConfig(cfg, func(o *sts.Options) {
		o.BaseEndpoint = aws.String("https://sts." + s.Region + ".amazonaws.com")
	})
	identity, err := client.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return aws.Config{}, "", err
	}
	caller := aws.ToString(identity.Arn)
	role := expectedRole[strings.LastIndexByte(expectedRole, '/')+1:]
	prefix := "arn:aws:sts::" + s.AccountID + ":assumed-role/" + role + "/"
	session, matched := strings.CutPrefix(caller, prefix)
	if aws.ToString(identity.Account) != s.AccountID || !matched || session == "" || strings.Contains(session, "/") {
		return aws.Config{}, "", fmt.Errorf("the %s AWS caller differs from the approved Tooling role and account", profileKey)
	}
	return cfg, caller, nil
}

func (s OnboardingSpec) verifyStateBucket(ctx context.Context, cfg aws.Config, name, key, lock string) error {
	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String("https://s3." + s.Region + ".amazonaws.com")
	})
	bucket, owner := aws.String(name), aws.String(s.AccountID)
	location, err := client.GetBucketLocation(ctx, &s3.GetBucketLocationInput{Bucket: bucket, ExpectedBucketOwner: owner})
	if err != nil {
		return err
	}
	reg := string(location.LocationConstraint)
	switch reg {
	case "":
		reg = "us-east-1"
	case "EU":
		reg = "eu-west-1"
	}
	if reg != s.Region {
		return errors.New("state bucket region differs from the onboarding binding")
	}
	versioning, err := client.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: bucket, ExpectedBucketOwner: owner})
	if err != nil {
		return err
	}
	if versioning.Status != types.BucketVersioningStatusEnabled {
		return errors.New("state bucket versioning is not enabled")
	}
	encryption, err := client.GetBucketEncryption(ctx, &s3.GetBucketEncryptionInput{Bucket: bucket, ExpectedBucketOwner: owner})
	if err != nil {
		return err
	}
	config := encryption.ServerSideEncryptionConfiguration
	if config == nil || len(config.Rules) != 1 || config.Rules[0].ApplyServerSideEncryptionByDefault == nil ||
		config.Rules[0].ApplyServerSideEncryptionByDefault.SSEAlgorithm != types.ServerSideEncryptionAes256 {
		return errors.New("state bucket does not have the reviewed AES256 encryption")
	}
	ownership, err := client.GetBucketOwnershipControls(ctx, &s3.GetBucketOwnershipControlsInput{Bucket: bucket, ExpectedBucketOwner: owner})
	if err != nil {
		return err
	}
	if ownership.OwnershipControls == nil || len(ownership.OwnershipControls.Rules) != 1 ||
		ownership.OwnershipControls.Rules[0].ObjectOwnership != types.ObjectOwnershipBucketOwnerEnforced {
		return errors.New("state bucket does not enforce bucket ownership")
	}
	block, err := client.GetPublicAccessBlock(ctx, &s3.GetPublicAccessBlockInput{Bucket: bucket, ExpectedBucketOwner: owner})
	if err != nil {
		return err
	}
	b := block.PublicAccessBlockConfiguration
	if b == nil || !aws.ToBool(b.BlockPublicAcls) || !aws.ToBool(b.BlockPublicPolicy) || !aws.ToBool(b.IgnorePublicAcls) || !aws.ToBool(b.RestrictPublicBuckets) {
		return errors.New("state bucket public access blocks are incomplete")
	}
	policy, err := client.GetBucketPolicyStatus(ctx, &s3.GetBucketPolicyStatusInput{Bucket: bucket, ExpectedBucketOwner: owner})
	if err != nil {
		return err
	}
	if policy.PolicyStatus == nil || policy.PolicyStatus.IsPublic == nil || *policy.PolicyStatus.IsPublic {
		return errors.New("state bucket policy is missing or public")
	}
	for _, prefix := range []string{key, lock} {
		objects, err := client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: bucket, ExpectedBucketOwner: owner, Prefix: aws.String(prefix), MaxKeys: aws.Int32(4)})
		if err != nil {
			return err
		}
		if aws.ToBool(objects.IsTruncated) {
			return errors.New("unexpected objects under the exact onboarding state prefix")
		}
		for _, object := range objects.Contents {
			switch aws.ToString(object.Key) {
			case lock:
				return errors.New("the onboarding state lock is held")
			case key:
			default:
				return errors.New("unexpected object under the exact onboarding state prefix")
			}
		}
	}
	return nil
}
