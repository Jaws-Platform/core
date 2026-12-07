package bucketengine

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/provider/cloudfront"
	"github.com/Jaws-Platform/core/internal/provider/s3"
	"github.com/Jaws-Platform/core/internal/workload/hosting"
	"github.com/Jaws-Platform/core/internal/workload/site"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
)

//go:embed hosting/main.tf
var hostingRoot []byte

//go:embed hosting/attachment.tf
var hostingAttachment []byte

//go:embed hosting/directories.js
var hostingFunction []byte

func HostingDigest() string {
	return fmt.Sprintf("%x", sha256.Sum256(bytes.Join([][]byte{hostingRoot, hostingAttachment, hostingFunction, providerLock}, []byte{0})))
}

type HostingEngine struct{ base *Engine }

func NewHosting(cfg Config) (*HostingEngine, error) {
	base, err := New(cfg)
	if err != nil {
		return nil, err
	}
	return &HostingEngine{base}, nil
}

func hostingIntent(p hosting.Plan) Intent {
	b := p.Pair.Origin
	prefix := b.Prefix
	if prefix == "" {
		// Legacy whole-bucket sites are accepted only for zero-change adoption.
		// The generic AWS connection validates a prefix but does not use it.
		prefix = "site/"
	}
	return Intent{BindingID: b.ID, PhysicalName: b.PhysicalName, Account: b.Account, Region: b.Region,
		ProvisionRole: b.ProvisionRole, DataRole: b.DataRole, RecoveryRole: b.RecoveryRole, Prefix: prefix, StateKey: b.BackendKey()}
}

func (e *HostingEngine) backend(p hosting.Plan) (*Engine, error) {
	b := p.Pair.Origin
	return e.base.WithBackend(b.StateBucket, b.StateRegion, b.StateKMSKey, "")
}

// Probe is read-only and happens before capacity admission or OpenTofu writes.
// Existing remote resources require either protected engine state or adoption.
func (e *HostingEngine) Probe(ctx context.Context, p hosting.Plan, reserved bool) error {
	engine, err := e.backend(p)
	if err != nil {
		return err
	}
	i := hostingIntent(p)
	if !reserved && !p.Pair.Site.ReusedOrigin && p.Spec.Previous.Distribution == "" {
		if err := CheckCreateRegion(i.Region); err != nil {
			return err
		}
		taken, err := engine.NameTaken(ctx, i)
		if err != nil {
			return err
		}
		if taken {
			return errors.New("site origin name already exists; use a different owner naming prefix or review exact adoption")
		}
	}
	if err := engine.Preflight(ctx, i); err != nil {
		return err
	}
	if !reserved && p.Pair.Site.ReusedOrigin {
		c, err := engine.connect(ctx, i)
		if err != nil {
			return err
		}
		if err := prove(ctx, c, i, true); err != nil {
			return err
		}
		if err := ready(ctx, c.bucket, i); err != nil {
			return fmt.Errorf("standalone origin does not have its managed baseline: %w", err)
		}
	}
	return nil
}

const (
	originAddr    = "aws_s3_bucket.origin"
	distAddr      = "aws_cloudfront_distribution.site"
	oacAddr       = "aws_cloudfront_origin_access_control.site"
	functionAddr  = "aws_cloudfront_function.directories"
	publisherAddr = "aws_iam_role_policy.publisher[0]"
)

var siteAddresses = []string{
	originAddr, distAddr, oacAddr, functionAddr,
	"aws_s3_bucket_ownership_controls.origin", "aws_s3_bucket_policy.origin",
	"aws_s3_bucket_public_access_block.origin", "aws_s3_bucket_server_side_encryption_configuration.origin",
	"aws_s3_bucket_versioning.origin", `aws_route53_record.site["A"]`, `aws_route53_record.site["AAAA"]`,
}

type hostingState struct {
	Addresses map[string]string
	Moving    bool
}

func standaloneAddress(address string) string {
	return strings.Replace(address, ".origin", ".private", 1)
}

func inspectHostingState(raw []byte, p hosting.Plan) (hostingState, error) {
	var doc struct {
		Format string `json:"format_version"`
		Values struct {
			Root struct {
				Children  []json.RawMessage `json:"child_modules"`
				Resources []struct {
					Address, Mode string
					Values        struct {
						ID, Bucket, Name, Type string
						ZoneID                 string `json:"zone_id"`
						Tags                   map[string]string
					}
				}
			} `json:"root_module"`
		}
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return hostingState{}, err
	}
	if !strings.HasPrefix(doc.Format, "1.") || len(doc.Values.Root.Children) != 0 {
		return hostingState{}, errors.New("unrecognized or shared hosting state")
	}
	found := map[string]string{}
	oldCount := 0
	o := p.Pair.Origin
	for _, r := range doc.Values.Root.Resources {
		if r.Mode == "data" && r.Address == "data.aws_route53_zone.site" {
			continue
		}
		if slices.Contains(addresses, r.Address) {
			if !p.Pair.Site.ReusedOrigin {
				return hostingState{}, errors.New("standalone bucket state requires an approved attachment")
			}
			oldCount++
			r.Address = strings.Replace(r.Address, ".private", ".origin", 1)
		}
		v := r.Values
		if r.Mode != "managed" || found[r.Address] != "" || v.ID == "" ||
			(r.Address != publisherAddr && !slices.Contains(siteAddresses, r.Address)) {
			return hostingState{}, fmt.Errorf("unexpected resource in protected hosting state: %s", r.Address)
		}
		switch {
		case strings.HasPrefix(r.Address, "aws_s3_"):
			if v.Bucket != o.PhysicalName ||
				r.Address == originAddr && (v.ID != o.PhysicalName ||
					p.Spec.Previous.Distribution == "" && v.Tags["JAWSBinding"] != o.ID ||
					p.Spec.Previous.Distribution != "" && v.Tags["JAWSBinding"] != "") {
				return hostingState{}, fmt.Errorf("state origin %s disagrees with protected binding", r.Address)
			}
		case strings.HasPrefix(r.Address, "aws_route53_record."):
			if v.ZoneID != p.Spec.ZoneID || strings.TrimSuffix(v.Name, ".") != p.Spec.Hostname ||
				r.Address != fmt.Sprintf("aws_route53_record.site[%q]", v.Type) {
				return hostingState{}, errors.New("state DNS alias disagrees with protected binding")
			}
		case r.Address == distAddr:
			if p.Spec.Previous.Distribution != "" && v.ID != p.Spec.Previous.Distribution ||
				p.Spec.Previous.Distribution == "" && v.Tags["JAWSBinding"] != p.Pair.Site.ID {
				return hostingState{}, errors.New("state distribution disagrees with protected binding")
			}
		case r.Address == oacAddr:
			if p.Spec.Previous.Distribution != "" && v.ID != p.Spec.Import.OACID || v.Name != hostingOAC(p) {
				return hostingState{}, errors.New("state origin access control disagrees with protected binding")
			}
		case r.Address == functionAddr:
			if v.Name != hostingFunctionName(p) {
				return hostingState{}, errors.New("state viewer function disagrees with protected binding")
			}
		}
		found[r.Address] = v.ID
	}
	if oldCount != 0 && (oldCount != len(addresses) || len(found) != oldCount) {
		return hostingState{}, errors.New("attachment requires the complete exclusive standalone bucket state")
	}
	return hostingState{Addresses: found, Moving: oldCount != 0}, nil
}

type hostingPlanMode struct {
	Publish, Zero, MoveOrigin, ReplaceOriginPolicy bool
}

func checkHostingPlan(raw []byte, tracked map[string]string, mode hostingPlanMode) (bool, error) {
	var plan struct {
		Format  string `json:"format_version"`
		Errored bool
		Drift   []json.RawMessage `json:"resource_drift"`
		Changes []struct {
			Address, Mode string
			Previous      string `json:"previous_address"`
			Change        struct {
				Actions   []string
				Importing json.RawMessage
			}
		} `json:"resource_changes"`
	}
	if err := json.Unmarshal(raw, &plan); err != nil {
		return false, err
	}
	if plan.Errored || !strings.HasPrefix(plan.Format, "1.") || len(plan.Drift) != 0 || mode.Zero && mode.MoveOrigin {
		return false, errors.New("hosting plan has drift or cannot be verified")
	}
	expected := slices.Clone(siteAddresses)
	if mode.Publish {
		expected = append(expected, publisherAddr)
	}
	seen := map[string]bool{}
	writes := false
	for _, r := range plan.Changes {
		if r.Mode == "data" && r.Address == "data.aws_route53_zone.site" {
			continue
		}
		a := r.Change.Actions
		previous := ""
		if mode.MoveOrigin && strings.HasPrefix(r.Address, "aws_s3_") && tracked[r.Address] != "" {
			previous = standaloneAddress(r.Address)
		}
		if r.Mode != "managed" || !slices.Contains(expected, r.Address) || seen[r.Address] || r.Previous != previous ||
			len(r.Change.Importing) != 0 && string(r.Change.Importing) != "null" || len(a) != 1 {
			return false, fmt.Errorf("unexpected hosting plan operation at %s", r.Address)
		}
		switch {
		case a[0] == "no-op" && tracked[r.Address] != "":
			writes = writes || previous != ""
		case a[0] == "update" && r.Address == "aws_s3_bucket_policy.origin" &&
			tracked[r.Address] != "" && mode.ReplaceOriginPolicy && !mode.Zero:
			writes = true
		case a[0] == "create" && tracked[r.Address] == "" && !mode.Zero:
			writes = true
		default:
			return false, fmt.Errorf("hosting plan must preserve tracked and live resources (%s, %v)", r.Address, a)
		}
		seen[r.Address] = true
	}
	if len(seen) != len(expected) {
		return false, errors.New("hosting plan is missing expected resources")
	}
	return writes, nil
}

func hostingOAC(p hosting.Plan) string {
	if p.Spec.Previous.Distribution != "" {
		return p.Spec.Import.OACName
	}
	return "jaws-site-" + p.Pair.Site.ID
}

func hostingFunctionName(p hosting.Plan) string {
	if p.Spec.Previous.Distribution != "" {
		return p.Spec.Import.FunctionName
	}
	return "jaws-index-" + p.Pair.Site.ID
}

func hostingInputs(p hosting.Plan, publish bool) (map[string]any, error) {
	b, s := p.Pair.Origin, p.Spec
	dns, err := arn.Parse(s.DNSRole)
	if err != nil {
		return nil, err
	}
	dest := hostingDestination(p, "")
	bucketTags := map[string]string{"JAWSBinding": b.ID}
	distributionTags := map[string]string{"JAWSBinding": p.Pair.Site.ID}
	if s.Previous.Distribution != "" {
		bucketTags, distributionTags = nil, nil
		if err := json.Unmarshal([]byte(s.Import.BucketTags), &bucketTags); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(s.Import.DistributionTags), &distributionTags); err != nil {
			return nil, err
		}
	}
	inputs := map[string]any{
		"account": b.Account, "region": b.Region, "provision_role": b.ProvisionRole, "dns_role": s.DNSRole,
		"dns_account": dns.AccountID, "session": "jaws-" + b.ID, "name": b.PhysicalName, "binding": b.ID,
		"publisher_role": p.Pair.Site.DataRole, "recovery_role": b.RecoveryRole, "prefix": p.Pair.Site.Prefix, "hostname": s.Hostname,
		"zone_id": s.ZoneID, "certificate": s.Certificate, "error_page": s.ErrorPage, "bucket_tags": bucketTags,
		"distribution_tags": distributionTags, "oac_name": hostingOAC(p), "function_name": hostingFunctionName(p),
		"ownership_bucket": dest.Ownership.Bucket, "ownership_key": dest.Ownership.Key,
		"publish_ready": publish, "adopting": s.Previous.Distribution != "",
	}
	if p.Pair.Site.OriginName != "" {
		inputs["standalone_role"], inputs["standalone_prefix"] = b.DataRole, b.Prefix
	}
	return inputs, nil
}

func hostingDestination(p hosting.Plan, distribution string) hosting.PublishBinding {
	if p.Spec.Previous.Distribution != "" {
		dest := p.Spec.Previous
		dest.Managed = p.Pair.Site.ID
		return dest
	}
	b := p.Pair.Origin
	return hosting.PublishBinding{
		Site: p.Spec.Site, URL: p.Spec.URL, Bucket: b.PhysicalName, Prefix: p.Pair.Site.Prefix, Region: b.Region,
		Owner: b.Account, Distribution: distribution, Managed: p.Pair.Site.ID,
		Ownership: hosting.Ownership{Bucket: b.PhysicalName, Key: "jaws-state/" + p.Pair.Site.ID + "/ownership.json", Owner: b.Account, Region: b.Region},
	}
}

func writeHostingInputs(dir string, p hosting.Plan, publish bool) error {
	inputs, err := hostingInputs(p, publish)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(inputs)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "hosting.auto.tfvars.json"), raw, 0600)
}

func (e *HostingEngine) workspace(ctx context.Context, p hosting.Plan, engine *Engine, i Intent, c clients, dir string) (run, error) {
	r, err := engine.installRoot(ctx, dir)
	if err != nil {
		return r, err
	}
	for name, data := range map[string][]byte{"main.tf": hostingRoot, "directories.js": hostingFunction} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			return r, err
		}
	}
	if p.Pair.Site.ReusedOrigin {
		if err := os.WriteFile(filepath.Join(dir, "attachment.tf"), hostingAttachment, 0600); err != nil {
			return r, err
		}
	}
	if err := writeHostingInputs(dir, p, false); err != nil {
		return r, err
	}
	cred, err := c.tooling.Credentials.Retrieve(ctx)
	if err != nil {
		return r, err
	}
	r.env = []string{"HOME=" + dir, "PATH=" + dir, "TF_IN_AUTOMATION=true", "TF_INPUT=false", "AWS_EC2_METADATA_DISABLED=true",
		"AWS_REGION=" + engine.cfg.StateRegion, "AWS_ACCESS_KEY_ID=" + cred.AccessKeyID,
		"AWS_SECRET_ACCESS_KEY=" + cred.SecretAccessKey, "AWS_SESSION_TOKEN=" + cred.SessionToken}
	args, err := engine.backendArgs(i)
	if err != nil {
		return r, err
	}
	_, err = r.tofu(ctx, args...)
	return r, err
}

func planHosting(ctx context.Context, r run, p hosting.Plan, tracked hostingState, mode hostingPlanMode) (bool, error) {
	if err := writeHostingInputs(r.dir, p, mode.Publish); err != nil {
		return false, err
	}
	if _, err := r.tofu(ctx, "plan", "-out=hosting.tfplan", "-input=false", "-no-color", "-lock-timeout=60s"); err != nil {
		return false, err
	}
	raw, err := r.tofu(ctx, "show", "-json", "hosting.tfplan")
	if err != nil {
		return false, err
	}
	return checkHostingPlan(raw, tracked.Addresses, mode)
}

func readHostingState(ctx context.Context, r run, p hosting.Plan) (hostingState, error) {
	raw, err := r.tofu(ctx, "show", "-json")
	if err != nil {
		return hostingState{}, err
	}
	return inspectHostingState(raw, p)
}

func verifyHosting(ctx context.Context, p hosting.Plan, c clients, state map[string]string) (hosting.PublishBinding, error) {
	var empty hosting.PublishBinding
	i := hostingIntent(p)
	if err := checkStorage(ctx, c.bucket, i.PhysicalName, i.Account, false, ""); err != nil {
		return empty, err
	}
	if _, err := c.bucket.GetObjectLockConfiguration(ctx, &awss3.GetObjectLockConfigurationInput{Bucket: &i.PhysicalName, ExpectedBucketOwner: &i.Account}); !code(err, "ObjectLockConfigurationNotFoundError") {
		return empty, fmt.Errorf("origin must support versioned publishing without Object Lock: %v", err)
	}
	status, err := c.bucket.GetBucketPolicyStatus(ctx, &awss3.GetBucketPolicyStatusInput{Bucket: &i.PhysicalName, ExpectedBucketOwner: &i.Account})
	if err != nil {
		return empty, err
	}
	if status.PolicyStatus == nil || status.PolicyStatus.IsPublic == nil || *status.PolicyStatus.IsPublic {
		return empty, errors.New("S3 origin policy must be private")
	}
	dest := hostingDestination(p, state[distAddr])
	_, err = cloudfront.Verify(ctx, c.target, cloudfront.Binding{DistributionID: dest.Distribution,
		ExpectedOwner: dest.Owner, URL: dest.URL, Bucket: dest.Bucket, Prefix: dest.Prefix, Region: dest.Region, RequireOAC: true})
	if err != nil {
		return empty, err
	}
	if p.Spec.Previous.Distribution != "" {
		store, err := s3.OpenOwnershipStore(ctx, c.target, s3.OwnershipBinding{Bucket: dest.Ownership.Bucket,
			Key: dest.Ownership.Key, Region: dest.Ownership.Region, Owner: dest.Ownership.Owner})
		if err != nil {
			return empty, err
		}
		target := site.S3Destination{Bucket: dest.Bucket, Prefix: dest.Prefix, Region: dest.Region,
			Owner: dest.Owner, DistributionID: dest.Distribution}
		history := site.Ownership{Store: store, Target: site.OwnershipTarget{S3: &target}}
		if err := history.VerifyHandoff(ctx, site.Request{Binding: config.SiteBinding{Site: dest.Site},
			Repository: p.Repository, Deployment: p.Spec.Import.Deployment}); err != nil {
			return empty, fmt.Errorf("verify existing publisher history: %w", err)
		}
	}
	return dest, nil
}

// Ensure applies saved, inspected plans to one protected backend. Adoption
// and ready-site verification demand a fully tracked zero-change plan.
func (e *HostingEngine) Ensure(ctx context.Context, p hosting.Plan, previouslyReady bool) (hosting.PublishBinding, error) {
	var empty hosting.PublishBinding
	engine, err := e.backend(p)
	if err != nil {
		return empty, err
	}
	i := hostingIntent(p)
	c, err := engine.connect(ctx, i)
	if err != nil {
		return empty, err
	}
	if p.Action == "adopt" {
		if err := verifyRetiredHostingStates(ctx, p, c); err != nil {
			return empty, err
		}
	}
	dir, err := os.MkdirTemp("", "jaws-public-static-site-")
	if err != nil {
		return empty, err
	}
	defer os.RemoveAll(dir)
	r, err := e.workspace(ctx, p, engine, i, c, dir)
	if err != nil {
		return empty, err
	}
	tracked, err := readHostingState(ctx, r, p)
	if err != nil {
		return empty, err
	}
	adoption := p.Spec.Previous.Distribution != ""
	publish := tracked.Addresses[publisherAddr] != ""
	if (adoption || previouslyReady) && (!publish || len(tracked.Addresses) != len(siteAddresses)+1 || tracked.Moving) {
		return empty, errors.New("hosting handoff requires complete exclusive state including the scoped publisher policy")
	}
	present, err := exists(ctx, c.bucket, i.PhysicalName, i.Account, i.Region)
	if err != nil {
		return empty, err
	}
	if present != (tracked.Addresses[originAddr] != "") {
		return empty, errors.New("origin presence disagrees with protected state; hold for owner reconciliation")
	}
	if present && !adoption {
		if err := prove(ctx, c, i, true); err != nil {
			return empty, err
		}
	}
	mode := hostingPlanMode{Publish: publish, Zero: adoption || previouslyReady || publish, MoveOrigin: tracked.Moving}
	if p.Pair.Site.ReusedOrigin && !mode.Zero {
		baselineErr := ready(ctx, c.bucket, i)
		if tracked.Moving && baselineErr != nil {
			return empty, fmt.Errorf("verify standalone origin before state handoff: %w", baselineErr)
		}
		mode.ReplaceOriginPolicy = baselineErr == nil
	}
	writes, err := planHosting(ctx, r, p, tracked, mode)
	if err != nil {
		return empty, err
	}
	if writes {
		if _, err := r.tofu(ctx, "apply", "-input=false", "-no-color", "-lock-timeout=60s", "hosting.tfplan"); err != nil {
			return empty, err
		}
		tracked, err = readHostingState(ctx, r, p)
		if err != nil {
			return empty, err
		}
		if _, err := planHosting(ctx, r, p, tracked, hostingPlanMode{Zero: true}); err != nil {
			return empty, err
		}
	}
	dest, err := verifyHosting(ctx, p, c, tracked.Addresses)
	if err != nil {
		return empty, err
	}
	if !publish {
		writes, err := planHosting(ctx, r, p, tracked, hostingPlanMode{Publish: true})
		if err != nil {
			return empty, err
		}
		if !writes {
			return empty, errors.New("expected creation of scoped publisher policy")
		}
		if _, err := r.tofu(ctx, "apply", "-input=false", "-no-color", "-lock-timeout=60s", "hosting.tfplan"); err != nil {
			return empty, err
		}
		tracked, err = readHostingState(ctx, r, p)
		if err != nil {
			return empty, err
		}
		if _, err := planHosting(ctx, r, p, tracked, hostingPlanMode{Publish: true, Zero: true}); err != nil {
			return empty, err
		}
	}
	return dest, nil
}

// The owner removes the old infrastructure writers and hands off each
// dedicated source backend. Verify the pinned latest version through the
// tooling identity and refuse if any prior state still manages resources.
func verifyRetiredHostingStates(ctx context.Context, p hosting.Plan, c clients) error {
	var sources []hosting.SourceState
	if err := json.Unmarshal([]byte(p.Spec.Import.SourceStates), &sources); err != nil || len(sources) == 0 {
		return errors.New("adoption requires versioned retirement evidence for its source state")
	}
	target := p.Pair.Origin
	for _, source := range sources {
		if !name.MatchString(source.Bucket) || !account.MatchString(source.Owner) || !region.MatchString(source.Region) ||
			!stateKey.MatchString(source.Key) || source.Version == "" || source.Version == "null" ||
			source.Bucket == target.StateBucket && source.Key == target.StateKey {
			return errors.New("invalid retired source state binding")
		}
		client := awss3.NewFromConfig(c.tooling, func(o *awss3.Options) { o.Region = source.Region })
		obj, err := client.GetObject(ctx, &awss3.GetObjectInput{
			Bucket: &source.Bucket, Key: &source.Key, ExpectedBucketOwner: &source.Owner,
		})
		if err != nil {
			return fmt.Errorf("read retired source state: %w", err)
		}
		err = checkRetiredState(io.LimitReader(obj.Body, 16<<20), aws.ToString(obj.VersionId), source.Version)
		if err := errors.Join(err, obj.Body.Close()); err != nil {
			return err
		}
	}
	return nil
}

func checkRetiredState(body io.Reader, actual, reviewed string) error {
	var state struct {
		Version   int
		Resources []json.RawMessage
	}
	if actual != reviewed {
		return errors.New("latest source state version differs from the owner-reviewed handoff")
	}
	dec := json.NewDecoder(body)
	if err := dec.Decode(&state); err != nil || state.Version != 4 || state.Resources == nil || len(state.Resources) != 0 {
		return errors.New("retired source state must be a recognized state without resources")
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("invalid trailing retired state data")
	}
	return nil
}
