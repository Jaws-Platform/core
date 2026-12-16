import argparse
import hashlib
import importlib.util
import json
import tempfile
from pathlib import Path
import subprocess
import unittest
from unittest.mock import patch


SCRIPT = Path(__file__).resolve().parents[1] / ".github" / "actions" / "publish-image" / "publish.py"
SPEC = importlib.util.spec_from_file_location("publish_image", SCRIPT)
publish_image = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(publish_image)


class PublishTest(unittest.TestCase):
    def setUp(self):
        self.archive = SCRIPT
        self.manifest = b'{"schemaVersion":2}'
        self.digest = "sha256:" + hashlib.sha256(self.manifest).hexdigest()
        self.target = publish_image.binding({
            "project": "weather", "deployment": "service", "policy_revision": "review-1",
            "publisher_role": "arn:aws:iam::111111111111:role/weather-ci",
            "repository": "111111111111.dkr.ecr.us-east-1.amazonaws.com/weather/api",
            "beacon_url": "https://abc123.execute-api.us-east-1.amazonaws.com/control",
        })
        self.commands = []

    def invoke(self, args, **kwargs):
        self.commands.append(args)
        if "inspect" in args:
            return self.manifest
        if "get-login-password" in args:
            return b"fixture-token"
        if "login" in args:
            self.assertEqual(kwargs["input_data"], b"fixture-token")
        if "copy" in args:
            self.assertTrue({"--all", "--preserve-digests"} <= set(args))
            self.assertEqual(args[-1], "docker://" + self.target["repository"] + ":candidate")
        return b""

    def test_publishes_and_verifies_exact_digest(self):
        with patch.object(publish_image, "invoke", self.invoke), patch.object(
            publish_image, "observed_digest", side_effect=[None, self.digest]
        ):
            publish_image.publish(self.target, "candidate", self.digest, self.archive)
        self.assertTrue(any("copy" in args for args in self.commands))

    def test_refuses_a_binding_for_another_declaration(self):
        publish_image.require_declared(self.target, "weather", "service")
        publish_image.require_declared(self.target, None, "")
        for project, deployment, field in (("climate", "service", "project"), ("weather", "release", "deployment")):
            with self.assertRaisesRegex(publish_image.PublishError, f"different {field}"):
                publish_image.require_declared(self.target, project, deployment)

    def test_resumes_same_immutable_tag_without_copy(self):
        with patch.object(publish_image, "invoke", self.invoke), patch.object(
            publish_image, "observed_digest", return_value=self.digest
        ):
            publish_image.publish(self.target, "candidate", self.digest, self.archive)
        self.assertEqual(len(self.commands), 1)

    def test_holds_conflicting_immutable_tag(self):
        with patch.object(publish_image, "invoke", self.invoke), patch.object(
            publish_image, "observed_digest", return_value="sha256:" + "a" * 64
        ), self.assertRaisesRegex(publish_image.PublishError, "different digest"):
            publish_image.publish(self.target, "candidate", self.digest, self.archive)
        self.assertEqual(len(self.commands), 1)

    def test_reconciles_lost_copy_response(self):
        def lost(args, **kwargs):
            result = self.invoke(args, **kwargs)
            if "copy" in args:
                raise publish_image.PublishError("transient")
            return result

        with patch.object(publish_image, "invoke", lost), patch.object(
            publish_image, "observed_digest", side_effect=[None, self.digest]
        ):
            publish_image.publish(self.target, "candidate", self.digest, self.archive)

    def test_timed_out_copy_can_have_committed_the_same_digest(self):
        def timed_out(args, **kwargs):
            result = self.invoke(args, **kwargs)
            if "copy" in args:
                raise subprocess.TimeoutExpired(args[0], kwargs["timeout"])
            return result

        with patch.object(publish_image, "invoke", timed_out), patch.object(
            publish_image, "observed_digest", side_effect=[None, self.digest]
        ):
            publish_image.publish(self.target, "candidate", self.digest, self.archive)

    def test_wrong_account_stops_before_registry_lookup(self):
        caller = {"Account": "222222222222", "Arn": "arn:aws:sts::222222222222:assumed-role/weather-ci/run"}
        with patch.object(publish_image, "aws", return_value=caller) as aws, self.assertRaisesRegex(
            publish_image.PublishError, "enrolled publisher"
        ):
            publish_image.verify_publisher(self.target)
        aws.assert_called_once_with(self.target, "sts", "get-caller-identity")

    def submitted(self, pipeline):
        """Submit, and return the command and the pipeline file it named."""
        seen = {}

        def run(command, **kwargs):
            seen["command"], seen["timeout"] = command, kwargs["timeout"]
            if "--pipeline" in command:
                seen["pipeline"] = Path(command[command.index("--pipeline") + 1]).read_text()
            return subprocess.CompletedProcess(command, 0, stdout=b'{"operation_id": "r-1"}')

        args = argparse.Namespace(request_id="ci-1", evidence_digest=None, pipeline=pipeline)
        with patch.object(publish_image.subprocess, "run", run):
            self.assertEqual(publish_image.submit(self.target, self.digest, args), "r-1")
        return seen

    def test_submits_the_pipeline_as_written(self):
        written = '{"pipeline":"p","stage":[{"name":"dev"}]}'
        seen = self.submitted(written)
        self.assertEqual(seen["pipeline"], written)
        self.assertFalse(Path(seen["command"][seen["command"].index("--pipeline") + 1]).exists())
        self.assertNotIn("--pipeline", self.submitted("")["command"])

    def test_gives_the_command_time_to_submit_twice(self):
        # Core waits 20 seconds for an answer, pauses for 2 and may submit once more.
        self.assertGreater(self.submitted("")["timeout"], 2 * 20 + 2)

    def test_follows_a_release_with_its_verdict(self):
        for code in (0, 1, 2):
            calls = []

            def run(command, **kwargs):
                calls.append((command, kwargs["env"]["JAWS_BEACON_URL"]))
                return subprocess.CompletedProcess(command, code)

            with patch.object(publish_image.subprocess, "run", run), patch.dict(
                publish_image.os.environ, {"GITHUB_STEP_SUMMARY": "/tmp/summary"}
            ):
                self.assertEqual(publish_image.follow(self.target, "10000000-0000-4000-8000-000000000001"), code)
            self.assertEqual(calls, [(["jaws", "beacon", "status", "--project", "weather", "--operation-id",
                                       "10000000-0000-4000-8000-000000000001", "--wait", "--summary", "/tmp/summary"],
                                      self.target["beacon_url"])])


class ArtifactTest(unittest.TestCase):
    def setUp(self):
        self.host = "111111111111.dkr.ecr.us-east-1.amazonaws.com"
        self.repo = dict(kind="image-repository", name="builds", project="weather",
                         arn="arn:aws:ecr:us-east-1:111111111111:repository/dev-builds",
                         registry=self.host, uri=self.host + "/dev-builds")
        self.publisher = dict(kind="image-publisher", name="push", project="weather",
                              arn="arn:aws:iam::111111111111:role/jaws-publish-weather-push",
                              github_subject="repo:org@12/weather@34:environment:publish")
        self.doc = dict(repository=self.repo, publisher=self.publisher)
        self.scope = ("weather", "push", "builds", "linux/amd64")
        env = dict(GITHUB_ACTIONS="true", GITHUB_REPOSITORY="org/weather",
                   GITHUB_REPOSITORY_OWNER_ID="12", GITHUB_REPOSITORY_ID="34")
        context = patch.dict(publish_image.os.environ, env)
        context.start()
        self.addCleanup(context.stop)
        self.target = publish_image.artifact_binding(self.doc, *self.scope)
        self.raw = '{"schemaVersion":2}'
        self.pin = publish_image.manifest_digest(self.raw.encode())

    def test_scoped_to_both_owner_outputs(self):
        self.assertEqual(self.target["name"], "dev-builds")
        for key, field, value in [
            ("repository", "kind", "image-publisher"), ("repository", "registry", "public.ecr.aws"),
            ("repository", "uri", self.host + "/other"), ("repository", "name", "foreign"),
            ("publisher", "project", "other"), ("publisher", "name", "release"),
            ("publisher", "arn", self.publisher["arn"].replace("111111111111", "222222222222")),
            ("publisher", "github_subject", "repo:org@12/weather@99:environment:publish"),
            ("publisher", "github_subject", "repo:org/weather:environment:*"),
            ("publisher", "github_subject", "repo:org@12/weather:environment:publish"),
        ]:
            doc = {**self.doc, key: {**self.doc[key], field: value}}
            with self.subTest(field=field), self.assertRaises(publish_image.PublishError):
                publish_image.artifact_binding(doc, *self.scope)
        with self.assertRaises(publish_image.PublishError):
            publish_image.binding(self.doc)
        with self.assertRaises(publish_image.PublishError):
            publish_image.distinct_fields([("publisher", {}), ("publisher", self.publisher)])

    def test_physical_name_must_match_the_resource(self):
        wrong = dict(self.repo, uri=self.host + "/other", arn=self.repo["arn"].replace("dev-builds", "other"))
        with self.assertRaises(publish_image.PublishError):
            publish_image.artifact_binding(dict(self.doc, repository=wrong), *self.scope)

    def test_conflict_precedes_login_and_partial_retry_copies_only_missing_tag(self):
        def run(observed, copies, error=False):
            with patch.object(publish_image, "verify_platform"), patch.object(
                publish_image, "invoke", return_value=self.raw.encode()
            ) as invoke, patch.object(publish_image, "observed_digest", side_effect=observed):
                def push():
                    publish_image.publish(self.target, "v1", self.pin, SCRIPT, alias="source",
                                          checksum=hashlib.sha256(SCRIPT.read_bytes()).hexdigest())
                if error:
                    with self.assertRaises(publish_image.PublishError):
                        push()
                else:
                    push()
                commands = [call.args[0] for call in invoke.call_args_list]
                self.assertEqual([c[-1].split(":")[-1] for c in commands if "copy" in c], copies)
                self.assertEqual(any("login" in c for c in commands), bool(copies))

        foreign = "sha256:" + "b" * 64
        run([None, foreign], [], True)
        run([self.pin, self.pin], [])
        run([self.pin, None, self.pin, self.pin, self.pin], ["source"])
        run([None, self.pin, self.pin, self.pin, foreign], ["v1"], True)
        run([None, None, foreign], ["v1"], True)

    def test_archive_snapshot_resists_path_replacement(self):
        with tempfile.TemporaryDirectory() as tmp:
            archive = Path(tmp) / "input"
            archive.write_bytes(b"first")
            expected = hashlib.sha256(b"first").hexdigest()
            frozen = publish_image.snapshot(archive, tmp, expected)
            archive.write_bytes(b"second")
            self.assertEqual(frozen.read_bytes(), b"first")
            link = Path(tmp) / "link"
            link.symlink_to(archive)
            with self.assertRaises(OSError):
                publish_image.snapshot(link, tmp, expected)
            with tempfile.TemporaryDirectory() as other, self.assertRaises(publish_image.PublishError):
                publish_image.snapshot(archive, other, expected)

    def test_exact_tag_and_manifest_readback(self):
        result = dict(imageId=dict(imageTag="v1", imageDigest=self.pin),
                      imageManifest=self.raw, registryId="111111111111", repositoryName="dev-builds")
        with patch.object(publish_image, "aws", return_value=dict(images=[result], failures=[])) as call:
            self.assertEqual(publish_image.observed_digest(self.target, "v1"), self.pin)
            call.assert_called_once_with(self.target, "ecr", "batch-get-image", "--registry-id", "111111111111",
                                         "--repository-name", "dev-builds", "--image-ids", "imageTag=v1")
            for key in ("imageManifest", "registryId", "repositoryName"):
                with self.subTest(key=key), self.assertRaises(publish_image.PublishError):
                    call.return_value = dict(images=[dict(result, **{key:"different"})], failures=[])
                    publish_image.observed_digest(self.target, "v1")

    def test_only_explicit_missing_tag_permits_a_copy(self):
        for code, tag in (("AccessDenied", "v1"), ("ImageNotFound", "v2"), ("ImageNotFound", "v1")):
            response = dict(images=[], failures=[dict(failureCode=code, imageId=dict(imageTag=tag))])
            with patch.object(publish_image, "aws", return_value=response):
                if code == "ImageNotFound" and tag == "v1":
                    self.assertIsNone(publish_image.artifact_digest(self.target, "v1"))
                else:
                    with self.assertRaises(publish_image.PublishError):
                        publish_image.artifact_digest(self.target, "v1")

    def test_no_service_permissions_or_submission(self):
        args = ["publish.py", "artifact", "--project", "weather", "--job", "push", "--resource", "builds",
                "--platform", "linux/amd64", "--tag", "v1", "--digest", self.pin, "--archive", str(SCRIPT),
                "--archive-sha256", "b" * 64]
        session = dict(Account="111111111111", Arn="arn:aws:sts::111111111111:assumed-role/jaws-publish-weather-push/run")
        with patch.object(publish_image.sys, "argv", args), patch.dict(
            publish_image.os.environ, JAWS_CI_BINDING=json.dumps(self.doc)
        ), patch.object(publish_image, "aws", return_value=session) as aws, patch.object(
            publish_image, "publish"
        ) as push, patch.object(publish_image, "submit") as submit, patch.object(publish_image, "output") as output:
            publish_image.main()
            aws.assert_called_once_with(self.target, "sts", "get-caller-identity")
            push.assert_called_once_with(self.target, "v1", self.pin, SCRIPT, checksum="b" * 64, alias=None)
            submit.assert_not_called()
            output.assert_called_once_with(dict(image=self.repo["uri"] + "@" + self.pin, digest=self.pin))

    def test_platform_must_match_the_hashed_config(self):
        raw = json.dumps(dict(os="linux", architecture="amd64",
                              rootfs=dict(type="layers", diff_ids=[self.pin]))).encode()
        layer = dict(mediaType="application/vnd.oci.image.layer.v1.tar", digest=self.pin, size=12)
        doc = dict(schemaVersion=2, mediaType="application/vnd.oci.image.manifest.v1+json",
                   config=dict(mediaType="application/vnd.oci.image.config.v1+json", size=len(raw),
                               digest=publish_image.manifest_digest(raw)), layers=[layer])
        with patch.object(publish_image, "invoke", return_value=raw):
            publish_image.verify_platform([], "oci", json.dumps(doc), "linux/amd64")
            with self.assertRaises(publish_image.PublishError):
                publish_image.verify_platform([], "oci", json.dumps(doc), "linux/arm64")
            for patch_layer in (dict(size=0), dict(urls=["https://example.invalid"]),
                                dict(mediaType="foreign"), dict(digest="invalid")):
                with self.subTest(change=patch_layer), self.assertRaises(publish_image.PublishError):
                    changed = dict(doc, layers=[dict(layer, **patch_layer)])
                    publish_image.verify_platform([], "oci", json.dumps(changed), "linux/amd64")
            doc["config"]["digest"] = self.pin
            with self.assertRaises(publish_image.PublishError):
                publish_image.verify_platform([], "oci", json.dumps(doc), "linux/amd64")


if __name__ == "__main__":
    unittest.main()
