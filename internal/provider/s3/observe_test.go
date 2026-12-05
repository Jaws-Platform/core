package s3

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Jaws-Platform/core/internal/artifact"
	"github.com/Jaws-Platform/core/internal/config"
	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

type fakeS3 struct {
	t      *testing.T
	pages  []*awss3.ListObjectsV2Output
	tokens []string
	reads  []string
	getErr error
}

var fixture = Binding{Bucket: "example-bucket", Prefix: "docs/", Region: "us-east-1", Owner: "123456789012"}

func (f *fakeS3) ListObjectsV2(_ context.Context, in *awss3.ListObjectsV2Input, _ ...func(*awss3.Options)) (*awss3.ListObjectsV2Output, error) {
	f.t.Helper()
	if aws.ToString(in.Bucket) != fixture.Bucket || aws.ToString(in.Prefix) != fixture.Prefix || aws.ToString(in.ExpectedBucketOwner) != fixture.Owner {
		f.t.Fatalf("wrong list binding: %+v", in)
	}
	index := len(f.tokens)
	if index >= len(f.pages) {
		f.t.Fatal("unexpected list call")
	}
	f.tokens = append(f.tokens, aws.ToString(in.ContinuationToken))
	return f.pages[index], nil
}
func (f *fakeS3) GetObject(_ context.Context, in *awss3.GetObjectInput, _ ...func(*awss3.Options)) (*awss3.GetObjectOutput, error) {
	f.t.Helper()
	if aws.ToString(in.Bucket) != fixture.Bucket || aws.ToString(in.ExpectedBucketOwner) != fixture.Owner || aws.ToString(in.IfMatch) != `"multipart-etag-2"` {
		f.t.Fatalf("wrong conditional read: %+v", in)
	}
	f.reads = append(f.reads, aws.ToString(in.Key))
	if f.getErr != nil {
		return nil, f.getErr
	}
	return &awss3.GetObjectOutput{Body: io.NopCloser(strings.NewReader("contents"))}, nil
}
func page(next string, keys ...string) *awss3.ListObjectsV2Output {
	p := &awss3.ListObjectsV2Output{IsTruncated: aws.Bool(next != "")}
	if next != "" {
		p.NextContinuationToken = &next
	}
	for _, key := range keys {
		p.Contents = append(p.Contents, types.Object{Key: aws.String(key), ETag: aws.String(`"multipart-etag-2"`)})
	}
	return p
}
func TestPaginatedScopedRead(t *testing.T) {
	f := &fakeS3{t: t, pages: []*awss3.ListObjectsV2Output{page("page 2", "docs/assets/keep.txt"), page("", "docs/index.html")}}
	obs, err := observe(t.Context(), f, fixture, []string{"index.html"})
	if err != nil {
		t.Fatal(err)
	}
	sum, _ := artifact.Hash(strings.NewReader("contents"))
	if len(obs.Owned) != 1 || obs.Owned["index.html"] != sum || len(obs.Other) != 1 || obs.Other[0] != "assets/keep.txt" {
		t.Fatalf("unexpected observation %+v", obs)
	}
	if len(f.tokens) != 2 || f.tokens[1] != "page 2" || len(f.reads) != 1 || f.reads[0] != "docs/index.html" {
		t.Fatalf("unexpected requests %+v", f)
	}
}
func TestRejectsIncompleteObservations(t *testing.T) {
	cases := map[string][]*awss3.ListObjectsV2Output{
		"missing token":    {{IsTruncated: aws.Bool(true)}},
		"repeated token":   {page("x"), page("x")},
		"duplicate key":    {page("x", "docs/a"), page("", "docs/a")},
		"out of prefix":    {page("", "docs-other/file")},
		"directory marker": {page("", "docs/asset/")},
		"unsafe key":       {page("", "docs/../index.html")},
	}
	for name, pages := range cases {
		t.Run(name, func(t *testing.T) {
			f := &fakeS3{t: t, pages: pages}
			if _, err := observe(t.Context(), f, fixture, nil); err == nil {
				t.Fatal("accepted incomplete or ambiguous listing")
			}
		})
	}
	f := &fakeS3{t: t, pages: []*awss3.ListObjectsV2Output{page("", "docs/index.html")}, getErr: errors.New("precondition failed")}
	if _, err := observe(t.Context(), f, fixture, []string{"index.html"}); !errors.Is(err, f.getErr) {
		t.Fatalf("lost read failure: %v", err)
	}
}
func TestOperatorBinding(t *testing.T) {
	src, err := os.ReadFile("../../../examples/docs-site/s3-binding.json")
	if err != nil {
		t.Fatal(err)
	}
	logical := config.SiteBinding{Site: "product-docs", URL: "https://docs.example.com/"}
	path := filepath.Join(t.TempDir(), "binding.json")
	for _, tc := range []struct {
		old, new string
		ok       bool
	}{
		{"sites/product-docs/", "", true},
		{"sites/product-docs/", "docs", false},
		{`"prefix"`, `"other"`, false},
		{`"prefix"`, `"prefix":"a/","prefix"`, false},
		{`"region"`, `"region":"us-east-1","REGION"`, false},
		{"123456789012", "123", false},
		{"https://docs.example.com/", "https://other.example.com/", false},
		{"example-platform-sites", "arn:aws:s3:us-east-1:123456789012:accesspoint/other", false},
	} {
		data := strings.Replace(string(src), tc.old, tc.new, 1)
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := ReadBinding(path, logical)
		if (err == nil) != tc.ok {
			t.Fatalf("%s -> %s: %v", tc.old, tc.new, err)
		}
	}
}

func TestSiteOwnershipBinding(t *testing.T) {
	src, err := os.ReadFile("../../../examples/docs-site/s3-binding.json")
	if err != nil {
		t.Fatal(err)
	}
	logical := config.SiteBinding{Site: "product-docs", URL: "https://docs.example.com/", Paths: []string{"**"}}
	path := filepath.Join(t.TempDir(), "binding.json")
	for _, tc := range []struct {
		name, field string
		want        *OwnershipBinding
	}{
		{"required", "", nil},
		{"separate bucket", `"ownership_state":{"bucket":"example-state","key":"sites/docs.json"},`, &OwnershipBinding{
			Bucket: "example-state", Key: "sites/docs.json", Region: "us-east-1", Owner: "123456789012",
		}},
		{"explicit account and region", `"ownership_state":{"bucket":"example-state","key":"sites/docs.json","region":"us-west-2","expected_bucket_owner":"987654321012"},`, &OwnershipBinding{
			Bucket: "example-state", Key: "sites/docs.json", Region: "us-west-2", Owner: "987654321012",
		}},
		{"outside origin prefix", `"ownership_state":{"bucket":"example-platform-sites","key":"private/docs.json"},`, &OwnershipBinding{
			Bucket: "example-platform-sites", Key: "private/docs.json", Region: "us-east-1", Owner: "123456789012",
		}},
		{"inside origin prefix", `"ownership_state":{"bucket":"example-platform-sites","key":"sites/product-docs/core.json"},`, nil},
		{"wildcard state key", `"ownership_state":{"bucket":"example-state","key":"sites/*.json"},`, nil},
		{"ambiguous key", `"ownership_state":{"bucket":"example-state","key":"sites/docs.json","key":"sites/other.json"},`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := strings.Replace(string(src), `"region":`, tc.field+`"region":`, 1)
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			b, err := ReadBinding(path, logical)
			if tc.want == nil {
				if err == nil {
					t.Fatalf("accepted unsafe ownership binding: %+v", b)
				}
				return
			}
			if err != nil || b.Ownership == nil || *b.Ownership != *tc.want {
				t.Fatalf("ownership binding = %+v, %v", b.Ownership, err)
			}
		})
	}
}
