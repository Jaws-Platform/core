# Release a container service from CI

A `container-service` pipeline that delegates `dockerfile` (Contract 0.19.0) lets a project hand its build, check and publication to one reusable workflow. The project keeps a Dockerfile. The platform owns the pipeline.

## What the project keeps

```hcl
deployment "release" {
  inputs = { dockerfile = "Dockerfile" }
}
```

From Contract 0.22.0 the project [writes out its pipeline](#write-out-the-pipeline-from-contract-0220) instead.

The workflow builds the Dockerfile's directory for linux/amd64 into one OCI archive. That archive is the image that is published and promoted.

The image names one command that knows whether the service works:

```dockerfile
LABEL io.github.jaws-platform.check.v1='["/app/check","--offline"]'
```

Exit code 0 passes. Anything else, a missing label or 45 seconds without an exit stops the run before publication. Write what went wrong to standard error: the job summary shows the last 4 KB of it. The command runs in a new container of the image with `JAWS_CHECK=build`, no network, no added privileges, 2 GiB of memory and a 64 MiB `/tmp`. The service itself is not started. The [Contract specification](https://github.com/Jaws-Platform/contract/blob/main/docs/image-check.md) covers the label, the limits, the result record and the check on a deployed stage.

Run the same check on your own machine:

```sh
docker build --platform linux/amd64 --tag service:candidate .
jaws core check --image service:candidate
```

Any CI system can do the same. `--digest` and `--result FILE` write the record whose digest is submitted with the image, and `--summary FILE` appends Markdown. The command exits 1 when the check fails and 2 when it could not run.

## Write out the pipeline from Contract 0.22.0

**Your owner enrolls the deployment before you publish with 0.22.0.** Beacon refuses a pipeline that it was not configured for. Checking one in a pull request needs no enrollment. [Owner's guide](releases.md)

`.jaws/project.hcl` shows every stage and the values you chose:

```hcl
contract_version = "0.22.0"
project          = "catalog-api"

deployment "release" {
  pipeline = "service-release"

  build {
    dockerfile = "Dockerfile"
    check      = "image"
  }

  stage "dev" {
    check = "image"
  }

  stage "prod" {
    approval    = "platform-owner"
    healthy_for = "5m"
  }
}
```

Keep a copy of your owner's template beside it as `.jaws/pipeline.hcl`. Only the owner can write it, because it comes from their files:

```sh
jaws core template --platform "$OWNER" --project catalog-api > pipeline.hcl
```

The workflow compares the two files and stops on the first run that does not fit, with the line to change:

```text
.jaws/project.hcl:18: deployment.release.stage.prod.healthy_for: "2m" is below the template's range, 5m to 30m
```

It also stops when the copy is missing or was written for another contract version. Ask your owner for a new copy then. The copy holds every pipeline that the project's service deployments use, and each deployment is checked against its own. The copy grants nothing, and an old one can pass a value that the owner no longer allows. `jaws core validate` with the owner's files is the check that counts.

With `publish: true` the workflow submits the image with this pipeline and follows the release. The job summary shows each stage. The job passes when the release completes or waits for an approval, and fails when the release fails, is held or is cancelled. A release that still runs after 45 minutes goes on without the job: follow it with `jaws beacon status`. The job also fails when Beacon gives no answer for 10 minutes, and the summary then shows what was known last. To release again after a failure, start a new run. A job that is run again finds the same release.

## Call the workflow

```yaml
name: Release
on:
  pull_request:
  workflow_dispatch:
permissions: {}
jobs:
  release:
    uses: Jaws-Platform/core/.github/workflows/container-release.yml@REVIEWED_CORE_COMMIT
    permissions:
      contents: read
      id-token: write
    with:
      publish: ${{ github.event_name == 'workflow_dispatch' }}
    secrets:
      binding: ${{ secrets.JAWS_CI_BINDING }}
```

`project` defaults to the repository root, where Core discovers `project.hcl` or `.jaws/project.hcl`, and `deployment` defaults to `release`. Pull requests build and check only. Publication runs only when `publish` is true on the default branch. It re-checks the archive after transfer, then uses the [publishing action](ci-image-publishing.md) of the same Core release with the owner's CI binding. The tag is `ci-<run ID>` and the request ID `<repository>-ci-<run ID>`, so a retried job reuses both. When the answer to a submission is lost, Core sends it once more with the same request ID, and Beacon returns the release it already has.

The job that runs project code holds no identity token. The caller grants `id-token: write` for the publish job, which never checks out the project. Pull requests from forks build and check with a read-only token and no secrets. To review a fork's changes before they run, require approval for outside contributors in the repository's Actions settings.

The workflow builds the Core client and uses the publishing action from the same Core commit it was called at. Pin the workflow by tag or commit. `jaws core inputs --project PATH --deployment NAME` prints what the workflow reads from the declaration. It checks the project schema, the Dockerfile path and, from Contract 0.22.0, the template copy. It has no platform file, so it cannot tell whether the owner delegated the build. Publication stops when the binding names another project or deployment.

## What a passing check proves

The check result is reported by the project's CI. Beacon stores its digest as an audit reference and does not verify that this workflow produced it. The platform can rely on the result only where the publisher role's trust names this workflow at an exact commit.
