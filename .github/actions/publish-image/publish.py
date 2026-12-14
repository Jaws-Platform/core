#!/usr/bin/env python3
"""Publish an OCI archive to its enrolled ECR repository and submit to Beacon."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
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


def require_declared(target, project, deployment):
    """Refuse a binding issued for something other than what this run built."""
    for field, declared in (("project", project), ("deployment", deployment)):
        if declared and declared != target[field]:
            raise PublishError(f"The binding names a different {field} from the project declaration.")


def invoke(args, *, input_data=None, missing=None, env=None, timeout=90):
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
    return None if output is None else json.loads(output)


def verify_publisher(target):
    account = target["account"]
    role_name = target["publisher_role"].rsplit("/", 1)[1]
    session = aws(target, "sts", "get-caller-identity")
    if session["Account"] != account or not session["Arn"].startswith(f"arn:aws:sts::{account}:assumed-role/{role_name}/"):
        raise PublishError("AWS credentials do not match the enrolled publisher.")
    result = aws(target, "ecr", "describe-repositories", "--registry-id", account,
                 "--repository-names", target["name"])["repositories"]
    if len(result) != 1 or (result[0].get("registryId"), result[0].get("repositoryUri"),
                            result[0].get("imageTagMutability")) != (account, target["repository"], "IMMUTABLE"):
        raise PublishError("The enrolled ECR repository could not be verified as immutable.")


def observed_digest(target, tag):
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


def publish(target, tag, expected, archive):
    source = "oci-archive:" + str(archive.resolve(strict=True))
    with tempfile.TemporaryDirectory(prefix="jaws-ecr-") as work:
        skopeo = ["skopeo", "--tmpdir", work]
        manifest = invoke([*skopeo, "inspect", "--raw", source])
        if "sha256:" + hashlib.sha256(manifest).hexdigest() != expected:
            raise PublishError("The OCI archive does not contain the expected release manifest.")
        observed = observed_digest(target, tag)
        if observed is not None:
            if observed != expected:
                raise PublishError("The immutable ECR tag is bound to a different digest.")
            return
        token = invoke(["aws", "--region", target["region"], "ecr", "get-login-password"],
                       env={**os.environ, "AWS_IGNORE_CONFIGURED_ENDPOINT_URLS": "true"})
        authfile = str(Path(work) / "auth.json")
        invoke([*skopeo, "login", "--authfile", authfile, "--username", "AWS", "--password-stdin",
                target["host"]], input_data=token)
        try:
            invoke([*skopeo, "copy", "--authfile", authfile, "--all", "--preserve-digests",
                    source, f'docker://{target["repository"]}:{tag}'], timeout=900)
        except (PublishError, subprocess.TimeoutExpired):
            # A competing retry or a lost response can commit the same artifact.
            require_digest(target, tag, expected)
            return
    require_digest(target, tag, expected)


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
        proc = subprocess.run(command, env={**os.environ, "JAWS_BEACON_URL": target["beacon_url"]},
                              stdout=subprocess.PIPE, timeout=30)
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
    parser.add_argument("mode", choices=("binding", "publish", "submit", "publish-submit", "follow"))
    parser.add_argument("--binding", type=Path, help="Reviewed binding JSON. Defaults to JAWS_CI_BINDING.")
    parser.add_argument("--project", help="Declared project the binding must name.")
    parser.add_argument("--deployment", help="Declared deployment the binding must name.")
    parser.add_argument("--archive", type=Path)
    parser.add_argument("--tag")
    parser.add_argument("--digest")
    parser.add_argument("--request-id")
    parser.add_argument("--evidence-digest")
    parser.add_argument("--pipeline", help="Pipeline JSON from jaws core inputs, for a service declared on Contract 0.22.0.")
    parser.add_argument("--release-id", help="Release to follow.")
    args = parser.parse_args()
    try:
        document = args.binding.read_text() if args.binding else os.environ.get("JAWS_CI_BINDING", "")
        target = binding(json.loads(document))
        require_declared(target, args.project, args.deployment)
        if args.mode == "binding":
            output({key: target[key] for key in ("account", "region", "publisher_role")})
            return
        if args.mode == "follow":
            sys.exit(follow(target, args.release_id or ""))
        if not LABEL.fullmatch(args.tag or "") or not DIGEST.fullmatch(args.digest or ""):
            parser.error("Provide an immutable --tag and a build --digest.")
        if args.mode != "submit" and args.archive is None:
            parser.error("Publishing requires an OCI --archive.")
        if args.mode != "publish" and not LABEL.fullmatch(args.request_id or ""):
            parser.error("Submission requires a stable --request-id.")
        if args.evidence_digest and not DIGEST.fullmatch(args.evidence_digest):
            parser.error("--evidence-digest must be a SHA-256 digest.")
        verify_publisher(target)
        if args.mode != "submit":
            publish(target, args.tag, args.digest, args.archive)
        else:
            require_digest(target, args.tag, args.digest)
        values = {"image": f'{target["repository"]}@{args.digest}', "digest": args.digest}
        if args.mode != "publish":
            values["release_id"] = submit(target, args.digest, args)
        output(values)
    except (PublishError, OSError, ValueError, TypeError, KeyError, subprocess.TimeoutExpired) as error:
        # Only PublishError messages are authored here. External output may carry private data.
        detail = str(error) if isinstance(error, PublishError) else type(error).__name__
        parser.exit(1, f"JAWS image publishing failed: {detail}\n")


if __name__ == "__main__":
    main()
