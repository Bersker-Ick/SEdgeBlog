#!/usr/bin/env python3
"""Exercise bundle integrity failures in disposable copies, never in the source tree."""
import json
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

SOURCE = Path(__file__).resolve().parents[1]

class BundleCheck(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        root = Path(self.temp.name)
        self.bundle = root / "integrations/ai"
        shutil.copytree(SOURCE, self.bundle)
        (root / "packages/contracts/src").mkdir(parents=True)
        shutil.copy2(SOURCE.parents[1] / "packages/contracts/src/agent-operations.ts", root / "packages/contracts/src/agent-operations.ts")
        self.manifest = json.loads((self.bundle / "manifest.json").read_text())

    def check(self, success=False):
        (self.bundle / "manifest.json").write_text(json.dumps(self.manifest))
        result = subprocess.run(["python3", str(self.bundle / "tools/check-bundle.py"), "--write-digests"], capture_output=True, text=True)
        self.assertEqual(result.returncode == 0, success, result.stdout + result.stderr)

    def test_current_bundle(self):
        self.check(success=True)

    def test_duplicate_dependency(self):
        skill = self.manifest["skills"][-1]
        skill["requiredOperations"].append(skill["requiredOperations"][0])
        self.check()

    def test_unknown_dependency(self):
        self.manifest["skills"][-1]["requiredOperations"].append("updates.arbitrary-shell")
        self.check()

    def test_unlisted_skill(self):
        (self.bundle / "skills/unlisted").mkdir()
        self.check()

    def test_missing_reference(self):
        (self.bundle / "skills/sedge-update/references/recovery.md").unlink()
        self.check()

    def test_reference_operation_not_declared(self):
        path = self.bundle / "skills/sedge-update/references/recovery.md"
        path.write_text(path.read_text() + "\n`themes.list`\n")
        self.check()

    def test_symlink_folder(self):
        path = self.bundle / "skills/sedge-update"
        moved = self.bundle / "copied-skill"
        path.rename(moved)
        path.symlink_to(moved, target_is_directory=True)
        self.check()

if __name__ == "__main__":
    unittest.main()
