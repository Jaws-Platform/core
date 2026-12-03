from pathlib import Path
import shutil
from tempfile import TemporaryDirectory
import unittest

from jaws_core.config import check_platform, check_project, read_declaration, resolve_site


EXAMPLES = Path(__file__).resolve().parents[1] / "vendor" / "contract" / "examples"
HUB_DIR = EXAMPLES / "platform"


class HclContractTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.hub = read_declaration(HUB_DIR / "platform.hcl", "platform")
        check_platform(cls.hub)

    def project(self, name):
        return read_declaration(EXAMPLES / "projects" / (name + ".hcl"), "project")

    def modified(self, document, old, new):
        self.assertIn(old, document.source)
        with TemporaryDirectory() as tmp:
            path = Path(tmp) / "changed.hcl"
            path.write_text(document.source.replace(old, new, 1))
            return read_declaration(path, "project")

    def test_all_contract_projects_have_valid_matching_declarations(self):
        checked = {}
        for path in (EXAMPLES / "projects").glob("*.hcl"):
            doc = self.project(path.stem)
            self.assertEqual(path.stem, doc.data["project"])
            checked[path.stem] = check_project(self.hub, doc)
        self.assertEqual(checked.keys(), self.hub.data["onboarding"].keys())
        self.assertEqual(checked["forecast"]["train"], ("job", "model-training"))
        self.assertEqual(checked["forecast"]["release"], ("deployment", "api-release"))

    def test_onboarded_archive_can_have_no_operations(self):
        archive = self.modified(self.project("docs"), self.project("docs").source,
                                'contract_version = "0.3.0"\nproject = "docs"\n')
        self.assertEqual(check_project(self.hub, archive), {})

    def test_release_retarget_fixture_is_rejected(self):
        project = read_declaration(EXAMPLES / "rejected" / "retarget.hcl", "project")
        with self.assertRaisesRegex(ValueError, r"deployment\.publish\.inputs\.site"):
            check_project(self.hub, project)

    def test_internal_site_cannot_use_public_site_previewer(self):
        with self.assertRaisesRegex(ValueError, "design-only"):
            resolve_site(self.hub, self.project("handbook"), "publish", "example-org/staff-handbook")

    def copy_platform(self, tmp):
        root = Path(tmp)
        shutil.copytree(HUB_DIR / "registries", root / "registries")
        return Path(shutil.copy(HUB_DIR / "platform.hcl", root))

    def test_registry_errors_name_the_source_file_and_field(self):
        cases = [
            ("onboarding", '["staff-site"]', '["public-site"]', r"onboarding\.handbook\.site: .*audience"),
            ("onboarding", 'site         = "staff-handbook"', 'site         = "missing"', r"unknown site"),
            ("onboarding", 'dev = "development"', 'dev = "missing"', r"environments\.dev: unknown account"),
            ("accounts", "222222222222", "111111111111", r"account ID already registered"),
            ("sites", 'site "staff-handbook"', 'site "product-docs"', r"duplicate block label"),
            ("profiles", 'profile "gpu-small"', 'site "gpu-small"', r"only profile blocks"),
        ]
        for name, old, new, message in cases:
            with self.subTest(name=name, old=old), TemporaryDirectory() as tmp:
                platform = self.copy_platform(tmp)
                path = platform.parent / "registries" / (name + ".hcl")
                source = path.read_text()
                self.assertIn(old, source)
                path.write_text(source.replace(old, new, 1))
                with self.assertRaisesRegex(ValueError, name + r"\.hcl:\d+: .*" + message):
                    check_platform(read_declaration(platform, "platform"))

    def test_declared_registries_have_one_local_source(self):
        with TemporaryDirectory() as tmp:
            platform = self.copy_platform(tmp)
            original = platform.read_text()
            platform.write_text(original + '\nsite "other" {}\n')
            with self.assertRaisesRegex(ValueError, r"platform\.hcl:.*sites\.hcl"):
                read_declaration(platform, "platform")
            platform.write_text(original.replace('"sites"', '"../sites"'))
            with self.assertRaisesRegex(ValueError, "registries"):
                read_declaration(platform, "platform")
            platform.write_text(original)
            sites = platform.parent / "registries" / "sites.hcl"
            moved = sites.rename(platform.parent / "outside.hcl")
            with self.assertRaisesRegex(ValueError, "regular file"):
                read_declaration(platform, "platform")
            sites.symlink_to(moved)
            with self.assertRaisesRegex(ValueError, "regular file"):
                read_declaration(platform, "platform")

    def test_gpu_grants_are_scoped(self):
        for old, new in [("gpu-small", "unapproved-profile"), ("forecast/models", "unapproved/output")]:
            with self.subTest(new=new), self.assertRaisesRegex(ValueError, "outside platform"):
                check_project(self.hub, self.modified(self.project("forecast"), old, new))

    def test_job_cannot_become_a_deployment(self):
        doc = self.modified(self.project("forecast"), 'job "train"', 'deployment "train"')
        with self.assertRaisesRegex(ValueError, "requires a job"):
            check_project(self.hub, doc)

    def test_job_label_cannot_change_service_release_semantics(self):
        doc = self.modified(self.project("forecast"), 'deployment "release"', 'job "release"')
        with self.assertRaisesRegex(ValueError, "requires a deployment"):
            check_project(self.hub, doc)

    def test_rejects_unsupported_expressions_and_duplicate_object_keys(self):
        for new, reason in [('directory = var.directory', 'literal'), ('directory = "${path}"', 'templates'),
                            ('directory = "site", directory = "other"', 'duplicate')]:
            with self.subTest(new=new), self.assertRaisesRegex(ValueError, reason):
                self.modified(self.project("docs"), 'directory = "site"', new)

    def test_rejects_duplicate_block_and_old_contract_version(self):
        doc = self.project("docs")
        with self.assertRaisesRegex(ValueError, "duplicate block"):
            self.modified(doc, doc.source, doc.source + '\ndeployment "publish" {}\n')
        with self.assertRaisesRegex(ValueError, "contract_version"):
            self.modified(doc, '"0.3.0"', '"0.2.0"')
