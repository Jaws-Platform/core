# Prepare Beacon tooling and check service hosts

For a new installation with separately reviewed bootstrap, foundation, and runtime plans, see the [repeatable Tooling onboarding workflow](onboarding.md).

These examples use the forecast project from the published v0.7.0 contract. Its API goes through dev and prod. Its status service can go directly to prod. Both use the same project worker. The account IDs, host IDs and image digests in this directory are fictional.

Core performs setup checks independently. The automated container release requires customer-installed Beacon on Fargate, durable state in DynamoDB and a Lambda worker per release-enabled project. Beacon coordinates a submitted digest across waits and approvals. The worker verifies authority before acting in each workload account. The controller image will have its own source repository and release cycle. Submission, scheduling, worker execution and host replacement are pending.

## Prepare the Tooling account bundle offline

From the Core checkout, build the CLI and locate the public forecast platform in its pinned Go module.

```sh
GOWORK=off make setup
platform="$(GOWORK=off go list -m -f '{{.Dir}}/examples/platform/platform.hcl' github.com/Jaws-Platform/contract)"
review_dir="$(mktemp -d)"
./bin/jaws-core service prepare-tooling \
  --platform "$platform" --operator examples/release-tooling/operator.json \
  --out "$review_dir/tooling"
```

Core validates the entire platform and takes the Tooling account ID from the platform registry. The operator supplies exact names, subnets, security groups and image references. The worker names must cover every project with an enrolled container release. A site, job or bucket alone consumes no worker. Core creates a new private directory. A competing prepare, an invalid binding or a marshal failure leaves an existing bundle intact. To review a policy change, prepare a fresh directory.

For a project with `name_prefix = "science"`, supply complete worker function and role names such as `science-release` and `science-reader`. Core checks both names against the enrollment and passes those exact strings to OpenTofu. Shared Tooling keeps the names supplied by its owner. This bundle prepares a new installation. An installed worker and role retain their recorded names and recovery access across prefix changes. Upgrading an existing installation requires reconciling those bindings before applying a change.

| File | What to review |
| --- | --- |
| `enrollment-review.json` | Policy revision, repository, approved image-source names, service, pipeline, ordered accounts and gates. This records the owner's declarations. |
| `tooling.auto.tfvars.json` | Exact Tooling account, network, names, pinned images and project worker names. |
| `main.tf`, `variables.tf`, `.terraform.lock.hcl` | Pinned OpenTofu 1.13.11 and AWS provider 6.73.0, provider account guard, backend settings, installation resources and IAM policies. |

The module declares a private Linux x86_64 Fargate task, an on-demand DynamoDB table with point-in-time recovery, and a Linux x86_64 image-based Lambda per project. Beacon can query the enrolled partitions and invoke the named workers. Each worker can read its own project partition.

For `beacon_image`, use the full digest reference from the Beacon release. The example shows the ECR Public format, `public.ecr.aws/<alias>/<repository>@sha256:<digest>`. Fargate pulls the public image anonymously. Give the task's private subnet outbound connectivity to the registry. For installations that use an internal image, supply a digest-pinned private ECR mirror. The task execution role then receives pull permissions for that repository. [Beacon releases](https://github.com/Jaws-Platform/beacon/releases) · [ECR Public pulls](https://docs.aws.amazon.com/AmazonECR/latest/public/docker-pull-ecr-image.html) · [Fargate networking](https://docs.aws.amazon.com/AmazonECS/latest/developerguide/fargate-tasks-services.html)

The `worker_image` must implement the Lambda runtime interface and use private ECR in the function's region, pinned by digest. With cross-account ECR, authorize the installing principal to read the worker image and configure the source repository to allow both function creation and subsequent image retrieval by Lambda. [Lambda container images](https://docs.aws.amazon.com/lambda/latest/dg/images-create.html)

A real installation needs operator-approved images, private networking with access to the required AWS endpoints, and an existing protected, versioned S3 state bucket. The partial S3 backend enables encryption and lock files. The operator must verify the bucket owner, credentials, bucket, region, key and recovery access before initialization. Keep generated reviews, actual bindings, provider state and plans private. The module's acceptance tests exercise mock plans. The Beacon and release-worker images and permissions for admitted releases still need to ship. [OpenTofu S3 backend](https://opentofu.org/docs/language/settings/backends/s3/)

## Observe dedicated workload hosts

The first workload target is a dedicated Linux EC2 instance per service in each enabled workload account. The operator's private binding names the inspection role, region and instance ID for each registered account and service. The example contains three hosts for two services. The two production entries must select different instances, even if they use different role names. [Example host bindings](hosts.json)

For an installed environment in a commercial AWS region, set `private_platform` and `private_host_bindings` to the owner-controlled files and use a Tooling identity. This command calls AWS. The repository tests substitute a local provider or an in-memory SDK transport.

```sh
./bin/jaws-core service verify-hosts --platform "$private_platform" --bindings "$private_host_bindings"
```

Core checks coverage and dedicated-host collisions before opening a session. It verifies the Tooling account, assumes each exact workload inspection role, and checks the assumed identity. EC2 must return one running instance with the requested ID and expected reservation owner. Systems Manager must return that same instance as an online Linux EC2 managed node. The inspection role needs `ec2:DescribeInstances` and `ssm:DescribeInstanceInformation`. The Tooling caller needs permission to assume that role. [EC2 reservation owner](https://docs.aws.amazon.com/AWSEC2/latest/APIReference/API_Reservation.html) · [SSM managed node inspection](https://docs.aws.amazon.com/systems-manager/latest/APIReference/API_DescribeInstanceInformation.html)

A failed check exits nonzero and identifies the affected account and service. Correct the binding or restore the host, then repeat the command to obtain fresh observations for the entire policy. A successful check establishes host identity and management connectivity at inspection time. Application readiness, exclusive use of a live service credential, retention of records, and a verified drain or fence before a replacement starts require the installation and release runtime.
