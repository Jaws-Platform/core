# Managed GPU client for offline integration

The published `jaws core job preview` continues to emit a local, non-dispatchable review. The separate `plan` verb reads a protected enrollment and matching qualification from the isolated Beacon listener. Supply its IPv4 loopback origin in `JAWS_BEACON_URL`, a scoped fixture identity in `JAWS_BEACON_TOKEN` and a separately protected file containing the raw Ed25519 public key in `JAWS_GPU_ROOT`. No hosted gateway or cloud credentials are supported by this client.

In an enrolled fictional checkout, obtain a qualification plan first.

```sh
jaws core job plan --platform "$OWNER" --project "$PROJECT" --repository "$REPOSITORY" \
  --job qualify --image-digest "$IMAGE" --plan qualify.json
```

Review the returned SHA256, rates, costs, scope, deadline and assigned profile. A designated human signs the decision outside the CLI. A separate issuer supplies the signed spend grant. Submit that evidence using the approver identity, then submit the reviewed plan using the project identity.

```sh
jaws beacon gpu approve --project rook --request-id test-1 --plan qualify.json \
  --plan-sha256 "$HASH" --evidence "$GRANT"
jaws beacon gpu submit --project rook --request-id test-1 --plan qualify.json --plan-sha256 "$HASH"
jaws beacon gpu lookup --project rook --request-id test-1
```

After qualification passes, create a separate training plan and repeat approval and submission with a fresh request ID, digest and grant.

```sh
jaws core job plan --platform "$OWNER" --project "$PROJECT" --repository "$REPOSITORY" \
  --job train --profile single-spot --image-digest "$IMAGE" --snapshot s42 \
  --config experiments/run-42.json --wall-time 100m --gpu-time 80m --retries 2 --plan fit.json
jaws beacon gpu status --project rook --operation-id "$ID"
jaws beacon gpu events --project rook --operation-id "$ID" --after 0
jaws beacon gpu fetch --project rook --operation-id "$ID" --output ./verified-candidate
```

A successful submit returns an admission receipt. CI can exit. Repeat the identical request after a lost response. Only a completed model is downloadable. Fetch verifies exact versions, provenance, declared checks, roles, sizes and SHA-256 values before renaming a private staging directory. Use a new output directory. Nothing is published.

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
