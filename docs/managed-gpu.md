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
  --job train --compute-profile single-spot --image-digest "$IMAGE" --snapshot s42 \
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

## Stage a private installation

An installation owner can build one service directory locally. The command never provisions infrastructure, contacts Beacon, creates approvals or enables dispatch. Keep the source files, site receipt and output outside source control and CI logs. Project operators continue to use the normal planning and approval commands.

```sh
JAWS_GPU_ROOT="$OWNER/root.pub" jaws core job install \
  --source "$OWNER/incoming" --site-sha256 "$REVIEWED_SITE_SHA" \
  --role guard --output "$OWNER/staged/guard"
```

Use an independently authenticated 32-byte Ed25519 public root and a separately reviewed SHA-256 of the exact site.json bytes, including whitespace. Use a regular public root file which other users cannot modify. Use real owner-only directories, clean paths, single-link regular files and a new destination under an existing private parent. Use 0700 for directories and 0600 for inputs. The command validates the enrollment, placement, dataset, prices, principals and requested role, then atomically publishes the directory without replacement on Linux or macOS. Supply only the required inputs to each role's preparation process.

The [site format](../internal/provider/gpuinstall/site.go) is private JSON. All digest fields use `sha256:` plus 64 lowercase hexadecimal digits. Every role needs `site.json` and the exact signed `enrollment` file.

| Site fields | Operator input |
| --- | --- |
| Project, Account, Region, ToolingAccount | Signed project, 12-digit workload account and region, plus a distinct Tooling account |
| EnrollmentSHA, Origin, CertificateSHA, AuthoritySHA | Exact enrollment digest, HTTPS Beacon origin, digest of Worker PEM certificate file and server CA PEM file |
| WorkerImage, GuardSHA, TransferSHA, CheckerSHA | Approved immutable image manifest and separate executable digests. Independently verify delivered bytes and architecture at each destination. |
| Observer, Controls | Base64 encoded Ed25519 public key of the independent observer and reviewed host controls digest |
| WorkloadRole, AuditRole | Separate executor and audit role names, distinct from pull, training and restore roles even when case is ignored |
| JournalBucket, MeasurementBucket, PermitBucket | Tooling journal and telemetry stores, workload permit store. This installation uses the signed workload bucket for dataset and outputs in separate prefixes. |
| Functions | Object mapping worker, verifier, inspector and watchdog to distinct numbered Lambda ARNs. Only watchdog runs in the workload account. |
| Queues | Each signed queue name maps to Repository, PullRole, GuardChannel set to isolated-host-v1 and Pools. Each pool key is its full compute environment ARN. Values specify launch template ID, numeric Version as a string, Runtime and integer DiskGiB. |

| Role | Additional source files | Delivery |
| --- | --- | --- |
| worker | ca, certificate, key in PEM | Supply only CA certificates in ca, the leaf and optional intermediate certificates in certificate, and one private key in key. Only this role receives the mTLS private key. Verify its leaf fingerprint maps to the project's Worker in Beacon. |
| verifier | verifier.seed | 32 raw bytes corresponding to the enrolled proof public key |
| observer | observer.seed | 32 raw bytes corresponding to the distinct site observer key. Provide the trusted sample separately under /run/jaws-observer/sample.json. |
| inspector | checker | Pinned Linux checker executable for the enrolled trainer |
| watchdog | None | Independent workload stop and scan service |
| guard | None | Send PackageSHA from the receipt to the protected host bootstrap through a separate trusted channel. |

Core checks the training split, positive row count, producer, audit digest, manifest role, digest, serialized size and member inventory. It applies the enrollment placement checks to the signed policy, including conflicting queues and numbered definitions. Review retained enrollments together when compiling the policy.

Mount each output read-only at /mnt/jaws in its own security boundary, owned by its service identity. Never mount the parent. For Lambda use the receipt's Function, WorkerImage, Mode and Config to verify the numbered function, image digest, JAWS_WORKER_MODE and JAWS_GPU_CONFIG. Set PROJECT and AWS_REGION from the approved site. Keep invocation disabled until independent verification. The receipt carries no credentials and Dispatchable stays false.

Rehearse with disposable keys, no outbound network and closed admission. Check actual certificate mappings, immutable package delivery, role boundaries, host controls, retention and kill paths before private use. Each activation, restore qualification and campaign still requires its own authorization. Rotate by staging fresh directories and draining the old installation. Keep the old read, audit and cancellation paths until settlement.
