[![JAWS](https://raw.githubusercontent.com/Jaws-Platform/jaws-branding/main/assets/banner/jaws-readme-banner.png)](https://github.com/Jaws-Platform)

# core

[![GitHub release](https://img.shields.io/github/v/release/Jaws-Platform/core?label=release)](https://github.com/Jaws-Platform/core/releases/latest)
[![CI](https://github.com/Jaws-Platform/core/actions/workflows/ci.yml/badge.svg?event=pull_request)](https://github.com/Jaws-Platform/core/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](https://github.com/Jaws-Platform/core/blob/main/LICENSE)

JAWS Core validates platform and project HCL declarations against the pinned JAWS contract. It previews and applies governed requests for private buckets and publishes site changes to a local directory or a bound S3 origin with CloudFront.

## Run a preview

From a clean checkout with Git, Make and Go 1.25 or newer on macOS or Linux, run:

```sh
make demo
make review test
```

Core embeds the platform and project schemas from JAWS contract v0.6.0, release commit `9e0b5a5a4495c7cddd5799da3622315914ea219a`. Go verifies the module against `go.sum` when building Core. HCL validation and local site previews can run offline after the build. [Module pin](go.mod) · [Contract release](https://github.com/Jaws-Platform/contract/releases/tag/v0.6.0)

To build and test Core directly from the checkout, run `go build -o ./bin/jaws-core ./cmd/jaws-core` and `go test ./...`. When upgrading from Core v0.1.0, replace `python -m jaws_core` with the compiled executable.

To upgrade from contract v0.5.0 or v0.4.0, set `contract_version = "0.6.0"` in the platform entry file and each project file. Existing deployments and jobs keep their pipeline labels and inputs. Existing bucket declarations keep their logical labels and grants. Preserve the original protected operator settings and provisioning ledger during the upgrade. Acquire a fresh bucket preview and applicable approval against the current policy before resuming a reservation. If upgrading from v0.3.0, also replace `organization` and the short repository name in each onboarding block with one `repository` containing the full HTTPS URL. Supply that same URL to `--repository`. Finish an in-progress publish with its original Core binary and plan before upgrading. Generate a fresh preview with the new version for subsequent publishes.

The demo reads the docs project HCL from the pinned module and uses a synthetic build and inventory. The site owns its index and stylesheet. Its existing operator notes stay protected.

```text
add        assets/site.css
overwrite  index.html
retain     retained/notes.txt
```

To try the CLI commands below, run `make setup` in the checkout and copy the example declarations into an editable directory. Keep `contract_examples` set in the same shell for the subsequent examples.

```sh
module_examples="$(go list -m -f '{{.Dir}}/examples' github.com/Jaws-Platform/contract)"
contract_examples="$(mktemp -d)"
cp -R "$module_examples/platform" "$module_examples/projects" "$contract_examples/"
chmod -R u+w "$contract_examples"
```

For your own deployment, substitute the paths to your declarations and build and the enrolled repository URL.

```sh
./bin/jaws-core preview \
  --platform "$contract_examples/platform/platform.hcl" \
  --project "$contract_examples/projects/docs.hcl" \
  --repository https://github.com/example-org/product-docs --deployment publish \
  --artifact examples/docs-site/artifact --inventory examples/docs-site/inventory.json
```

Core compares the caller-supplied URL to the enrolled URL exactly as written, including the host and full path. This comparison runs offline. The CI integration is responsible for authenticating the caller and binding its identity to the enrolled repository before granting publish credentials. Exit status 0 means the plan completed, 1 means an ownership conflict and 2 means invalid inputs or an unsupported operation. Use `make review` to validate the projects included in the pinned contract. [Public fixture](examples/docs-site) · [Contribution guide](CONTRIBUTING.md)

## Publish to a disposable local site

Core can publish public-site files with just the CLI, an artifact and the platform and project declarations. The project selects the build directory. The platform binds that repository to its site and owned file keys. For this local exercise the operator supplies the physical target directory and the enrolled repository URL.

From the checkout, use the example declarations prepared above and run these commands in Bash or Zsh.

```sh
workspace=$(mktemp -d)
mkdir "$workspace/served"
printf 'Previous site\n' > "$workspace/served/index.html"
printf 'Operator notes\n' > "$workspace/served/notes.txt"

site_args=(
  --platform "$contract_examples/platform/platform.hcl"
  --project "$contract_examples/projects/docs.hcl"
  --repository https://github.com/example-org/product-docs --deployment publish
  --artifact examples/docs-site/artifact --target "$workspace/served"
)
./bin/jaws-core preview "${site_args[@]}" --plan "$workspace/first.json"
./bin/jaws-core publish "${site_args[@]}" --plan "$workspace/first.json"
./bin/jaws-core preview "${site_args[@]}" --plan "$workspace/next.json"
```

The first preview proposes adding the stylesheet, overwriting the index and retaining the notes. The second reports both owned files unchanged. An owned file absent from the artifact is a proposed removal. Review those rows before applying. A conflict with an unowned path prevents creation of the plan. Use a fresh plan filename for each preview.

**Stale preview.** Core checks the build, bound site, physical target directory and file hashes before the first write. If someone edits the index between preview and publish, Core identifies the stale key. Preview again and review the new plan.

**Interrupted publish.** Retry the same command with `--resume` and the same trusted plan and build. For each owned file, Core accepts the original or intended bytes and applies the remaining changes. It verifies the final hashes, including retained files. An unexpected edit requires a fresh preview.

Use an operator-controlled workspace with the plan outside both trees. Core serializes its own publishers using a directory lock. Other writers must respect that lock or stay idle during publication. Individual replacements are atomic. Readers can see a mixture of revisions during a multi-file change. The target and its writable parent must share a filesystem for staging. A killed process may leave a `.jaws-publish-*` staging directory beside the target. Recovery addresses process interruptions. Power-loss durability is outside this local rehearsal.

## Preview a site in S3

A platform operator can compare a local build with the current contents of an existing general-purpose S3 bucket. Take the site label and URL from the platform and the bucket, prefix, region and 12-digit bucket owner from the existing hosting configuration. Keep this binding file in the operator-controlled checkout. An explicit empty prefix selects the bucket root. Use a read-only AWS identity scoped to the bound destination. [Example operator binding](examples/docs-site/s3-binding.json)

```sh
./bin/jaws-core preview \
  --platform "$contract_examples/platform/platform.hcl" \
  --project "$contract_examples/projects/docs.hcl" \
  --repository https://github.com/example-org/product-docs --deployment publish \
  --artifact examples/docs-site/artifact --s3-binding /path/to/operator/s3-binding.json
```

Core uses the AWS SDK credential chain. It lists the entire prefix with `s3:ListBucket`, reads each existing publisher-owned object with `s3:GetObject` and computes SHA-256 over its bytes. It sends the expected bucket owner on every request and uses the listed ETag as the condition on the object read. Objects outside the site's ownership are classified by name alone. Include any KMS access required by your owned objects. This reads and transfers the owned bytes on each run. [AWS ListObjectsV2](https://docs.aws.amazon.com/AmazonS3/latest/API/API_ListObjectsV2.html) · [AWS GetObject](https://docs.aws.amazon.com/AmazonS3/latest/API/API_GetObject.html)

The report describes observations across multiple requests. Concurrent writers can change the prefix during the scan. Running this preview without `--plan` prints a report and requires only read access to the S3 destination. A listed key that cannot be represented by the contract’s relative file keys, including a directory-marker object ending in a slash, stops the preview and identifies that key.

## Publish a reviewed S3 plan

Add `distribution_id` to the six-field operator binding to enable a saved S3 plan. Use the ID from the platform's hosting configuration. The original six-field binding still works for the read-only report above. The following values illustrate the complete binding for a dedicated test site.

```json
{
  "site": "product-docs",
  "url": "https://docs.example.com/",
  "bucket": "example-platform-sites",
  "prefix": "sites/product-docs/",
  "region": "us-east-1",
  "expected_bucket_owner": "123456789012",
  "distribution_id": "EEXAMPLEDIST"
}
```

The existing bucket must have versioning enabled, `BucketOwnerEnforced` ownership and Object Lock disabled. Existing owned objects need a current version ID. Replacing an object supports STANDARD storage and SSE-S3 encryption. Core carries forward its serving headers, user metadata and version-specific tags. New keys use the bucket's default encryption. New HTML and extensionless pages require cache revalidation, and other new assets have a one-hour max age.

The bound CloudFront distribution must be enabled, deployed and owned by the expected account. It must serve this HTTPS root URL as its sole alias, with one default cache behavior pointing to the bound regional S3 origin and prefix. Additional cache behaviors, origin failover, staged traffic splits and Lambda@Edge associations are unsupported. The operator is responsible for any installed CloudFront Functions, including directory-index rewrites.

**Give the publisher an exclusive window.** Pause other writers to the prefix, wait for in-flight work, and hold the routing configuration steady from preview through completion or recovery. S3 operations are conditional per object. Readers can see a mixed release during the update. Protect the binding and plan in the operator workspace. The repository URL must match the project's enrollment. The AWS role determines which cloud operations the runner may perform.

From the checkout, put your binding at the indicated path and use a fresh plan filename outside the artifact. The commands below use Bash or Zsh.

```sh
workspace=$(mktemp -d)
plan="$workspace/site-plan.json"
site_args=(
  --platform "$contract_examples/platform/platform.hcl"
  --project "$contract_examples/projects/docs.hcl"
  --repository https://github.com/example-org/product-docs --deployment publish
  --artifact examples/docs-site/artifact
  --s3-binding /path/to/operator/s3-binding.json
)
./bin/jaws-core preview "${site_args[@]}" --plan "$plan"
```

Review every proposed change, especially `remove` rows for owned files missing from the build. A build containing an unowned key produces a conflict and prevents plan creation. Apply the reviewed plan with the same binding, build and declarations.

```sh
./bin/jaws-core publish "${site_args[@]}" --plan "$plan"
```

Core rechecks the binding, build hashes, owned object revisions and retained key names. It sends verified assets first, HTML next and removals last. A replacement creates a new version. A removal creates a delete marker, leaving prior versions subject to the bucket's lifecycle rules. Core verifies the final owned versions and retained names before refreshing the distribution.

**Recovery.** For an interruption or an unconfirmed cache request, keep the exclusive window and retry the original plan.

```sh
./bin/jaws-core publish "${site_args[@]}" --plan "$plan" --resume
```

Resume accepts completed changes with the intended bytes and applies the remainder. An unexpected revision or a changed retained key set calls for a fresh preview and review. For a plan with changes, Core submits one distribution-wide `/*` invalidation. Retries use the same caller reference. The CLI prints the invalidation ID and CloudFront status. `InProgress` means the origin is verified and edge propagation is pending. `Completed` confirms the invalidation finished. A plan with zero changes skips invalidation. [CloudFront invalidation behavior](https://docs.aws.amazon.com/cloudfront/latest/APIReference/API_CreateInvalidation.html)

### AWS permissions

Use the SDK credential chain with an identity scoped to the operator binding. A saved-plan preview needs the first three rows. Publishing also needs the mutation and invalidation actions below.

| Scope | Operations | Permissions |
| --- | --- | --- |
| Bound bucket and prefix | List current key names. Restrict the bucket-level list grant with the `s3:prefix` condition. | `s3:ListBucket` |
| Bound bucket and exact owned object keys | Inspect bucket settings and read owned current bytes. | Bucket: `s3:GetBucketVersioning`, `s3:GetBucketOwnershipControls`, `s3:GetBucketObjectLockConfiguration`. Owned keys: `s3:GetObject`. |
| Bound distribution ARN | Verify the configured origin and alias. | `cloudfront:GetDistribution` |
| Exact owned object keys | Add or replace objects, carry forward tags on replacements and create delete markers for removals. | `s3:PutObject`, `s3:GetObjectVersionTagging` for replacements, `s3:PutObjectTagging` when copying tags and `s3:DeleteObject` for removals. |
| Bound distribution ARN | Submit or recover the plan's invalidation. | `cloudfront:CreateInvalidation` |

Restrict each action to its resource type. Clearing an owned key requires a delete marker only; leave permanent version deletion outside the publishing role. [AWS S3 policy actions](https://docs.aws.amazon.com/AmazonS3/latest/userguide/using-with-s3-policy-actions.html)

## Provision a governed private bucket

A storage-only project can declare a logical bucket with `uses` and `environment`. Platform onboarding grants the offering, environments, optional case-sensitive names and one `s3-bucket` ceiling across the project. A new physical bucket starts with the logical label, or with the onboarding `name_prefix` and a hyphen followed by the label. The project-wide prefix applies to future allocations. Core binds existing IAM roles, tooling stores and site origins by their owner-supplied identifiers. Project worker and role creation belongs to the service tooling implementation. `bucket preview` shows the physical target, access roles, protected stores, effective policy revision and dependency pins. The trusted executor applies the reviewed operation and returns the binding after checking S3. [Operator setup, approval, retry and retention](examples/private-bucket/README.md)
