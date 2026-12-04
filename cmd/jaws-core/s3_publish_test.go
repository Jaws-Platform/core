package main

import (
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const demoDistribution = `<Distribution><Id>EXAMPLE123</Id><ARN>arn:aws:cloudfront::123456789012:distribution/EXAMPLE123</ARN><Status>Deployed</Status><DistributionConfig>
<Enabled>true</Enabled><Aliases><Quantity>1</Quantity><Items><CNAME>docs.example.com</CNAME></Items></Aliases>
<Origins><Quantity>1</Quantity><Items><Origin><Id>docs</Id><DomainName>example-platform-sites.s3.us-east-1.amazonaws.com</DomainName><OriginPath>/sites/product-docs</OriginPath><S3OriginConfig><OriginAccessIdentity></OriginAccessIdentity></S3OriginConfig></Origin></Items></Origins>
<DefaultCacheBehavior><TargetOriginId>docs</TargetOriginId></DefaultCacheBehavior></DistributionConfig></Distribution>`

// Exercise both real SDK clients. The local HTTP service accepts one conditional
// creation and drops the first cache acknowledgement after the origin is verified.
func TestReviewedS3PublishAndRefreshRetry(t *testing.T) {
	f := newFixture(t)
	must(t, os.Remove(filepath.Join(f.artifact, "site/assets/site.css")))
	index := read(t, filepath.Join(f.artifact, "site/index.html"))
	binding := filepath.Join(f.root, "s3.json")
	example := read(t, "../../examples/docs-site/s3-binding.json")
	write(t, binding, strings.Replace(example, `"region":`, `"distribution_id":"EXAMPLE123","region":`, 1))
	var mu sync.Mutex
	var uploaded, caller string
	var puts, refreshes int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/xml")
		path := r.URL.Path
		switch {
		case r.Method == "GET" && strings.HasSuffix(path, "/distribution/EXAMPLE123"):
			fmt.Fprint(w, demoDistribution)
			return
		case r.Method == "POST" && strings.HasSuffix(path, "/distribution/EXAMPLE123/invalidation"):
			var batch struct {
				CallerReference string
				Paths           struct {
					Quantity int
					Paths    []string `xml:"Items>Path"`
				}
			}
			err := xml.NewDecoder(r.Body).Decode(&batch)
			if err != nil || batch.CallerReference == "" || batch.Paths.Quantity != 1 || len(batch.Paths.Paths) != 1 || batch.Paths.Paths[0] != "/*" || uploaded != index {
				t.Errorf("unexpected invalidation after %d puts: %+v, %v", puts, batch, err)
				http.Error(w, "invalid", 400)
				return
			}
			refreshes++
			if refreshes == 1 {
				caller = batch.CallerReference
				http.Error(w, "response unavailable", 503)
				return
			}
			if caller != batch.CallerReference {
				t.Errorf("cache retry used new caller reference %q", batch.CallerReference)
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `<Invalidation><Id>I-TEST</Id><Status>InProgress</Status><InvalidationBatch><CallerReference>%s</CallerReference><Paths><Quantity>1</Quantity><Items><Path>/*</Path></Items></Paths></InvalidationBatch></Invalidation>`, batch.CallerReference)
			return
		}
		if r.Header.Get("X-Amz-Expected-Bucket-Owner") != "123456789012" {
			t.Errorf("S3 request missing expected owner: %s", r.URL)
			http.Error(w, "owner", 400)
			return
		}
		query := r.URL.Query()
		switch {
		case r.Method == "GET" && query.Has("ownershipControls"):
			fmt.Fprint(w, `<OwnershipControls><Rule><ObjectOwnership>BucketOwnerEnforced</ObjectOwnership></Rule></OwnershipControls>`)
		case r.Method == "GET" && query.Has("versioning"):
			fmt.Fprint(w, `<VersioningConfiguration><Status>Enabled</Status></VersioningConfiguration>`)
		case r.Method == "GET" && query.Has("object-lock"):
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `<Error><Code>ObjectLockConfigurationNotFoundError</Code><Message>no lock</Message></Error>`)
		case r.Method == "GET" && query.Get("list-type") == "2" && query.Get("prefix") == "sites/product-docs/":
			fmt.Fprint(w, `<ListBucketResult><IsTruncated>false</IsTruncated>`)
			if puts > 0 {
				fmt.Fprint(w, `<Contents><Key>sites/product-docs/index.html</Key><ETag>"current"</ETag></Contents>`)
			}
			fmt.Fprint(w, `<Contents><Key>sites/product-docs/notes.txt</Key></Contents></ListBucketResult>`)
		case r.Method == "PUT" && strings.HasSuffix(path, "/sites/product-docs/index.html"):
			b, err := io.ReadAll(r.Body)
			if err != nil || string(b) != index || r.Header.Get("If-None-Match") != "*" || puts != 0 {
				t.Errorf("invalid conditional creation: %v", err)
				http.Error(w, "conflict", 412)
				return
			}
			puts++
			uploaded = string(b)
			w.Header().Set("ETag", `"current"`)
			w.Header().Set("x-amz-version-id", "v1")
			w.WriteHeader(http.StatusOK)
		case r.Method == "GET" && strings.HasSuffix(path, "/sites/product-docs/index.html") && puts == 1 && r.Header.Get("If-Match") == `"current"`:
			w.Header().Set("ETag", `"current"`)
			w.Header().Set("x-amz-version-id", "v1")
			fmt.Fprint(w, uploaded)
		default:
			t.Errorf("unexpected AWS request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	for key, value := range map[string]string{
		"AWS_ENDPOINT_URL_S3": server.URL, "AWS_ENDPOINT_URL_CLOUDFRONT": server.URL,
		"AWS_ACCESS_KEY_ID": "test", "AWS_SECRET_ACCESS_KEY": "test", "AWS_SESSION_TOKEN": "", "AWS_PROFILE": "",
		"AWS_EC2_METADATA_DISABLED": "true", "AWS_MAX_ATTEMPTS": "1",
		"AWS_SHARED_CREDENTIALS_FILE": filepath.Join(f.root, "no-credentials"), "AWS_CONFIG_FILE": filepath.Join(f.root, "no-config"),
	} {
		t.Setenv(key, value)
	}
	args := []string{"--s3-binding", binding, "--plan", f.plan}
	checkCLI(t, 0, f.args("preview", args...), "add\tindex.html", "retain\tnotes.txt")
	checkCLI(t, 2, f.args("publish", args...), "1 file(s) changed", "cache refresh unconfirmed")
	checkCLI(t, 0, f.args("publish", append(args, "--resume")...), "0 file(s) changed", "I-TEST", "InProgress")
	mu.Lock()
	defer mu.Unlock()
	if puts != 1 || refreshes != 2 {
		t.Fatalf("got %d uploads and %d refresh requests", puts, refreshes)
	}
}
