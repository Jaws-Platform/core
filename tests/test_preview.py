import hashlib
import json
from pathlib import Path
import shutil
import subprocess
import sys
from tempfile import TemporaryDirectory
import unittest


CORE = Path(__file__).resolve().parents[1]
EXAMPLE = CORE / "examples" / "docs-site"
REPOSITORY = "example-org/product-docs"
CONTRACT_EXAMPLES = CORE / "vendor" / "contract" / "examples"
ACTIONS = {"add", "overwrite", "unchanged", "remove", "retain", "conflict"}


class SitePreviewTest(unittest.TestCase):
    def setUp(self):
        workspace = TemporaryDirectory()
        self.addCleanup(workspace.cleanup)
        self.root = Path(workspace.name)
        self.artifact = shutil.copytree(EXAMPLE / "artifact", self.root / "artifact")
        self.inventory = Path(shutil.copy(EXAMPLE / "inventory.json", self.root))
        self.platform = shutil.copytree(CONTRACT_EXAMPLES / "platform", self.root / "platform") / "platform.hcl"
        self.project = Path(shutil.copy(CONTRACT_EXAMPLES / "projects" / "docs.hcl", self.root))

    def preview(self, *, repository=REPOSITORY, project=None):
        return subprocess.run(
            [
                sys.executable, "-m", "jaws_core", "preview",
                "--platform", str(self.platform),
                "--project", str(project or self.project),
                "--deployment", "publish",
                "--artifact", str(self.artifact),
                "--inventory", str(self.inventory),
                "--repository", repository,
            ],
            cwd=CORE, capture_output=True, text=True, check=False,
        )

    def input_bytes(self):
        return {
            path.relative_to(self.root): path.read_bytes()
            for path in self.root.rglob("*") if path.is_file()
        }

    def write_inventory(self, inventory):
        self.inventory.write_text(json.dumps(inventory), encoding="utf-8")

    def test_preview_is_deterministic_and_read_only(self):
        inputs_before = self.input_bytes()
        first = self.preview()
        second = self.preview()
        self.assertEqual(first.returncode, 0, first.stderr)
        self.assertEqual(second.returncode, 0, second.stderr)
        self.assertEqual(first.stdout, second.stdout)
        self.assertEqual(self.input_bytes(), inputs_before)
        rows = [
            line for line in first.stdout.splitlines()
            if line.partition("\t")[0] in ACTIONS
        ]
        self.assertEqual(rows, [
            "add\tassets/site.css",
            "overwrite\tindex.html",
            "retain\tretained/notes.txt",
        ])

    def test_missing_owned_file_and_unchanged_file(self):
        inventory = json.loads(self.inventory.read_text())
        inventory["files"]["assets/site.css"] = hashlib.sha256(
            (self.artifact / "site/assets/site.css").read_bytes()
        ).hexdigest()
        self.write_inventory(inventory)
        (self.artifact / "site/index.html").unlink()
        result = self.preview()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("remove\tindex.html", result.stdout.splitlines())
        self.assertIn("unchanged\tassets/site.css", result.stdout.splitlines())

    def test_build_cannot_overwrite_retained_content(self):
        protected = self.artifact / "site" / "retained" / "notes.txt"
        protected.parent.mkdir()
        protected.write_text("This file came from the site build.\n", encoding="utf-8")
        inputs_before = self.input_bytes()
        result = self.preview()
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("conflict\tretained/notes.txt", result.stdout.splitlines())
        self.assertEqual(self.input_bytes(), inputs_before)

    def test_a_new_unlisted_build_file_is_also_protected(self):
        (self.artifact / "site" / "unlisted.html").write_text(
            "<title>Unlisted</title>", encoding="utf-8"
        )
        result = self.preview()
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("conflict\tunlisted.html", result.stdout.splitlines())

    def test_project_cannot_retarget_publication(self):
        original = self.project.read_text()
        self.assertIn('directory = "site"', original)
        self.project.write_text(original.replace('directory = "site"', 'directory = "site", site = "other"'))
        result = self.preview()
        self.assertEqual(result.returncode, 2)
        self.assertIn("deployment.publish.inputs.site", result.stderr)

    def test_calling_repository_must_match_enrollment(self):
        result = self.preview(repository="example/another-site")
        self.assertEqual(result.returncode, 2)
        self.assertIn("repository", result.stderr.lower())

    def test_known_pipeline_needs_an_onboarding_grant(self):
        onboarding = self.platform.parent / "registries" / "onboarding.hcl"
        platform = onboarding.read_text(encoding="utf-8")
        self.assertIn('pipelines    = ["public-site"]', platform)
        onboarding.write_text(
            platform.replace('pipelines    = ["public-site"]', "pipelines    = []", 1),
            encoding="utf-8",
        )
        result = self.preview()
        self.assertEqual(result.returncode, 2)
        self.assertIn("deployment.publish.uses", result.stderr)

    def test_artifact_symlinks_are_rejected(self):
        outside = self.root / "outside.txt"
        outside.write_text("Outside the submitted artifact.\n", encoding="utf-8")
        (self.artifact / "site" / "link.txt").symlink_to(outside)
        result = self.preview()
        self.assertEqual(result.returncode, 2)
        self.assertIn("link.txt", result.stderr)

    def test_inventory_must_belong_to_the_enrolled_destination(self):
        inventory = json.loads(self.inventory.read_text(encoding="utf-8"))
        inventory["destination"] = "another-site"
        self.write_inventory(inventory)
        result = self.preview()
        self.assertEqual(result.returncode, 2)
        self.assertIn("destination", result.stderr.lower())

    def test_duplicate_project_keys_are_not_silently_replaced(self):
        with self.project.open("a", encoding="utf-8") as project:
            project.write('\nproject = "docs"\n')
        result = self.preview()
        self.assertEqual(result.returncode, 2)
        self.assertIn("duplicate", result.stderr.lower())

    def test_unusable_inventory_checksum_is_rejected(self):
        inventory = json.loads(self.inventory.read_text(encoding="utf-8"))
        inventory["files"]["index.html"] = "unknown"
        self.write_inventory(inventory)
        result = self.preview()
        self.assertEqual(result.returncode, 2)
        self.assertIn("index.html", result.stderr)


if __name__ == "__main__":
    unittest.main()
