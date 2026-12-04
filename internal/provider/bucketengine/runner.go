package bucketengine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
		return nil, fmt.Errorf("OpenTofu %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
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
	init := []string{"init", "-no-color", "-input=false", "-lockfile=readonly", "-backend-config=bucket=" + e.cfg.StateBucket, "-backend-config=region=" + e.cfg.StateRegion, "-backend-config=key=jaws/private-bucket/" + i.PhysicalName + "/" + i.BindingID + ".tfstate", "-backend-config=allowed_account_ids=[\"" + e.cfg.ToolingAccount + "\"]"}
	if e.cfg.StateKMSKey != "" {
		init = append(init, "-backend-config=kms_key_id="+e.cfg.StateKMSKey)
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
	} else if tracked || previouslyReady {
		return errors.New("managed bucket is absent; hold reservation for owner reconciliation")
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
		return errors.New("target changed while planning; retry reservation")
	}
	if current {
		if err := prove(ctx, c, i, tracked); err != nil {
			return err
		}
	}
	if _, err := r.tofu(ctx, "apply", "-input=false", "-no-color", "-lock-timeout=60s", "reviewed.tfplan"); err != nil {
		return err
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
