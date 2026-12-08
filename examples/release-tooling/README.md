# Prepare Beacon tooling and check service hosts

These examples use the forecast project from Core's pinned contract. Its API goes through dev and prod. Its status service can go directly to prod. Both use the same project Worker. The account, host, network, storage, and IAM bindings are fictional. The PostgreSQL example uses the published artifact digests.

Core validates platform enrollment and prepares Tooling locally. The existing DynamoDB installer uses a Fargate controller and a Lambda Worker per release-enabled project. The paused PostgreSQL installer uses the private Beacon API, paired Beacon and PostgreSQL containers, and a project-scoped status Worker.

## Prepare the paused PostgreSQL bundle offline

Use the PostgreSQL option to prepare a fresh review directory from the exact released module. The example uses fictional bindings and a placeholder public proxy CA for local validation.

```sh
GOWORK=off make setup
platform="$(GOWORK=off go list -m -f '{{.Dir}}/examples/platform/platform.hcl' github.com/Jaws-Platform/contract)"
review_dir="$(mktemp -d)"
./bin/jaws-core service prepare-tooling --runtime postgresql \
  --platform "$platform" --operator examples/release-tooling/postgresql-operator.json \
  --out "$review_dir/tooling"
```

Core verifies the embedded Tooling v0.2.0 module tree and checks the three image manifest digests and proxy ZIP SHA-256 from the GitHub releases. It takes the account from the platform, checks the image, storage, and secret references against the account and region, and requires bindings for every enrolled container-release project. For an enrolled name prefix, choose an installation name that gives the derived Worker names that prefix. Each project operator is bound by IAM role ARN, `RoleId`, and API permissions. [Tooling release](https://github.com/Jaws-Platform/terraform-aws-release-tooling/releases/tag/v0.2.0) · [Beacon images](https://github.com/Jaws-Platform/beacon/releases/tag/v0.2.0) · [Worker image](https://github.com/Jaws-Platform/worker/releases/tag/v0.2.0)

The private directory contains `tooling-release.json` with the exact pins, `enrollment-review.json`, `tooling.auto.tfvars.json`, the released module files, and `core.tf` with the account guard and encrypted S3 backend with native state locking. ECS desired count is zero. The pinned module sets Worker concurrency to zero and uses the paused API and Worker modes. Preparation runs without loading AWS credentials, copying artifacts or changing cloud resources.

For a customer bundle, use the actual owner-reviewed private network, retained PostgreSQL identity, access point, bucket, secret and IAM bindings. Verify the mirrored manifests in Tooling ECR and the tagged proxy ZIP in versioned S3 at the exact `VersionId`. Supply the protected backend bucket, region, state and lock bindings at initialization. The Tooling module documents bootstrap and the owner-mediated writer grant. Verify the installed IAM path, proxy boundary and recovery before starting a task. [Released PostgreSQL module](https://github.com/Jaws-Platform/terraform-aws-release-tooling/tree/v0.2.0/modules/postgresql)

## Prepare the DynamoDB Tooling bundle offline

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

A real installation needs operator-approved images, private networking with access to the required AWS endpoints, and an existing protected, versioned S3 state bucket. The partial S3 backend enables encryption and lock files. The operator must verify the bucket owner, credentials, bucket, region, key and recovery access before initialization. Keep generated reviews, actual bindings, provider state and plans private. The module's acceptance tests exercise mock plans. [OpenTofu S3 backend](https://opentofu.org/docs/language/settings/backends/s3/)

## Observe dedicated workload hosts

The first workload target is a dedicated Linux EC2 instance per service in each enabled workload account. The operator's private binding names the inspection role, region and instance ID for each registered account and service. The example contains three hosts for two services. The two production entries must select different instances, even if they use different role names. [Example host bindings](hosts.json)

For an installed environment in a commercial AWS region, set `private_platform` and `private_host_bindings` to the owner-controlled files and use a Tooling identity. This command calls AWS. The repository tests substitute a local provider or an in-memory SDK transport.

```sh
./bin/jaws-core service verify-hosts --platform "$private_platform" --bindings "$private_host_bindings"
```

Core checks coverage and dedicated-host collisions before opening a session. It verifies the Tooling account, assumes each exact workload inspection role, and checks the assumed identity. EC2 must return one running instance with the requested ID and expected reservation owner. Systems Manager must return that same instance as an online Linux EC2 managed node. The inspection role needs `ec2:DescribeInstances` and `ssm:DescribeInstanceInformation`. The Tooling caller needs permission to assume that role. [EC2 reservation owner](https://docs.aws.amazon.com/AWSEC2/latest/APIReference/API_Reservation.html) · [SSM managed node inspection](https://docs.aws.amazon.com/systems-manager/latest/APIReference/API_DescribeInstanceInformation.html)

A failed check exits nonzero and identifies the affected account and service. Correct the binding or restore the host, then repeat the command to obtain fresh observations for the entire policy. A successful check establishes host identity and management connectivity at inspection time. Application readiness, exclusive use of a live service credential, retention of records, and a verified drain or fence before a replacement starts require the installation and release runtime.
