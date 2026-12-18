[![JAWS](https://raw.githubusercontent.com/Jaws-Platform/jaws-branding/main/assets/banner/jaws-readme-banner.png)](https://github.com/Jaws-Platform)

# core

[![GitHub release](https://img.shields.io/github/v/release/Jaws-Platform/core?label=release)](https://github.com/Jaws-Platform/core/releases/latest)
[![CI](https://github.com/Jaws-Platform/core/actions/workflows/ci.yml/badge.svg?event=pull_request)](https://github.com/Jaws-Platform/core/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](https://github.com/Jaws-Platform/core/blob/main/LICENSE)

JAWS Core validates platform and project HCL declarations against the pinned JAWS contract. It reads Contract 0.11.0 through 0.20.0, and 0.22.0. It previews and applies governed requests for private buckets and publishes site changes to a local directory or a bound S3 origin with CloudFront. For container services, it resolves the enrolled route, prepares the Tooling installation and checks dedicated workload hosts.

[Preview GPU jobs offline](docs/gpu-preview.md) to see policy and limits without authorizing compute. The [managed GPU client](docs/managed-gpu.md) adds planning, approval, submission and verified model retrieval for a dedicated private Beacon endpoint or a loopback fixture. Core uses the Contract v0.22.0 Go module. Existing GPU declarations keep `contract_version = "0.20.0"`.

## Find declarations

Keep one entry per role. The operator supplies a trusted owner checkout independently of the project. From the project root, use this reader with a trusted owner root in `OWNER`.

```sh
jaws core validate --platform "$OWNER" --print
jaws core validate --platform "$OWNER"
jaws core validate --platform "$OWNER" --project /work/docs /work/gateway
```

| Input | Preferred path in that repository | Legacy root |
| --- | --- | --- |
| Required `--platform` | `.jaws/platform.hcl` | `platform.hcl` |
| HCL `--project` | `.jaws/project.hcl` or `.jaws/jaws.hcl` | `project.hcl` or `jaws.hcl` |

A directory selects exactly one matching entry, with no parent search. Missing, ambiguous, linked or invalid entries fail. Named registries come only from `registries/NAME.hcl` next to the owner entry. When a command needs a project declaration, omitting `--project` searches only the working directory. Use `--print` for owner-only validation. Beacon's `--project` still names an enrolled project.

**Migration.** Move the owner entry and its registries together. Keep the project's existing basename. Explicit HCL files bypass discovery and work with older readers that support the declared version. For example, use `jaws core validate --platform "$OWNER/.jaws/platform.hcl" --project .jaws/project.hcl`. Never derive the owner path from a project checkout. Use separate trusted inputs for repository identity, approvals and operator bindings.

Keep V1 YAML, workflow locations, content directories and mirror prefixes unchanged. Include hidden inputs in checkouts and filters. Package only intended content. Site and mirror publication reject selected files under a `.jaws` directory. Compare normalized policy and preview evidence before switching. Re-review any changed commit, artifact or plan digest. Roll back paths and callers together. This layout uses the existing Contract schemas.

## Application placement in Contract 0.16.0

This reader requires the matching Contract schemas. During local qualification use a Go workspace with Core as its only main module and a local replacement for the Contract module. Pin and verify the published dependency before releasing Core.

Run `jaws-core validate --platform .jaws/platform.hcl --print` to inspect the nested enrollment and effective environment kinds. Review with `--project` and the exact matching project declarations to check grants and see shared account references. The ordered active accounts supply placement, each project selects a subset, and each pipeline chooses its complete release route.

When a verified Organizations management ID is available, the trusted operator supplies it as `JAWS_VERIFIED_MANAGEMENT_ACCOUNT_ID` in the Core process environment. Never source this value from a submitting project. It adds a physical exclusion and rejects inconsistent registrations. Contacts and workforce also check the observed management ID. Tooling and management accounts are excluded from workload destinations even for operator publications and mirrors. An owner that registers no account of kind `tooling` can name one of its workload accounts as `tooling_account`. That account remains a workload destination, so the provisioning state, the ledger and the executor share it with the workloads it hosts. Registering a tooling account later ends this: Core then rejects a workload account as `tooling_account`. Keep the previous pinned readers for existing work and regenerate reviews when the policy revision changes.

## Install the CLI

Release archives support ARM64 (including Apple Silicon) and x86-64 (Intel/AMD, named `amd64` in the archives) on macOS and Linux. The [public Homebrew tap](https://github.com/Jaws-Platform/homebrew-tap) packages both macOS builds. The preview below runs with the installed binary and local files.

Run `jaws --version` or `jaws version` to see the JAWS banner and installed Core version. For scripts, `jaws version --short` prints just the version number. The same commands work with `jaws core` and `jaws-core`. Use `--help` on any of these entry points to see the banner and available commands.

### macOS with Homebrew

```sh
brew install jaws-platform/tap/jaws-core
pkg=$(brew --prefix jaws-platform/tap/jaws-core)
```

The package installs into its own keg. Run `"$pkg/bin/jaws" --help` to try V2 directly. To make `jaws` and `jaws-core` available by name in the current shell, explicitly put the keg on `PATH`. In Bash or Zsh:

```sh
previous_jaws_path=$PATH
export PATH="$pkg/bin:$PATH"
hash -r
command -v jaws
jaws --help
fixture="$pkg/share/jaws-core/examples/docs-site"
```

JAWS V1 users can run `command -v jaws` before and after installation to confirm that it still resolves to V1. The explicit `PATH` change above selects V2 in this shell. To return to V1, open a new shell or run the following in the switched shell:

```sh
export PATH="$previous_jaws_path"
hash -r
command -v jaws
```

Use the absolute path `"$pkg/bin/jaws-core"` for V2 scripts that need to keep the V1 `jaws` on `PATH`. Both V2 invocations use the same Core arguments, output and exit status.

### Linux with a pinned archive

Use a specific version and the archive matching the runner's CPU. `uname -m` reports `x86_64` for `amd64` or `aarch64` for `arm64`.

```sh
tag=v0.10.1
arch=amd64
archive="jaws-core-${tag}-linux-${arch}.tar.gz"
base="https://github.com/Jaws-Platform/core/releases/download/$tag"
work=$(mktemp -d)
cd "$work"
curl -fsSLO "$base/SHA256SUMS"
curl -fsSLO "$base/$archive"
awk -v name="$archive" '$2 == name' SHA256SUMS | sha256sum --check --strict && tar -xzf "$archive"
```

After verification and extraction succeed, run `./jaws --help` or explicitly prepend the extracted directory to `PATH` for the commands below. The release also includes `darwin-amd64` and `darwin-arm64` archives for direct macOS installation. To verify either macOS archive before extraction, use `shasum -a 256 -c` in place of `sha256sum --check --strict`.

```sh
export PATH="$work:$PATH"
fixture="$work/examples/docs-site"
```

## Run a preview

With `jaws` on `PATH` and `fixture` set as above, run the bundled generic local preview without Go, Docker or AWS credentials:

```sh
jaws --help
jaws core preview \
  --platform "$fixture/platform" --project "$fixture/project" \
  --repository https://github.com/example-org/product-docs --deployment publish \
  --artifact "$fixture/artifact" --inventory "$fixture/inventory.json"
```

For an older archive with a flat fixture, use its matching CLI with `--platform "$fixture/platform/platform.hcl" --project "$fixture/project/docs.hcl"`. New archives use `platform/.jaws/platform.hcl` and `project/.jaws/project.hcl`.

Core reads the example HCL, artifact and inventory. It reports `add` for `assets/site.css`, `overwrite` for `index.html`, and `retain` for `retained/notes.txt` with exit status 0. The release bundles the generic platform and docs project from the pinned contract with the Core preview files. Run `jaws core validate` with the same platform and project paths to review their declared operations.

## Publish a container image from CI

For [standalone private images](docs/image-repositories.md#publish-a-standalone-private-image), use the action's `artifact` mode with a `publish-image` job. It returns the verified digest and leaves execution to a separately authorized job.

Use the [JAWS publishing action](docs/ci-image-publishing.md) to publish an existing OCI archive into an enrolled ECR repository and submit the verified digest to Beacon. It works with your own build steps and uses the platform’s short-lived publisher credentials. A project whose service pipeline delegates `dockerfile` and `smoke_test` can instead call the [container release workflow](docs/container-release.md), which builds, smoke tests and publishes for it.

### Develop from source

From a clean checkout with Git, Make and Go 1.25 or newer on macOS or Linux, run:

```sh
make demo
make review test
```

Core embeds the platform and project schemas from the JAWS Contract module pinned in `go.mod`. Go verifies the published module against `go.sum` when building Core. HCL validation and local site previews can run offline after the build. [Module pin](go.mod)

To build and test Core directly from the checkout, run `go build -o ./bin/jaws-core ./cmd/jaws-core` and `go test ./...`. When upgrading from Core v0.1.0, replace `python -m jaws_core` with the compiled executable.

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

These source exercises use the pinned Go module’s fixture paths. For your own deployment, substitute the paths to your declarations and build and the enrolled repository URL.

```sh
./bin/jaws-core preview \
  --platform "$contract_examples/platform/platform.hcl" \
  --project "$contract_examples/projects/docs.hcl" \
  --repository https://github.com/example-org/product-docs --deployment publish \
  --artifact examples/docs-site/artifact --inventory examples/docs-site/inventory.json
```

Core compares the caller-supplied URL to the enrolled URL exactly as written, including the host and full path. This comparison runs offline. The CI integration is responsible for authenticating the caller and binding its identity to the enrolled repository before granting publish credentials. Exit status 0 means the plan completed, 1 means an ownership conflict and 2 means invalid inputs or an unsupported operation. Use `make review` to validate the projects included in the pinned contract. [Public fixture](examples/docs-site) · [Contribution guide](CONTRIBUTING.md)

## Group projects by application

An application declares the workload region and maps environment names to existing account aliases. Each enrolled repository selects its targets explicitly. The following owner HCL grants a datasets project access to the production target. Its operations and infrastructure still require individual grants.

```hcl
application "research" {
  display_name = "Research Lab"
  region       = "us-west-2"
  environments = { dev = "development", prod = "production" }
}

project "datasets" {
  repository  = "https://git.example.org/science/datasets"
  application = "research"
  targets     = ["prod"]
}
```

Try the complete [application example](https://github.com/Jaws-Platform/contract/tree/v0.11.0/examples/applications) from the pinned Contract module.

```sh
app_examples="$(go list -m -f '{{.Dir}}/examples/applications' github.com/Jaws-Platform/contract)"
./bin/jaws-core validate --platform "$app_examples/platform.hcl" --project "$app_examples/project.hcl"
```

An organization or nested OU can list `applications = ["research", "analytics"]`. Core combines the full set of environment accounts from those applications with any directly listed accounts. Shared accounts count once per parent. Conflicting parents and conflicting stages fail validation. For split development and production OUs, place the accounts explicitly. Workforce and contact previews verify the resulting placement against AWS.

Core checks the protected destination against application placement for buckets, service hosts, S3 site origins and private mirrors. Tooling stores retain their own regions. An existing or in-flight bucket keeps its recorded binding. A changed application region requires a separate migration review. Catalog fields such as `display_name`, `description`, `homepage`, `icon` and `tags` have no effect on the policy revision. A managed group's directory display name remains part of its identity.

### Managed public static sites

Use `jaws core hosting` to provision a private S3 origin and its public CloudFront site before
publishing. An owner can also adopt compatible live hosting with a zero-change handoff.
[Setup, provisioning and migration](docs/managed-static-sites.md)

### Image repositories and publishing

Use `jaws core image` to create a project's private or public ECR repositories and the role its
GitHub workflow assumes to push to them. A project declares the repositories as resources and
names them in a `publish-image` job.
[Declarations, provisioning and permissions](docs/image-repositories.md)

### Upgrade to Contract v0.11.0

Keep the previous Core binary, declarations, operator bindings and reviewed plans together for recovery. In a separate copy, update both version headers to `0.11.0` and migrate the owner registries, filenames, block names and grants together.

| Previous owner declaration | Current owner declaration |
| --- | --- |
| `onboarding.hcl` and `onboarding "datasets"` | `projects.hcl` and `project "datasets"` |
| `resource_types.hcl` and `resource_type "private-bucket"` | `infrastructure.hcl` and `infrastructure "private-bucket"` |
| `resource_grants.<kind>.resource_types` | `resource_grants.<kind>.infrastructure` |

Standalone projects can keep direct environment mappings. To share placement, add the `applications` registry, replace a project's direct mapping with `application` and `targets`, then verify its resolved accounts and region. The repository keeps `project = "datasets"` and its `resource` blocks. Review inherited workforce access and contact changes before activation. Re-preview production operations under the reviewed policy.

When upgrading from contract v0.5.0 or v0.6.0, review the stage accounts and named operation bindings before setting `contract_version = "0.11.0"` in the platform entry file and each project file. Existing bucket declarations keep their logical names and grants. Preserve the original protected operator settings, provisioning ledger and independent recovery access. Obtain a fresh bucket preview and applicable approval against the current policy before resuming a reservation. Finish an in-progress site publish with its original binary and plan. For v0.4.0 and earlier, also review the earlier migration steps. [Stage-account review](#preview-the-stage-account-upgrade) · [Operation comparison](#compare-operation-bindings-before-removing-uses) · [Earlier migration steps](https://github.com/Jaws-Platform/core/blob/v0.6.0/README.md#run-a-preview)

## Configure Beacon access

Save your Beacon API's address, and the AWS profile that signs requests to it, once:

```sh
jaws configure
```

`jaws beacon submit`, `status`, `cancel`, `retry` and `approve` then need nothing exported. The settings are in `~/.jaws/config.hcl`, which you can also edit. Keep a profile for each Beacon:

```hcl
profile "default" {
  beacon_url  = "https://abc123.execute-api.us-east-1.amazonaws.com/prod"
  aws_profile = "tooling-approver"
}

profile "customer-b" {
  beacon_url  = "https://def456.execute-api.us-west-2.amazonaws.com/prod"
  aws_profile = "customer-b-release"
}
```

Choose one with `--profile customer-b`, or with `JAWS_PROFILE` for a whole session. Otherwise Core uses `default`. `jaws configure set`, `unset`, `list` and `profiles` work without questions. `list` shows the values in use and where each comes from.

The first value found wins:

| | With `--profile` | Without `--profile` |
| --- | --- | --- |
| Beacon address | `--beacon-url`, then the profile | `--beacon-url`, then `JAWS_BEACON_URL`, then the profile |
| AWS identity | The profile, then the AWS SDK's usual order | AWS variables such as `AWS_PROFILE` or `AWS_ACCESS_KEY_ID`, then the profile, then the AWS SDK's usual order |

The file holds no secrets. AWS credentials stay with the AWS CLI. `JAWS_CONFIG_FILE` names another file. `jaws beacon gpu`, `jaws beacon upgrade` and `jaws beacon status --service-arn` do not use profiles.

## Check a deployed Beacon

Customer operators can inspect the installed Beacon ECS service using the service ARN from their Tooling account. Use the AWS SDK credential chain with a role that allows only `ecs:DescribeServices` on that service ARN for this operation. The ARN selects the region and cluster.

```sh
AWS_PROFILE=tooling-readonly jaws beacon status \
  --service-arn arn:aws:ecs:us-east-2:111122223333:service/platform-operations/release-scheduler
```

The command reports the ECS service status, desired, running and pending task counts, and task definition. Exit status 0 means the service lookup succeeded. Exit status 2 means invalid input or a failed lookup. Release and worker health require their own checks. [AWS ECS permissions](https://docs.aws.amazon.com/service-authorization/latest/reference/list_ecs.html)

## Upgrade a deployed Beacon

When a new Beacon release is published, preview and apply the upgrade against the same service ARN. The preview changes nothing. The apply copies the release's images into your private registry, moves the single writer under the stop and writer-grant procedure, and returns to the earlier images if the new task does not become healthy.

```sh
jaws beacon upgrade preview --service-arn "$service" --plan beacon-upgrade.json
jaws beacon upgrade apply --plan beacon-upgrade.json --plan-sha256 <digest printed by the preview>
```

[Steps, recovery and permissions](docs/beacon-upgrades.md)

## Preview workforce access to AWS accounts

Platform owners declare `access "read_only"` or `access "administrator"` on an organization, nested OU or registered account. The optional `registries/identities.hcl` declares the complete direct roster of an explicitly managed native Identity Center group. The contract provides [generic organization, account and identity examples](https://github.com/Jaws-Platform/contract/tree/v0.11.0/examples/platform/registries).

Run the preview with the owner-authorized read-only AWS profile. Save the output in the same protected workspace as the owner binding.

```sh
umask 077
jaws core workforce preview \
  --platform ./platform/.jaws/platform.hcl \
  --owner-binding ./private/workforce-binding.json \
  --reader-aws-profile workforce-review > ./private/workforce-preview.json
```

The binding comes from customer-controlled ownership records. It contains the following keys.

| Key | Value |
| --- | --- |
| `organization_id`, `management_account_id`, `organization_alias` | Verified AWS organization, its management account and the matching local alias when an organization is declared. |
| `region`, `instance_arn`, `identity_store_id` | The organization Identity Center instance's home region, ARN and attached identity store. |
| `reader_role_arn` | IAM role ARN of the read-only preview role in the management account. Core verifies the assumed role with STS before reading organization or directory data. Restrict the role's trust to platform owners and grant only the read operations listed below. |
| `permission_sets` | Map from each used label to its reviewed `arn`, exact `name`, ISO 8601 `session_duration` and `owner` (`jaws`, `v1` or `external`). Preserve existing ARNs and durations on adoption. Core verifies the standard AWS managed policies and the two V1 read-only denies, and checks for extra inline policies, customer policy references and permissions boundaries. |
| `user_ids`, `group_ids` | Maps from previously reviewed exact directory names to stable IDs. Include existing bindings to detect a different identity behind the same name. |
| `native_managed_group_ids` | Map from a `managed_group` block label to its explicitly adopted native group ID. A missing or unadopted group requires a separate owner review before its roster can be previewed. |
| `assignment_ownership` | Array of reviewed tuples with `account_id`, `permission_set_arn`, `principal_type` (`USER` or `GROUP`), `principal_id` and `owner`. Optional `sources` record prior declarations using `scope`, `alias` and, for an OU, `ou_path`. Core treats observed tuples without a record as externally owned. |

The preview uses these AWS read operations.

- Organizations uses `DescribeOrganization`, `ListRoots`, `ListAccounts`, `ListParents`, `DescribeOrganizationalUnit` and `ListOrganizationalUnitsForParent`.
- Identity Store uses `ListUsers`, `ListGroups` and `ListGroupMemberships`.
- Identity Center uses `DescribeInstance`, `DescribePermissionSet`, `ListManagedPoliciesInPermissionSet`, `ListCustomerManagedPolicyReferencesInPermissionSet`, `GetPermissionsBoundaryForPermissionSet`, `GetInlinePolicyForPermissionSet`, `ListPermissionSetsProvisionedToAccount`, `ListAccountAssignments`, `ListAccountAssignmentsForPrincipal` and `ListApplicationAssignmentsForPrincipal`. [AWS Identity Center service authorization reference](https://docs.aws.amazon.com/service-authorization/latest/reference/list_iam-identity-center.html)

The JSON report includes separate membership and account-assignment changes. Ownership records for accounts outside the eligible set stay visible for owner review. It traces gains, losses and retained access through direct and group assignments and the declarations that contribute to each tuple. A roster change can be held for visible outside assignments or applications, or for incomplete visibility. Review other access paths and existing AWS sessions separately. Pass a prior `observation_sha256` with `--expect-observation` to reject a changed AWS observation.

## Preview AWS account contacts

Use the [Contract v0.18.0 authoring guide](https://github.com/Jaws-Platform/contract/blob/v0.18.0/docs/platform.md#manage-aws-account-contacts) to declare complete contacts in the protected platform. The owner preview includes every registered account and all four contact roles. It verifies each account's AWS Organizations ancestry and any declared placement. Each member role takes its nearest OU default, then its organization default, unless the account overrides or opts out of that role. The management account inherits organization defaults only with `contacts = "inherit"`.

Use a scoped read-only role in the bound management account. The role needs `organizations:DescribeOrganization`, `ListRoots`, `ListAccounts`, `ListParents`, `DescribeOrganizationalUnit` and `ListOrganizationalUnitsForParent` as applicable. Member reads also require `organizations:ListAWSServiceAccessForOrganization`, Organizations all features and trusted access for `account.amazonaws.com`. Both account paths use `account:GetContactInformation` and `account:GetAlternateContact`. Member requests include the verified account ID. Management requests omit it.

Create a private owner binding with mode `0600`. This fictional example binds one member and has no prior ownership entries.

```json
{
  "organization_alias": "example",
  "organization_id": "o-1234567890",
  "management_account_id": "111111111111",
  "region": "us-east-1",
  "reader_role_arn": "arn:aws:iam::111111111111:role/ContactsPreviewReader",
  "accounts": {"development": "222222222222"}
}
```

The binding's `accounts` must match the platform aliases and IDs. Provide any prior ownership in `contact_ownership`, keyed by physical account ID and then by role. The values are `jaws`, `v1` and `external`. Use the protected ownership inventory to populate this field.

```sh
jaws core contacts preview \
  --platform /private/platform/.jaws/platform.hcl \
  --owner-binding /private/platform/contacts-binding.json \
  --reader-aws-profile contacts-reader \
  --out /private/platform/previews/contacts.json
```

Use a private output directory with mode `0700`. Core creates a new private JSON file with the declarations, selected and current records, and proposed changes. A field change with a null new value proposes a clear. Ownership outcomes distinguish matching records eligible for adoption, JAWS ownership eligible for release while preserving AWS values, and prior ownership that requires a handoff. All outcomes are review proposals. Use `--expect-observation` with the observation hash from an earlier preview to hold on observed contact or placement drift. Keep the binding and preview in the protected owner workspace.

### Apply one member contact

The protected owner can use `jaws core contacts plan` and `jaws core contacts apply` for one physical member account and role. A preview remains read-only. Review the full plan, establish exclusive ownership and approve its exact file digest. [Permissions, example, recovery and live qualification](docs/member-contacts.md)

## Review a platform written with expressions

From Contract v0.15.0, the platform entry file and its registry files may define `locals` and use interpolation, `for` expressions, conditionals, operators, indexing and splats. A `dynamic` block generates one labeled block per element of a list or map, and each generated block is checked like a written one. Core evaluates them first, then applies the schema and every cross-registry check to the result. Project declarations, block labels, `contract_version` and `registries` stay literal, and function calls are rejected. Core derives the policy revision from the evaluated values, so a refactor that produces the same values keeps its revision. [Contract guide](https://github.com/Jaws-Platform/contract/blob/main/docs/platform.md#share-values-with-locals-and-expressions)

Print the evaluated platform to review what a change to a local actually changes. Compare the output before and after a refactor; identical output means identical policy.

```sh
./bin/jaws-core validate --platform platform/.jaws/platform.hcl --print
```

Core writes the normalized declaration as JSON with sorted keys and exits with status 0, or reports the first rejected expression as `file:line: field: message` with status 2. A schema error on a computed field also shows the value the expression produced.

## Preview the stage-account upgrade

Before upgrading a v0.5.0 or v0.6.0 installation to named operations, run this Core build against a private copy of the existing platform checkout and a project declaration. The platform entry file loads its registries, so a review of one project checks bindings across every enrollment. This command reads local HCL. Keep its output with the platform owner because it identifies projects and physical AWS accounts.

```sh
./bin/jaws-core validate --platform platform/.jaws/platform.hcl --project api/.jaws/project.hcl
```

For a v0.5.0 or v0.6.0 platform, Core prints any upgrade findings on standard error and exits with status 2 because the pinned schemas require v0.11.0. Each account collision lists the physical ID and the project, environment label and account alias of every affected binding. A custom target, backward step or route ending at staging also produces a diagnostic.

Review the affected resources, grants and recovery access before editing the platform. Bind each stage to its intended dedicated account, or explicitly retire a binding after confirming it is unused. Preserve deployed data, ownership records and independent recovery access. An enrollment edit cannot transfer a workload. Re-run the review after each change. Use the corrected bindings in a private v0.11.0 platform copy for the operation comparison below.

Core enforces one stage label per physical workload account across all enrollments, including unused environments and resource-only projects. Multiple projects may use the same registered alias for the same stage, subject to their own grants. Site and bucket commands revalidate the entire platform before opening the target or provisioning backend. The contract defines the ordered service targets and their gates. Each named deployment resolves its service and pipeline from owner enrollment. A review shows the resolved service key and its ordered route. Installation must still verify the physical service identity, and release execution is pending.

## Prepare a governed container service

`jaws-core service prepare-tooling` builds a private OpenTofu bundle from the owner's actual release enrollments. A second command, `jaws-core service verify-hosts`, checks dedicated EC2 targets against the registered workload accounts and Systems Manager. Preparation runs offline. Verification requires operator AWS access. Release submission, progression and recovery remain pending work for customer-installed Beacon and the project worker. [Operator commands and fictional fixtures](examples/release-tooling/README.md)

## Check a service pipeline against its template

From Contract 0.22.0 the owner writes a service pipeline as a [template with limits](https://github.com/Jaws-Platform/contract/blob/v0.22.0/docs/platform.md#define-a-service-pipeline), and each project writes out the pipeline it runs. `validate` checks that the two fit and prints the result:

```text
catalog-api: deployment release -> service-release (service catalog-api, route dev -> prod), ...
  release runs service-release:
    build: dockerfile "Dockerfile" (any path), check image
    dev: deploy, check image
    prod: approval platform-owner, deploy, healthy for 5m (5m to 30m)
```

`jaws core template --platform "$OWNER" --project catalog-api` prints the copy of the template that the project keeps as `.jaws/pipeline.hcl`, so that its [CI can check a change early](docs/container-release.md#write-out-the-pipeline-from-contract-0220). [Enroll the deployment](docs/releases.md) to have Beacon take its releases through these stages. Until then the template enforces nothing while a release runs.

## Compare operation bindings before removing `uses`

First validate the original platform and project files together with the Core build that pins their contract version (v0.5.0 or v0.6.0). This checks each project's selected pipeline against its original enrollment. Retain those revisions for recovery. Prepare a private copy of the proposed platform with the same project names and repository URLs. Bind each job or deployment by its exact kind and name. For a container service, identify the intended installed service in the owner binding.

Set the proposed platform to v0.11.0, then use this Core build to compare it against the **unchanged v0.5.0 or v0.6.0 project files**. Supply each project you want reviewed.

```sh
./bin/jaws-core validate --platform proposed/platform.hcl --project previous/projects/*.hcl
```

The command reports the old selection, the owner's proposed pipeline and any service key. It identifies missing bindings, changed pipelines or operation kinds, and newly granted names. A matching pipeline label still requires owner review of its definition, route, service identity and account bindings. The comparison covers the files supplied. It exits with status 2 even when every label matches because the platform and projects declare different contract versions.

Resolve unexpected differences with the owner. On a copy of each project, remove `uses` from jobs and deployments, retain delegated inputs and set the project's `contract_version` to `"0.11.0"`. Keep `uses` on resource requests and retain v0.6.0 project name prefixes, grants and recorded physical bindings. Run `validate` again with the proposed platform and the updated project files. Only matching versions can pass validation and proceed to an operational command.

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

## Manage site ownership

Use a Core build with Contract v0.11.0 and update both HCL version headers together. With neither ownership field set, Core manages the site's entire bound publish directory or S3 prefix. Set `owned_paths` to narrow that scope with exact paths and wildcards, such as `["index.html", "assets/**"]`. A single `*` stays within one directory level. A whole `**` segment matches across directories. An explicit legacy `owned_files` list retains its exact grants. The project still selects its build directory, and Core walks it to find the files.

With the default or an explicit `owned_paths` rule, Core reads its protected record on preview and uses it to identify previously published files. A matching destination file that Core never recorded stays in place. A build collision with an unrecorded file, or a recorded file with unexpected bytes, blocks the plan. Core requires a nonempty build in either case. A saved plan pins the prior record and lists the exact file changes.

```sh
./bin/jaws-core preview "${site_args[@]}" --plan "$plan"
./bin/jaws-core publish "${site_args[@]}" --plan "$plan"
```

For a local target, Core stores the record beside the publish directory in an operator-controlled parent. For S3, add one `ownership_state` object to the protected operator binding. It identifies a private, versioned bucket and a unique key for this site outside its public content. It inherits the destination region and bucket owner unless `region` and `expected_bucket_owner` are supplied inside `ownership_state`. Reuse this binding for previews and publishes.

```json
{
  "ownership_state": {
    "bucket": "example-platform-state",
    "key": "sites/product-docs/prod.json"
  }
}
```

For an existing site, seed the record once with the verified live build and its prior `owned_files` allowlist. Set up the protected S3 record location first. For a local target, add `owned_paths = ["**"]` alongside the old list during the seed to enable the record. Verify every build file is covered by the prior allowlist, preview zero origin changes, and apply that plan to initialize the record. Then remove the old list, configure the desired scope, and preview again. An offline `--inventory` preview has only its synthetic inventory. Use the actual target or protected S3 binding to review previously published files.

Core claims the saved plan before writing content and advances the record after verifying the published files and requesting any required CloudFront invalidation. If publication stops, retry the original plan and build with `--resume`. If unexpected origin drift prevents resuming, reconcile the origin and restore the verified pre-publication record through the operator's recovery access before previewing again.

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

For a public site, the bound CloudFront distribution must be enabled, deployed and owned by the expected account. It must serve this HTTPS root URL as its sole alias, with one default cache behavior pointing to the bound regional S3 origin and prefix. Additional cache behaviors, origin failover, staged traffic splits and Lambda@Edge associations are unsupported. The operator is responsible for any installed CloudFront Functions, including directory-index rewrites.

### Publish to an existing private site

Enroll the project in a `private-site` pipeline that delegates `directory`. Declare the audience and mirror grants in the owner registry. For example, a private site may grant the staff audience access to `/files/documents/handbook/*`:

```hcl
site "staff-portal" {
  url      = "https://staff.example.com/"
  audience = ["staff"]
  mounts   = { documents = { source = "company-documents/mirror", read_prefixes = ["handbook/"] } }
}
```

Use `--s3-binding` and `--plan` for both preview and publish. Add `private_edge_etag` to the complete S3 binding and set it to the ETag from a trusted `GetDistribution` response for the reviewed configuration. Core checks the ETag, the default content origin, S3 origin access controls, a versioned viewer-request Lambda on each route, and exact agreement between the ordered mirror routes and the owner grants. The operator reviews the Lambda, audience and mirror permissions and verifies the serving behavior before relying on the binding. A change to the distribution requires review of the new ETag and a fresh plan.

The private origin must have all four S3 public access blocks. The artifact must contain `index.html` and reserves `files` and `files/` for mirrors. Core publishes only to the bound content prefix, sets `Cache-Control: private, no-store` on uploaded objects, and refreshes the site's distribution if content changes. The publisher needs `s3:GetBucketPublicAccessBlock` on the content bucket in addition to the usual permissions below. Give publisher credentials access only to the site's content and its ownership record.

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

Resume accepts completed changes with the intended bytes and applies the remainder. When using legacy exact ownership without a state record, unexpected origin drift calls for a fresh preview and review. For a plan with changes, Core submits one distribution-wide `/*` invalidation. Retries use the same caller reference. The CLI prints the invalidation ID and CloudFront status. `InProgress` means the origin is verified and edge propagation is pending. `Completed` confirms the invalidation finished. A plan with zero changes skips invalidation. [CloudFront invalidation behavior](https://docs.aws.amazon.com/cloudfront/latest/APIReference/API_CreateInvalidation.html)

### AWS permissions

Use the SDK credential chain with an identity scoped to the operator binding. A saved-plan preview needs the first three rows. Publishing also needs the mutation and invalidation actions below.

| Scope | Operations | Permissions |
| --- | --- | --- |
| Bound bucket and prefix | List current key names. Restrict the bucket-level list grant with the `s3:prefix` condition. | `s3:ListBucket` |
| Bound bucket and publisher object scope | Inspect bucket settings and read current bytes for the plan. | Bucket: `s3:GetBucketVersioning`, `s3:GetBucketOwnershipControls`, `s3:GetBucketObjectLockConfiguration`. Objects: `s3:GetObject`. |
| Bound distribution ARN | Verify the configured origin and alias. | `cloudfront:GetDistribution` |
| Publisher object scope | Add or replace objects, carry forward tags on replacements and create delete markers for removals. | `s3:PutObject`, `s3:GetObjectVersionTagging` for replacements, `s3:PutObjectTagging` when copying tags and `s3:DeleteObject` for removals. |
| Bound distribution ARN | Submit or recover the plan's invalidation. | `cloudfront:CreateInvalidation` |

Restrict each action to its resource type. Use exact object ARNs for literal ownership or a dedicated site prefix such as `arn:aws:s3:::example-platform-sites/sites/product-docs/*` for whole-prefix ownership. IAM `*` spans slashes, so Core evaluates the Contract paths and the ownership record before approving concrete keys. Keep permanent version deletion outside the publishing role. [AWS S3 policy actions](https://docs.aws.amazon.com/AmazonS3/latest/userguide/using-with-s3-policy-actions.html) · [IAM resource wildcards](https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_policies_elements_resource.html)

With `ownership_state`, preview and publish also need `s3:GetBucketVersioning` on the state bucket and `s3:GetObject` on the exact state key. To confirm absence before the first publish, grant `s3:ListBucket` with an `s3:prefix` condition equal to that key. Publish also needs `s3:PutObject` on the exact key. Core writes it conditionally against the prior revision. Keep access to restore prior state versions separate from the publisher. Add any KMS access required by the bucket policy. [S3 conditional writes](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-writes.html)

## Provision a governed private bucket

A storage-only project can declare a logical bucket with `uses` and `environment`. The platform project grants the offering, environments, optional case-sensitive names and one `s3-bucket` ceiling across the project. A new physical bucket starts with the logical label, or with the project’s `name_prefix` and a hyphen followed by the label. The project-wide prefix applies to future allocations. Core binds existing IAM roles, tooling stores and site origins by their owner-supplied identifiers. Project worker and role creation belongs to the service tooling implementation. `bucket preview` shows the physical target, access roles, protected stores, effective policy revision and dependency pins. The trusted executor applies the reviewed operation and returns the binding after checking S3. [Operator setup, approval, retry and retention](examples/private-bucket/README.md)

### Publish a private mirror

The `private-mirror` job in Contract v0.11.0 uses owner-approved directory
prefixes and one logical write destination. In a trusted checkout of the
enrolled repository, preview the original regular-file blobs at a full Git
commit. The owner supplies a private binding such as
`{"destination":"records-archive","bucket":"example-records-archive","region":"us-east-1","expected_bucket_owner":"123456789012"}`.
The physical bucket must be private and versioned. Keep the binding and saved
plan in the operator workspace.

```sh
jaws core mirror preview --platform "$OWNER/.jaws/platform.hcl" --project ./records/.jaws/project.hcl \
  --repository https://github.com/example/records --job mirror \
  --source ./records --commit "$reviewed_commit" \
  --s3-binding mirror-binding.json --plan mirror-plan.json

jaws core mirror apply --platform "$OWNER/.jaws/platform.hcl" --project ./records/.jaws/project.hcl \
  --repository https://github.com/example/records --job mirror \
  --source ./records --commit "$reviewed_commit" \
  --s3-binding mirror-binding.json --plan mirror-plan.json \
  --plan-sha256 "$approved_plan_sha256"
```

Use a read-only identity for previews. Keep the approved plan checksum with the
protected approval and serialize applies with a single authorized writer. Apply
checks the current destination versions and conditionally creates or replaces
only reviewed keys. It preserves destination-only files and prior versions, and
reports zero removals. In the same exclusive writer window, use `--resume` with
the original approval to finish a partial apply.
