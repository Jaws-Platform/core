# Managed public static sites

An enrolled project requests a site and its dedicated S3 origin with one resource. The
existing `publish` deployment still takes the built directory. Provisioning can finish
with an empty origin. Use the complete owner and project example in Contract v0.12.0.

```hcl
contract_version = "0.12.0"
project          = "docs"

resource "web" {
  uses        = "public-static-site"
  environment = "prod"
}

deployment "publish" {
  inputs = { directory = "site" }
}
```

## Upgrade and enroll

1. Select a Core release that pins the public Contract v0.12.0 module. Core accepts matching
   v0.11.0 platform and project files during the transition.
2. In a protected copy, upgrade both HCL headers and rename owner `resource_grants` to
   `infrastructure_grants`. Preserve the current grant values and operator files. The new
   version alone does not enroll managed hosting or change existing destinations.
3. Add the two approved offerings and grants. Mark the `s3-bucket` offering with
   `site_origin = true` and select it in the `static-site` offering's `origin`.
   Bind the project to its public site and set the site's `hosting` map with the
   logical resource, environment and approved hosted zone. Both grants must allow that
   logical name and environment. Approval required by either grant covers the pair.
4. Add `hosting_targets` to the same protected operator file used for private buckets.
   Keep the same DynamoDB ledger and S3 backend. The ledger charges the origin to the
   existing project S3 ceiling and hosting to its own ceiling in a single transaction.
   The example uses a separate DNS role in tooling and an ACM certificate in the target
   account. [Protected operator example](../examples/managed-static-site/operator.json)

The owner gets the certificate through the approved DNS validation process and renews it
through its certificate stack. Use a valid ACM certificate in `us-east-1` for the
custom hostname. Core attaches that certificate and creates the A and AAAA aliases in the
approved public zone. The DNS role should grant zone lookup and record changes scoped to
the two hostname aliases. For a fresh site, Core creates the alias records with overwrite
disabled. AWS handles certificate and distribution propagation.
[CloudFront certificate requirements](https://docs.aws.amazon.com/AmazonCloudFront/latest/DeveloperGuide/cnames-and-https-requirements.html)

Bootstrap the bucket, CloudFront, inline publisher-policy and protected backend permissions
for the provisioning role. Keep its trust limited to the owner executor. Provide a separate
publisher role with trust limited to the enrolled repository's protected publishing job.
For a fresh site, start that role without S3 site or CloudFront access. Core attaches the
scoped policy after verifying infrastructure readiness. The policy permits the exact
ownership record and the content prefix, versioned deletes, and refresh of the one
distribution. Keep recovery access independent. The distribution reads the prefix through
Origin Access Control. The single managed policy on the bucket covers the origin,
publisher boundaries and recovery. Keep all other bucket-policy writers disabled.

## Provision and first publish

Use protected checkout and plan paths and supply the authenticated repository identity to
each command. The example variables refer to protected paths.

```sh
jaws core hosting preview --platform "$platform" --project "$project" \
  --repository "$repository" --operator "$operator" --resource web --plan "$hosting_plan"

jaws core hosting apply --platform "$platform" --project "$project" \
  --repository "$repository" --operator "$operator" --resource web --plan "$hosting_plan" \
  --signature "$approval_signature" --binding-out "$publisher_binding"
```

The reviewer signs the ASCII SHA-256 digest printed by `jaws core hosting digest --plan FILE`
using the protected Ed25519 approval key. Omit the signature when both grants permit
unattended apply. The initial apply reserves both slots before any hosting write. State
uses the S3 backend lock. Core verifies the completed infrastructure before attaching the
publisher policy and writes the protected binding after both ledger records become ready.

Run the existing `jaws core preview` and `jaws core publish` commands with the generated
`--s3-binding`, the captured build artifact and its reviewed publish plan. Keep the binding
in owner-controlled storage. Pass the `site` directory only in the project HCL.

## Adopt a compatible existing public site

The old publishing path remains available with its previous owner and project declarations.
Keep that protected snapshot available until the managed handoff succeeds. Preserve the
existing binding and publisher history location, including their S3 versions.

1. In a separate owner change, verify the exact existing origin and its prefix, CloudFront
   distribution and OAC, viewer function, A and AAAA aliases, ACM certificate, publisher
   policy and exact ownership record. The new module models a private versioned origin with
   an OAC and a dedicated single-origin CloudFront alias. Reconcile incompatible settings as
   a separate owner-reviewed infrastructure change before adoption. The existing publisher
   role must have the scoped inline policy `jaws-public-site-publisher` for the handoff.
2. Freeze the existing infrastructure writers and protect the old S3 state versions. Use
   the [Core-owned module](../internal/provider/bucketengine/hosting/) and its pinned
   [AWS provider lock](../internal/provider/bucketengine/module/.terraform.lock.hcl) to
   prepare exclusive state in the shared backend at
   `jaws/public-static-site/<live-bucket>/<adoption-id>.tfstate`. Use a fresh 32-character
   lowercase hexadecimal ID. The owner state transfer can move state or import the exact
   resources at the module's declared addresses. Keep the certificate and its validation
   records with their existing custodian. Set `adopting = true` and `publish_ready = true`,
   with the exact existing resource names, tags and publisher ownership location. Keep the
   old writers disabled and retire the dedicated source state objects. Archive prior versions.
3. Add a protected `adoption` object to the hosting target with `id`,
   `existing_binding` (an absolute owner-controlled path), `oac_id`, `oac_name`,
   `viewer_function`, `bucket_tags`, `distribution_tags` and `retired_source_states`.
   Each retired source entry contains `bucket`, `key`, `expected_bucket_owner`, `region`
   and the latest `version_id` of the retired Terraform/OpenTofu JSON state. Core verifies
   those versions contain no resources. A shared source stack must first have a dedicated
   handoff state or use a separately reviewed state migration before this workflow can
   verify exclusive ownership.
4. Run `jaws core hosting preview-adoption` with the same flags as `preview`. Core checks
   the resource identities and immutable destination, reads the existing publisher history,
   and requires a drift-free zero-change plan. Review the source state evidence and the
   former writers' retirement. Sign the digest with the owner key and also obtain the grant
   approval signature if required. Run `jaws core hosting adopt` with the same flags as
   `apply` and `--owner-signature "$owner_signature"`. It rechecks the handoff without
   applying infrastructure changes, records the two grants and issues the managed binding.
5. Switch the publishing job to the generated binding only after the owner verifies the
   destination and history are the same. Keep the publisher's prior configuration available
   during rollback review. The authenticated site pipeline uses its own declarations, edge
   verification and mount grants.

## Retry and retain

After an interrupted apply, keep the same operator settings, backend and ledger
reservation, then retry the protected plan. If policy has changed, preview and reapprove
the same immutable binding. An existing untracked bucket, unexpected state address,
unexpected remote drift, or DNS-name collision holds the reservation for owner
reconciliation. Restore the protected state version or complete an explicitly authorized
state handoff before retrying. OpenTofu never imports on ordinary apply. New shared-name
S3 creation in `us-east-1` is denied because an ambiguous same-account S3 create in that
region can modify an existing bucket. An existing origin there can pass owner adoption.

To retain a site, remove the resource from the project declaration and preview and apply
with its recorded logical label. This retires both ledger entries while preserving the
origin, distribution, DNS, publisher history and occupied slots. Stop its publishing job
before retiring it. Owners reconcile an uncertain or retained pair together. The
standalone bucket release command cannot free the origin's slot.
