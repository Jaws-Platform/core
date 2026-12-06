package s3

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/Jaws-Platform/core/internal/workload/site"
)

// Keep serving policy deterministic across CLI hosts. Unknown asset types are
// binary. Existing objects retain the serving metadata of the reviewed version.
var contentTypes = map[string]string{
	".avif": "image/avif", ".css": "text/css; charset=utf-8", ".gif": "image/gif",
	".htm": "text/html; charset=utf-8", ".html": "text/html; charset=utf-8",
	".ico": "image/x-icon", ".jpeg": "image/jpeg", ".jpg": "image/jpeg", ".js": "text/javascript; charset=utf-8",
	".json": "application/json; charset=utf-8", ".map": "application/json; charset=utf-8", ".mjs": "text/javascript; charset=utf-8",
	".pdf": "application/pdf", ".png": "image/png", ".svg": "image/svg+xml", ".txt": "text/plain; charset=utf-8",
	".wasm": "application/wasm", ".webmanifest": "application/manifest+json", ".webp": "image/webp", ".woff": "font/woff", ".woff2": "font/woff2", ".xml": "application/xml; charset=utf-8",
}

func defaultHeaders(key string) (string, string) {
	ext := strings.ToLower(path.Ext(key))
	contentType := contentTypes[ext]
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	cache := "public, max-age=3600"
	if ext == ".html" || ext == ".htm" || ext == "" {
		cache = "public, max-age=0, must-revalidate"
	}
	return contentType, cache
}

func preserveHeaders(req *awss3.PutObjectInput, head *awss3.HeadObjectOutput) error {
	if aws.ToInt32(head.MissingMeta) != 0 {
		return fmt.Errorf("S3 returned incomplete user metadata")
	}
	if head.ServerSideEncryption != types.ServerSideEncryptionAes256 || head.SSECustomerAlgorithm != nil || head.SSEKMSKeyId != nil {
		return fmt.Errorf("replacement currently requires SSE-S3 encryption")
	}
	if head.StorageClass != "" && head.StorageClass != types.StorageClassStandard {
		return fmt.Errorf("replacement currently requires STANDARD storage")
	}
	expires := head.Expires
	if head.ExpiresString != nil {
		stamp, err := http.ParseTime(*head.ExpiresString)
		if err != nil {
			return fmt.Errorf("cannot preserve Expires header: %w", err)
		}
		expires = &stamp
	}
	req.ServerSideEncryption = head.ServerSideEncryption
	req.CacheControl = head.CacheControl
	req.ContentType = head.ContentType
	req.ContentDisposition = head.ContentDisposition
	req.ContentEncoding = head.ContentEncoding
	req.ContentLanguage = head.ContentLanguage
	req.Expires = expires
	req.WebsiteRedirectLocation = head.WebsiteRedirectLocation
	req.Metadata = head.Metadata
	return nil
}

func (t *Target) preserveTags(ctx context.Context, req *awss3.PutObjectInput, version string) error {
	result, err := t.client.GetObjectTagging(ctx, &awss3.GetObjectTaggingInput{Bucket: req.Bucket, Key: req.Key, ExpectedBucketOwner: req.ExpectedBucketOwner, VersionId: &version})
	if err != nil {
		return fmt.Errorf("inspect tags on the prior version: %w", err)
	}
	if aws.ToString(result.VersionId) != version {
		return fmt.Errorf("tag response did not identify the requested version")
	}
	if len(result.TagSet) == 0 {
		return nil
	}
	tags := url.Values{}
	for _, tag := range result.TagSet {
		if tag.Key == nil || tag.Value == nil || tags.Has(*tag.Key) {
			return fmt.Errorf("S3 returned incomplete or duplicate tags")
		}
		tags.Set(*tag.Key, *tag.Value)
	}
	req.Tagging = aws.String(tags.Encode())
	return nil
}

func (t *Target) Put(ctx context.Context, key string, prior *site.ObjectVersion, digest string, source io.Reader) (site.ObjectVersion, error) {
	full, err := t.objectKey(key)
	if err != nil {
		return site.ObjectVersion{}, err
	}
	// Snapshot and build.Open are separate reads. Stage the bytes we verified in
	// a seekable file so the SDK can sign and retry the very same payload.
	stage, err := os.CreateTemp("", "jaws-s3-publish-*")
	if err != nil {
		return site.ObjectVersion{}, err
	}
	defer os.Remove(stage.Name())
	defer stage.Close()
	h := sha256.New()
	size, err := io.Copy(io.MultiWriter(stage, h), source)
	if err != nil {
		return site.ObjectVersion{}, err
	}
	sum := h.Sum(nil)
	if hex.EncodeToString(sum) != digest {
		return site.ObjectVersion{}, fmt.Errorf("artifact changed at %q; create a fresh preview", key)
	}
	if _, err = stage.Seek(0, io.SeekStart); err != nil {
		return site.ObjectVersion{}, err
	}
	req := &awss3.PutObjectInput{Bucket: &t.binding.Bucket, ExpectedBucketOwner: &t.binding.Owner, Key: &full, Body: stage, ContentLength: &size, ChecksumSHA256: aws.String(base64.StdEncoding.EncodeToString(sum))}
	if prior == nil {
		req.IfNoneMatch = aws.String("*")
		contentType, cache := defaultHeaders(key)
		req.ContentType = &contentType
		req.CacheControl = &cache
	} else {
		head, err := t.current(ctx, full, *prior)
		if err != nil {
			return site.ObjectVersion{}, fmt.Errorf("verify replacement of %q: %w", key, err)
		}
		req.IfMatch = &prior.ETag
		if err := preserveHeaders(req, head); err != nil {
			return site.ObjectVersion{}, fmt.Errorf("%s: %w", key, err)
		}
		if err := t.preserveTags(ctx, req, prior.VersionID); err != nil {
			return site.ObjectVersion{}, fmt.Errorf("%s: %w", key, err)
		}
	}
	if t.binding.PrivateEdgeETag != "" || (len(t.mirrorPaths) > 0 && prior == nil) {
		req.CacheControl = aws.String("private, no-store")
	}
	result, err := t.client.PutObject(ctx, req)
	if err != nil {
		return site.ObjectVersion{}, fmt.Errorf("upload %q: %w", key, err)
	}
	version := site.ObjectVersion{Digest: digest, ETag: aws.ToString(result.ETag), VersionID: aws.ToString(result.VersionId)}
	if version.ETag == "" || !versioned(version.VersionID) || (prior != nil && version.VersionID == prior.VersionID) {
		return site.ObjectVersion{}, fmt.Errorf("missing new-version evidence for %q; inspect the current version before retrying", key)
	}
	return version, nil
}
