# Prepare a repeatable release Tooling installation

Core prepares private OpenTofu roots for bootstrap, foundation, and runtime. Each root has its own state and reviewed plan. Bootstrap uses encrypted local state. Foundation and runtime use separate keys and native locks in the customer’s protected S3 backend. The legacy `service prepare-tooling` command remains available for its embedded runtime bundle.

The examples use fictional bindings. Keep real operator settings, generated roots, saved plans, foundation outputs, and receipts in the customer workspace. [Example onboarding settings](onboarding.example.json)

## Bind the installed identities and modules

Supply the enrolled AWS account and Region. Use customer AWS profiles for the bootstrap owner, foundation installer, runtime installer, the two backend writers, and the Worker mirror publisher. Use exact assumed roles. Specify the bootstrap owner in `bootstrap.bootstrap_role_arn`, the foundation, runtime and publisher ARNs in `role_arns`, and the writer role names under `bootstrap.roots`. Clear ambient AWS access keys, session tokens, profile and endpoint overrides before running Core or OpenTofu. The independent recovery principal and the writer trust are inputs to the state module. If the owner supplies `operator_roles` or `boundary_policies`, the bootstrap root creates them from the reviewed trust and policy documents. Existing roles can be bound by profile and ARN. Set `create_ecs_service_linked_role` for an account where the owner has confirmed that AWSServiceRoleForECS is absent.

Pass `--tofu "$tofu"` to resolve the release pinned in Core. Bootstrap selects `registry.opentofu.org/jaws-platform/state-backend/aws` and foundation and runtime select `registry.opentofu.org/jaws-platform/release-tooling/aws`. Core uses OpenTofu 1.13.11 to install each exact version in a disposable directory without providers or a backend. It verifies the complete source tree against the recorded release digest, then copies the checked module into the prepared root. The private review records the Registry source, version, commit, and SHA-256. [OpenTofu Registry module protocol](https://opentofu.org/docs/internals/module-registry-protocol/)

For local module development or offline rehearsals, use `--module DIR --module-sha256 SHA256` instead. Compute the review checksum with `jaws-core service onboarding-module-digest --module DIR`. Core verifies the local source snapshot before publishing the bundle.

## Bootstrap the backend

```sh
umask 077
jaws-core service prepare-onboarding --phase bootstrap \
  --spec "$spec" --tofu "$tofu" \
  --out "$installation/bootstrap"
jaws-core service onboarding-preflight --phase bootstrap --spec "$spec" \
  > "$installation/bootstrap-identity.json"
```

The owner supplies `TF_VAR_bootstrap_passphrase` from protected custody to initialize, inspect, plan or apply the bootstrap root. Core configures OpenTofu to enforce encryption for local bootstrap state and saved plans. Retain the encrypted bootstrap state and its recovery material independently. Verify S3 controls and exact-version recovery before applying the remote roots.

Use OpenTofu 1.13.11 in each prepared root. Before plan and apply, compare `jaws-core service onboarding-module-digest --module ./module` with `module_sha256` in `onboarding-review.json`. Initialize with `tofu init -input=false -lockfile=readonly`, validate, save a plan with `tofu plan -out=reviewed.tfplan`, and inspect `tofu show reviewed.tfplan`. Record the plan SHA-256 with the owner review. Apply that same saved plan from the authoritative root after rechecking the identity and hashes. Resolve uncertain results against its state before retrying. Keep the default workspace. Review the resulting state and lock release, then check for a no-change plan.

## Verify or provision egress and the worker registry

Choose exactly one `foundation.network` binding.

- `managed` creates an IPv4 VPC, same-zone private and public subnets, an Internet gateway, a public NAT gateway, a dedicated Beacon security group and a DynamoDB gateway endpoint.
- `existing` binds the owner-approved VPC, private subnets and security groups. The module checks the effective routes and accepts customer-operated NAT devices. An installed Beacon cold start and worker wake prove functional connectivity.

The foundation creates its own immutable regional Worker repository by default. To bind an existing immutable repository in the same account and Region, set `create_worker_repository = false` and use the exact repository name. Set the foundation Beacon role and release-table names to the matching runtime values.

```sh
jaws-core service prepare-onboarding --phase foundation \
  --spec "$spec" --tofu "$tofu" \
  --out "$installation/foundation"
jaws-core service onboarding-preflight --phase foundation --spec "$spec" \
  > "$installation/foundation-identity.json"
```

Use the saved-plan review procedure on the foundation root. Capture its reviewed output once applied.

```sh
tofu -chdir="$installation/foundation" output -json > "$installation/foundation-output.json"
jaws-core service mirror-worker --spec "$spec" \
  --foundation-output "$installation/foundation-output.json" > "$installation/worker-mirror.json"
```

`mirror-worker` writes only to the reviewed immutable repository, after checking its identity, exact ARN and account. Give its publisher only `ecr:DescribeRepositories`, `BatchGetImage`, `BatchCheckLayerAvailability`, `InitiateLayerUpload`, `UploadLayerPart`, `CompleteLayerUpload`, and `PutImage` on that repository. It fetches the public Linux/amd64 image at the release digest, verifies each uploaded blob and submits the original manifest to regional ECR. It then checks the tag and compares the raw private manifest by digest. An identical existing tag can be reused. A different digest at the approved tag stops the operation.

## Prepare and qualify the runtime

```sh
jaws-core service onboarding-preflight --phase runtime --spec "$spec" \
  > "$installation/runtime-identity.json"
jaws-core service prepare-onboarding --phase runtime --spec "$spec" \
  --tofu "$tofu" \
  --foundation-output "$installation/foundation-output.json" \
  --out "$installation/runtime"
```

For ordinary project workers, also supply `--platform` with the full owner platform. Core requires the installer’s workers to match its container-service enrollments. A qualification-only runtime uses a separate project partition, exact boundaries, and an empty ordinary project map.

Runtime preparation validates the applied network and repository outputs and fetches the public release and private manifest again, using the runtime role for private ECR. Give this role `ecr:BatchGetImage` for verification and the documented exact repository access for Lambda image creation. Core writes the verified private digest into the runtime root and retains a manifest receipt in its review. It verifies existing customer network IDs against the original binding. The runtime module independently checks the actual subnet and security group VPC and configures the private Fargate service.

Use the saved-plan review procedure on the runtime root. Review IAM trust and permission boundaries, the table and backend bindings, both image references, and the qualification policy. Use the release-tooling module’s qualification example to verify the deployed task digest, Lambda’s resolved private digest, and the correlated task-role invocation and worker receipt. The qualification trail starts after the operator verifies the installed exact-function selectors. Keep workload admission, target permissions, and production promotion in their authorized rollout.
