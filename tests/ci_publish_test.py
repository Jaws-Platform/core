import argparse
import hashlib
import importlib.util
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
            seen["command"] = command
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


if __name__ == "__main__":
    unittest.main()
