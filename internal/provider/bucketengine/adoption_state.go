package bucketengine

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Jaws-Platform/core/internal/workload/bucket"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

const adoptionStateLimit = 8 << 20

var adoptionKey = regexp.MustCompile(`^[a-zA-Z0-9._=/-]+\.tfstate$`)

func validAdoptionKey(key string) bool {
	return adoptionKey.MatchString(key) && path.Clean(key) == key && !path.IsAbs(key) && !strings.HasPrefix(key, "../")
}

type AdoptionBackend struct {
	client *s3.Client
	cfg    Config
}

func (e *Engine) OpenAdoptionBackend(ctx context.Context, i Intent) (*AdoptionBackend, error) {
	c, err := e.connect(ctx, i)
	if err != nil {
		return nil, err
	}
	if i.PhysicalName == e.cfg.StateBucket {
		return nil, errors.New("adoption targets the protected state bucket")
	}
	present, err := exists(ctx, c.bucket, i.PhysicalName, i.Account, i.Region)
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, errors.New("adoption requires the existing bucket")
	}
	if err := e.verifyAdopted(ctx, c.bucket, i); err != nil {
		return nil, err
	}
	if err := checkStorage(ctx, c.state, e.cfg.StateBucket, e.cfg.ToolingAccount, true, e.cfg.StateKMSKey); err != nil {
		return nil, err
	}
	return &AdoptionBackend{client: c.state, cfg: e.cfg}, nil
}

func (a *AdoptionBackend) Read(ctx context.Context, key string) (bucket.AdoptionVersion, error) {
	if !validAdoptionKey(key) {
		return bucket.AdoptionVersion{}, errors.New("invalid adoption state key")
	}
	out, err := a.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: &a.cfg.StateBucket, Key: &key, ExpectedBucketOwner: &a.cfg.ToolingAccount,
	})
	if code(err, "NotFound", "NoSuchKey", "404") {
		return bucket.AdoptionVersion{}, nil
	}
	if code(err, "AccessDenied", "Forbidden", "403") {
		// With prefix-scoped inventory, S3 can return 403 for an absent
		// key. Confirm absence with an explicit exact-prefix request.
		list, listErr := a.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket: &a.cfg.StateBucket, Prefix: &key, ExpectedBucketOwner: &a.cfg.ToolingAccount, MaxKeys: aws.Int32(2),
		})
		if listErr == nil && list != nil && !aws.ToBool(list.IsTruncated) &&
			!slices.ContainsFunc(list.Contents, func(object types.Object) bool { return aws.ToString(object.Key) == key }) {
			return bucket.AdoptionVersion{}, nil
		}
	}
	if err != nil {
		return bucket.AdoptionVersion{}, err
	}
	defer out.Body.Close()
	data, err := io.ReadAll(io.LimitReader(out.Body, adoptionStateLimit+1))
	if err != nil {
		return bucket.AdoptionVersion{}, err
	}
	version, etag := aws.ToString(out.VersionId), aws.ToString(out.ETag)
	if version == "" || version == "null" || etag == "" || len(data) > adoptionStateLimit {
		return bucket.AdoptionVersion{}, errors.New("state is oversized or lacks versioned identity")
	}
	return bucket.AdoptionVersion{Version: version, ETag: etag, SHA: fingerprint(data)}, nil
}

func (a *AdoptionBackend) put(key string, data []byte) *s3.PutObjectInput {
	req := &s3.PutObjectInput{
		Bucket: &a.cfg.StateBucket, Key: &key, ExpectedBucketOwner: &a.cfg.ToolingAccount,
		Body: bytes.NewReader(data), ContentType: aws.String("application/json"),
		ServerSideEncryption: types.ServerSideEncryptionAes256,
	}
	if a.cfg.StateKMSKey != "" {
		req.ServerSideEncryption = types.ServerSideEncryptionAwsKms
		req.SSEKMSKeyId = &a.cfg.StateKMSKey
	}
	return req
}

func (a *AdoptionBackend) Write(ctx context.Context, key string, data []byte, prior bucket.AdoptionVersion) (bucket.AdoptionVersion, error) {
	if !validAdoptionKey(key) || len(data) == 0 || len(data) > adoptionStateLimit {
		return bucket.AdoptionVersion{}, errors.New("invalid adoption state payload or key")
	}
	req := a.put(key, data)
	if prior.Version == "" {
		req.IfNoneMatch = aws.String("*")
	} else {
		req.IfMatch = &prior.ETag
	}
	result, err := a.client.PutObject(ctx, req)
	if err != nil {
		return bucket.AdoptionVersion{}, fmt.Errorf("conditional state write: %w", err)
	}
	current, err := a.Read(ctx, key)
	if err != nil {
		return bucket.AdoptionVersion{}, err
	}
	if current.Version != aws.ToString(result.VersionId) || current.SHA != fingerprint(data) {
		return bucket.AdoptionVersion{}, errors.New("could not verify exact state version after conditional write")
	}
	return current, nil
}

func (a *AdoptionBackend) Lock(ctx context.Context, key string) (func(context.Context) error, error) {
	if !validAdoptionKey(key) {
		return nil, errors.New("invalid adoption lock key")
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	// The body has the same fields as OpenTofu's S3 lock file.
	data, err := json.Marshal(struct {
		ID, Operation, Info, Who, Version string
		Created                           time.Time
		Path                              string
	}{hex.EncodeToString(nonce[:]), "jaws adopt", "", "jaws-core", Version, time.Now().UTC(), a.cfg.StateBucket + "/" + key})
	if err != nil {
		return nil, err
	}
	lockKey := key + ".tflock"
	req := a.put(lockKey, data)
	req.IfNoneMatch = aws.String("*")
	held, err := a.client.PutObject(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("lock %s: %w", key, err)
	}
	if aws.ToString(held.ETag) == "" {
		return nil, fmt.Errorf("adoption lock %s needs operator recovery", key)
	}
	return func(ctx context.Context) error {
		_, err := a.client.DeleteObject(ctx, &s3.DeleteObjectInput{
			Bucket: &a.cfg.StateBucket, Key: &lockKey, ExpectedBucketOwner: &a.cfg.ToolingAccount, IfMatch: held.ETag,
		})
		if err != nil {
			return fmt.Errorf("release adoption lock %s: %w", key, err)
		}
		return nil
	}, nil
}

// LegacyWriterHold pins the live bucket policy that freezes the legacy executor
// on the old state and lock while leaving the worker and data paths alone.
type LegacyWriterHold struct {
	SourceKey     string `json:"source_key"`
	SourceVersion string `json:"source_version"`
	WriterRole    string `json:"writer_role"`
	PolicySHA     string `json:"policy_sha256"`
}

func AdoptionHoldPolicyDigest(document string) (string, error) {
	var parsed map[string]any
	if err := json.Unmarshal([]byte(document), &parsed); err != nil {
		return "", err
	}
	normalized, err := json.Marshal(canonical(parsed))
	if err != nil {
		return "", err
	}
	return fingerprint(normalized), nil
}

func (a *AdoptionBackend) VerifyLegacyWriterHold(ctx context.Context, hold LegacyWriterHold) error {
	p, err := a.client.GetBucketPolicy(ctx, &s3.GetBucketPolicyInput{
		Bucket: &a.cfg.StateBucket, ExpectedBucketOwner: &a.cfg.ToolingAccount,
	})
	if err != nil {
		return err
	}
	document := aws.ToString(p.Policy)
	digest, err := AdoptionHoldPolicyDigest(document)
	if err != nil || digest != hold.PolicySHA {
		return errors.New("protected state policy differs from the reviewed legacy writer hold")
	}
	var policy struct{ Statement []json.RawMessage }
	if err := json.Unmarshal([]byte(document), &policy); err != nil {
		return err
	}
	target := "arn:aws:s3:::" + a.cfg.StateBucket + "/" + hold.SourceKey
	for _, raw := range policy.Statement {
		var marker struct{ Sid string }
		if err := json.Unmarshal(raw, &marker); err != nil {
			return err
		}
		if marker.Sid != "HoldLegacyStateWriterForAdoption" {
			continue
		}
		var s struct {
			Sid, Effect      string
			Principal        json.RawMessage
			Action, Resource []string
			Condition        map[string]map[string]string
		}
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
		if s.Sid == "HoldLegacyStateWriterForAdoption" && s.Effect == "Deny" &&
			string(s.Principal) == `"*"` && len(s.Condition) == 1 && len(s.Condition["ArnEquals"]) == 1 &&
			s.Condition["ArnEquals"]["aws:PrincipalArn"] == hold.WriterRole &&
			slices.Contains(s.Action, "s3:PutObject") && slices.Contains(s.Action, "s3:DeleteObject") &&
			slices.Contains(s.Resource, target) && slices.Contains(s.Resource, target+".tflock") {
			return nil
		}
	}
	return errors.New("legacy writer is not explicitly held on the old state and lock")
}
