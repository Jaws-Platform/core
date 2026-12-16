# Image repositories and publishing

An enrolled project requests its container image repositories as resources and names them in a `publish-image` job. Core creates each repository in the project's account, then one role that the project's GitHub workflow assumes to push to them. Use the complete owner and project example in Contract v0.17.0.

```hcl
contract_version = "0.17.0"
project          = "gateway"

resource "gateway" {
  uses        = "public-image"
  environment = "prod"
}

resource "gateway-builds" {
  uses        = "private-image"
  environment = "prod"
  keep_images = 20
}

job "publish" {
  inputs = { repository = ["gateway", "gateway-builds"] }
}
```

`repository` takes one label or a list. `keep_images` keeps the newest images of a private repository and expires the rest. A public repository keeps every image, because ECR Public has no lifecycle policies.

## Offer repositories and publishing

The owner registers one offering per visibility, a pipeline on the `publish-image` workload and a grant per project.

```hcl
infrastructure "public-image" {
  kind       = "image-repository"
  visibility = "public"
  on_removal = "retain"
}

pipeline "image-release" {
  workload           = "publish-image"
  project_inputs     = ["repository"]
  github_environment = "publish"
}
```

```hcl
jobs = { publish = { pipeline = "image-release" } }
infrastructure_grants = {
  "image-repository" = {
    infrastructure  = ["public-image", "private-image"]
    environments    = [environment.prod]
    max_per_project = 2
    allowed_names   = ["gateway", "gateway-builds"]
  }
}
```

The repository takes the resource label as its name, after the project's `name_prefix` and a hyphen when one is set. `github_environment` is the GitHub environment whose runs can assume the publish role. Protect it in the project repository, for example by limiting it to the default branch.

Add `image_targets` to the protected operator file used for buckets and hosting, keyed by project and environment. Keep the same DynamoDB ledger, S3 backend and OpenTofu archive. [Protected operator example](../examples/image-repository/operator.json)

```json
"image_targets": {
  "gateway": {
    "prod": {
      "account": "444444444444",
      "region": "us-east-1",
      "provision_role": "arn:aws:iam::444444444444:role/gateway-image-provision",
      "github_owner_id": "1001",
      "github_repository_id": "2002"
    }
  }
}
```

With both GitHub IDs, the role trusts the immutable subject `repo:<owner>@<owner_id>/<name>@<repository_id>:environment:<github_environment>`. Supply them when the repository issues that form. Without them, the role trusts `repo:<owner>/<name>:environment:<github_environment>`. `region` places private repositories and must match the application region. A public repository is always created in `us-east-1`.

The target account needs the GitHub OIDC provider for `https://token.actions.githubusercontent.com`. The provisioning role trusts the tooling executor and needs these permissions:

| Purpose | Actions | Resource |
| --- | --- | --- |
| Private repositories | `ecr:CreateRepository`, `ecr:DescribeRepositories`, `ecr:ListTagsForResource`, `ecr:TagResource`, `ecr:PutLifecyclePolicy`, `ecr:GetLifecyclePolicy`, `ecr:DeleteLifecyclePolicy` | The project's repository names |
| Public repositories | `ecr-public:CreateRepository`, `ecr-public:DescribeRepositories`, `ecr-public:GetRepositoryCatalogData`, `ecr-public:ListTagsForResource`, `ecr-public:TagResource` | The project's repository names |
| Publish role | `iam:CreateRole`, `iam:GetRole`, `iam:TagRole`, `iam:UpdateAssumeRolePolicy`, `iam:UpdateRole`, `iam:ListRolePolicies`, `iam:ListAttachedRolePolicies`, `iam:PutRolePolicy`, `iam:GetRolePolicy` | `role/jaws-publish-*` |
| OIDC provider lookup | `iam:ListOpenIDConnectProviders`, `iam:GetOpenIDConnectProvider` | `*` |

## Provision

Run each command from the protected executor with tooling credentials. A preview reads the ledger and changes nothing. Apply reserves the slot, runs the pinned OpenTofu root with its own state, and writes a binding file.

```sh
common="--platform owner/.jaws/platform.hcl --project gateway/.jaws/project.hcl --repository https://github.com/example/gateway --operator operator.json"

jaws core image preview $common --resource gateway --plan gateway.json
jaws core image apply   $common --resource gateway --plan gateway.json --binding-out gateway-binding.json

jaws core image preview $common --job publish --plan publisher.json
jaws core image apply   $common --job publish --plan publisher.json --binding-out publisher-binding.json
```

An owner with a single account can name that workload account as `tooling_account`, when the platform registers no account of kind `tooling`. The state bucket, the ledger table, the executor and `provision_role` are then all in the account that holds the repositories.

Apply every repository a job names before its publisher. Where the grant requires approval, sign the digest from `jaws core image digest --plan FILE` with the protected approval key and pass `--signature`.

The repository binding has the repository `uri` and its `registry`. The publisher binding has the role `arn`. Neither is secret. In the project repository, store the role ARN and registry as Actions variables. Run the job in the trusted GitHub environment, then log in and push:

```yaml
permissions:
  contents: read
  id-token: write
```

```yaml
environment: publish
steps:
  - uses: aws-actions/configure-aws-credentials@REVIEWED_COMMIT
    with:
      role-to-assume: ${{ vars.PUBLISH_ROLE_ARN }}
      aws-region: us-east-1
```

## Changes and limits

- A private repository has immutable tags, scans on push and uses AES-256 encryption.
- Changing `keep_images` updates the lifecycle policy. Removing it removes the policy and keeps the images.
- Adding or removing a repository in the job's `repository` input changes the publisher's plan. Preview and apply the publisher again. The role keeps its name and ARN.
- Core never replaces or deletes a repository or role. A plan that would do so is refused. Removing a declaration retains the repository and its slot: preview and apply the same label to record it.
- An interrupted apply keeps its reservation. Apply the same plan again to finish it.
- Core does not adopt a repository that already exists. If the name is taken in the account, apply fails and holds the slot until the name is free.
- The publish role can push and cannot delete images or change a repository.

## Publish a standalone private image

A project can release an artifact without updating a service. Request a private repository and a `publish-image` job as above. Provision the repository before its publisher. Keep both complete binding files in the protected configuration. Combine them into one Actions environment variable, `JAWS_IMAGE_BINDING`, using the following command on the owner side.

```sh
jq -n --slurpfile repo repository-binding.json --slurpfile role publisher-binding.json \
  '{repository:$repo[0], publisher:$role[0]}'
```

The publisher job runs in the enrolled GitHub environment with `contents: read` and `id-token: write`. Use a reviewed action revision, a trusted OCI archive and its expected single-platform manifest digest. In a project with a name prefix, `resource` remains the logical label. Core's repository binding supplies the physical URL. The following example assumes the owner offered a private repository called `gateway-builds` to the `publish` job.

```yaml
- name: Publish the checked archive
  id: image
  uses: Jaws-Platform/core/.github/actions/publish-image@REVIEWED_CORE_COMMIT
  with:
    mode: artifact
    binding: ${{ vars.JAWS_IMAGE_BINDING }}
    project: gateway
    job: publish
    resource: gateway-builds
    platform: linux/amd64
    archive: ${{ runner.temp }}/image.oci.tar
    archive-sha256: ${{ needs.build.outputs.archive }}
    digest: ${{ needs.build.outputs.digest }}
    tag: ${{ github.event.release.tag_name }}
    alias: sha-${{ github.sha }}
```

The action checks both bindings, the GitHub repository identity and the assumed role. AWS verifies the protected environment subject. Protect the ref and restrict changes to the bindings and workflow. Only a private repository managed by Core with immutable tags is supported. The standalone role can read the manifest with `BatchGetImage`. It cannot inspect or change repository policy. Verify immutability and retention independently during installation and monitor for drift.

Pass the lowercase 64-character SHA-256 of the complete tar as `archive-sha256` from the trusted build. The action takes a private copy, verifies the checksum and uses that copy for inspection and upload. Allow scratch space for the copy and Skopeo extraction. Supply a regular file on a protected runner.

The optional `alias` names a second distinct immutable tag. Core checks both before writing either and confirms both digests before returning success. ECR cannot commit two tags atomically. On interruption, retry the same pair with the original retained bytes. Only missing tags will be copied. Stop for review on a conflict, including a race during publication.

A build must supply a single OCI image manifest, for linux/amd64 or linux/arm64. Keep image indexes and attestations separate. The helper checks the referenced config bytes and target platform, copies with digest preservation and checks the exact registry, repository, tag, digest and returned manifest bytes. Only an explicit missing image for that tag permits a copy. A repeated identical request reuses the image. A conflict or ambiguous read fails. Retry a lost response with the original archive and digest.

`steps.image.outputs.image` is the pinned repository URL and `steps.image.outputs.digest` is its manifest digest. There is no release ID or Beacon submission. A consumer still needs its own approved operation. Keep old digests available while any dependent operation can resume. Omitting `keep_images` avoids automatic count-based expiration.
