#!/usr/bin/env python3
"""Publish an OCI archive to enrolled ECR, optionally submitting a service release to Beacon."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import subprocess
import sys
import tempfile
import time


LABEL = re.compile(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,127}")
DIGEST = re.compile(r"sha256:[a-f0-9]{64}")
REPOSITORY = re.compile(
    r"(?P<host>(?P<account>[0-9]{12})\.dkr\.ecr\.(?P<region>[a-z0-9-]+)\.amazonaws\.com)"
    r"/(?P<name>[a-z0-9]+(?:[._/-][a-z0-9]+)*)"
)
GATEWAY = re.compile(r"https://[a-z0-9]+\.execute-api\.[a-z0-9-]+\.amazonaws\.com/[A-Za-z0-9_-]{1,128}")


class PublishError(RuntimeError):
    pass


def binding(document):
    fields = {"project", "repository", "publisher_role", "beacon_url", "policy_revision", "deployment"}
    if (not isinstance(document, dict) or document.keys() != fields
            or any(not isinstance(value, str) for value in document.values())):
        raise PublishError("Invalid publishing binding fields.")
    repo = REPOSITORY.fullmatch(document["repository"])
    if not repo or len(repo["name"]) > 256:
        raise PublishError("The binding must name an exact private ECR repository.")
    role = re.fullmatch(r"arn:aws:iam::" + repo["account"] + r":role/[A-Za-z0-9_+=,.@/-]+",
                        document["publisher_role"])
    if not (role and GATEWAY.fullmatch(document["beacon_url"]) and LABEL.fullmatch(document["project"])
            and LABEL.fullmatch(document["policy_revision"]) and LABEL.fullmatch(document["deployment"])):
        raise PublishError("Invalid project, policy revision, publisher role, or Beacon URL.")
    return {**document, **repo.groupdict()}


def distinct_fields(pairs):
    document = dict(pairs)
    if len(document) != len(pairs):
        raise PublishError("Duplicate JSON field.")
    return document


def artifact_binding(document, project, job, resource, platform):
    """Consume two owner-controlled core image apply outputs without a service grant."""
    if not isinstance(document, dict) or set(document) != {"repository", "publisher"}:
        raise PublishError("Supply both image bindings.")
    repo, pub = document["repository"], document["publisher"]
    if (not isinstance(repo, dict) or not isinstance(pub, dict)
            or set(repo) != {"kind", "project", "name", "arn", "uri", "registry"}
            or set(pub) != {"kind", "project", "name", "arn", "github_subject"}
            or any(not isinstance(v, str) for v in (*pub.values(), *repo.values()))
            or not all(LABEL.fullmatch(v or "") for v in (project, job, resource))
            or platform not in ("linux/amd64", "linux/arm64")
            or repo["kind"] != "image-repository" or pub["kind"] != "image-publisher"
            or repo["project"] != project or pub["project"] != project
            or pub["name"] != job or repo["name"] != resource):
        raise PublishError("Invalid project, publisher, repository or platform.")
    match = REPOSITORY.fullmatch(repo["uri"])
    if not match or len(match["name"]) > 256:
        raise PublishError("A private ECR repository is required.")
    account, region, name = match["account"], match["region"], match["name"]
    if ((name != resource and not name.endswith("-" + resource))
            or repo["registry"] != match["host"]
            or repo["arn"] != f"arn:aws:ecr:{region}:{account}:repository/{name}"
            or pub["arn"] != f"arn:aws:iam::{account}:role/jaws-publish-{project}-{job}"):
        raise PublishError("Image bindings disagree on destination or role.")
    subject = re.fullmatch(r"repo:([A-Za-z0-9-]+)(?:@([0-9]+))?/([A-Za-z0-9_.-]+)(?:@([0-9]+))?:environment:([^*?:\r\n]+)",
                           pub["github_subject"])
    if not subject or bool(subject[2]) != bool(subject[4]):
        raise PublishError("Expected a protected GitHub environment subject.")
    if os.environ.get("GITHUB_ACTIONS") == "true":
        if (os.environ.get("GITHUB_REPOSITORY") != f"{subject[1]}/{subject[3]}"
                or subject[2] and (os.environ.get("GITHUB_REPOSITORY_OWNER_ID") != subject[2]
                                   or os.environ.get("GITHUB_REPOSITORY_ID") != subject[4])):
            raise PublishError("The GitHub repository differs from enrollment.")
    return dict(match.groupdict(), project=project, job=job, repository=repo["uri"],
                publisher_role=pub["arn"], platform=platform)


def require_declared(target, project, deployment):
    """Refuse a binding issued for something other than what this run built."""
    for field, declared in (("project", project), ("deployment", deployment)):
        if declared and declared != target[field]:
            raise PublishError(f"The binding names a different {field} from the project declaration.")


def invoke(args, *, input_data=None, missing=None, env=None, timeout=90):
    if args[0] == "skopeo" and env is None:
        env = {k: v for k, v in os.environ.items() if not k.startswith(("AWS_", "ACTIONS_ID_TOKEN_", "JAWS_CI_"))}
    result = subprocess.run(args, input=input_data, env=env, capture_output=True, timeout=timeout)
    if result.returncode:
        if missing and f"({missing})".encode() in result.stderr:
            return None
        tool = Path(args[0]).name
        raise PublishError(f"{tool} request failed ({result.returncode}). Check the enrolled permissions or connectivity.")
    return result.stdout


def aws(target, *args, missing=None):
    output = invoke(["aws", "--region", target["region"], "--no-cli-pager", "--no-cli-auto-prompt",
                     "--output", "json", *args], missing=missing,
                    env={**os.environ, "AWS_IGNORE_CONFIGURED_ENDPOINT_URLS": "true"})
    return None if output is None else json.loads(output, object_pairs_hook=distinct_fields)


def verify_publisher(target):
    account = target["account"]
    role_name = target["publisher_role"].rsplit("/", 1)[1]
    session = aws(target, "sts", "get-caller-identity")
    if (not isinstance(session, dict) or session.get("Account") != account
            or not isinstance(session.get("Arn"), str)
            or not session["Arn"].startswith(f"arn:aws:sts::{account}:assumed-role/{role_name}/")):
        raise PublishError("AWS credentials do not match the enrolled publisher.")
    if "job" in target:
        # Core provisions these private repositories with immutable tags.
        # The publish-only role can read manifests but cannot describe or edit repositories.
        return
    result = aws(target, "ecr", "describe-repositories", "--registry-id", account,
                 "--repository-names", target["name"])["repositories"]
    if len(result) != 1 or (result[0].get("registryId"), result[0].get("repositoryUri"),
                            result[0].get("imageTagMutability")) != (account, target["repository"], "IMMUTABLE"):
        raise PublishError("The enrolled ECR repository could not be verified as immutable.")


def manifest_digest(raw):
    return "sha256:" + hashlib.sha256(raw).hexdigest()


def artifact_digest(target, tag):
    # Do not treat access denial, throttling or an empty response as absence.
    result = aws(target, "ecr", "batch-get-image", "--registry-id", target["account"],
                 "--repository-name", target["name"], "--image-ids", f"imageTag={tag}")
    if not isinstance(result, dict) or not all(isinstance(result.get(k), list) for k in ("images", "failures")):
        raise PublishError("Invalid ECR manifest response.")
    images, failures = result["images"], result["failures"]
    if (images == [] and len(failures) == 1 and failures[0]["failureCode"] == "ImageNotFound"
            and failures[0]["imageId"] == {"imageTag": tag}):
        return None
    if failures != [] or len(images) != 1:
        raise PublishError("ECR did not return an unambiguous image manifest.")
    image = images[0]
    if not isinstance(image, dict) or not isinstance(image.get("imageManifest"), str):
        raise PublishError("Invalid ECR manifest.")
    digest = manifest_digest(image["imageManifest"].encode())
    if (image["registryId"] != target["account"] or image["repositoryName"] != target["name"]
            or image["imageId"]["imageTag"] != tag or image["imageId"]["imageDigest"] != digest):
        raise PublishError("The returned manifest does not match its ECR identity.")
    return digest


def verify_platform(skopeo, source, manifest, platform):
    doc = json.loads(manifest, object_pairs_hook=distinct_fields)
    if (not isinstance(doc, dict) or doc["schemaVersion"] != 2
            or doc["mediaType"] != "application/vnd.oci.image.manifest.v1+json"
            or not isinstance(doc["layers"], list) or not doc["layers"]
            or "subject" in doc or "artifactType" in doc):
        raise PublishError("Provide a single OCI image manifest.")
    for descriptor in [doc["config"], *doc["layers"]]:
        if (not isinstance(descriptor, dict) or not DIGEST.fullmatch(descriptor["digest"])
                or type(descriptor["size"]) is not int or descriptor["size"] <= 0
                or "urls" in descriptor or "data" in descriptor):
            raise PublishError("Expected local OCI blobs with SHA-256 digests.")
    layer_types = {"application/vnd.oci.image.layer.v1.tar" + ext for ext in ("", "+gzip", "+zstd")}
    if (doc["config"]["mediaType"] != "application/vnd.oci.image.config.v1+json"
            or any(layer["mediaType"] not in layer_types for layer in doc["layers"])):
        raise PublishError("Unsupported OCI config or layer type.")
    raw = invoke([*skopeo, "inspect", "--config", "--raw", source], timeout=600)
    config = json.loads(raw, object_pairs_hook=distinct_fields)
    if (doc["config"]["size"] != len(raw) or doc["config"]["digest"] != manifest_digest(raw)
            or f'{config["os"]}/{config["architecture"]}' != platform
            or config["rootfs"]["type"] != "layers" or not isinstance(config["rootfs"]["diff_ids"], list)
            or len(config["rootfs"]["diff_ids"]) != len(doc["layers"])
            or not all(DIGEST.fullmatch(d) for d in config["rootfs"]["diff_ids"])):
        raise PublishError("OCI config digest, layer inventory or platform mismatch.")


def snapshot(archive, work, checksum):
    # Inspect and copy the same private bytes even if the handoff path changes.
    path = Path(work) / "image.tar"
    digest = hashlib.sha256()
    with os.fdopen(os.open(archive, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK), "rb") as src:
        if not stat.S_ISREG(os.fstat(src.fileno()).st_mode):
            raise PublishError("Expected a regular archive file.")
        with path.open("xb") as dest:
            for chunk in iter(lambda: src.read(1 << 20), b""):
                digest.update(chunk)
                dest.write(chunk)
    if digest.hexdigest() != checksum:
        raise PublishError("The archive SHA-256 differs from the build receipt.")
    return path


def observed_digest(target, tag):
    if "job" in target:
        return artifact_digest(target, tag)
    result = aws(target, "ecr", "describe-images", "--registry-id", target["account"],
                 "--repository-name", target["name"], "--image-ids", f"imageTag={tag}",
                 missing="ImageNotFoundException")
    if result is None:
        return None
    images = result["imageDetails"]
    if len(images) != 1:
        raise PublishError("ECR returned an ambiguous image tag.")
    image = images[0]
    observed = image.get("imageDigest", "")
    if (image.get("registryId") != target["account"] or image.get("repositoryName") != target["name"]
            or tag not in image.get("imageTags", ()) or not DIGEST.fullmatch(observed)):
        raise PublishError("ECR returned an image outside the requested repository or tag.")
    return observed


def require_digest(target, tag, expected):
    for attempt in range(5):
        observed = observed_digest(target, tag)
        if observed == expected:
            return
        if observed is not None:
            raise PublishError("The immutable ECR tag is bound to a different digest.")
        if attempt < 4:
            time.sleep(1)
    raise PublishError("The expected digest could not be read back from ECR.")


def publish(target, tag, expected, archive, *, checksum=None, alias=None):
    with tempfile.TemporaryDirectory(prefix="jaws-ecr-") as work:
        standalone = "job" in target
        path = snapshot(archive, work, checksum) if standalone else archive.resolve(strict=True)
        source = "oci-archive:" + str(path)
        skopeo = ["skopeo", "--tmpdir", work]
        manifest = invoke([*skopeo, "inspect", "--raw", source], timeout=600 if standalone else 90)
        if manifest_digest(manifest) != expected:
            raise PublishError("The OCI archive does not contain the expected release manifest.")
        if standalone:
            verify_platform(skopeo, source, manifest, target["platform"])

        # Check the entire pair before the first irreversible write.
        tags = [tag, alias] if alias else [tag]
        missing = []
        for name in tags:
            observed = observed_digest(target, name)
            if observed is None:
                missing.append(name)
            elif observed != expected:
                raise PublishError("The immutable ECR tag is bound to a different digest.")
        if not missing:
            return
        token = invoke(["aws", "--region", target["region"], "ecr", "get-login-password"],
                       env={**os.environ, "AWS_IGNORE_CONFIGURED_ENDPOINT_URLS": "true"})
        authfile = str(Path(work) / "auth.json")
        invoke([*skopeo, "login", "--authfile", authfile, "--username", "AWS", "--password-stdin",
                target["host"]], input_data=token)
        for name in missing:
            try:
                invoke([*skopeo, "copy", "--authfile", authfile, "--all", "--preserve-digests",
                        source, f'docker://{target["repository"]}:{name}'], timeout=900)
            except (PublishError, subprocess.TimeoutExpired):
                # A lost response can still have committed. Only readback decides.
                pass
            require_digest(target, name, expected)
        if alias:
            # Two tag writes are not atomic. Confirm the pair after the last write.
            for name in tags:
                require_digest(target, name, expected)


def submit(target, expected, args):
    command = [os.environ.get("JAWS_BIN", "jaws"), "beacon", "submit", "--project", target["project"], "--request-id", args.request_id,
               "--digest", expected, "--source-repository", target["repository"],
               "--policy-revision", target["policy_revision"], "--deployment", target["deployment"]]
    if args.evidence_digest:
        command.extend(["--evidence-digest", args.evidence_digest])
    with tempfile.TemporaryDirectory(prefix="jaws-pipeline-") as work:
        if args.pipeline:
            written = Path(work) / "pipeline.json"
            written.write_text(args.pipeline, encoding="utf-8")
            command.extend(["--pipeline", str(written)])
        # Core owns API signing and response validation. Its endpoint comes from the enrolled binding.
        # It may submit twice, and waits up to 20 seconds for each answer.
        proc = subprocess.run(command, env={**os.environ, "JAWS_BEACON_URL": target["beacon_url"]},
                              stdout=subprocess.PIPE, timeout=60)
    if proc.returncode:
        raise PublishError("Beacon admission failed. Retry with the same request ID and digest.")
    return json.loads(proc.stdout)["operation_id"]


def follow(target, release):
    """Follow a release until it ends or needs a person. Returns Core's verdict: 0 unless it went wrong."""
    command = [os.environ.get("JAWS_BIN", "jaws"), "beacon", "status", "--project", target["project"],
               "--operation-id", release, "--wait"]
    if summary := os.environ.get("GITHUB_STEP_SUMMARY"):
        command.extend(["--summary", summary])
    return subprocess.run(command, env={**os.environ, "JAWS_BEACON_URL": target["beacon_url"]}).returncode


def output(values):
    if path := os.environ.get("GITHUB_OUTPUT"):
        with open(path, "a", encoding="utf-8") as file:
            for field, value in values.items():
                file.write(f"{field}={value}\n")
    else:
        print(json.dumps(values, sort_keys=True))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("binding", "artifact-binding", "artifact", "publish", "submit", "publish-submit", "follow"))
    parser.add_argument("--binding", type=Path, help="Reviewed binding JSON. Defaults to JAWS_CI_BINDING.")
    parser.add_argument("--project", help="Declared project the binding must name.")
    parser.add_argument("--deployment", help="Declared deployment the binding must name.")
    parser.add_argument("--job", help="Standalone publish-image job name.")
    parser.add_argument("--resource", help="Standalone private repository label.")
    parser.add_argument("--platform", choices=("linux/amd64", "linux/arm64"))
    parser.add_argument("--archive", type=Path)
    parser.add_argument("--tag")
    parser.add_argument("--alias", help="Optional second immutable tag in artifact mode.")
    parser.add_argument("--archive-sha256", help="SHA-256 of the standalone archive from the build.")
    parser.add_argument("--digest")
    parser.add_argument("--request-id")
    parser.add_argument("--evidence-digest")
    parser.add_argument("--pipeline", help="Pipeline JSON from jaws core inputs, for a service declared on Contract 0.22.0.")
    parser.add_argument("--release-id", help="Release to follow.")
    args = parser.parse_args()
    try:
        document = args.binding.read_text() if args.binding else os.environ.get("JAWS_CI_BINDING", "")
        document = json.loads(document, object_pairs_hook=distinct_fields)
        standalone = args.mode in ("artifact", "artifact-binding")
        if standalone:
            if any((args.deployment, args.request_id, args.release_id, args.pipeline, args.evidence_digest)):
                raise PublishError("Artifact publication cannot submit a deployment.")
            if (not LABEL.fullmatch(args.tag or "") or not DIGEST.fullmatch(args.digest or "")
                    or not re.fullmatch("[a-f0-9]{64}", args.archive_sha256 or "")
                    or not args.archive or not stat.S_ISREG(args.archive.lstat().st_mode)
                    or args.alias is not None and (not LABEL.fullmatch(args.alias) or args.alias == args.tag)):
                raise PublishError("Check the artifact archive, hashes and distinct immutable tags.")
            target = artifact_binding(document, args.project, args.job, args.resource, args.platform)
        else:
            if any((args.job, args.resource, args.platform, args.alias, args.archive_sha256)):
                raise PublishError("Job inputs require artifact mode.")
            target = binding(document)
            require_declared(target, args.project, args.deployment)
        if args.mode in ("binding", "artifact-binding"):
            output({key: target[key] for key in ("account", "region", "publisher_role")})
            return
        if args.mode == "follow":
            sys.exit(follow(target, args.release_id or ""))
        if not LABEL.fullmatch(args.tag or "") or not DIGEST.fullmatch(args.digest or ""):
            parser.error("Provide an immutable --tag and a build --digest.")
        if args.mode != "submit" and args.archive is None:
            parser.error("Publishing requires an OCI --archive.")
        if args.mode not in ("publish", "artifact") and not LABEL.fullmatch(args.request_id or ""):
            parser.error("Submission requires a stable --request-id.")
        if args.evidence_digest and not DIGEST.fullmatch(args.evidence_digest):
            parser.error("--evidence-digest must be a SHA-256 digest.")
        verify_publisher(target)
        if standalone:
            publish(target, args.tag, args.digest, args.archive, checksum=args.archive_sha256, alias=args.alias)
        elif args.mode != "submit":
            publish(target, args.tag, args.digest, args.archive)
        else:
            require_digest(target, args.tag, args.digest)
        values = {"image": f'{target["repository"]}@{args.digest}', "digest": args.digest}
        if args.mode not in ("publish", "artifact"):
            values["release_id"] = submit(target, args.digest, args)
        output(values)
    except (PublishError, OSError, ValueError, TypeError, KeyError, IndexError, subprocess.TimeoutExpired) as error:
        # Only PublishError messages are authored here. External output may carry private data.
        detail = str(error) if isinstance(error, PublishError) else type(error).__name__
        parser.exit(1, f"JAWS image publishing failed: {detail}\n")


if __name__ == "__main__":
    main()
