# Release a container service from CI

A `container-service` pipeline that delegates `dockerfile` and `smoke_test` (Contract 0.18.0) lets a project hand its build, check and publication to one reusable workflow. The project keeps a Dockerfile and its tests. The platform owns the pipeline.

## What the project keeps

```hcl
deployment "release" {
  inputs = {
    dockerfile      = "Dockerfile"
    smoke_test      = "tests/smoke.sh"
    acceptance_test = "tests/acceptance.py"
  }
}
```

| Input | Runs | Checks |
| --- | --- | --- |
| `dockerfile` | Once per run | Built for linux/amd64 from the Dockerfile's directory into one OCI archive. That archive is the image that is published and promoted. |
| `smoke_test` | In CI, before publication | The built image, offline. Commit it as an executable. A nonzero exit stops the run. |
| `acceptance_test` | After each deployment | The deployed service in that stage, for each `test = "project.acceptance_test"` gate. |

The smoke test runs from the repository root with these variables:

| Variable | Value |
| --- | --- |
| `JAWS_IMAGE` | Local Docker tag of the built image |
| `JAWS_IMAGE_ARCHIVE` | Path to the OCI archive |
| `JAWS_IMAGE_DIGEST` | Image digest from the build |
| `JAWS_EVIDENCE` | Optional output path. A JSON record written here travels with the image and its digest is submitted as `evidence-digest`. |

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

`project` defaults to the repository root, where Core discovers `project.hcl` or `.jaws/project.hcl`, and `deployment` defaults to `release`. Pull requests build and smoke test only. Publication runs only when `publish` is true on the default branch. It re-checks the archive after transfer, then uses the [publishing action](ci-image-publishing.md) of the same Core release with the owner's CI binding. The tag is `ci-<run ID>` and the request ID `<repository>-ci-<run ID>`, so a retried job reuses both.

The workflow builds the Core client and uses the publishing action from the same Core commit it was called at, read from the run's OIDC token, so the caller must grant `id-token: write`. Pin the workflow by tag or commit. `jaws core inputs --project PATH --deployment NAME` prints the build inputs it reads; it checks the project schema and paths but not the platform, which Beacon enforces at submission.
