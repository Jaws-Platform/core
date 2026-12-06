# Private-bucket engine

Core embeds the execution roots and the AWS provider lock file. The v0.6.0 root module pin is the SHA-256 of the bytes of `module/main.tf`, a single NUL byte and the bytes of `module/policy.json.tftpl`, in that order. The customer supplies the official OpenTofu 1.13.11 ZIP archive for the trusted runner's OS and architecture. Core checks the archive digest before extracting the executable. The embedded lock file selects the AWS provider 6.73.0 from the OpenTofu registry. [OpenTofu release and checksum manifest](https://github.com/opentofu/opentofu/releases/tag/v1.13.11) · [Provider release](https://github.com/hashicorp/terraform-provider-aws/releases/tag/v6.73.0)

Core retains the six-input Registry v0.1.0 caller for its recorded digest. The v0.2.0 caller adds an optional read-only role and requires an exact policy match in the saved plan before apply. The reader can retrieve current objects by key under the data prefix. Core first runs `tofu get` with a temporary home and system Git over HTTPS. This fetch receives no customer credentials. The manifest must contain only the Core root and the exact expected child, registry address, version and installation directory. Core verifies installed bytes before initialization, state inspection, import, plan and apply. The provider lock remains a separate check.

The module digest covers the entire release. For each regular file, compute the SHA-256 of its bytes and append a line containing the lowercase hex hash, two ASCII spaces, its slash-relative path and a newline. Sort the lines by relative path in byte order before concatenation. The pin is the SHA-256 of that byte stream. Skip the root Git metadata directory. Symbolic links and special files fail verification. The release pin and digest implementation are in [registry.go](registry.go). [Qualified module selection](../../../examples/private-bucket/README.md#select-a-qualified-module)

Each reservation gets a separate state key at `jaws/private-bucket/<physical-bucket>/<binding-id>.tfstate`. The S3 backend encrypts the state and locks it using conditional writes to an adjacent `.tflock` object. Bootstrap the customer's state bucket with all four public access blocks, versioning, SSE-S3 or the configured customer-managed KMS key, and preserved prior versions. Grant the tooling executor access to state and locks. Give the independent recovery role access to state versions and any necessary KMS decryption rights. Run Core from a protected executor with independently authenticated project and platform inputs. [S3 backend settings and IAM](https://opentofu.org/docs/v1.13/language/settings/backends/s3/)

The target provisioning role must trust the tooling executor for STS role assumption. Grant it bucket creation, tagging at create, settings and policy management for the managed names, and read access to verify target ownership, versioning, encryption, lifecycle rules, public access, tags and policy. Provide CloudTrail event history access in the target region for partial-create recovery. Scope data-role trust to the enrolled project and withhold standing identity-policy permissions to unmanaged buckets. The provisioner uses one STS session name per reservation. For an interrupted create, Core verifies the target owner and the live `JAWSBinding` tag. Import at the original state location also requires the most recent successful CloudTrail create or delete event to be a create by that reservation's session. A ready binding needs its recorded bucket state. Delayed, expired or conflicting evidence leaves the reservation charged. [CloudTrail event history](https://docs.aws.amazon.com/awscloudtrail/latest/userguide/view-cloudtrail-events.html)

Preview probes each candidate using the verified target role. A successful signed HEAD confirms a collision. An explicit S3 region redirect can be confirmed with a second signed HEAD in that region. A signed versioning read returning `NoSuchBucket` confirms absence after a 404. Access denials and inconclusive responses hold the operation. [S3 HeadBucket](https://docs.aws.amazon.com/AmazonS3/latest/API/API_HeadBucket.html)

The provider sends a single SDK attempt for transient write failures. An uncertain create returns control to the reservation's reconciliation path. In `us-east-1`, S3 can acknowledge a duplicate same-account global bucket create and reset its ACLs. Core holds new creates there before reserving capacity. Resuming a legacy in-flight or ready bucket in that region requires its original bucket state and live protected tag. [S3 CreateBucket errors](https://docs.aws.amazon.com/AmazonS3/latest/API/API_CreateBucket.html#API_CreateBucket_Errors)

Core runs the engine inside a new private directory with the embedded configuration. It inspects the saved plan for replacement, destruction or a change in expected bucket existence before applying it. Readiness includes the observed S3 policy and its role and prefix restrictions. The private qualification checks the effective IAM policy, including organization and identity policy restrictions, using the actual scoped role and versioned data.

To exercise the module in a disposable source checkout with the pinned OpenTofu executable, run the following commands in this directory. The mock plan uses the installed provider schema and local test state.

```sh
tofu -chdir=module init -backend=false -lockfile=readonly
tofu -chdir=module validate
tofu -chdir=module test
```

To exercise the qualified registry root from a clean checkout, supply the official ZIP for the current OS/architecture. The test initializes the production caller with the verified published module and locked provider, validates it, and submits the representative test plan to Core's plan validator. The provider is mocked and the test uses local test state.

```sh
JAWS_TEST_TOFU_ARCHIVE=/path/to/opentofu-release.zip go test -count=1 -run '^TestPublishedRegistryInstallation$' ./internal/provider/bucketengine
```
