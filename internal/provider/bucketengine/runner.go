package bucketengine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var addresses = []string{
	"aws_s3_bucket.private",
	"aws_s3_bucket_ownership_controls.private",
	"aws_s3_bucket_policy.private",
	"aws_s3_bucket_public_access_block.private",
	"aws_s3_bucket_server_side_encryption_configuration.private",
	"aws_s3_bucket_versioning.private",
}

func sessionARN(i Intent) string {
	return "arn:aws:sts::" + i.Account + ":assumed-role/" + filepath.Base(i.ProvisionRole) + "/jaws-" + i.BindingID
}

type layout bool

const (
	rootLayout  layout = false
	childLayout layout = true
)

func (l layout) address(addr string) string {
	if l == childLayout {
		return childName + "." + addr
	}
	return addr
}

type run struct {
	dir            string
	env            []string
	registryDigest string
}

func (r run) tofu(ctx context.Context, args ...string) ([]byte, error) {
	if r.registryDigest != "" {
		if err := verifyRegistry(r.dir, r.registryDigest); err != nil {
			return nil, err
		}
	}
	cmd := exec.CommandContext(ctx, filepath.Join(r.dir, "tofu"), args...)
	cmd.Dir = r.dir
	cmd.Env = r.env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stdout.Bytes(), fmt.Errorf("OpenTofu %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

var stateKey = regexp.MustCompile(`^[a-zA-Z0-9._/-]+$`)

func (e *Engine) backendArgs(i Intent) ([]string, error) {
	if !bindingID.MatchString(i.BindingID) || !stateKey.MatchString(i.StateKey) ||
		path.Clean(i.StateKey) != i.StateKey || path.IsAbs(i.StateKey) || strings.HasPrefix(i.StateKey, "../") ||
		path.Base(i.StateKey) != i.BindingID+".tfstate" {
		return nil, errors.New("invalid recorded bucket state key")
	}
	init := []string{"init", "-no-color", "-input=false", "-lockfile=readonly", "-backend-config=bucket=" + e.cfg.StateBucket, "-backend-config=region=" + e.cfg.StateRegion, "-backend-config=key=" + i.StateKey, "-backend-config=allowed_account_ids=[\"" + e.cfg.ToolingAccount + "\"]"}
	if e.cfg.StateKMSKey != "" {
		init = append(init, "-backend-config=kms_key_id="+e.cfg.StateKMSKey)
	}
	return init, nil
}

func (e *Engine) installRoot(ctx context.Context, dir string) (run, error) {
	r := run{dir: dir}
	if err := install(dir, e.archive, e.registryDigest); err != nil {
		return r, err
	}
	if e.adopted != nil {
		if err := os.WriteFile(filepath.Join(dir, "main.tf"), adoptedModule, 0600); err != nil {
			return r, err
		}
	}
	if e.layout == childLayout {
		// The registry's Git transport also invokes system utilities. Fetch with
		// an isolated home, no customer credentials, and only HTTPS enabled.
		r.env = []string{"HOME=" + dir, "PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=https", "GIT_TERMINAL_PROMPT=0"}
		if _, err := r.tofu(ctx, "get", "-no-color"); err != nil {
			return r, err
		}
		r.registryDigest = e.registryDigest
		if err := verifyRegistry(dir, r.registryDigest); err != nil {
			return r, err
		}
	}
	return r, nil
}

func (e *Engine) workspace(ctx context.Context, i Intent, c clients, dir string) (run, error) {
	r, err := e.installRoot(ctx, dir)
	if err != nil {
		return r, err
	}
	cred, err := c.tooling.Credentials.Retrieve(ctx)
	if err != nil {
		return r, err
	}
	// Isolate config, plugin search paths, CLI arguments and workspaces from
	// the current checkout. Use the same resolved tooling credentials as SDK.
	r.env = []string{"HOME=" + dir, "PATH=" + dir, "TF_IN_AUTOMATION=true", "TF_INPUT=false", "AWS_EC2_METADATA_DISABLED=true", "AWS_REGION=" + e.cfg.StateRegion, "AWS_ACCESS_KEY_ID=" + cred.AccessKeyID, "AWS_SECRET_ACCESS_KEY=" + cred.SecretAccessKey, "AWS_SESSION_TOKEN=" + cred.SessionToken}
	inputs := map[string]any{"account": i.Account, "region": i.Region, "provision_role": i.ProvisionRole, "session": "jaws-" + i.BindingID, "name": i.PhysicalName, "binding": i.BindingID, "data_role": i.DataRole, "recovery_role": i.RecoveryRole, "prefix": i.Prefix}
	if i.ReaderRole != "" {
		inputs["reader_role"] = i.ReaderRole
	}
	if e.adopted != nil {
		delete(inputs, "binding")
		delete(inputs, "data_role")
		delete(inputs, "recovery_role")
		delete(inputs, "prefix")
		inputs["adopted_tags"] = e.adopted.Tags
		inputs["adopted_policy"] = e.adopted.Policy
	}
	b, err := json.Marshal(inputs)
	if err != nil {
		return r, err
	}
	if err := os.WriteFile(filepath.Join(dir, "bucket.auto.tfvars.json"), b, 0600); err != nil {
		return r, err
	}
	init, err := e.backendArgs(i)
	if err != nil {
		return r, err
	}
	_, err = r.tofu(ctx, init...)
	return r, err
}

type stateModule struct {
	Address   string
	Children  []stateModule `json:"child_modules"`
	Resources []struct {
		Address string
		Values  struct {
			ID, Bucket string
			Tags       map[string]string
		}
	}
}

type inspectedState struct{ tracked, moving bool }

func (l layout) checkState(data []byte, i Intent) (inspectedState, error) {
	var doc struct {
		FormatVersion string `json:"format_version"`
		Values        struct {
			Root stateModule `json:"root_module"`
		}
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return inspectedState{}, err
	}
	m := doc.Values.Root
	if !strings.HasPrefix(doc.FormatVersion, "1.") || m.Address != "" {
		return inspectedState{}, errors.New("unknown engine state; reconcile binding")
	}
	stored := rootLayout
	if len(m.Children) != 0 {
		if l != childLayout || len(m.Children) != 1 || len(m.Resources) != 0 ||
			m.Children[0].Address != childName || len(m.Children[0].Children) != 0 {
			return inspectedState{}, errors.New("unexpected module in bucket state; reconcile binding")
		}
		m = m.Children[0]
		stored = childLayout
	}
	result := inspectedState{moving: l == childLayout && stored == rootLayout && len(m.Resources) != 0}
	seen := map[string]bool{}
	for _, r := range m.Resources {
		base := strings.TrimPrefix(r.Address, childName+".")
		if seen[r.Address] || !slices.Contains(addresses, base) || r.Address != stored.address(base) || r.Values.Bucket != i.PhysicalName {
			return inspectedState{}, errors.New("engine state contains another binding or an unexpected address")
		}
		seen[r.Address] = true
		if base == addresses[0] {
			if r.Values.ID != i.PhysicalName || (r.Values.Tags["JAWSBinding"] != "" && r.Values.Tags["JAWSBinding"] != i.BindingID) {
				return inspectedState{}, errors.New("conflicting S3 ownership in engine state")
			}
			result.tracked = true
		}
	}
	if result.moving && len(seen) != len(addresses) {
		return inspectedState{}, errors.New("incomplete legacy state; finish reconciliation with the previous module pin")
	}
	return result, nil
}

func (l layout) checkPlan(data []byte, present, moving bool) error {
	var doc struct {
		FormatVersion string `json:"format_version"`
		Errored       bool
		Changes       []struct {
			Address  string
			Previous string `json:"previous_address"`
			Change   struct{ Actions []string }
		} `json:"resource_changes"`
		Drift []json.RawMessage `json:"resource_drift"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return err
	}
	if doc.Errored || !strings.HasPrefix(doc.FormatVersion, "1.") || len(doc.Changes) != len(addresses) {
		return errors.New("incomplete OpenTofu plan")
	}
	if moving && (l != childLayout || !present || len(doc.Drift) != 0) {
		return errors.New("bucket migration requires an existing bucket and a drift-free plan")
	}
	seen := map[string]bool{}
	for _, r := range doc.Changes {
		base := strings.TrimPrefix(r.Address, childName+".")
		a := r.Change.Actions
		if seen[r.Address] || !slices.Contains(addresses, base) || r.Address != l.address(base) ||
			len(a) != 1 || !slices.Contains([]string{"no-op", "create", "update"}, a[0]) {
			return errors.New("unexpected or destructive bucket plan; reconcile binding")
		}
		if moving {
			if r.Previous != base || a[0] != "no-op" {
				return errors.New("bucket migration requires six unchanged resources with their exact previous addresses")
			}
		} else if r.Previous != "" {
			return errors.New("unexpected move in bucket plan")
		}
		if base == addresses[0] && (a[0] == "create") == present {
			return errors.New("bucket creation plan disagrees with observed ownership")
		}
		seen[r.Address] = true
	}
	return nil
}

// State repair is allowed only after the independent S3 and CloudTrail checks
// establish ownership. The import targets the selected execution layout.
func (l layout) resume(ctx context.Context, r run, c clients, i Intent, tracked bool) error {
	if err := prove(ctx, c, i, tracked); err != nil {
		return err
	}
	if tracked {
		return nil
	}
	_, err := r.tofu(ctx, "import", "-input=false", "-no-color", "-lock-timeout=60s", l.address(addresses[0]), i.PhysicalName)
	return err
}

// Ensure receives an admitted immutable reservation. Any error leaves the
// reservation in place. Each command that changes state takes the S3 lock.
func (e *Engine) Ensure(ctx context.Context, i Intent, previouslyReady bool) error {
	if e.adopted != nil {
		return e.ensureAdopted(ctx, i, previouslyReady)
	}
	if i.PhysicalName == e.cfg.StateBucket {
		return errors.New("target is the protected state bucket")
	}
	if !bindingID.MatchString(i.BindingID) {
		return errors.New("invalid reservation ID")
	}
	c, err := e.connect(ctx, i)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "jaws-private-bucket-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	r, err := e.workspace(ctx, i, c, dir)
	if err != nil {
		return err
	}
	raw, err := r.tofu(ctx, "show", "-json")
	if err != nil {
		return err
	}
	state, err := e.layout.checkState(raw, i)
	if err != nil {
		return err
	}
	tracked := state.tracked
	if previouslyReady && !tracked {
		return errors.New("ready binding lacks its recorded bucket state; hold for owner reconciliation")
	}
	present, err := exists(ctx, c.bucket, i.PhysicalName, i.Account, i.Region)
	if err != nil {
		return fmt.Errorf("cannot establish bucket ownership: %w", err)
	}
	if present {
		if err := e.layout.resume(ctx, r, c, i, tracked); err != nil {
			return err
		}
	} else {
		if tracked || previouslyReady {
			return errors.New("managed bucket is absent; hold reservation for owner reconciliation")
		}
		if err := CheckCreateRegion(i.Region); err != nil {
			return err
		}
	}
	if _, err := r.tofu(ctx, "plan", "-input=false", "-no-color", "-lock-timeout=60s", "-out=reviewed.tfplan"); err != nil {
		return err
	}
	raw, err = r.tofu(ctx, "show", "-json", "reviewed.tfplan")
	if err != nil {
		return err
	}
	if err := e.layout.checkPlan(raw, present, state.moving); err != nil {
		return err
	}
	if e.registryDigest == RegistryDigest {
		if err := checkPlannedPolicy(raw, i); err != nil {
			return err
		}
	}
	current, err := exists(ctx, c.bucket, i.PhysicalName, i.Account, i.Region)
	if err != nil {
		return err
	}
	if current != present {
		if current && !tracked && !previouslyReady {
			if err := prove(ctx, c, i, false); errors.Is(err, ErrNameTaken) {
				return err
			}
		}
		return errors.New("target changed while planning; reconcile the original reservation before a fresh preview")
	}
	if current {
		if err := prove(ctx, c, i, tracked); err != nil {
			return err
		}
	}
	output, err := r.tofu(ctx, "apply", "-json", "-input=false", "-lock-timeout=60s", "reviewed.tfplan")
	if err != nil {
		return e.layout.applyError(output, err, i.PhysicalName, !present)
	}
	liveTag, err := tag(ctx, c.bucket, i)
	if err != nil {
		return err
	}
	if liveTag != i.BindingID {
		return errors.New("bound bucket lacks the reservation's ownership tag")
	}
	return ready(ctx, c.bucket, i)
}

// ErrNameTaken requires an explicit foreign-namespace collision from the create
// operation. A lost response or same-account conflict can result from an earlier
// successful write by this reservation and always needs ownership reconciliation.
var ErrNameTaken = errors.New("S3 rejected the reviewed bucket name; reconcile the reservation and preview again")

var createConflict = regexp.MustCompile(`^operation error S3: CreateBucket, https response error StatusCode: 409, RequestID: [A-Za-z0-9-]+, HostID: [A-Za-z0-9/+=_-]+, (?:api error )?BucketAlreadyExists:`)

func (l layout) applyError(output []byte, cause error, physical string, creating bool) error {
	decoder := json.NewDecoder(bytes.NewReader(output))
	var messages []string
	confirmed := false
	for {
		var row struct {
			Type       string
			Diagnostic struct{ Severity, Address, Summary string }
		}
		if err := decoder.Decode(&row); err != nil {
			if err != io.EOF {
				return fmt.Errorf("reading OpenTofu apply diagnostic: %w", errors.Join(cause, err))
			}
			break
		}
		d := row.Diagnostic
		if row.Type != "diagnostic" || d.Severity != "error" {
			continue
		}
		messages = append(messages, d.Summary)
		detail, ok := strings.CutPrefix(d.Summary, "creating S3 Bucket ("+physical+"): ")
		if creating && ok && d.Address == l.address(addresses[0]) && createConflict.MatchString(detail) {
			confirmed = true
		}
	}
	if confirmed && len(messages) == 1 {
		return ErrNameTaken
	}
	if len(messages) != 0 {
		return fmt.Errorf("%w: %s", cause, strings.Join(messages, ", "))
	}
	return cause
}

// VerifyConflict runs after the owner drains writers and authorizes release of
// a recorded S3 create collision. Check the original backend, then the account.
func (e *Engine) VerifyConflict(ctx context.Context, i Intent) error {
	c, err := e.connect(ctx, i)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "jaws-bucket-reconcile-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	r, err := e.workspace(ctx, i, c, dir)
	if err != nil {
		return err
	}
	raw, err := r.tofu(ctx, "show", "-json")
	if err != nil {
		return err
	}
	if err := e.layout.checkEmptyState(raw); err != nil {
		return err
	}
	owned, err := accountOwns(ctx, c.bucket, i.PhysicalName)
	if err != nil || !owned {
		return err
	}
	other, err := tag(ctx, c.bucket, i)
	if err != nil {
		return err
	}
	if !competingCreate(ctx, c, i, other) {
		return errors.New("workload account owns the name without proof of a competing reservation; hold for reconciliation")
	}
	return nil
}

func (l layout) checkEmptyState(data []byte) error {
	var doc struct {
		FormatVersion string `json:"format_version"`
		Values        struct {
			Root stateModule `json:"root_module"`
		}
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return err
	}
	m := doc.Values.Root
	if !strings.HasPrefix(doc.FormatVersion, "1.") || m.Address != "" || len(m.Resources) != 0 {
		return errors.New("state is unknown or contains managed resources; hold reservation")
	}
	if len(m.Children) == 0 {
		return nil
	}
	if l == childLayout && len(m.Children) == 1 && m.Children[0].Address == childName &&
		len(m.Children[0].Resources) == 0 && len(m.Children[0].Children) == 0 {
		return nil
	}
	return errors.New("bucket state contains resources or unexpected child modules; hold reservation")
}
