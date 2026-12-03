package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestS3PreviewFromCLI(t *testing.T) {
	f := newFixture(t)
	b := filepath.Join(f.root, "s3-binding.json")
	write(t, b, read(t, "../../examples/docs-site/s3-binding.json"))
	// Run the real SDK against a loopback service with test-only credentials.
	var handler http.HandlerFunc = func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("X-Amz-Expected-Bucket-Owner") != "123456789012" {
			t.Errorf("wrong method or owner: %s %s", r.Method, r.URL)
			http.Error(w, "bad request", 400)
			return
		}
		if r.URL.Query().Get("list-type") == "2" && r.URL.Query().Get("prefix") == "sites/product-docs/" {
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprint(w, `<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><IsTruncated>false</IsTruncated><Contents><Key>sites/product-docs/index.html</Key><ETag>"opaque"</ETag></Contents><Contents><Key>sites/product-docs/notes.txt</Key></Contents></ListBucketResult>`)
		} else if strings.HasSuffix(r.URL.Path, "/sites/product-docs/index.html") && r.Header.Get("If-Match") == `"opaque"` {
			fmt.Fprint(w, "old index")
		} else {
			t.Errorf("unexpected S3 request %s", r.URL)
			http.NotFound(w, r)
		}
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	for k, v := range map[string]string{
		"AWS_ENDPOINT_URL_S3": server.URL, "AWS_ACCESS_KEY_ID": "test", "AWS_SECRET_ACCESS_KEY": "test",
		"AWS_SESSION_TOKEN": "", "AWS_EC2_METADATA_DISABLED": "true", "AWS_MAX_ATTEMPTS": "1", "AWS_PROFILE": "",
		"AWS_SHARED_CREDENTIALS_FILE": filepath.Join(f.root, "no-credentials"), "AWS_CONFIG_FILE": filepath.Join(f.root, "no-aws-config"),
	} {
		t.Setenv(k, v)
	}
	args := f.args("preview", "--s3-binding", b)
	checkCLI(t, 0, args, "S3 preview", "s3://example-platform-sites/sites/product-docs/", "add\tassets/site.css", "overwrite\tindex.html", "retain\tnotes.txt")
	write(t, filepath.Join(f.artifact, "site/notes.txt"), "attempted overwrite")
	checkCLI(t, 1, args, "conflict\tnotes.txt")
	checkCLI(t, 2, append(args, "--plan", f.plan))
	if _, err := os.Stat(f.plan); !os.IsNotExist(err) {
		t.Fatal("S3 preview created an executable plan")
	}
	checkCLI(t, 2, f.args("publish", "--s3-binding", b))
	checkCLI(t, 2, append(args, "--inventory", f.inventory))
}
