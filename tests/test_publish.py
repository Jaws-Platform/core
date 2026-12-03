from pathlib import Path
import shutil
import signal
import subprocess
import sys
import tempfile
import unittest

CORE = Path(__file__).resolve().parents[1]
EXAMPLES = CORE / "vendor/contract/examples"


class LocalPublishTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.target = self.root / "served"
        self.target.mkdir()
        self.index = self.target / "index.html"
        self.index.write_bytes(b"old page")
        self.notes = self.target / "notes.txt"
        self.notes.write_bytes(b"operator\x00notes\n")
        self.artifact = shutil.copytree(CORE / "examples/docs-site/artifact", self.root / "build")
        self.plan = self.root / "plan.json"

    def cli(self, command, *extra, driver=None):
        prefix = ["-m", "jaws_core"] if driver is None else ["-c", driver]
        return subprocess.run([
            sys.executable, *prefix, command, "--platform", str(EXAMPLES / "platform/platform.hcl"),
            "--project", str(EXAMPLES / "projects/docs.hcl"), "--repository", "example-org/product-docs",
            "--deployment", "publish", "--artifact", str(self.artifact),
            "--target", str(self.target), "--plan", str(self.plan), *extra,
        ], cwd=CORE, capture_output=True, text=True)

    def ok(self, command, *extra):
        result = self.cli(command, *extra)
        self.assertEqual(result.returncode, 0, result.stderr)
        return result.stdout

    def test_publish_verify_repreview_and_owned_removal(self):
        self.assertIn("overwrite\tindex.html", self.ok("preview"))
        self.index.chmod(0o600)
        self.ok("publish")
        self.assertEqual(self.index.stat().st_mode & 0o777, 0o600)
        for file in ("index.html", "assets/site.css"):
            self.assertEqual((self.target / file).read_bytes(), (self.artifact / "site" / file).read_bytes())
        self.plan = self.root / "next.json"
        self.assertEqual(self.ok("preview").splitlines()[1:],
                         ["unchanged\tassets/site.css", "unchanged\tindex.html", "retain\tnotes.txt"])
        (self.artifact / "site/index.html").unlink()
        self.plan = self.root / "removal.json"
        self.assertIn("remove\tindex.html", self.ok("preview"))
        self.ok("publish")
        self.assertFalse(self.index.exists())
        self.assertEqual(self.notes.read_bytes(), b"operator\x00notes\n")

    def test_stale_preview_rejects_before_first_write(self):
        self.ok("preview")
        self.index.write_bytes(b"edited after preview")
        for flags in ([], ["--resume"]):
            result = self.cli("publish", *flags)
            self.assertEqual(result.returncode, 2)
            self.assertIn("target changed at 'index.html'", result.stderr)
            self.assertFalse((self.target / "assets").exists())
            self.assertEqual(self.index.read_bytes(), b"edited after preview")
            self.assertEqual(self.notes.read_bytes(), b"operator\x00notes\n")

    def test_real_process_interruption_then_resume(self):
        self.ok("preview")
        # Kill the CLI immediately after the first real atomic replacement.
        driver = """
import os, signal
from unittest.mock import patch
from jaws_core.__main__ import main
replace = os.replace
def replace_then_stop(*args, **kwargs):
    replace(*args, **kwargs)
    os.kill(os.getpid(), signal.SIGKILL)
with patch("jaws_core.publish.os.replace", replace_then_stop):
    raise SystemExit(main())
"""
        self.assertEqual(self.cli("publish", driver=driver).returncode, -signal.SIGKILL)
        css = self.target / "assets/site.css"
        self.assertEqual(css.read_bytes(), (self.artifact / "site/assets/site.css").read_bytes())
        inode = css.stat().st_ino
        self.assertEqual(self.index.read_bytes(), b"old page")
        self.assertIn("1 file(s) changed", self.ok("publish", "--resume"))
        self.assertEqual(css.stat().st_ino, inode)
        self.assertEqual(self.index.read_bytes(), (self.artifact / "site/index.html").read_bytes())
        self.assertIn("0 file(s) changed", self.ok("publish", "--resume"))
        self.assertEqual(self.notes.read_bytes(), b"operator\x00notes\n")

    def test_plan_cannot_be_applied_to_another_directory(self):
        self.ok("preview")
        copy = self.root / "copy"
        shutil.copytree(self.target, copy)
        self.target = copy
        result = self.cli("publish")
        self.assertEqual(result.returncode, 2)
        self.assertIn("plan does not match", result.stderr)
        self.assertEqual((copy / "index.html").read_bytes(), b"old page")

    def test_unowned_artifact_blocks_plan(self):
        (self.artifact / "site/notes.txt").write_text("wrong owner")
        result = self.cli("preview")
        self.assertEqual(result.returncode, 1)
        self.assertIn("conflict\tnotes.txt", result.stdout)
        self.assertFalse(self.plan.exists())
        self.assertEqual(self.notes.read_bytes(), b"operator\x00notes\n")

    def test_rejects_changed_build_and_symlink_target_entry(self):
        self.ok("preview")
        (self.artifact / "site/index.html").write_text("different build")
        self.assertIn("artifact changed at 'index.html'", self.cli("publish").stderr)
        self.index.unlink()
        self.index.symlink_to(self.notes)
        self.plan = self.root / "other.json"
        self.assertEqual(self.cli("preview").returncode, 2)
        self.assertFalse(self.plan.exists())
        self.assertEqual(self.notes.read_bytes(), b"operator\x00notes\n")
