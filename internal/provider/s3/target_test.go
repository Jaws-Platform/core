package s3

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net/url"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsS3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"github.com/Jaws-Platform/core/internal/artifact"
	"github.com/Jaws-Platform/core/internal/workload/site"
)

type writeFixture struct {
	fakeS3
	versioning types.BucketVersioningStatus
	ownership  types.ObjectOwnership
	lockErr    error
	head       *awsS3.HeadObjectOutput
	tags       *awsS3.GetObjectTaggingOutput
	put        *awsS3.PutObjectInput
	delete     *awsS3.DeleteObjectInput
	payload    string
	putErr     error
}

func writer(t *testing.T) (*Target, *writeFixture) {
	f := &writeFixture{
		fakeS3:     fakeS3{t: t, pages: []*awsS3.ListObjectsV2Output{page("", "docs/index.html", "docs/operator.txt")}},
		versioning: types.BucketVersioningStatusEnabled, ownership: types.ObjectOwnershipBucketOwnerEnforced,
		lockErr: &smithy.GenericAPIError{Code: "ObjectLockConfigurationNotFoundError"},
		head:    &awsS3.HeadObjectOutput{VersionId: aws.String("old"), ETag: aws.String(`"multipart-etag-2"`), ServerSideEncryption: types.ServerSideEncryptionAes256, ContentType: aws.String("text/html; charset=utf-8"), ContentLanguage: aws.String("en"), CacheControl: aws.String("public, max-age=0, must-revalidate"), Metadata: map[string]string{"origin": "platform"}},
		tags:    &awsS3.GetObjectTaggingOutput{VersionId: aws.String("old"), TagSet: []types.Tag{{Key: aws.String("a + b"), Value: aws.String("x/y")}}},
	}
	return &Target{client: f, binding: fixture}, f
}

func (f *writeFixture) bound(bucket, owner *string) {
	f.t.Helper()
	if aws.ToString(bucket) != fixture.Bucket || aws.ToString(owner) != fixture.Owner {
		f.t.Fatalf("wrong S3 scope %v %v", bucket, owner)
	}
}
func (f *writeFixture) GetBucketVersioning(_ context.Context, p *awsS3.GetBucketVersioningInput, _ ...func(*awsS3.Options)) (*awsS3.GetBucketVersioningOutput, error) {
	f.bound(p.Bucket, p.ExpectedBucketOwner)
	return &awsS3.GetBucketVersioningOutput{Status: f.versioning}, nil
}
func (f *writeFixture) GetBucketOwnershipControls(_ context.Context, p *awsS3.GetBucketOwnershipControlsInput, _ ...func(*awsS3.Options)) (*awsS3.GetBucketOwnershipControlsOutput, error) {
	f.bound(p.Bucket, p.ExpectedBucketOwner)
	return &awsS3.GetBucketOwnershipControlsOutput{OwnershipControls: &types.OwnershipControls{Rules: []types.OwnershipControlsRule{{ObjectOwnership: f.ownership}}}}, nil
}
func (f *writeFixture) GetObjectLockConfiguration(_ context.Context, p *awsS3.GetObjectLockConfigurationInput, _ ...func(*awsS3.Options)) (*awsS3.GetObjectLockConfigurationOutput, error) {
	f.bound(p.Bucket, p.ExpectedBucketOwner)
	return &awsS3.GetObjectLockConfigurationOutput{}, f.lockErr
}
func (f *writeFixture) GetPublicAccessBlock(_ context.Context, p *awsS3.GetPublicAccessBlockInput, _ ...func(*awsS3.Options)) (*awsS3.GetPublicAccessBlockOutput, error) {
	f.bound(p.Bucket, p.ExpectedBucketOwner)
	f.t.Fatal("public binding inspected the private-site public access block")
	return nil, nil
}
func (f *writeFixture) GetObject(ctx context.Context, p *awsS3.GetObjectInput, opts ...func(*awsS3.Options)) (*awsS3.GetObjectOutput, error) {
	result, err := f.fakeS3.GetObject(ctx, p, opts...)
	if err != nil {
		return nil, err
	}
	result.VersionId = aws.String("old")
	result.ETag = p.IfMatch
	return result, nil
}
func (f *writeFixture) HeadObject(_ context.Context, p *awsS3.HeadObjectInput, _ ...func(*awsS3.Options)) (*awsS3.HeadObjectOutput, error) {
	f.bound(p.Bucket, p.ExpectedBucketOwner)
	if aws.ToString(p.Key) != "docs/index.html" || aws.ToString(p.IfMatch) != `"multipart-etag-2"` || p.VersionId != nil {
		f.t.Fatalf("invalid HEAD %+v", p)
	}
	return f.head, nil
}
func (f *writeFixture) GetObjectTagging(_ context.Context, p *awsS3.GetObjectTaggingInput, _ ...func(*awsS3.Options)) (*awsS3.GetObjectTaggingOutput, error) {
	f.bound(p.Bucket, p.ExpectedBucketOwner)
	if aws.ToString(p.VersionId) != "old" || aws.ToString(p.Key) != "docs/index.html" {
		f.t.Fatalf("invalid tag query %+v", p)
	}
	return f.tags, nil
}
func (f *writeFixture) PutObject(_ context.Context, p *awsS3.PutObjectInput, _ ...func(*awsS3.Options)) (*awsS3.PutObjectOutput, error) {
	f.bound(p.Bucket, p.ExpectedBucketOwner)
	f.put = p
	data, err := io.ReadAll(p.Body)
	if err != nil {
		return nil, err
	}
	f.payload = string(data)
	return &awsS3.PutObjectOutput{ETag: aws.String(`"updated-etag"`), VersionId: aws.String("updated")}, f.putErr
}
func (f *writeFixture) DeleteObject(_ context.Context, p *awsS3.DeleteObjectInput, _ ...func(*awsS3.Options)) (*awsS3.DeleteObjectOutput, error) {
	f.bound(p.Bucket, p.ExpectedBucketOwner)
	f.delete = p
	return &awsS3.DeleteObjectOutput{DeleteMarker: aws.Bool(true), VersionId: aws.String("marker")}, nil
}
func previous(t *testing.T, target *Target) site.ObjectVersion {
	t.Helper()
	snapshot, err := target.Snapshot(t.Context(), []string{"index.html", "assets/next.css"})
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Owned) != 1 || len(snapshot.Other) != 1 || snapshot.Other[0] != "operator.txt" || snapshot.Owned["index.html"].VersionID != "old" {
		t.Fatal(snapshot)
	}
	return snapshot.Owned["index.html"]
}
func TestS3RejectsUnsafeWriteBuckets(t *testing.T) {
	cases := map[string]func(*writeFixture){
		"suspended":                  func(f *writeFixture) { f.versioning = types.BucketVersioningStatusSuspended },
		"ACLs enabled":               func(f *writeFixture) { f.ownership = types.ObjectOwnershipObjectWriter },
		"object lock":                func(f *writeFixture) { f.lockErr = nil },
		"unknown lock configuration": func(f *writeFixture) { f.lockErr = &smithy.GenericAPIError{Code: "AccessDenied"} },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			target, f := writer(t)
			mutate(f)
			if _, err := target.Snapshot(t.Context(), []string{"index.html"}); err == nil {
				t.Fatal("accepted unsafe bucket")
			}
			if _, err := target.Put(t.Context(), "index.html", nil, "", strings.NewReader("")); err == nil || f.put != nil {
				t.Fatal("uploaded after failed snapshot")
			}
		})
	}
}
func TestS3ConditionalReplacementPreservesMetadataAndTags(t *testing.T) {
	target, f := writer(t)
	prior := previous(t, target)
	data := "new content"
	digest, _ := artifact.Hash(strings.NewReader(data))
	got, err := target.Put(t.Context(), "index.html", &prior, digest, strings.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	p := f.put
	sum := sha256.Sum256([]byte(data))
	tags, err := url.ParseQuery(aws.ToString(p.Tagging))
	if err != nil {
		t.Fatal(err)
	}
	if got.Digest != digest || got.VersionID != "updated" || got.ETag != `"updated-etag"` ||
		aws.ToString(p.Key) != "docs/index.html" || aws.ToString(p.IfMatch) != prior.ETag || p.IfNoneMatch != nil || data != f.payload ||
		aws.ToInt64(p.ContentLength) != int64(len(data)) || aws.ToString(p.ChecksumSHA256) != base64.StdEncoding.EncodeToString(sum[:]) ||
		p.Metadata["origin"] != "platform" || aws.ToString(p.ContentLanguage) != "en" || aws.ToString(p.ContentType) != aws.ToString(f.head.ContentType) ||
		aws.ToString(p.CacheControl) != aws.ToString(f.head.CacheControl) || p.ServerSideEncryption != types.ServerSideEncryptionAes256 || tags.Get("a + b") != "x/y" {
		t.Fatalf("incorrect conditional upload: %+v", p)
	}
}
func TestS3ConditionalCreateAndRecoverableRemoval(t *testing.T) {
	target, f := writer(t)
	prior := previous(t, target)
	data := "stylesheet"
	digest, _ := artifact.Hash(strings.NewReader(data))
	_, err := target.Put(t.Context(), "assets/next.css", nil, digest, strings.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	p := f.put
	if aws.ToString(p.IfNoneMatch) != "*" || p.IfMatch != nil || aws.ToString(p.Key) != "docs/assets/next.css" || aws.ToString(p.ContentType) != "text/css; charset=utf-8" || aws.ToString(p.CacheControl) != "public, max-age=3600" {
		t.Fatal(p)
	}
	if err := target.Remove(t.Context(), "index.html", prior); err != nil {
		t.Fatal(err)
	}
	d := f.delete
	if aws.ToString(d.Key) != "docs/index.html" || aws.ToString(d.IfMatch) != prior.ETag || d.VersionId != nil || d.BypassGovernanceRetention != nil {
		t.Fatalf("invalid removal %+v", d)
	}
}
func TestS3RejectsStaleVersionOwnershipAndPayload(t *testing.T) {
	target, f := writer(t)
	prior := previous(t, target)
	data := "new"
	digest, _ := artifact.Hash(strings.NewReader(data))
	for _, key := range []string{"operator.txt", "../index.html"} {
		if _, err := target.Put(t.Context(), key, nil, digest, strings.NewReader(data)); err == nil {
			t.Fatal(key)
		}
		if err := target.Remove(t.Context(), key, prior); err == nil {
			t.Fatal(key)
		}
	}
	if _, err := target.Put(t.Context(), "index.html", &prior, digest, strings.NewReader("changed after preflight")); err == nil {
		t.Fatal("accepted changed input")
	}
	f.head.VersionId = aws.String("same-bytes-new-version")
	if _, err := target.Put(t.Context(), "index.html", &prior, digest, strings.NewReader(data)); err == nil {
		t.Fatal("accepted changed current version")
	}
	if err := target.Remove(t.Context(), "index.html", prior); err == nil {
		t.Fatal("removed changed version")
	}
	if f.put != nil || f.delete != nil {
		t.Fatal("mutated a stale or unowned object")
	}
}
func TestS3ReplacementRejectsUnpreservableMetadataAndPropagatesConflict(t *testing.T) {
	target, f := writer(t)
	prior := previous(t, target)
	digest, _ := artifact.Hash(strings.NewReader("new"))
	f.head.MissingMeta = aws.Int32(2)
	if _, err := target.Put(t.Context(), "index.html", &prior, digest, strings.NewReader("new")); err == nil || f.put != nil {
		t.Fatal("silently dropped metadata")
	}
	f.head.MissingMeta = nil
	f.tags.VersionId = aws.String("another")
	if _, err := target.Put(t.Context(), "index.html", &prior, digest, strings.NewReader("new")); err == nil || f.put != nil {
		t.Fatal("copied another version's tags")
	}
	f.tags.VersionId = aws.String("old")
	f.putErr = errors.New("precondition failed")
	if _, err := target.Put(t.Context(), "index.html", &prior, digest, strings.NewReader("new")); !errors.Is(err, f.putErr) {
		t.Fatalf("lost conditional conflict: %v", err)
	}
}
