# Upgrade an installed Beacon

When a new Beacon release is published, move your installation to it with two commands. The first changes nothing and saves a plan. The second copies the release's images into your registry and moves the writer.

```sh
export AWS_PROFILE=tooling-admin
service=arn:aws:ecs:us-east-2:111122223333:service/platform-operations/platform-operations

jaws beacon upgrade preview --service-arn "$service" --plan beacon-upgrade.json
jaws beacon upgrade apply --plan beacon-upgrade.json --plan-sha256 <digest printed by the preview>
```

The preview targets the latest Beacon release. Add `--release v0.10.1` to choose one. To return to an earlier version later, preview and apply an upgrade to its tag.

This applies to the PostgreSQL runtime: one ECS service whose task has a `beacon` and a `postgres` container, with both images pinned by digest in private ECR in the service's account and region.

## What the preview does

It reads the [Beacon release](https://github.com/Jaws-Platform/beacon/releases) and the checksums and image manifest digests it published. It reads the service, its task definition and its writer grant, and requires exactly one healthy task that holds the grant. It prints the current and new image of each container and the apply command, and saves the plan to a new file. The plan records the current task definition and images. These are what a failed apply returns to.

## What the apply does

1. Checks the plan against the SHA-256 you pass and against the installation as it is now. A writer that was replaced since the preview needs a new preview.
2. Copies the two images into the repositories the installation already uses. It downloads each OCI archive from the release, verifies its size and checksum, uploads the blobs and tags the image with the release tag. Images that are already present are not downloaded.
3. Compares each new image with the one it replaces. The platform must match, and so must the PostgreSQL major version, because a newer major cannot open the existing data directory.
4. Registers a new revision of the service's task definition that differs only in the two images.
5. Sets the service to zero tasks and waits for the task to stop. PostgreSQL must exit with status 0 and log `database system is shut down` after its last start. The image also starts and stops a temporary server whenever a task starts, and that server's shutdown doesn't count.
6. Clears the writer grant of the stopped task with a conditional delete. The grant bucket is versioned, so earlier grants remain in its history.
7. Starts one task on the new revision and waits until both containers are healthy on the planned digests and the task holds the writer grant.

Beacon is unavailable from step 5 to step 7, usually for a few minutes. Steps 1 to 4 leave the running writer untouched, and a failure there stops before anything is stopped.

If the new task does not become healthy, the apply stops it, clears its grant, starts the earlier task definition again and verifies it. The command then exits nonzero and says that the earlier images are running.

You can repeat the same apply after an interruption. It continues from the state it finds: a stopped service resumes at step 5, and an installation that already runs the planned images reports success.

If the earlier PostgreSQL did not prove a clean shutdown, the apply stops with the service at zero tasks and the grant kept. Review the task's logs. Repeating the apply with `--allow-unclean-shutdown` clears the grant and lets PostgreSQL recover on start.

## After the apply

The command prints the two new image references. Record them in the `images` variable of your Tooling configuration so its next OpenTofu plan describes the running installation. Changing `images` in OpenTofu alone does not upgrade a running installation safely: it replaces the task without clearing the writer grant, and the new PostgreSQL then refuses to start.

Check the installation with the release's own verification steps, such as an authenticated read of an existing operation with `jaws beacon status --project NAME --operation-id ID`.

## Permissions

Use the AWS SDK credential chain with a role in the Tooling account. The preview needs the read actions. The apply needs all of them.

| Service | Actions | Resource |
| --- | --- | --- |
| STS | `sts:GetCallerIdentity` | |
| ECS, read | `ecs:DescribeServices`, `ecs:DescribeTaskDefinition`, `ecs:ListTasks`, `ecs:DescribeTasks` | The Beacon service, its cluster's tasks and its task definitions |
| ECS, write | `ecs:RegisterTaskDefinition`, `ecs:UpdateService`, and `iam:PassRole` for the task and execution roles to `ecs-tasks.amazonaws.com` | The same |
| ECR, read | `ecr:GetAuthorizationToken`, `ecr:BatchGetImage`, `ecr:BatchCheckLayerAvailability`, `ecr:GetDownloadUrlForLayer` | The two image repositories |
| ECR, write | `ecr:InitiateLayerUpload`, `ecr:UploadLayerPart`, `ecr:CompleteLayerUpload`, `ecr:PutImage` | The same |
| S3, read | `s3:ListBucketVersions` on the writer grant bucket, `s3:GetObject` and `s3:GetObjectVersion` on `<installation>/writer.json` | |
| S3, write | `s3:DeleteObject` on `<installation>/writer.json` | |
| CloudWatch Logs | `logs:FilterLogEvents` | The task's log group |

The command also reads the public Beacon release from `api.github.com` and `github.com`. Set `GITHUB_TOKEN` if your network shares a rate-limited address.

Beacon releases also push the same images, with the same digests, to JAWS's ECR Public registry, `public.ecr.aws/y5x7d1s2`. The command copies the images from there, anonymously, instead of downloading the release archives. Every blob is checked against the manifest digest the release published. If the registry does not serve an image, as for releases before v0.10.2, the command says so and uses the release archive. Set `JAWS_BEACON_PUBLIC_REGISTRY` to read from another registry (`public.ecr.aws/<alias>`), or set it empty to use the release archives alone.
