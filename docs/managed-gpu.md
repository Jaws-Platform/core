# Managed GPU client

Use the JAWS CLI from a project checkout or CI. A project supplies HCL, a trainer and a committed experiment file. Core uses the [Contract v0.22.0 Go module](https://github.com/Jaws-Platform/contract/releases/tag/v0.22.0) internally. The [Rook example](https://github.com/Jaws-Platform/contract/tree/v0.21.0/examples/gpu) keeps `contract_version = "0.20.0"`. No Go code or HCL migration is required for project authors.

A standalone Core installation can [preview a job](gpu-preview.md). A preview report never authorizes submission. Managed commands require a dedicated Beacon endpoint, signed enrollment, independent approval issuer and project Worker. Core supplies no signing keys.

## Connect to a private installation

Use an operator-provided HTTPS origin with a matching server identity. Set these variables to protected files belonging to the current caller. The client uses TLS 1.3 and ignores proxy settings and redirects. Paths, trailing slashes, user information, queries and fragments in the origin are rejected.

```sh
unset JAWS_BEACON_TOKEN
export JAWS_BEACON_URL=https://gpu.example.invalid:8443
export JAWS_GPU_CA=/run/jaws/server-ca.pem
export JAWS_GPU_CERT=/run/jaws/client.pem
export JAWS_GPU_KEY=/run/jaws/client-key.pem
export JAWS_GPU_ROOT=/run/jaws/installation.pub
```

The CA, client chain and matching private key use PEM. The installation root file contains 32 raw Ed25519 public key bytes. Beacon maps the client certificate to one project and actor. Use separately provisioned identities for CI and human approval. Keep credentials out of repositories and logs. An installation must verify the repository and protected ref before issuing a CI identity.

For the offline fixture only, leave all three TLS file variables unset, use `http://127.0.0.1:PORT` and supply its scoped `JAWS_BEACON_TOKEN`. A failed private connection never falls back to this mode. Both modes require the protected installation root for plan verification.

Set `OWNER` and `PROJECT` to the trusted owner and project checkouts, `REPOSITORY` to the enrolled repository URL and `IMAGE` to the reviewed trainer digest in `sha256:` form. Use a private directory for plans, receipts and grants. Keep them out of source control and public CI logs.

Run `jaws core job --help` or `jaws beacon gpu --help` to inspect the available commands.

## Qualify the trainer

If no matching restore pass exists, first plan the separate qualification job. The owner fixes its profile.

```sh
jaws core job plan --platform "$OWNER" --project "$PROJECT" --repository "$REPOSITORY" \
  --job qualify --image-digest "$IMAGE" --plan qualify.json
```

Review the scope, profile, rates, cost estimates and limits. Use the returned `SHA256` field as `QUALIFY_HASH`. It identifies the typed plan and differs from a checksum of the formatted JSON file. A designated human signs the decision outside the CLI. A separate issuer supplies the signed spend grant as `QUALIFY_GRANT`. Under the approver identity, record that evidence for request `test-1`.

```sh
jaws beacon gpu approve --project rook --request-id test-1 --plan qualify.json \
  --plan-sha256 "$QUALIFY_HASH" --evidence "$QUALIFY_GRANT"
```

Under the project identity, submit the identical plan and request ID. Check for completion before planning training.

```sh
jaws beacon gpu submit --project rook --request-id test-1 --plan qualify.json \
  --plan-sha256 "$QUALIFY_HASH"
jaws beacon gpu lookup --project rook --request-id test-1
```

## Plan and submit a campaign

Both Spot and On-Demand require a matching restore pass. A compatible experiment may reuse the pass. Each training campaign still needs its own approval. The following Spot example requests up to two replacements within the original time limits.

```sh
jaws core job plan --platform "$OWNER" --project "$PROJECT" --repository "$REPOSITORY" \
  --job train --profile single-spot --image-digest "$IMAGE" --snapshot s42 \
  --config experiments/run-42.json --wall-time 100m --gpu-time 80m --retries 2 --plan fit.json
```

Use this plan's `SHA256` as `FIT_HASH`. Obtain a fresh decision and grant for request `exp-42`. Record it under the approver identity.

```sh
jaws beacon gpu approve --project rook --request-id exp-42 --plan fit.json \
  --plan-sha256 "$FIT_HASH" --evidence "$FIT_GRANT"
```

Under the project identity, submit and retain the receipt's `ID` as `ID`. CI can exit after admission. If the reply is lost, run `jaws beacon gpu lookup --project rook --request-id exp-42` or repeat the identical submission.

```sh
jaws beacon gpu submit --project rook --request-id exp-42 --plan fit.json \
  --plan-sha256 "$FIT_HASH"
```

## Follow the job and retrieve the result

Use an identity authorized for each operation. Fetch requires download access and a completed training campaign.

```sh
jaws beacon gpu status --project rook --operation-id "$ID"
jaws beacon gpu events --project rook --operation-id "$ID" --after 0
jaws beacon gpu fetch --project rook --operation-id "$ID" --output ./verified-candidate
```

Fetch verifies exact versions, provenance, declared checks, roles, sizes and SHA-256 values before renaming a private staging directory. Use a new output directory. Nothing is published.

Use `jaws beacon gpu cancel --project rook --operation-id "$ID"` to request shutdown. Inspect status until cleanup settles. A reviewed On-Demand recovery uses `jaws beacon gpu resume --project rook --operation-id "$ID" --evidence "$REVIEW"` with the current signed checkpoint-specific review. The original campaign clock continues.

## Compile an unsigned enrollment

An installation reviewer can compile a candidate separately from project submission.

```sh
jaws core job enrollment --platform "$OWNER" --project "$PROJECT" --repository "$REPOSITORY" \
  --job train --bindings "$INSTALLATION_FACTS" > proposed-policy.json
```

The [compiler](../cmd/jaws-core/gpu_enrollment.go) takes a protected Contract GPU Policy JSON record. Supply trainer descriptors and schemas, measured profile and test definition identities, bucket and timing margins, data versions, prices, public keys, directory principals, and experiment paths as keys of Files. Empty digest values request calculation from the committed blobs. An explicit digest must match.

The owner declarations determine the projects, jobs, environment, training profiles, assigned restore job, approver lists, delegation, limits and storage prefixes. The compiler checks physical placements and derives experiment digests and revisions. Only a separate trusted installation issuer may sign the resulting policy. The plan client reads a signed enrollment from Beacon. A local candidate cannot authorize submission.

For an installation with existing projects or earlier trainer revisions, pass `--installed FILE` with a JSON array of signed Contract GPU enrollments. The [placement check](../cmd/jaws-core/gpu_placement.go) verifies each under `JAWS_GPU_ROOT` before comparing the candidate. It rejects changes to a numbered definition's image, role or resources, inconsistent queue capacity, reused task roles across projects or kinds, and intersecting project write prefixes. A new image needs a new numbered definition.

Without the option the compiler can check only the current candidate. The trusted issuer must obtain a complete inventory, including retained versions, before signing. These offline checks cannot establish what is actually installed in an account.

The inventory check also protects retained data. The same project name cannot switch repositories. Dataset prefixes may overlap other read-only datasets subject to independent grants. Writes may never overlap datasets, other projects or a different storage purpose from an earlier revision. Assign distinct keys to the installation, spending and qualification issuers and to each signing principal. Review the [placement cases](../cmd/jaws-core/gpu_placement_test.go) before signing.
