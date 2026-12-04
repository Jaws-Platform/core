# Private-bucket engine

Core embeds its OpenTofu root module and the AWS provider lock file. The module pin is the SHA-256 of the bytes of `module/main.tf`, a single NUL byte and the bytes of `module/policy.json.tftpl`, in that order. The customer supplies the official OpenTofu 1.13.11 ZIP archive for the trusted runner's OS and architecture. Core checks the archive digest before extracting the executable. The embedded lock file selects the AWS provider 6.73.0 from the OpenTofu registry. [OpenTofu release and checksum manifest](https://github.com/opentofu/opentofu/releases/tag/v1.13.11) · [Provider release](https://github.com/hashicorp/terraform-provider-aws/releases/tag/v6.73.0)

Each reservation gets a separate state key at `jaws/private-bucket/<physical-bucket>/<binding-id>.tfstate`. The S3 backend encrypts the state and locks it using conditional writes to an adjacent `.tflock` object. Bootstrap the customer's state bucket with all four public access blocks, versioning, SSE-S3 or the configured customer-managed KMS key, and preserved prior versions. Grant the tooling executor access to state and locks. Give the independent recovery role access to state versions and any necessary KMS decryption rights. Run Core from a protected executor with independently authenticated project and platform inputs. [S3 backend settings and IAM](https://opentofu.org/docs/v1.13/language/settings/backends/s3/)

The target provisioning role must trust the tooling executor for STS role assumption. Grant it bucket creation, tagging at create, settings and policy management for the managed names, and read access to verify target ownership, versioning, encryption, lifecycle rules, public access, tags and policy. Provide CloudTrail event history access in the target region for partial-create recovery. Scope data-role trust to the enrolled project and withhold standing identity-policy permissions to unmanaged buckets. The provisioner uses one STS session name per reservation. A retry with missing state searches for a successful create by that session and checks the current target owner before importing. Delayed, expired or conflicting evidence leaves the reservation charged. [CloudTrail event history](https://docs.aws.amazon.com/awscloudtrail/latest/userguide/view-cloudtrail-events.html)

Core runs the engine inside a new private directory with the embedded configuration. It inspects the saved plan for replacement, destruction or a change in expected bucket existence before applying it. Readiness includes the observed S3 policy and its role and prefix restrictions. The private qualification checks the effective IAM policy, including organization and identity policy restrictions, using the actual scoped role and versioned data.

To exercise the module in a disposable source checkout with the pinned OpenTofu executable, run the following commands in this directory. The mock plan uses the installed provider schema and local test state.

```sh
tofu -chdir=module init -backend=false -lockfile=readonly
tofu -chdir=module validate
tofu -chdir=module test
```
