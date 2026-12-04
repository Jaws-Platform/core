# Governed private bucket

The released contract's `reports` example can request a bucket independently of a deployment. Its `results` declaration selects `private-bucket` in `prod`. The example platform requires separate approval in `prod` and gives standing approval in `dev`. The private bucket uses bucket-owner-enforced ownership, public-access blocking, SSE-S3 encryption, versioning and retention of object versions. The data role receives a single object prefix. The customer recovery role can list and retrieve versions.

## Bind the customer stores

Use separately authorized owner credentials to prepare the tooling and target accounts. This release binds existing stores and roles. Keep the operator binding, platform registries, trusted Core binary, plan files and AWS credential chain in a protected executor workspace. Authenticate each submitting repository at the executor, then supply its enrolled URL. Fetch the reviewed project declaration as data. Only the trusted executor can select command arguments and run with provisioning credentials.

| Customer binding | Bootstrap requirement |
| --- | --- |
| Engine state | Dedicated tooling-account S3 bucket with the four public-access blocks, versioning, encryption and no version expiry. Default to SSE-S3 or set `state_kms_key` to the customer KMS key ARN and grant independent recovery access. Core uses native S3 lockfiles and a separate state key per binding. |
| Provisioning ledger | Dedicated single-region tooling-account DynamoDB table with string partition key `pk`, string sort key `sk`, PITR enabled and TTL disabled. Keep its ARN stable across enrollment changes. Preview needs the table description, continuous-backup and TTL descriptions, `GetItem` and `Query`. Apply additionally needs transactional `PutItem`, `UpdateItem` and `ConditionCheckItem`. The owner release path also needs `DeleteItem`. |
| Provisioning role | Tooling executor can access the state key and its `.tflock` and assume a target-account provisioning role. Only the trusted provisioner can use its `jaws-<binding ID>` session names. Allow target bucket creation/configuration, reading bucket settings and tags, and `cloudtrail:LookupEvents` in the target region. Keep bucket deletion and permanent object-version deletion outside the role. |
| Project access | Assign a distinct data identity to each project's trust boundary. Keep it out of provisioning, state, quota and approval roles. Bind the object prefix with its trailing `/`. Bootstrap IAM must keep workload identities from writing an unconfigured bucket during creation. |
| Customer recovery | Independently authorize the owner to inspect and restore the S3 backend, its locks and version history, recover the provisioning table and any encryption keys, and retrieve target object versions. For cross-account recovery, also grant the recovery role the corresponding identity-policy permissions. Verify access from an independent session. |

Copy `operator.json` to the private operator workspace and substitute the owner's settings. Install the official OpenTofu release ZIP for the executor OS and architecture at `tofu_archive`. Core verifies the ZIP's SHA-256 and extracts the executable privately. Core embeds the JAWS bucket module and its provider lock file. OpenTofu fetches the locked provider during initialization. The tooling account owns both stores. [Engine and module pins](../../internal/provider/bucketengine/pins.go) · [Provider lock](../../internal/provider/bucketengine/module/.terraform.lock.hcl)

For approval and owner release, configure separate Ed25519 public keys as base64 encodings of the raw 32 bytes. Keep signing keys in the corresponding protected reviewer and owner paths. Use the following Bash commands with `contract_examples` prepared as in the Core README and `work` pointing to the private operator workspace.

```bash
core=./bin/jaws-core
args=(--platform "$contract_examples/platform/platform.hcl" --project "$contract_examples/projects/reports.hcl"
      --repository https://git.example.org/teams/reports --operator "$work/operator.json")
"$core" bucket bootstrap "${args[@]}" --resource results
"$core" bucket preview "${args[@]}" --resource results --plan "$work/results.json"
```

Bootstrap checks the table, protected bucket and assumed target account. Check IAM write and recovery permissions separately as the owner before opening admission. Keep provisioning writes paused while restoring either store and until each recorded binding, state version, occupied slot and actual target bucket agree.

## Review and apply

The saved plan describes one logical operation. A fresh creation preview proposes a unique binding ID and physical name. Review its settings, project, account, region, data role and prefix, recovery role, plan identity and policy revision. The protected approver reproduces the digest from the reviewed file and signs its ASCII bytes. This OpenSSL 3 example uses a protected PEM private key.

```bash
"$core" bucket digest --plan "$work/results.json" > "$work/reviewed-digest"
openssl pkeyutl -sign -rawin -inkey "$reviewer_key" -in "$work/reviewed-digest" -out "$work/results.sig"
openssl base64 -A -in "$work/results.sig" -out "$work/results.sig.b64"
"$core" bucket apply "${args[@]}" --resource results --plan "$work/results.json" --signature "$work/results.sig.b64"
```

For standing grants omit `--signature`. Apply resolves the current platform and project HCL again. A changed plan or governing policy requires a new preview and any required signature. Two previews may show the same free slot. A DynamoDB transaction records ownership and claims it before OpenTofu runs. In-flight, ready and retained bindings each occupy one slot. A zero ceiling pauses new reservations. Re-enrollment under the same project label uses the same counter.

## Resume and retain

After an interruption, retry the same apply. The protected reservation identifies the state key, provisioning session and physical bucket. Core checks ownership before resuming configuration or repairing a missing state binding. A matching name alone leaves the slot occupied for owner reconciliation. Save the ready binding, access prefix and identity in the customer workspace.

After removing or renaming a declaration, run `bucket preview` with the common arguments and no `--resource` to list missing declarations with their charged bindings. Select each old logical name with `--resource`, save its retention plan, and apply that plan with the applicable approval. Retention records the existing private bucket and keeps its OpenTofu state, versions, recovery access and slot. Preview a replacement name as a separate request under the current ceiling.

To relinquish a slot, the owner pauses and drains provisioning writers and removes the declaration. Use `bucket review-release` with the common arguments, `--resource`, a fresh `--plan` path and either `--disposition absent` or `--disposition transferred --recipient NEW_OWNER`. For a transfer, first complete the protected ownership, access and state handoff and retain its evidence. The owner signs the reviewed receipt using `bucket digest --owner-release --plan FILE` and the separate owner key. Run `bucket release` with the common arguments, `--resource`, `--plan` and `--signature`. For absence, Core checks S3 with the recorded owner and region. For a completed transfer, it requires the owner's signature naming the binding and recipient. The transaction checks the binding generation and updates capacity. Archive the signed receipt with the handoff or absence evidence.

The generic suite exercises admission, approvals, contention, interrupted creation and retention locally. Live first-write checks, cross-project and prefix denials, independent recovery and retrieval of retained versions belong in the customer's private qualification workspace.
