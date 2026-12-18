# Run service releases through a pipeline

From Contract 0.22.0 a service writes out its pipeline, and Beacon takes each release through it: deploy, check, approval, healthy period, and back to the previous image when something fails. This page is for the platform owner. Projects read [Release a container service from CI](container-release.md).

**You need a Beacon newer than v0.13.0 and a Worker newer than v0.11.0.** Earlier ones do not run pipelines. To approve from your own machine, or to let GitHub's runners follow a release, you also need a Release Tooling newer than v0.6.1, which opens those routes on the public API. [What Beacon does with a release](https://github.com/Jaws-Platform/beacon/blob/main/docs/releases.md) · [What the Worker checks for itself](https://github.com/Jaws-Platform/worker/blob/main/docs/releases.md)

## Enroll a deployment

Your platform files already hold the template, the accounts, the region and the approvers. Write what is left, the targets, in a private file:

```json
{"catalog-api": {"release": {
  "dev": {
    "role": "role/catalog-release",
    "instance": "i-22222222222222222",
    "repository": "catalog-api",
    "deploy_seconds": 600,
    "observe": {"name": "catalog-observe", "version": "3", "sha256": "SHA256_OF_THE_DOCUMENT"},
    "apply": {"name": "catalog-apply", "version": "3", "sha256": "SHA256_OF_THE_DOCUMENT"},
    "check": {"name": "catalog-check", "version": "2", "sha256": "SHA256_OF_THE_DOCUMENT"}
  },
  "prod": {}
}}}
```

`prod` has the same members, without `check`: only the first stage can run one. `repository` is the repository's name in the stage's own account. `deploy_seconds` is how long the host may take to settle, so allow for its longest graceful stop. Each document is the host adapter's SSM document, with the SHA-256 that AWS reports for that version.

```sh
jaws core enrollment --platform "$OWNER" --targets targets.json > enrollment.json
```

For each deployment, the output has two parts:

| Member | Goes to |
| --- | --- |
| `beacon` | The deployment's entry in `BEACON_RELEASES`. Add `worker_arn`, the published version of the Worker that has the configuration below |
| `worker_enrollment` | `JAWS_RELEASE_ENROLLMENT` of the Worker. Use the string as it is: Beacon's digest covers its exact bytes |

The command contacts nothing. Its output holds no secret, but it names accounts and hosts, so keep it in your private repository. A changed target changes the digest, and Beacon then holds an open release. Finish or cancel it first.

Give the project its copy of the template with `jaws core template --platform "$OWNER" --project catalog-api`.

## Make an approver's key

```sh
(umask 077 && openssl genpkey -algorithm ed25519 -out approver.pem)
printf 'ed25519:%s\n' "$(openssl pkey -in approver.pem -pubout -outform DER | tail -c 32 | base64)"
```

The second command prints the `public_key` of an `approver` in your platform files. This needs OpenSSL, for example from Homebrew. The LibreSSL that macOS brings may not know this kind of key.

Keep the private key in that file, or in the macOS keychain. For the keychain, copy the key's 32 bytes and paste them when `security` asks for the password:

```sh
openssl pkey -in approver.pem -outform DER | tail -c 32 | base64 | pbcopy
security add-generic-password -a "$USER" -s catalog-approver -w
pbcopy < /dev/null
```

The last command clears the clipboard. Then keep `approver.pem` somewhere safe and offline, or delete it: either copy can approve releases.

## Approve a release

Run `jaws configure` once with your Beacon API's address and an AWS profile whose role has the Beacon roles `reader` and `issuer`. Or set `JAWS_BEACON_URL` and `AWS_PROFILE`. [Profiles and which value wins](../README.md#configure-beacon-access)

```sh
jaws beacon approve --project catalog-api --operation-id "$RELEASE" --keychain catalog-approver
```

```text
catalog-api release 4f0c0000-0000-4000-8000-000000000001: waiting
image sha256:bbbb...

STAGE  STATE    STEPS
dev    passed   deploy, check image
prod   waiting  [approval platform-owner], deploy, healthy for 5m

prod: sha256:aaaa...
   -> sha256:bbbb...
  approval by platform-owner, then deploy, healthy for 5m
  The deploy may begin until 15 December 2026 09:00 UTC. If it fails, the stage may go back to the first image.

Approve this release for prod? [y/N]
```

Your key signs exactly what is shown, on your machine, and only after you answer `y`. Use `--key-file approver.pem` for a key in a file. `--expires-in` is how long the deploy may wait to begin, 24 hours unless you say otherwise.

Beacon cannot check a signature. The Worker does, before it deploys. If you signed with another key, the release waits again and says so. Once the command says `Beacon has the approval`, the deploy can begin.

## Follow, cancel and retry

```sh
jaws beacon status --project catalog-api --operation-id "$RELEASE"
jaws beacon status --project catalog-api --operation-id "$RELEASE" --wait
jaws beacon cancel --project catalog-api --operation-id "$RELEASE"
jaws beacon retry  --project catalog-api --operation-id "$RELEASE"
```

`status` shows the stages, with the current step in brackets, and says why a release waits, is held or ended. `--wait` follows it until it ends or needs a person, and exits with 1 when it failed, was held, was cancelled or was replaced by a newer one. `--json` prints Beacon's whole answer.

A **held** release needs you. `status` says what `retry` and `cancel` would do. Cancelling a held release closes it and leaves the host as it is, so read what the host last answered first.

A deployment has one open release. A new one takes the place of a release that waits for its approval, and is refused while another runs or is held.
