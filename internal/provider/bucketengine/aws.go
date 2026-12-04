package bucketengine

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
)

type Config struct{ TofuPath, StateBucket, StateRegion, ToolingAccount, StateKMSKey string }
type Intent struct{ BindingID, PhysicalName, Account, Region, ProvisionRole, DataRole, RecoveryRole, Prefix string }
type Engine struct {
	cfg     Config
	archive []byte
}

var (
	account    = regexp.MustCompile("^[0-9]{12}$")
	region     = regexp.MustCompile("^[a-z]{2}(-[a-z0-9]+)+-[0-9]+$")
	name       = regexp.MustCompile("^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$")
	role       = regexp.MustCompile("^arn:aws:iam::([0-9]{12}):role/([a-zA-Z0-9_+=,@.-]+/)*[a-zA-Z0-9_+=,@.-]+$")
	prefixPath = regexp.MustCompile("^([a-zA-Z0-9_+=,@.-]+/)+$")
	bindingID  = regexp.MustCompile("^[0-9a-f]{32}$")
)

func New(cfg Config) (*Engine, error) {
	if !account.MatchString(cfg.ToolingAccount) || !region.MatchString(cfg.StateRegion) || !name.MatchString(cfg.StateBucket) {
		return nil, errors.New("invalid customer S3 backend account, region or bucket")
	}
	if cfg.StateKMSKey != "" && !strings.HasPrefix(cfg.StateKMSKey, "arn:aws:kms:"+cfg.StateRegion+":"+cfg.ToolingAccount+":key/") {
		return nil, errors.New("backend encryption key must belong to the tooling account and region")
	}
	archive, err := pinnedArchive(cfg.TofuPath)
	if err != nil {
		return nil, err
	}
	return &Engine{cfg, archive}, nil
}

func (e *Engine) validate(i Intent) error {
	if !name.MatchString(i.PhysicalName) || i.PhysicalName == e.cfg.StateBucket || !account.MatchString(i.Account) || !region.MatchString(i.Region) {
		return errors.New("invalid target bucket, account or region")
	}
	if !prefixPath.MatchString(i.Prefix) || strings.Contains("/"+i.Prefix, "/../") || strings.Contains("/"+i.Prefix, "/./") {
		return errors.New("data prefix requires literal, nonempty directory segments")
	}
	for _, target := range []string{i.ProvisionRole, i.DataRole, i.RecoveryRole} {
		parts := role.FindStringSubmatch(target)
		if parts == nil || (parts[1] != i.Account && !(target == i.RecoveryRole && parts[1] == e.cfg.ToolingAccount)) {
			return errors.New("role does not belong to the bound account")
		}
	}
	if i.ProvisionRole == i.RecoveryRole || i.ProvisionRole == i.DataRole || i.DataRole == i.RecoveryRole {
		return errors.New("provisioning, data and recovery roles must be distinct")
	}
	return nil
}

type clients struct {
	tooling, target aws.Config
	state, bucket   *s3.Client
}

func (e *Engine) connect(ctx context.Context, i Intent) (clients, error) {
	var c clients
	if err := e.validate(i); err != nil {
		return c, err
	}
	var err error
	c.tooling, err = config.LoadDefaultConfig(ctx, config.WithRegion(e.cfg.StateRegion))
	if err != nil {
		return c, err
	}
	svc := sts.NewFromConfig(c.tooling)
	caller, err := svc.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return c, err
	}
	if aws.ToString(caller.Account) != e.cfg.ToolingAccount {
		return c, errors.New("caller is outside the customer tooling account")
	}
	c.target = c.tooling
	c.target.Region = i.Region
	session := "jaws-preflight"
	if i.BindingID != "" {
		if !bindingID.MatchString(i.BindingID) {
			return c, errors.New("invalid reservation ID")
		}
		session = "jaws-" + i.BindingID
	}
	c.target.Credentials = aws.NewCredentialsCache(stscreds.NewAssumeRoleProvider(svc, i.ProvisionRole, func(o *stscreds.AssumeRoleOptions) { o.RoleSessionName = session }))
	id, err := sts.NewFromConfig(c.target).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return c, err
	}
	if aws.ToString(id.Account) != i.Account {
		return c, errors.New("assumed provisioning role is outside the target account")
	}
	c.state = s3.NewFromConfig(c.tooling)
	c.bucket = s3.NewFromConfig(c.target)
	return c, nil
}

func code(err error, allowed ...string) bool {
	var api smithy.APIError
	if !errors.As(err, &api) {
		return false
	}
	for _, v := range allowed {
		if api.ErrorCode() == v {
			return true
		}
	}
	return false
}

func exists(ctx context.Context, c *s3.Client, bucket, owner, region string) (bool, error) {
	h, err := c.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: &bucket, ExpectedBucketOwner: &owner})
	if code(err, "NotFound", "NoSuchBucket", "404") {
		// HEAD errors have no body. Only an explicit NoSuchBucket from a
		// signed, expected-owner request authorizes creation or slot release.
		_, statusErr := c.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: &bucket, ExpectedBucketOwner: &owner})
		if code(statusErr, "NoSuchBucket") {
			return false, nil
		}
		if statusErr != nil {
			return false, fmt.Errorf("cannot verify absence of %s: %w", bucket, statusErr)
		}
		return false, fmt.Errorf("bucket %s changed while verifying absence", bucket)
	}
	if err != nil {
		return false, err
	}
	if aws.ToString(h.BucketRegion) != region {
		return false, fmt.Errorf("bucket %s is outside the bound region", bucket)
	}
	return true, nil
}

func checkStorage(ctx context.Context, c *s3.Client, bucket, owner string, backend bool, key string) error {
	p, err := c.GetPublicAccessBlock(ctx, &s3.GetPublicAccessBlockInput{Bucket: &bucket, ExpectedBucketOwner: &owner})
	if err != nil {
		return err
	}
	b := p.PublicAccessBlockConfiguration
	if b == nil || !aws.ToBool(b.BlockPublicAcls) || !aws.ToBool(b.BlockPublicPolicy) || !aws.ToBool(b.IgnorePublicAcls) || !aws.ToBool(b.RestrictPublicBuckets) {
		return fmt.Errorf("%s requires all public access blocks", bucket)
	}
	v, err := c.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: &bucket, ExpectedBucketOwner: &owner})
	if err != nil {
		return err
	}
	if v.Status != "Enabled" {
		return fmt.Errorf("%s requires enabled versioning", bucket)
	}
	enc, err := c.GetBucketEncryption(ctx, &s3.GetBucketEncryptionInput{Bucket: &bucket, ExpectedBucketOwner: &owner})
	if err != nil {
		return err
	}
	if enc.ServerSideEncryptionConfiguration == nil || len(enc.ServerSideEncryptionConfiguration.Rules) != 1 {
		return errors.New("missing default encryption rule")
	}
	sse := enc.ServerSideEncryptionConfiguration.Rules[0].ApplyServerSideEncryptionByDefault
	if sse == nil || ((key == "" || !backend) && sse.SSEAlgorithm != "AES256") || (key != "" && (sse.SSEAlgorithm != "aws:kms" || aws.ToString(sse.KMSMasterKeyID) != key)) {
		return errors.New("bucket encryption differs from configured recovery settings")
	}
	l, err := c.GetBucketLifecycleConfiguration(ctx, &s3.GetBucketLifecycleConfigurationInput{Bucket: &bucket, ExpectedBucketOwner: &owner})
	if code(err, "NoSuchLifecycleConfiguration") {
		return nil
	}
	if err != nil {
		return err
	}
	for _, r := range l.Rules {
		if r.Status == "Enabled" && (r.Expiration != nil || r.NoncurrentVersionExpiration != nil) {
			return fmt.Errorf("%s has an enabled version expiry rule", bucket)
		}
	}
	return nil
}

// Preflight uses read-only AWS operations. The native S3 lock is selected in
// the embedded backend. Its IAM permissions must be established at bootstrap.
func (e *Engine) Preflight(ctx context.Context, i Intent) error {
	c, err := e.connect(ctx, i)
	if err != nil {
		return err
	}
	ok, err := exists(ctx, c.state, e.cfg.StateBucket, e.cfg.ToolingAccount, e.cfg.StateRegion)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("customer-owned engine state bucket is absent")
	}
	return checkStorage(ctx, c.state, e.cfg.StateBucket, e.cfg.ToolingAccount, true, e.cfg.StateKMSKey)
}

func ready(ctx context.Context, c *s3.Client, i Intent) error {
	if err := checkStorage(ctx, c, i.PhysicalName, i.Account, false, ""); err != nil {
		return err
	}
	b, o := &i.PhysicalName, &i.Account
	control, err := c.GetBucketOwnershipControls(ctx, &s3.GetBucketOwnershipControlsInput{Bucket: b, ExpectedBucketOwner: o})
	if err != nil {
		return err
	}
	if control.OwnershipControls == nil || len(control.OwnershipControls.Rules) != 1 || control.OwnershipControls.Rules[0].ObjectOwnership != "BucketOwnerEnforced" {
		return errors.New("S3 object ownership is not enforced")
	}
	p, err := c.GetBucketPolicyStatus(ctx, &s3.GetBucketPolicyStatusInput{Bucket: b, ExpectedBucketOwner: o})
	if err != nil {
		return err
	}
	if p.PolicyStatus == nil || p.PolicyStatus.IsPublic == nil || *p.PolicyStatus.IsPublic {
		return errors.New("S3 did not verify a private bucket policy")
	}
	got, err := c.GetBucketPolicy(ctx, &s3.GetBucketPolicyInput{Bucket: b, ExpectedBucketOwner: o})
	if err != nil {
		return err
	}
	return checkPolicy(aws.ToString(got.Policy), policy(i))
}

func (e *Engine) VerifyAbsent(ctx context.Context, i Intent) error {
	c, err := e.connect(ctx, i)
	if err != nil {
		return err
	}
	present, err := exists(ctx, c.bucket, i.PhysicalName, i.Account, i.Region)
	if err != nil {
		return err
	}
	if present {
		return errors.New("bucket still exists")
	}
	return nil
}
