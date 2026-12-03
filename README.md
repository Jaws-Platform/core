[![JAWS](https://raw.githubusercontent.com/Jaws-Platform/jaws-branding/main/assets/banner/jaws-readme-banner.png)](https://github.com/Jaws-Platform)

# core

[![GitHub release](https://img.shields.io/github/v/release/Jaws-Platform/core?label=release)](https://github.com/Jaws-Platform/core/releases/latest)
[![CI](https://github.com/Jaws-Platform/core/actions/workflows/ci.yml/badge.svg?event=pull_request)](https://github.com/Jaws-Platform/core/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](https://github.com/Jaws-Platform/core/blob/main/LICENSE)

JAWS Core validates platform and project HCL declarations against the pinned JAWS contract and previews and publishes site changes in a local workspace.

## Run a preview

From a clean checkout with Git, Make and Go 1.25 or newer on macOS or Linux, run:

```sh
make demo
make review test
```

Setup builds a native Go executable at `bin/jaws-core`. The binary embeds the platform and project schemas from [v0.3.0](https://github.com/Jaws-Platform/contract/releases/tag/v0.3.0), pinned to `924a5733a00b34ad7ce7234a1d1fea78b23aebc6`. A fresh build fetches the pinned public contract submodule and the Go dependencies. You can copy the built executable to another directory and run it offline. Preview reads local inputs and requires no AWS credentials.

When upgrading from Core v0.1.0, replace `python -m jaws_core` with the compiled executable. The contract checkout has moved from `vendor/contract` to `third_party/contract`. Existing platform and project declarations still use contract v0.3.0.

The demo uses the released docs project and a synthetic build and inventory. The site owns its index and stylesheet. Its existing operator notes stay protected.

```text
add        assets/site.css
overwrite  index.html
retain     retained/notes.txt
```

To use your own declarations and artifact after setup, substitute your paths and repository identity in this example.

```sh
./bin/jaws-core preview \
  --platform third_party/contract/examples/platform/platform.hcl \
  --project third_party/contract/examples/projects/docs.hcl \
  --repository example-org/product-docs --deployment publish \
  --artifact examples/docs-site/artifact --inventory examples/docs-site/inventory.json
```

The repository argument simulates caller identity for this local preview. Exit status 0 means the plan completed, 1 means an ownership conflict and 2 means invalid inputs or an unsupported operation. Use `make review` to validate the projects included in the pinned contract. [Public fixture](examples/docs-site) · [Contribution guide](CONTRIBUTING.md)

## Publish to a disposable local site

Core can publish public-site files with just the CLI, an artifact and the platform and project declarations. The project selects the build directory. The platform binds that repository to its site and owned file keys. For this local exercise the operator supplies the physical target directory and a simulated repository identity.

From the checkout, run `make setup`, then run these commands in Bash or Zsh:

```sh
workspace=$(mktemp -d)
mkdir "$workspace/served"
printf 'Previous site\n' > "$workspace/served/index.html"
printf 'Operator notes\n' > "$workspace/served/notes.txt"

site_args=(
  --platform third_party/contract/examples/platform/platform.hcl
  --project third_party/contract/examples/projects/docs.hcl
  --repository example-org/product-docs --deployment publish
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
  --platform third_party/contract/examples/platform/platform.hcl \
  --project third_party/contract/examples/projects/docs.hcl \
  --repository example-org/product-docs --deployment publish \
  --artifact examples/docs-site/artifact --s3-binding /path/to/operator/s3-binding.json
```

Core uses the AWS SDK credential chain. It lists the entire prefix with `s3:ListBucket`, reads each existing publisher-owned object with `s3:GetObject` and computes SHA-256 over its bytes. It sends the expected bucket owner on every request and uses the listed ETag as the condition on the object read. Objects outside the site's ownership are classified by name alone. Include any KMS access required by your owned objects. This reads and transfers the owned bytes on each run. [AWS ListObjectsV2](https://docs.aws.amazon.com/AmazonS3/latest/API/API_ListObjectsV2.html) · [AWS GetObject](https://docs.aws.amazon.com/AmazonS3/latest/API/API_GetObject.html)

The report describes observations across multiple requests. Concurrent writers can change the prefix during the scan. The S3 preview produces no executable plan. A listed key that cannot be represented by the contract’s relative file keys, including a directory-marker object ending in a slash, stops the preview and identifies that key.
