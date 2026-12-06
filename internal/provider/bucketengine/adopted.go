package bucketengine

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"

	"github.com/aws/aws-sdk-go-v2/service/s3"
)

//go:embed adopted/main.tf
var adoptedModule []byte

func AdoptedModuleDigest() string { return fingerprint(adoptedModule) }

type AdoptedConfig struct {
	Policy string            `json:"policy"`
	Tags   map[string]string `json:"tags"`
}

func (c AdoptedConfig) Digest() string {
	data, _ := json.Marshal(c)
	return fingerprint(data)
}

func (e Engine) WithAdopted(c AdoptedConfig) (*Engine, error) {
	var policy map[string]json.RawMessage
	if json.Unmarshal([]byte(c.Policy), &policy) != nil || policy["Statement"] == nil || c.Tags == nil || c.Tags["JAWSBinding"] != "" {
		return nil, errors.New("invalid adopted bucket controls")
	}
	e.layout = rootLayout
	e.registryDigest = ""
	e.adopted = &c
	return &e, nil
}

func (e *Engine) verifyAdopted(ctx context.Context, c *s3.Client, i Intent) error {
	if e.adopted == nil {
		return errors.New("missing adopted bucket controls")
	}
	if err := readyPolicy(ctx, c, i, e.adopted.Policy); err != nil {
		return err
	}
	tags, err := c.GetBucketTagging(ctx, &s3.GetBucketTaggingInput{
		Bucket: &i.PhysicalName, ExpectedBucketOwner: &i.Account,
	})
	if code(err, "NoSuchTagSet") && len(e.adopted.Tags) == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	observed := make(map[string]string, len(tags.TagSet))
	for _, tag := range tags.TagSet {
		if tag.Key == nil || tag.Value == nil {
			return errors.New("incomplete bucket tags")
		}
		observed[*tag.Key] = *tag.Value
	}
	if !maps.Equal(e.adopted.Tags, observed) {
		return errors.New("bucket tags differ from the approved adoption")
	}
	return nil
}

func (e *Engine) ensureAdopted(ctx context.Context, i Intent, previouslyReady bool) error {
	if !previouslyReady {
		return errors.New("only the approved adoption command may register this existing bucket")
	}
	c, err := e.connect(ctx, i)
	if err != nil {
		return err
	}
	present, err := exists(ctx, c.bucket, i.PhysicalName, i.Account, i.Region)
	if err != nil {
		return err
	}
	if !present {
		return errors.New("adopted bucket is absent; reconcile the binding")
	}
	if err := e.verifyAdopted(ctx, c.bucket, i); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "jaws-adopted-bucket-")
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
	state, err := rootLayout.checkState(raw, i)
	if err != nil {
		return err
	}
	if !state.tracked {
		return errors.New("adopted binding lacks its bucket state")
	}
	if _, err := r.tofu(ctx, "plan", "-input=false", "-no-color", "-lock-timeout=60s", "-out=reviewed.tfplan"); err != nil {
		return err
	}
	raw, err = r.tofu(ctx, "show", "-json", "reviewed.tfplan")
	if err != nil {
		return err
	}
	if err := rootLayout.checkPlan(raw, true, false); err != nil {
		return err
	}
	var plan struct {
		Drift   []json.RawMessage `json:"resource_drift"`
		Changes []struct {
			Change struct {
				Actions []string
			}
		} `json:"resource_changes"`
	}
	if err := json.Unmarshal(raw, &plan); err != nil {
		return err
	}
	if len(plan.Drift) != 0 {
		return errors.New("adopted bucket drift requires a fresh protected review")
	}
	for _, resource := range plan.Changes {
		if !slices.Equal(resource.Change.Actions, []string{"no-op"}) {
			return errors.New("adopted bucket plan requires a fresh protected review")
		}
	}
	return nil
}
