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

type run struct {
	dir string
	env []string
}

func (r run) tofu(ctx context.Context, args ...string) ([]byte, error) {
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

func (e *Engine) workspace(ctx context.Context, i Intent, c clients, dir string) (run, error) {
	r := run{dir: dir}
	if err := install(dir, e.archive); err != nil {
		return r, err
	}
	cred, err := c.tooling.Credentials.Retrieve(ctx)
	if err != nil {
		return r, err
	}
	// Isolate config, plugin search paths, CLI arguments and workspaces from
	// the current checkout. Use the same resolved tooling credentials as SDK.
	r.env = []string{"HOME=" + dir, "PATH=" + dir, "TF_IN_AUTOMATION=true", "TF_INPUT=false", "AWS_EC2_METADATA_DISABLED=true", "AWS_REGION=" + e.cfg.StateRegion, "AWS_ACCESS_KEY_ID=" + cred.AccessKeyID, "AWS_SECRET_ACCESS_KEY=" + cred.SecretAccessKey, "AWS_SESSION_TOKEN=" + cred.SessionToken}
	inputs := map[string]string{"account": i.Account, "region": i.Region, "provision_role": i.ProvisionRole, "session": "jaws-" + i.BindingID, "name": i.PhysicalName, "binding": i.BindingID, "data_role": i.DataRole, "recovery_role": i.RecoveryRole, "prefix": i.Prefix}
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

func checkState(data []byte, i Intent) (bool, error) {
	var doc struct {
		FormatVersion string `json:"format_version"`
		Values        struct {
			Root struct {
				Children  []json.RawMessage `json:"child_modules"`
				Resources []struct {
					Address string
					Values  struct {
						ID, Bucket string
						Tags       map[string]string
					}
				}
			} `json:"root_module"`
		}
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return false, err
	}
	if !strings.HasPrefix(doc.FormatVersion, "1.") || len(doc.Values.Root.Children) != 0 {
		return false, errors.New("unknown engine state; reconcile binding")
	}
	tracked := false
	for _, r := range doc.Values.Root.Resources {
		if !slices.Contains(addresses, r.Address) || r.Values.Bucket != i.PhysicalName {
			return false, errors.New("engine state contains another binding")
		}
		if r.Address == addresses[0] {
			if r.Values.ID != i.PhysicalName || (r.Values.Tags["JAWSBinding"] != "" && r.Values.Tags["JAWSBinding"] != i.BindingID) {
				return false, errors.New("conflicting S3 ownership in engine state")
			}
			tracked = true
		}
	}
	return tracked, nil
}

func checkPlan(data []byte, present bool) error {
	var doc struct {
		FormatVersion string `json:"format_version"`
		Changes       []struct {
			Address string
			Change  struct{ Actions []string }
		} `json:"resource_changes"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return err
	}
	if !strings.HasPrefix(doc.FormatVersion, "1.") || len(doc.Changes) != len(addresses) {
		return errors.New("incomplete OpenTofu plan")
	}
	seen := map[string]bool{}
	for _, r := range doc.Changes {
		a := r.Change.Actions
		if seen[r.Address] || !slices.Contains(addresses, r.Address) || len(a) != 1 || !slices.Contains([]string{"no-op", "create", "update"}, a[0]) {
			return errors.New("unexpected or destructive bucket plan; reconcile binding")
		}
		if r.Address == addresses[0] && (a[0] == "create") == present {
			return errors.New("bucket creation plan disagrees with observed ownership")
		}
		seen[r.Address] = true
	}
	return nil
}

// Ensure receives an admitted immutable reservation. Any error leaves the
// reservation in place. Each command that changes state takes the S3 lock.
func (e *Engine) Ensure(ctx context.Context, i Intent, previouslyReady bool) error {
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
	tracked, err := checkState(raw, i)
	if err != nil {
		return err
	}
	if previouslyReady && !tracked {
		return errors.New("ready binding lacks its recorded bucket state; hold for owner reconciliation")
	}
	present, err := exists(ctx, c.bucket, i.PhysicalName, i.Account, i.Region)
	if err != nil {
		return fmt.Errorf("cannot establish bucket ownership: %w", err)
	}
	if present {
		if err := prove(ctx, c, i, tracked); err != nil {
			return err
		}
		if !tracked {
			if _, err := r.tofu(ctx, "import", "-input=false", "-no-color", "-lock-timeout=60s", addresses[0], i.PhysicalName); err != nil {
				return err
			}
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
	if err := checkPlan(raw, present); err != nil {
		return err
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
		return applyError(output, err, i.PhysicalName, !present)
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

func applyError(output []byte, cause error, physical string, creating bool) error {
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
		if creating && ok && d.Address == addresses[0] && createConflict.MatchString(detail) {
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
	if err := checkEmptyState(raw); err != nil {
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

func checkEmptyState(data []byte) error {
	var doc struct {
		FormatVersion string `json:"format_version"`
		Values        struct {
			Root struct {
				Children  []json.RawMessage `json:"child_modules"`
				Resources []json.RawMessage `json:"resources"`
			} `json:"root_module"`
		} `json:"values"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return err
	}
	if !strings.HasPrefix(doc.FormatVersion, "1.") || len(doc.Values.Root.Children) != 0 || len(doc.Values.Root.Resources) != 0 {
		return errors.New("state is unknown or contains managed resources; hold reservation")
	}
	return nil
}
