# Update one AWS member contact

Start with the [read-only owner preview](../README.md#preview-aws-account-contacts). The same platform HCL selects complete records using the nearest verified OU, organization defaults and account overrides. The preview shows opt-outs and ownership changes across the registry. A plan authorizes nothing by itself. Each approved operation covers one member and one of `primary`, `billing`, `security` or `operations`.

| Plan action | AWS effect | Protected inventory after verification |
| --- | --- | --- |
| `put_and_own` | Put one complete primary or alternate record, including creation of an absent alternate | Record `jaws` for this role |
| `adopt` | Read an already matching contact | Record `jaws` |
| `release` | Preserve the live value when a managed role becomes unmanaged | Remove only this ownership entry |

An unmanaged role without JAWS ownership or an unchanged JAWS record needs no action. Management-account defaults require explicit inheritance. The reader omits `AccountId` for management. The writer always supplies a verified member ID and rejects management, even with opt-in. No project flag, declaration or generic apply can select a contact operation.

## Establish authority

Use a protected owner executor with a trusted platform checkout, a single authoritative inventory and a separately controlled owner approval channel. Use private directories (0700) and regular files (0600, no hard links or symlinks). Keep plans, approvals, evidence, contact values and recovery copies outside source control, build artifacts, routine logs and project workspaces. Disable SDK request tracing. Pin the same reviewed Core build during a transaction.

* Use two distinct assumed roles in the bound management account. Core verifies both STS sessions. The independent reader needs the [Organizations and contact read permissions](../README.md#preview-aws-account-contacts), all features and trusted access for `account.amazonaws.com`. Grant no writes to the reader. This path supports management-based administration only.
* Scope the writer to the exact [accountInOrganization resource](https://docs.aws.amazon.com/service-authorization/latest/reference/list_account.html), for example `arn:aws:account::111111111111:account/o-1234567890/222222222222`. For an alternate, allow only `account:PutAlternateContact` on that ARN with `ForAllValues:StringEquals` on `account:AlternateContactTypes` for the one uppercase type and `Null` set to `false` for that key. For a primary update, allow only `account:PutContactInformation` on the member ARN. Adoption and release require writer identity verification alone. Exclude other write grants, project principals, root email, alternate deletion and phone verification. Check effective permissions separately. STS identity checks cannot establish the full IAM policy.
* Inventory the current writer for this exact organization, account and role. Active `v1` and `external` entries block planning. Before a separately approved handoff, archive the old state, current fields, owner and recovery procedure. Verify independent recovery access. Stop and drain the former writer, release just its ownership while preserving AWS, confirm by independent read and retain evidence. Only then remove that entry from the protected inventory and record the resulting unowned state. Never clear an entry merely to make a plan pass.
* Serialize all executors and edits to this inventory. Core takes a nonblocking exclusive lock on its directory during apply. The AWS [primary](https://docs.aws.amazon.com/accounts/latest/APIReference/API_PutContactInformation.html) and [alternate](https://docs.aws.amazon.com/accounts/latest/APIReference/API_PutAlternateContact.html) requests have no conditional version check. A local lock cannot fence another machine or an outside administrator. Hold the operation if exclusivity is uncertain.

## Plan and approve

Add `contact_operation` to the private preview binding. Preserve existing ownership entries and progress fields. This fictional binding illustrates a previously unowned role. Replace the example digest strings with the SHA-256 values of the owner's verified evidence for the specific target.

```json
{
  "organization_alias": "example",
  "organization_id": "o-1234567890",
  "management_account_id": "111111111111",
  "region": "us-east-1",
  "reader_role_arn": "arn:aws:iam::111111111111:role/ContactsPreviewReader",
  "accounts": {"development": "222222222222"},
  "contact_operation": {
    "member_account_id": "222222222222",
    "role": "security",
    "writer_role_arn": "arn:aws:iam::111111111111:role/MemberSecurityWriter",
    "previous_owner": "none",
    "exclusive_writer_sha256": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
    "recovery_sha256": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
  }
}
```

Use `previous_owner = "jaws"` for a role already held in `contact_ownership`. Evidence digests bind owner attestations to the plan. The owner must verify their contents and continued validity. Core cannot detect an unrecorded external writer.

```sh
umask 077
private=/private/owner/contacts
jaws core contacts plan --platform "$OWNER" \
  --owner-binding "$private/binding.json" --reader-aws-profile contacts-reader \
  --out "$private/review.json"
```

Read the new private plan. Verify the organization, region, reader and writer, member ID, ancestry, role, single action and previous owner. Check every affected declaration and the full `current`, `effective` and `proposed_field_changes` records, including unchanged fields. The other preview entries provide drift checks only. An alternate title edit still sends all four alternate fields.

After explicit approval, have the trusted approval channel supply a separate private file containing only the lowercase SHA-256 digest of the exact plan bytes, including the final newline. Never auto-approve a freshly generated plan. The digest identifies the review. Access controls on this file, the trusted invocation and writer role authenticate the owner. A preview observation hash cannot substitute. Plans expire one hour after `created_at`. Withdraw the approval file to revoke pending authorization and stop the executor before changing inputs.

```sh
jaws core contacts apply --platform "$OWNER" \
  --owner-binding "$private/binding.json" --reader-aws-profile contacts-reader \
  --writer-aws-profile contacts-writer --plan "$private/review.json" \
  --approval "$private/owner-approval.sha256"
```

Apply rebuilds the review from fresh policy, topology and contact reads. It records `pending_plan_sha256` durably before a Put, disables SDK write retries and independently reads back the entire registry. Only a verified result consumes `contact_operation`, updates ownership and records `last_applied_sha256`. Preserve the resulting inventory and a fresh private preview alongside the original plan. Earlier readers may reject the extended binding. Keep separate immutable pre-change evidence.

## Interruption and recovery

* While approval remains valid, retry the same command with the original files. A pending operation already at the desired result completes without another Put. Only the exact original baseline permits a retry. A completed replay verifies the result without changing anything.
* On a failed or ambiguous read, wait for a reliable independent observation. Partial results, changes elsewhere, lost authority, expiry or unexpected drift require a hold. Keep the pending state and all evidence. Block competing plans. Use the read-only preview and independent recovery access to reconcile actual state, including any in-flight write. If the original transaction cannot finish, stop all writers, revoke approval and have the owner archive the unresolved inventory and explicitly reconcile ownership and retire the pending entry under change control before a new plan. Never infer success from an HTTP response alone.
* To restore values, use the archived pre-change fields in a complete owner declaration, review current live state and obtain a **new** exact approval. Restoring a formerly absent alternate would require a separately authorized deletion. For handback, stop JAWS writes, verify preserved values and release ownership before resuming the former writer.

## Separate live gates

A proposed primary clear has a null new value. Before enabling it, independently qualify omission and exact [primary field](https://docs.aws.amazon.com/accounts/latest/APIReference/API_ContactInformation.html) readback for the affected fields. Only after that owner check may the primary operation include `clear_qualification_sha256` identifying its evidence. A retained or normalized value fails exact readback. A changed primary phone is blocked. [Phone verification](https://docs.aws.amazon.com/accounts/latest/APIReference/API_PutContactInformation.html) and [alternate deletion](https://docs.aws.amazon.com/accounts/latest/APIReference/API_DeleteAlternateContact.html) each require a separate owner decision and procedure. This command implements neither.

The [CLI tests](../cmd/jaws-core/contacts_apply_test.go) use fictional accounts. The [provider tests](../internal/provider/accountcontacts/writer_test.go) inspect SDK requests in memory. Live rollout still requires a designated member and role, verified permissions and handoff, exact owner approval, independent before and after reads, and recovery evidence.
