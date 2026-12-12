package bucketengine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

type Config struct{ TofuPath, StateBucket, StateRegion, ToolingAccount, StateKMSKey string }
type Intent struct{ BindingID, PhysicalName, Account, Region, ProvisionRole, DataRole, ReaderRole, RecoveryRole, Prefix, StateKey string }
type Engine struct {
	cfg            Config
	archive        []byte
	layout         layout
	registryDigest string
	adopted        *AdoptedConfig
}

var (
	account    = regexp.MustCompile("^[0-9]{12}$")
	region     = regexp.MustCompile("^[a-z]{2}(-[a-z0-9]+)+-[0-9]+$")
	name       = regexp.MustCompile("^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$")
	role       = regexp.MustCompile("^arn:aws:iam::([0-9]{12}):role/([a-zA-Z0-9_+=,@.-]+/)*[a-zA-Z0-9_+=,@.-]+$")
	prefixPath = regexp.MustCompile("^([a-zA-Z0-9_+=,@.-]+/)+$")
	bindingID  = regexp.MustCompile("^[0-9a-f]{32}$")
)

func (cfg Config) validate() error {
	if !account.MatchString(cfg.ToolingAccount) || !region.MatchString(cfg.StateRegion) || !name.MatchString(cfg.StateBucket) {
		return errors.New("invalid customer S3 backend account, region or bucket")
	}
	if cfg.StateKMSKey != "" && !strings.HasPrefix(cfg.StateKMSKey, "arn:aws:kms:"+cfg.StateRegion+":"+cfg.ToolingAccount+":key/") {
		return errors.New("backend encryption key must belong to the tooling account and region")
	}
	return nil
}

func New(cfg Config) (*Engine, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	archive, err := pinnedArchive(cfg.TofuPath)
	if err != nil {
		return nil, err
	}
	return &Engine{cfg: cfg, archive: archive}, nil
}

// WithBackend selects the reservation's protected state location while retaining
// the verified executable and the enrolled tooling account.
func (e Engine) WithBackend(bucket, region, kmsKey, digest string) (*Engine, error) {
	e.cfg.StateBucket, e.cfg.StateRegion, e.cfg.StateKMSKey = bucket, region, kmsKey
	switch digest {
	case "", LegacyRegistryDigest, RegistryDigest:
		e.registryDigest = digest
		e.layout = layout(digest != "")
	default:
		return nil, errors.New("unreviewed private-bucket module digest")
	}
	if err := e.cfg.validate(); err != nil {
		return nil, err
	}
	return &e, nil
}

func (e *Engine) validate(i Intent) error {
	if !name.MatchString(i.PhysicalName) || !account.MatchString(i.Account) || !region.MatchString(i.Region) {
		return errors.New("invalid target bucket, account or region")
	}
	if !prefixPath.MatchString(i.Prefix) || strings.Contains("/"+i.Prefix, "/../") || strings.Contains("/"+i.Prefix, "/./") {
		return errors.New("data prefix requires literal, nonempty directory segments")
	}
	roles := []string{i.ProvisionRole, i.RecoveryRole}
	if e.adopted == nil {
		roles = append(roles, i.DataRole)
		if i.ReaderRole != "" {
			if e.registryDigest != RegistryDigest || e.layout != childLayout {
				return errors.New("reader role requires the reviewed reader-capable registry module")
			}
			roles = append(roles, i.ReaderRole)
		}
	} else if i.DataRole != "" || i.ReaderRole != "" {
		return errors.New("adopted data access comes from the pinned policy")
	}
	seen := make(map[string]bool)
	for _, target := range roles {
		if seen[target] {
			return errors.New("provisioning, data, reader and recovery roles must be distinct")
		}
		seen[target] = true
		parts := role.FindStringSubmatch(target)
		if parts == nil || (parts[1] != i.Account && !(target == i.RecoveryRole && parts[1] == e.cfg.ToolingAccount)) {
			return errors.New("role does not belong to the bound account")
		}
	}
	return nil
}

type clients struct {
	tooling, target aws.Config
	state, bucket   *s3.Client
}

func (e *Engine) connect(ctx context.Context, i Intent) (clients, error) {
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(e.cfg.StateRegion))
	if err != nil {
		return clients{}, err
	}
	return e.connectWithConfig(ctx, i, cfg)
}

func (e *Engine) connectWithConfig(ctx context.Context, i Intent, cfg aws.Config) (clients, error) {
	if err := e.validate(i); err != nil {
		return clients{tooling: cfg}, err
	}
	return e.session(ctx, i, cfg)
}

// session proves the caller is the tooling account and the provisioning role
// lands in the target account. The caller has validated the intent.
func (e *Engine) session(ctx context.Context, i Intent, cfg aws.Config) (clients, error) {
	c := clients{tooling: cfg}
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

// NameTaken observes the global name using the verified target role. A
// successful HEAD in any account or region proves a collision. S3 returns
// generic HEAD errors for both missing and inaccessible buckets.
func (e *Engine) NameTaken(ctx context.Context, i Intent) (bool, error) {
	c, err := e.connect(ctx, i)
	if err != nil {
		return false, err
	}
	if i.PhysicalName == e.cfg.StateBucket {
		present, err := exists(ctx, c.state, e.cfg.StateBucket, e.cfg.ToolingAccount, e.cfg.StateRegion)
		if err != nil {
			return false, err
		}
		if !present {
			return false, errors.New("customer-owned engine state bucket is absent")
		}
		return true, nil
	}
	return nameTaken(ctx, c.bucket, i)
}

func nameTaken(ctx context.Context, c *s3.Client, i Intent) (bool, error) {
	head := &s3.HeadBucketInput{Bucket: &i.PhysicalName}
	_, err := c.HeadBucket(ctx, head)
	// Cross-region redirects identify where to retry a signed HEAD. A
	// location header on a denial does not establish availability.
	var redirect *smithyhttp.ResponseError
	if errors.As(err, &redirect) && redirect.HTTPStatusCode() == http.StatusMovedPermanently {
		hint := redirect.HTTPResponse().Header.Get("x-amz-bucket-region")
		if hint != i.Region && region.MatchString(hint) {
			_, err = c.HeadBucket(ctx, head, func(o *s3.Options) { o.Region = hint })
			if err != nil {
				return false, fmt.Errorf("regional confirmation for %s is inconclusive: %w", i.PhysicalName, err)
			}
		}
	}
	if err == nil {
		return true, nil
	}
	if code(err, "NotFound", "NoSuchBucket", "404") {
		_, err = c.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: &i.PhysicalName, ExpectedBucketOwner: &i.Account})
		if code(err, "NoSuchBucket") {
			return false, nil
		}
		if err == nil {
			return true, nil
		}
	}
	return false, fmt.Errorf("availability of %s is inconclusive: %w", i.PhysicalName, err)
}

// Shared-namespace CreateBucket in us-east-1 can succeed and reset another
// same-account bucket's ACLs between the last observation and the write.
func CheckCreateRegion(region string) error {
	if region == "us-east-1" {
		return errors.New("new shared-namespace bucket creation in us-east-1 is unavailable: S3 can reset an existing same-account bucket on a concurrent create")
	}
	return nil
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
	if i.PhysicalName == e.cfg.StateBucket {
		return errors.New("target is the protected state bucket")
	}
	c, err := e.connect(ctx, i)
	if err != nil {
		return err
	}
	if e.adopted != nil {
		// The adopted backend grants listing on the exact state prefix.
		// Check the region and owner without a prefixless HeadBucket.
		location, err := c.state.GetBucketLocation(ctx, &s3.GetBucketLocationInput{
			Bucket: &e.cfg.StateBucket, ExpectedBucketOwner: &e.cfg.ToolingAccount,
		})
		if err != nil {
			return err
		}
		region := string(location.LocationConstraint)
		switch region {
		case "":
			region = "us-east-1"
		case "EU":
			region = "eu-west-1"
		}
		if region != e.cfg.StateRegion {
			return errors.New("adopted backend is outside the bound region")
		}
		return checkStorage(ctx, c.state, e.cfg.StateBucket, e.cfg.ToolingAccount, true, e.cfg.StateKMSKey)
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
	return readyPolicy(ctx, c, i, policy(i))
}

func readyPolicy(ctx context.Context, c *s3.Client, i Intent, expectedPolicy string) error {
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
	return checkPolicy(aws.ToString(got.Policy), expectedPolicy)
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

// Conflict release needs account-wide evidence, including buckets in regions
// outside the binding. A denied HEAD can also describe a bucket we own.
func accountOwns(ctx context.Context, c *s3.Client, physical string) (bool, error) {
	pages := s3.NewListBucketsPaginator(c, &s3.ListBucketsInput{Prefix: &physical, MaxBuckets: aws.Int32(100)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return false, fmt.Errorf("cannot verify the workload account's buckets: %w", err)
		}
		if aws.ToString(page.Prefix) != physical || page.Owner == nil || aws.ToString(page.Owner.ID) == "" {
			return false, errors.New("incomplete account bucket listing; hold reservation")
		}
		for _, b := range page.Buckets {
			name := aws.ToString(b.Name)
			if !strings.HasPrefix(name, physical) {
				return false, errors.New("unexpected bucket in account listing; hold reservation")
			}
			if name == physical {
				return true, nil
			}
		}
	}
	return false, nil
}
