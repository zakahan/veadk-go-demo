import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
import zipfile
import sync_skills as sync


class SyncTests(unittest.TestCase):
    def archive(self, cfg, item, target):
        with zipfile.ZipFile(target, "w") as archive:
            archive.writestr("wrapper/SKILL.md", "---\nname: demo\ndescription: Example\n---\n# Demo")
            archive.writestr("wrapper/scripts/run.py", "print('hello')")

    def test_publish_and_idempotence(self):
        with tempfile.TemporaryDirectory() as tmp:
            cfg = {"session_token": "secret", "space_id": "ss-test", "work_dir": tmp}
            with patch.object(sync, "SHARED_DIR", Path(tmp)/"shared"), patch.object(sync, "list_skills", return_value=[{"Name": "demo", "Description": "Example"}]) as listing, patch.object(sync, "download", side_effect=self.archive):
                result = sync.sync(cfg)
                self.assertEqual(result, sync.sync(cfg))
                self.assertEqual(listing.call_count, 1)
            self.assertTrue((Path(tmp)/"skills/demo/scripts/run.py").is_file())
            self.assertNotIn("secret", (Path(tmp)/"skills/.catalog.json").read_text())

    def test_failure_is_not_published_and_can_retry(self):
        with tempfile.TemporaryDirectory() as tmp:
            cfg = {"session_token": "secret", "space_id": "ss-test", "work_dir": tmp}
            with patch.object(sync, "SHARED_DIR", Path(tmp)/"shared"), patch.object(sync, "list_skills", return_value=[{"Name": "demo"}]):
                with patch.object(sync, "download", side_effect=RuntimeError("failure")):
                    with self.assertRaises(RuntimeError): sync.sync(cfg)
                self.assertFalse((Path(tmp)/"skills").exists())
                with patch.object(sync, "download", side_effect=self.archive): sync.sync(cfg)
                self.assertTrue((Path(tmp)/"skills/.catalog.json").is_file())

    def test_zip_traversal_and_symlinks_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            archive = Path(tmp)/"bad.zip"
            for name in ["../escape", "/absolute", "folder\\escape", "link"]:
                with zipfile.ZipFile(archive, "w") as z:
                    item = zipfile.ZipInfo(name)
                    if name == "link": item.external_attr = 0o120777 << 16
                    z.writestr(item, "outside")
                with self.assertRaises(ValueError): sync.extract(archive, Path(tmp)/"out")


if __name__ == "__main__":
    unittest.main()
