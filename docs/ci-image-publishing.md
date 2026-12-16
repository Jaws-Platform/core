# Publish container images from CI

The JAWS publishing action copies an existing OCI archive into the first-stage ECR repository and can submit that exact digest to Beacon. The project controls when to run, how it builds, and what evidence it produces. The action reads back the immutable ECR tag, uses the server’s release ID, and reconciles an uncertain copy against the same tag and digest.

Use the version of Core that includes the CI admission flags. The runner needs Python 3.10+, AWS CLI v2, Skopeo with OCI archive support, and the V2 `jaws` executable on PATH for submission. Set `JAWS_BIN` to use an explicitly pinned Core binary installed outside PATH. Use a runner that can reach ECR and the configured private Beacon endpoint. The calling job grants `id-token: write` and runs on the enrolled protected ref or environment. The helper uses the platform's temporary AWS role credentials.

**A service declared on Contract 0.22.0 also passes its `pipeline`,** the JSON that `jaws core inputs` prints under that name. The action does not read the project file. With a pipeline it submits both, follows the release, writes its stages to the job summary and fails when the release does. It stops following after 45 minutes, which is no failure. [Service pipelines](container-release.md#write-out-the-pipeline-from-contract-0220)

## Enroll the publisher

The owner uses the JAWS release tooling module to bind or create an immutable first-stage ECR repository, enroll the exact GitHub OIDC subject, and grant submission to one private Beacon project. Store its non-secret `ci_binding` JSON in the project’s authorized CI configuration, for example in an environment variable named `JAWS_CI_BINDING`. The tooling owner independently wires the corresponding `beacon_publisher` output into the protected API configuration. Each account keeps its own image repository. The project runner never needs deployment credentials.

The CI binding is a JSON object with `project`, `deployment`, `policy_revision`, `repository`, `publisher_role`, and `beacon_url`. The repository must be an exact private ECR URL and the publisher role is in that repository’s account. Beacon enforces the current role ID, deployment and repository independently of the workflow’s inputs. For a private endpoint, qualify the runner route to its VPC endpoint before enabling submission.

## GitHub Actions example

Use a reviewed commit of JAWS Core for the action reference. The example runs after checkout and tool installation. The Docker Buildx builder must support OCI archive export, such as the docker-container driver. A CI retry reuses the original archive, tag, digest, and request ID. If rebuilding can change the digest, retain the archive for retries and choose a new build intent for new bytes.

```yaml
permissions:
  contents: read
  id-token: write
```

```yaml
- name: Build the standard service once
  id: build
  shell: bash
  run: |
    set -euo pipefail
    docker buildx build --platform linux/amd64 --tag service:candidate \
      --output "type=oci,dest=$RUNNER_TEMP/service.oci.tar" \
      --metadata-file "$RUNNER_TEMP/build.json" .
    digest=$(jq -er '."containerimage.digest"' "$RUNNER_TEMP/build.json")
    printf 'digest=%s\n' "$digest" >> "$GITHUB_OUTPUT"

- name: Publish and submit
  id: release
  uses: Jaws-Platform/core/.github/actions/publish-image@REVIEWED_CORE_COMMIT
  with:
    binding: ${{ vars.JAWS_CI_BINDING }}
    archive: ${{ runner.temp }}/service.oci.tar
    digest: ${{ steps.build.outputs.digest }}
    tag: ci-${{ github.run_id }}-service
    request-id: ci-${{ github.run_id }}-service
```

Set the optional `project` and `deployment` inputs to what the declaration names. The action then refuses a binding issued for anything else before it requests credentials.

Use `steps.release.outputs.release-id` when linking the build to the release. For a job that measures the final image, use the same action in `publish` mode, run the measurement on the verified digest, then call the action in `submit` mode with the same tag and digest and the optional `evidence-digest`. The evidence digest is an audit reference. The relevant gate still requires an authorized evidence issuer.

## Other CI runners

Invoke the same helper with the reviewed binding and temporary AWS publisher credentials. The helper derives the destination from the binding.

```sh
python3 .github/actions/publish-image/publish.py publish-submit \
  --binding ci-binding.json --archive service.oci.tar --tag "$image_tag" \
  --digest "$build_digest" --request-id "$release_request"
```

A paused Beacon can accept a submission and return a durable operation ID with `dispatch_paused`. The image publishing path and target dispatch are qualified separately. An admission receipt does not authorize an image copy or production deployment.

For a project that publishes an artifact without a service, use [standalone private image publication](image-repositories.md#publish-a-standalone-private-image). Its explicit `artifact` mode takes the two image bindings, excludes service inputs and makes no Beacon requests. The default service workflow and its separate `publish` and `submit` modes still require their original service binding.
