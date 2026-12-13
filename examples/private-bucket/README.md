# Governed private bucket

The released contract's `reports` example can request a bucket independently of a deployment. Its `results` declaration selects `private-bucket` in `prod`. The example platform requires separate approval in `prod` and gives standing approval in `dev`. The private bucket uses bucket-owner-enforced ownership, public-access blocking, SSE-S3 encryption, versioning and retention of object versions. The data role receives a single object prefix. An optional reader can retrieve current objects from that prefix by exact key. The customer recovery role can list and retrieve versions.

## Bind the customer stores

Use separately authorized owner credentials to prepare the tooling and target accounts. This release binds existing stores and roles. Keep the operator binding, platform registries, trusted Core binary, plan files and AWS credential chain in a protected executor workspace. Authenticate each submitting repository at the executor, then supply its enrolled URL. Fetch the reviewed project declaration as data. Only the trusted executor can select command arguments and run with provisioning credentials.

| Customer binding | Bootstrap requirement |
| --- | --- |
| Engine state | Dedicated tooling-account S3 bucket with the four public-access blocks, versioning, encryption and no version expiry. Default to SSE-S3 or set `state_kms_key` to the customer KMS key ARN and grant independent recovery access. Core uses native S3 lockfiles and a separate state key per binding. |
| Provisioning ledger | Dedicated single-region tooling-account DynamoDB table with string partition key `pk`, string sort key `sk`, PITR enabled and TTL disabled. Keep its ARN stable across enrollment changes. Preview needs the table description, continuous-backup and TTL descriptions, `GetItem` and `Query`. Apply additionally needs transactional `PutItem`, `UpdateItem` and `ConditionCheckItem`. The owner release path also needs `DeleteItem`. |
| Provisioning role | Tooling executor can access the state key and its `.tflock` and assume a target-account provisioning role. Only the trusted provisioner can use its `jaws-<binding ID>` session names. Allow target bucket creation/configuration and tag-on-create (`s3:TagResource`), reading bucket settings and tags, and `cloudtrail:LookupEvents` in the target region. Keep bucket deletion and permanent object-version deletion outside the role. |
| Project access | Assign a distinct data identity to each project's trust boundary. Keep it out of provisioning, state, quota and approval roles. Bind the object prefix with its trailing `/`. Bootstrap IAM must keep workload identities from writing an unconfigured bucket during creation. |
| Customer recovery | Independently authorize the owner to inspect and restore the S3 backend, its locks and version history, recover the provisioning table and any encryption keys, and retrieve target object versions. For cross-account recovery, also grant the recovery role the corresponding identity-policy permissions. Verify access from an independent session. |

Copy `operator.json` to the private operator workspace and substitute the owner's settings. Install the official OpenTofu release ZIP for the executor OS and architecture at `tofu_archive`. Core verifies the ZIP's SHA-256 and extracts the executable privately. Core embeds the calling root and provider lock file. By default it also uses the embedded v0.6.0 bucket resources. A qualified binding can select the pinned private-bucket registry module. OpenTofu fetches the locked provider during initialization. The tooling account owns both stores. [Engine and module pins](../../internal/provider/bucketengine/pins.go) · [Provider lock](../../internal/provider/bucketengine/module/.terraform.lock.hcl)

For approval and owner release, configure separate Ed25519 public keys as base64 encodings of the raw 32 bytes. Keep signing keys in the corresponding protected reviewer and owner paths. Use the following Bash commands with `contract_examples` prepared as in the Core README and `work` pointing to the private operator workspace.

```bash
core=./bin/jaws-core
args=(--platform "$contract_examples/platform/platform.hcl" --project "$contract_examples/projects/reports.hcl"
      --repository https://git.example.org/teams/reports --operator "$work/operator.json")
"$core" bucket bootstrap "${args[@]}" --resource results
"$core" bucket preview "${args[@]}" --resource results --plan "$work/results.json"
```

Bootstrap checks the table, protected bucket and assumed target account. Check IAM write and recovery permissions separately as the owner before opening admission. Keep provisioning writes paused while restoring either store and until each recorded binding, state version, occupied slot and actual target bucket agree.

## Select a qualified module

Core retains the exact release `registry.opentofu.org/jaws-platform/private-bucket/aws` version `0.1.0`. Its source commit is `6a0cea71390a78f634f25cd407538621d25de87f`. Its reviewed contents have SHA-256 `d4cbcb75403ee9b8810fdad0eedea95b622478808f05b9c7fc1d369a0c5fecd4`. [Registry module](https://search.opentofu.org/module/jaws-platform/private-bucket/aws/latest) · [Tagged source](https://github.com/Jaws-Platform/terraform-aws-private-bucket/tree/v0.1.0)

For new allocations with a separate reader, use [version 0.2.0](https://github.com/Jaws-Platform/terraform-aws-private-bucket/tree/v0.2.0) of the same module. The release commit is `374dbb7a6ab7225b238d8fef2fdb6b55e99d89d6` and the reviewed tree SHA-256 is `4cb8b5693f966baeaded98c2633dac15261b4c7be6c21cf0df5f20ebd6038896`. Add both fields to the selected target in the protected operator JSON. This example uses a fictional role in the reports production account.

```json
{
  "reader_role": "arn:aws:iam::333333333333:role/reports-prod-reader",
  "new_bucket_module_sha256": "4cb8b5693f966baeaded98c2633dac15261b4c7be6c21cf0df5f20ebd6038896"
}
```

The reader must be a distinct workload-account role dedicated to this project's read path. The bucket policy permits only `s3:GetObject` on current objects under the reviewed prefix, denies reads elsewhere and denies listing, version reads, writes and administration. Keep the reader's trust and identity grants scoped separately from the importer. The importer keeps its original conditional upload and read path. Only the independent recovery role has bucket-wide version access among these data identities.

Review the reader ARN and prefix in the plan before signing. Core compares the saved OpenTofu policy to the approved permissions before apply and verifies the live policy before readiness. Qualify an exact-key read in a fresh session and check denied listing, version access and out-of-prefix reads. Test write denials without modifying production data. A new reader requires a new allocation on the reader-capable pin. Existing, adopted and interrupted bindings retain their recorded access. Changing the operator default cannot add a reader to an existing resource.

For an existing binding, rehearse the six state moves on a restorable, isolated copy under the customer's authority and keep the qualification receipt privately. Verify both the copy's state and lock location before opening it. Record the reviewed plan showing all six previous addresses and child addresses, zero resource writes, the original bucket, roles, binding, backend identity, a version read by the independent recovery role and a clean second plan. Keep the original Core binary and operator binding available during qualification.

Check both `resource_changes` and `resource_drift` in the saved plan JSON. Six no-op moves can accompany drift in the bucket's computed `policy` or `versioning` attributes. Core holds the migration when it sees drift. Compare the recorded values with live S3 settings and the separate bucket policy and versioning resources. If only stale computed attributes differ, use the previous root and pin on the isolated copy to produce a separate refresh-only plan. Review that plan before applying it to the copy, then rerun the six-move plan and confirm zero drift. Obtain the required customer authorization before any refresh writes live state.

After qualification, add a `qualified_modules` entry to the protected operator JSON keyed by that exact binding ID and valued with the reviewed module digest. Keep that entry with the binding's backup. Core includes the source, version, commit and digest in the next preview. Review that operation and obtain the approval required for its target before applying. A complete v0.6.0 root state moves into `module.private_bucket` with six no-op actions. Partial legacy state requires reconciliation on the previous pin. A previously migrated child state also requires its qualified pin.

For new allocations in a qualified project and environment, set `new_bucket_module_sha256` on that operator target to the same digest. Core records this selection when reserving a new binding. Changing the target default leaves every existing generation on its previously selected path. Omit both settings to use the embedded v0.6.0 path. Installations running earlier Core releases keep their released binary until their owner authorizes an upgrade.

## Review and apply

The saved plan describes one logical operation. A fresh creation preview assigns a binding ID and checks the exact proposed physical name using the verified target workload account.

| Platform onboarding | First bucket name for `resource "results"` | After a confirmed collision in production |
| --- | --- | --- |
| `reports` omits `name_prefix` | `results` | `results-333333333333` |
| `cost-reports` sets `name_prefix = "finance"` | `finance-results` | `finance-results-333333333333` |

The same prefix applies in dev. Its collision fallback uses the dev account ID. Both projects have bindings in `operator.json`. To preview the second example, select `projects/cost-reports.hcl` and the enrolled URL `https://git.example.org/teams/cost-reports`. The project supplies only the logical resource label, offering and environment.

Preview holds on an inconclusive response, including an access denial. A fallback must itself be available and fit S3's 63-character limit. If another caller takes the reviewed name before reservation, apply stops. Generate a fresh preview and obtain any required approval. Previewing a bucket in `us-east-1` is supported. Core holds new global-namespace creates there because a same-account create racing the final check can succeed and reset an existing bucket's ACL. Existing owned buckets can still be verified and reconciled there. The generic workload targets use `us-west-2`. [S3 CreateBucket behavior](https://docs.aws.amazon.com/AmazonS3/latest/API/API_CreateBucket.html#API_CreateBucket_Errors)

Review its settings, project, account, region, data role, optional reader role, prefix, recovery role, plan identity and policy revision. The protected approver reproduces the digest from the reviewed file and signs its ASCII bytes. This OpenSSL 3 example uses a protected PEM private key.

```bash
"$core" bucket digest --plan "$work/results.json" > "$work/reviewed-digest"
openssl pkeyutl -sign -rawin -inkey "$reviewer_key" -in "$work/reviewed-digest" -out "$work/results.sig"
openssl base64 -A -in "$work/results.sig" -out "$work/results.sig.b64"
"$core" bucket apply "${args[@]}" --resource results --plan "$work/results.json" --signature "$work/results.sig.b64"
```

For standing grants omit `--signature`. Apply resolves the current platform and project HCL again. A changed plan or governing policy requires a new preview and any required signature. Two previews may show the same free slot. A DynamoDB transaction records ownership and claims it before OpenTofu runs. In-flight, ready and retained bindings each occupy one slot. A zero ceiling pauses new reservations. Re-enrollment under the same project label uses the same counter.

## Resume and retain

A prefix addition, change or removal affects the next allocation. Keep the protected provisioning table and its project and kind partition stable. New reservations record the backend bucket, region, encryption key selection and state key. The native lock is the state key followed by `.tflock`. A v0.5.0 ledger row recorded the physical bucket and binding ID. Its reviewed ensure plan recorded the backend bucket, region and KMS key. Add the plan path to the protected operator file, keyed by the original binding ID. Relative paths resolve beside that file.

```json
{
  "legacy_plans": {
    "0123456789abcdef0123456789abcdef": "archive/results-v0.5-plan.json"
  }
}
```

Core checks the plan against the ledger binding, provisioning table and tooling account. It opens the original `jaws/private-bucket/<physical-name>/<binding-id>.tfstate` key and its adjacent lock. If the operator cannot supply the matching archive, recover it from protected records before resuming. Keep the original operator file and reviewed plans with the ledger backups.

Scope provisioning and independent recovery permissions for **each recorded binding**. Use the exact target bucket ARN, object path, state key and lock key. Keep the legacy bucket and state permissions while authorizing new names. A policy restricted to `jaws-*` will miss new buckets and state keys that contain their names. Verify the recorded data and recovery roles can read their intended object versions and that the recovery role can retrieve versioned state and decrypt its KMS key. The STS session name identifies the provisioning attempt. The physical prefix never rewrites that session name, a role ARN or an application key such as `uploads/`.

After an interruption, retry the same apply under the policy version it reviewed. If the policy or contract version changed, preview the original binding again and obtain any required approval. The protected reservation identifies the state key, provisioning session and physical bucket. Core checks ownership before resuming configuration or repairing a missing state binding. If the protected binding tag, state or creation evidence cannot establish ownership, the reservation stays charged for reconciliation. In `us-east-1`, recovery requires the recorded state and matching live tag. Save the ready binding, access prefix and identity in the customer workspace.

After removing or renaming a declaration, run `bucket preview` with the common arguments and no `--resource` to list missing declarations with their charged bindings. Select each old logical name with `--resource`, save its retention plan, and apply that plan with the applicable approval. Retention records the existing private bucket and keeps its OpenTofu state, versions, recovery access and slot. Preview a replacement name as a separate request under the current ceiling.

To relinquish a slot, the owner pauses and drains provisioning writers and removes the declaration. Use `bucket review-release` with the common arguments, `--resource`, a fresh `--plan` path and either `--disposition absent` or `--disposition transferred --recipient NEW_OWNER`. For a transfer, first complete the protected ownership, access and state handoff and retain its evidence. The owner signs the reviewed receipt using `bucket digest --owner-release --plan FILE` and the separate owner key. Run `bucket release` with the common arguments, `--resource`, `--plan` and `--signature`. For absence, Core checks S3 with the recorded owner and region. For a completed transfer, it requires the owner's signature naming the binding and recipient. The transaction checks the binding generation and updates capacity. Archive the signed receipt with the handoff or absence evidence.

A definitive S3 create conflict after reservation can leave the binding in `name-conflict`. Drain all writers before using the owner-signed `--disposition collision` review and release. Core checks the original state and independently verifies that the reservation does not own the bucket. The foreign-account inventory check requires `s3:ListAllMyBuckets` in the target account. Keep the reservation if verification is inconclusive. Once released, start with a fresh preview and obtain the approval required for its exact name.

The generic suite exercises admission, approvals, contention, interrupted creation and retention locally. Live first-write checks, cross-project and prefix denials, independent recovery and retrieval of retained versions belong in the customer's private qualification workspace.

## Review a state-only adoption rehearsal

Run this command with owner-controlled inputs. First obtain the source state through independent recovery, pin its SHA-256 and make two local state copies. Use the pinned OpenTofu release to move the six private-bucket resources into a separate local configuration without applying either plan. Point the adopted configuration at the existing bucket, policy, tags and storage controls. Keep other resources at their original addresses. Generate a refreshed plan for each half with read-only AWS credentials and local backends. Export both using `tofu show -json`.

```sh
jaws core bucket review-adoption --bucket example-existing-dataset \
  --source-state source.tfstate --source-state-sha256 "$SOURCE_STATE_SHA256" \
  --adopted-plan-json adopted.show.json --remaining-plan-json remaining.show.json
```

The review checks the source state digest, the six expected bucket resources, the original policy and tags, unchanged resource identities, and the complete remaining resource set. It rejects drift, changes, and imports in either plan. Keep the review with the independently verified source version, both native plans and the recorded identities. The review reads local files. Live takeover requires separately protected state and ledger changes, a Core execution binding for the retained policy, and independent recovery verification.

## Execute an approved existing-bucket handoff

Use the reviewed operator binding, with an `adopted_configs` entry keyed by binding ID. The referenced JSON contains the approved existing bucket policy and tags. An adopted target has a scoped account inspector and a separate recovery role. Its workload access is described by the pinned production policy.

Store the plan beside `source.tfstate`, `normalized-source.tfstate`, `remaining.tfstate`, `adopted.tfstate`, `adopted-plan.json`, `remaining-plan.json`, and `legacy-writer-hold.json`. The original source state must match the independently recovered version. The hold records the source key and version, the legacy role ARN, and the digest of the protected state bucket policy containing the exact old-writer deny. The old and new states must be in the same enrolled versioned state bucket. Grant the executor only the two state keys and their native locks for the handoff.

```sh
jaws core bucket adopt-check --platform "$OWNER/.jaws/platform.hcl" --project .jaws/project.hcl \
  --repository "$REPOSITORY" --operator operator.json --plan adoption-plan.json
jaws core bucket adoption-digest --plan adoption-plan.json
jaws core bucket adopt --platform "$OWNER/.jaws/platform.hcl" --project .jaws/project.hcl \
  --repository "$REPOSITORY" --operator operator.json --plan adoption-plan.json \
  --signature owner-release.sig
```

The protected owner signs the ASCII digest using the enrolled Ed25519 key. Keep the legacy executor held while the transfer is in flight. The executor verifies live access settings, reserves capacity, locks both states, conditionally writes the adopted state, updates the original state, reads both exact versions back and marks the binding ready. Retry the same signed plan after reconciling an interrupted run. Hold on unexpected state versions or locks. Preserve predecessor versions for recovery. After independent readback, remove temporary old-state write authority and use ordinary Core preview and apply to verify the ready binding. Adopted bindings hold on drift for a new protected review.
