package bucketengine

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/Jaws-Platform/core/internal/workload/images"
	"github.com/aws/aws-sdk-go-v2/config"
)

//go:embed image/main.tf
var imageRoot []byte

func ImageDigest() string {
	return fmt.Sprintf("%x", sha256.Sum256(bytes.Join([][]byte{imageRoot, providerLock}, []byte{0})))
}

const (
	privateRepositoryAddr = "aws_ecr_repository.private[0]"
	keepImagesAddr        = "aws_ecr_lifecycle_policy.keep[0]"
	publicRepositoryAddr  = "aws_ecrpublic_repository.public[0]"
	publisherRoleAddr     = "aws_iam_role.publisher[0]"
	publisherPushAddr     = "aws_iam_role_policy.push[0]"
)

var (
	repositoryName = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*(/[a-z0-9]+([._-][a-z0-9]+)*)*$`)
	roleName       = regexp.MustCompile(`^[A-Za-z0-9+=,.@_-]{1,64}$`)
)

type ImageEngine struct{ base *Engine }

func NewImage(cfg Config) (*ImageEngine, error) {
	base, err := New(cfg)
	if err != nil {
		return nil, err
	}
	return &ImageEngine{base}, nil
}

// imageKind names the root's mode and the address whose presence in state
// means this binding owns the resource.
func imageKind(p images.Plan) (kind, primary string) {
	switch {
	case p.Binding.Kind == images.PublisherKind:
		return "publisher", publisherRoleAddr
	case p.Spec.Public:
		return "public", publicRepositoryAddr
	}
	return "private", privateRepositoryAddr
}

func imageInputs(p images.Plan) (map[string]any, error) {
	b, s := p.Binding, p.Spec
	kind, _ := imageKind(p)
	valid := repositoryName.MatchString(b.PhysicalName) && len(b.PhysicalName) <= 205
	switch kind {
	case "publisher":
		valid = roleName.MatchString(b.PhysicalName) && s.Subject != "" && !s.Public && s.KeepImages == 0
	case "public":
		valid = valid && b.Region == "us-east-1" && s.KeepImages == 0
	}
	if !valid || s.KeepImages < 0 || kind != "publisher" && s.Subject+s.PrivateTargets+s.PublicTargets != "" ||
		!account.MatchString(b.Account) || !region.MatchString(b.Region) || !bindingID.MatchString(b.ID) {
		return nil, errors.New("invalid image repository or publisher binding")
	}
	parts := role.FindStringSubmatch(b.ProvisionRole)
	if parts == nil || parts[1] != b.Account {
		return nil, errors.New("provisioning role does not belong to the bound account")
	}
	list := func(joined string) []string {
		if joined == "" {
			return []string{}
		}
		return strings.Split(joined, ",")
	}
	return map[string]any{
		"account": b.Account, "region": b.Region, "provision_role": b.ProvisionRole, "session": "jaws-" + b.ID,
		"binding": b.ID, "name": b.PhysicalName, "kind": kind, "keep_images": s.KeepImages, "subject": s.Subject,
		"private_repositories": list(s.PrivateTargets), "public_repositories": list(s.PublicTargets),
	}, nil
}

// inspectImageState accepts only this binding's own resources. It returns the
// tracked addresses.
func inspectImageState(raw []byte, p images.Plan) (map[string]bool, error) {
	var doc struct {
		Format string `json:"format_version"`
		Values struct {
			Root struct {
				Children  []json.RawMessage `json:"child_modules"`
				Resources []struct {
					Address, Mode string
					Values        struct {
						Name           string
						RepositoryName string `json:"repository_name"`
						Repository     string
						Role           string
						Tags           map[string]string
					}
				}
			} `json:"root_module"`
		}
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(doc.Format, "1.") || len(doc.Values.Root.Children) != 0 {
		return nil, errors.New("unrecognized or shared image state")
	}
	_, primary := imageKind(p)
	b := p.Binding
	tracked := map[string]bool{}
	for _, r := range doc.Values.Root.Resources {
		if r.Mode == "data" {
			continue
		}
		v := r.Values
		name, owned := v.Name, v.Tags["JAWSBinding"] == b.ID
		switch r.Address {
		case publicRepositoryAddr:
			name = v.RepositoryName
		case keepImagesAddr:
			name, owned = v.Repository, primary == privateRepositoryAddr
		case publisherPushAddr:
			name, owned = v.Role, primary == publisherRoleAddr
		case privateRepositoryAddr, publisherRoleAddr:
		default:
			owned = false
		}
		if r.Mode != "managed" || tracked[r.Address] || !owned || name != b.PhysicalName ||
			r.Address != primary && r.Address != keepImagesAddr && r.Address != publisherPushAddr {
			return nil, fmt.Errorf("unexpected resource in protected image state: %s", r.Address)
		}
		tracked[r.Address] = true
	}
	if len(tracked) != 0 && !tracked[primary] {
		return nil, errors.New("image state lacks its repository or role; hold for owner reconciliation")
	}
	return tracked, nil
}

// checkImagePlan allows a create of what is not tracked and an in-place
// update of what is. Only the lifecycle policy can be removed, when the
// project stops pruning. It reports whether the plan changes anything.
func checkImagePlan(raw []byte, p images.Plan, tracked map[string]bool) (bool, error) {
	var plan struct {
		Format  string `json:"format_version"`
		Errored bool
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
	if plan.Errored || !strings.HasPrefix(plan.Format, "1.") {
		return false, errors.New("image plan cannot be verified")
	}
	_, primary := imageKind(p)
	expected := []string{primary}
	switch {
	case primary == publisherRoleAddr:
		expected = append(expected, publisherPushAddr)
	case primary == privateRepositoryAddr && (p.Spec.KeepImages > 0 || tracked[keepImagesAddr]):
		expected = append(expected, keepImagesAddr)
	}
	seen := map[string]bool{}
	writes := false
	for _, r := range plan.Changes {
		if r.Mode == "data" {
			continue
		}
		a := r.Change.Actions
		if r.Mode != "managed" || !slices.Contains(expected, r.Address) || seen[r.Address] || r.Previous != "" ||
			len(r.Change.Importing) != 0 && string(r.Change.Importing) != "null" || len(a) != 1 {
			return false, fmt.Errorf("unexpected image plan operation at %s", r.Address)
		}
		switch {
		case a[0] == "no-op" && tracked[r.Address]:
		case a[0] == "create" && !tracked[r.Address],
			a[0] == "update" && tracked[r.Address],
			a[0] == "delete" && tracked[r.Address] && r.Address == keepImagesAddr && p.Spec.KeepImages == 0:
			writes = true
		default:
			return false, fmt.Errorf("image plan must preserve tracked resources (%s, %v)", r.Address, a)
		}
		seen[r.Address] = true
	}
	if len(seen) != len(expected) {
		return false, errors.New("image plan is missing expected resources")
	}
	return writes, nil
}

func imageOutput(raw []byte, p images.Plan) (images.Output, error) {
	var doc struct {
		ARN, URI struct{ Value string }
	}
	b := p.Binding
	out := images.Output{Kind: b.Kind, Project: b.Project, Name: b.Name, Subject: p.Spec.Subject}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return out, err
	}
	out.ARN, out.URI = doc.ARN.Value, doc.URI.Value
	if !strings.Contains(out.ARN, ":"+b.Account+":") {
		return out, errors.New("created image resource is outside the bound account")
	}
	if b.Kind == images.Kind {
		registry, ok := strings.CutSuffix(out.URI, "/"+b.PhysicalName)
		if !ok {
			return out, errors.New("repository address disagrees with the reviewed name")
		}
		out.Registry = registry
	}
	return out, nil
}

// Ensure applies one saved, inspected plan to the binding's own backend.
// A second plan must then show no change.
func (e *ImageEngine) Ensure(ctx context.Context, p images.Plan, previouslyReady bool) (images.Output, error) {
	var empty images.Output
	b := p.Binding
	inputs, err := imageInputs(p)
	if err != nil {
		return empty, err
	}
	engine, err := e.base.WithBackend(b.StateBucket, b.StateRegion, b.StateKMSKey, "")
	if err != nil {
		return empty, err
	}
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(engine.cfg.StateRegion))
	if err != nil {
		return empty, err
	}
	i := Intent{BindingID: b.ID, PhysicalName: b.PhysicalName, Account: b.Account, Region: b.Region, ProvisionRole: b.ProvisionRole, StateKey: b.StateKey}
	c, err := engine.session(ctx, i, cfg)
	if err != nil {
		return empty, err
	}
	dir, err := os.MkdirTemp("", "jaws-image-")
	if err != nil {
		return empty, err
	}
	defer os.RemoveAll(dir)
	r, err := engine.installRoot(ctx, dir)
	if err != nil {
		return empty, err
	}
	vars, err := json.Marshal(inputs)
	if err != nil {
		return empty, err
	}
	for name, data := range map[string][]byte{"main.tf": imageRoot, "image.auto.tfvars.json": vars} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			return empty, err
		}
	}
	cred, err := c.tooling.Credentials.Retrieve(ctx)
	if err != nil {
		return empty, err
	}
	r.env = []string{"HOME=" + dir, "PATH=" + dir, "TF_IN_AUTOMATION=true", "TF_INPUT=false", "AWS_EC2_METADATA_DISABLED=true",
		"AWS_REGION=" + engine.cfg.StateRegion, "AWS_ACCESS_KEY_ID=" + cred.AccessKeyID,
		"AWS_SECRET_ACCESS_KEY=" + cred.SecretAccessKey, "AWS_SESSION_TOKEN=" + cred.SessionToken}
	args, err := engine.backendArgs(i)
	if err != nil {
		return empty, err
	}
	if _, err := r.tofu(ctx, args...); err != nil {
		return empty, err
	}
	plan := func() (bool, error) {
		raw, err := r.tofu(ctx, "show", "-json")
		if err != nil {
			return false, err
		}
		tracked, err := inspectImageState(raw, p)
		if err != nil {
			return false, err
		}
		if previouslyReady && len(tracked) == 0 {
			return false, errors.New("ready binding lacks its recorded image state; hold for owner reconciliation")
		}
		if _, err := r.tofu(ctx, "plan", "-out=image.tfplan", "-input=false", "-no-color", "-lock-timeout=60s"); err != nil {
			return false, err
		}
		if raw, err = r.tofu(ctx, "show", "-json", "image.tfplan"); err != nil {
			return false, err
		}
		return checkImagePlan(raw, p, tracked)
	}
	writes, err := plan()
	if err != nil {
		return empty, err
	}
	if writes {
		if _, err := r.tofu(ctx, "apply", "-input=false", "-no-color", "-lock-timeout=60s", "image.tfplan"); err != nil {
			return empty, err
		}
		previouslyReady = true
		if writes, err = plan(); err != nil {
			return empty, err
		}
		if writes {
			return empty, errors.New("image resources did not settle after apply")
		}
	}
	raw, err := r.tofu(ctx, "output", "-json")
	if err != nil {
		return empty, err
	}
	return imageOutput(raw, p)
}
