package main

import (
	"encoding/json"
	"encoding/xml"
	"errors"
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

func TestReviewedS3PublishAndRefreshRetry(t *testing.T) {
	t.Run("exact ownership", func(t *testing.T) { testReviewedS3PublishAndRefreshRetry(t, false, false) })
	t.Run("automatic ownership", func(t *testing.T) { testReviewedS3PublishAndRefreshRetry(t, true, false) })
	t.Run("private site", func(t *testing.T) { testReviewedS3PublishAndRefreshRetry(t, true, true) })
}

func privateDistribution() string {
	const auth = `<LambdaFunctionAssociations><Quantity>1</Quantity><Items><LambdaFunctionAssociation><LambdaFunctionARN>arn:aws:lambda:us-east-1:123456789012:function:sign-in:2</LambdaFunctionARN><EventType>viewer-request</EventType><IncludeBody>false</IncludeBody></LambdaFunctionAssociation></Items></LambdaFunctionAssociations>`
	dist := strings.Replace(demoDistribution, "<Origins><Quantity>1", "<Origins><Quantity>2", 1)
	dist = strings.Replace(dist, "<S3OriginConfig>", "<OriginAccessControlId>CONTENT</OriginAccessControlId><S3OriginConfig>", 1)
	dist = strings.Replace(dist, "</Items></Origins>", `<Origin><Id>mirror</Id><DomainName>example-mirror.s3.us-east-1.amazonaws.com</DomainName><OriginAccessControlId>MIRROR</OriginAccessControlId><S3OriginConfig><OriginAccessIdentity></OriginAccessIdentity></S3OriginConfig></Origin></Items></Origins>`, 1)
	return strings.Replace(dist, "</DefaultCacheBehavior>", auth+`</DefaultCacheBehavior><CacheBehaviors><Quantity>1</Quantity><Items><CacheBehavior><PathPattern>/files/documents/handbook/*</PathPattern><TargetOriginId>mirror</TargetOriginId>`+auth+`</CacheBehavior></Items></CacheBehaviors>`, 1)
}

// Exercise both real SDK clients. The local HTTP service accepts one conditional
// creation and drops the first cache acknowledgement after the origin is verified.
func testReviewedS3PublishAndRefreshRetry(t *testing.T, managed, private bool) {
	t.Helper()
	f := newFixture(t)
	must(t, os.Remove(filepath.Join(f.artifact, "site/assets/site.css")))
	index := read(t, filepath.Join(f.artifact, "site/index.html"))
	binding := filepath.Join(f.root, "s3.json")
	example := read(t, "../../examples/docs-site/s3-binding.json")
	example = strings.Replace(example, `"region":`, `"distribution_id":"EXAMPLE123","region":`, 1)
	distribution := demoDistribution
	var edgeETag string
	if private {
		registry := filepath.Join(filepath.Dir(f.platform), "registries", "sites.hcl")
		replace(t, registry, `owned_files = ["index.html", "assets/site.css"]`, `owned_files = ["index.html", "assets/site.css"]
  audience = ["staff"]
  mounts = { documents = { source = "documents/mirror", read_prefixes = ["handbook/"] } }`)
		pipelines := filepath.Join(filepath.Dir(f.platform), "registries", "pipelines.hcl")
		replace(t, pipelines, `workload       = "site-publish"`, `workload       = "private-site"`)
		checkCLI(t, 2, f.local("preview"), "operator-owned --s3-binding")
		write(t, binding, example)
		checkCLI(t, 2, f.args("preview", "--plan", f.plan, "--s3-binding", binding), "private_edge_etag")
		example = strings.Replace(example, `"region":`, `"private_edge_etag":"TESTETAG","region":`, 1)
		distribution = privateDistribution()
		edgeETag = "TESTETAG"
	}
	const statePrefix = "site-state/product-docs.json"
	if managed {
		registry := filepath.Join(filepath.Dir(f.platform), "registries", "sites.hcl")
		replace(t, registry, "  "+`owned_files = ["index.html", "assets/site.css"]`+"\n", "")
		example = strings.Replace(example, `"region":`, `"ownership_state":{"bucket":"example-platform-state","key":"`+statePrefix+`"},"region":`, 1)
	}
	write(t, binding, example)
	var mu sync.Mutex
	var uploaded, caller string
	var puts, refreshes int
	var stateVersion, stateWrites int
	var state struct {
		Files   map[string]string
		Pending json.RawMessage
	}
	var stateBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/xml")
		path := r.URL.Path
		switch {
		case r.Method == "GET" && strings.HasSuffix(path, "/distribution/EXAMPLE123"):
			w.Header().Set("ETag", edgeETag)
			fmt.Fprint(w, distribution)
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
			if managed && (stateWrites != 1 || len(state.Pending) == 0 || len(state.Files) != 0) {
				t.Errorf("ownership advanced before the cache request: %+v", state)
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
		case managed && r.Method == "GET" && query.Get("list-type") == "2" && query.Get("prefix") == statePrefix && query.Get("max-keys") == "1":
			fmt.Fprint(w, `<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`)
		case managed && strings.HasSuffix(path, "/"+statePrefix):
			if r.Method == "GET" && stateBody == nil {
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `<Error><Code>AccessDenied</Code><Message>scoped read</Message></Error>`)
				return
			}
			etag := fmt.Sprintf(`"state-%d"`, stateWrites)
			if r.Method == "PUT" {
				match, none := r.Header.Get("If-Match"), r.Header.Get("If-None-Match")
				if (stateWrites == 0 && (none != "*" || match != "")) || (stateWrites != 0 && (none != "" || match != etag)) {
					t.Errorf("incorrect ownership condition: If-Match %q, If-None-Match %q", match, none)
					http.Error(w, "condition", http.StatusPreconditionFailed)
					return
				}
				var err error
				stateBody, err = io.ReadAll(r.Body)
				state.Pending = nil
				if err := errors.Join(err, json.Unmarshal(stateBody, &state)); err != nil {
					t.Errorf("invalid ownership state: %v", err)
					http.Error(w, "state", http.StatusBadRequest)
					return
				}
				stateWrites++
				stateVersion++
				etag = fmt.Sprintf(`"state-%d"`, stateWrites)
			}
			w.Header().Set("ETag", etag)
			w.Header().Set("x-amz-version-id", fmt.Sprintf("state-v%d", stateVersion))
			w.Header().Set("Content-Type", "application/json")
			if r.Method == "GET" {
				_, _ = w.Write(stateBody)
			}
		case r.Method == "GET" && query.Has("ownershipControls"):
			fmt.Fprint(w, `<OwnershipControls><Rule><ObjectOwnership>BucketOwnerEnforced</ObjectOwnership></Rule></OwnershipControls>`)
		case r.Method == "GET" && query.Has("versioning"):
			fmt.Fprint(w, `<VersioningConfiguration><Status>Enabled</Status></VersioningConfiguration>`)
		case r.Method == "GET" && query.Has("object-lock"):
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `<Error><Code>ObjectLockConfigurationNotFoundError</Code><Message>no lock</Message></Error>`)
		case private && r.Method == "GET" && query.Has("publicAccessBlock"):
			fmt.Fprint(w, `<PublicAccessBlockConfiguration><BlockPublicAcls>true</BlockPublicAcls><IgnorePublicAcls>true</IgnorePublicAcls><BlockPublicPolicy>true</BlockPublicPolicy><RestrictPublicBuckets>true</RestrictPublicBuckets></PublicAccessBlockConfiguration>`)
		case r.Method == "GET" && query.Get("list-type") == "2" && query.Get("prefix") == "sites/product-docs/":
			fmt.Fprint(w, `<ListBucketResult><IsTruncated>false</IsTruncated>`)
			if puts > 0 {
				fmt.Fprint(w, `<Contents><Key>sites/product-docs/index.html</Key><ETag>"current"</ETag></Contents>`)
			}
			fmt.Fprint(w, `<Contents><Key>sites/product-docs/notes.txt</Key></Contents></ListBucketResult>`)
		case r.Method == "PUT" && strings.HasSuffix(path, "/sites/product-docs/index.html"):
			if managed && (stateWrites != 1 || len(state.Pending) == 0 || len(state.Files) != 0) {
				t.Errorf("origin write without a prior ownership claim: %+v", state)
			}
			b, err := io.ReadAll(r.Body)
			if err != nil || string(b) != index || r.Header.Get("If-None-Match") != "*" || puts != 0 ||
				private && r.Header.Get("Cache-Control") != "private, no-store" {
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
	if private {
		reserved := filepath.Join(f.artifact, "site/files/mirror.txt")
		must(t, os.MkdirAll(filepath.Dir(reserved), 0755))
		write(t, reserved, "not deployable")
		checkCLI(t, 2, f.args("preview", args...), "reserved mirror path")
		must(t, os.Remove(reserved))
		mu.Lock()
		distribution = strings.Replace(distribution, "handbook/*", "ungranted/*", 1)
		mu.Unlock()
		checkCLI(t, 2, f.args("preview", args...), "mirror routes disagree")
		mu.Lock()
		distribution = privateDistribution()
		mu.Unlock()
	}
	checkCLI(t, 0, f.args("preview", args...), "add\tindex.html", "retain\tnotes.txt")
	if private {
		mu.Lock()
		edgeETag = "DRIFT"
		mu.Unlock()
		checkCLI(t, 2, f.args("publish", args...), "reviewed private_edge_etag")
		mu.Lock()
		edgeETag = "TESTETAG"
		mu.Unlock()
	}
	checkCLI(t, 2, f.args("publish", args...), "1 file(s) changed", "cache refresh unconfirmed")
	nextArgs := []string{"--s3-binding", binding, "--plan", filepath.Join(f.root, "next.json")}
	if managed {
		checkCLI(t, 2, f.args("preview", nextArgs...), "unfinished publication")
	}
	checkCLI(t, 0, f.args("publish", append(args, "--resume")...), "0 file(s) changed", "I-TEST", "InProgress")
	if private {
		mu.Lock()
		edgeETag = "UPDATED"
		mu.Unlock()
		replace(t, binding, `"private_edge_etag":"TESTETAG"`, `"private_edge_etag":"UPDATED"`)
		checkCLI(t, 2, f.args("publish", args...), "plan does not match")
	}
	if managed {
		checkCLI(t, 0, f.args("preview", nextArgs...), "unchanged\tindex.html", "retain\tnotes.txt")
		mu.Lock()
		stateVersion++ // A new S3 version with the same bytes and ETag still stales the plan.
		mu.Unlock()
		checkCLI(t, 2, f.args("publish", nextArgs...), "ownership record changed since preview")
	}
	mu.Lock()
	defer mu.Unlock()
	if puts != 1 || refreshes != 2 {
		t.Fatalf("got %d uploads and %d refresh requests", puts, refreshes)
	}
	if managed && (stateWrites != 2 || len(state.Pending) != 0 || len(state.Files) != 1 || state.Files["index.html"] == "") {
		t.Fatalf("unexpected final ownership record: %d writes: %+v", stateWrites, state)
	}
}
