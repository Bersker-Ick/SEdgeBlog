import pathlib
import struct
import unittest

from check_updater import validate_elf, validate_smoke


class UpdaterReleaseBoundary(unittest.TestCase):
    def elf(self, machine=62, segment=1):
        raw = bytearray(120)
        raw[:6] = b"\x7fELF\x02\x01"
        struct.pack_into("<H", raw, 18, machine)
        struct.pack_into("<Q", raw, 32, 64)
        struct.pack_into("<HH", raw, 54, 56, 1)
        struct.pack_into("<I", raw, 64, segment)
        return raw

    def test_loader_architecture_and_truncated_binary_rejected(self):
        validate_elf(self.elf(), "amd64")
        validate_elf(self.elf(machine=183), "arm64")
        for raw in [self.elf(segment=2), self.elf(segment=3), self.elf(machine=183), self.elf()[:90]]:
            with self.assertRaises(ValueError):
                validate_elf(raw, "amd64")

    def test_sqlite_smoke_cannot_be_skipped_or_replaced_by_self_test(self):
        passed = "--- PASS: TestCheckpointPreservesWALAndSource (0.01s)\nPASS\n"
        validate_smoke(passed)
        for output in ["0.1.0\n", "PASS\n", "--- SKIP: TestCheckpointPreservesWALAndSource\nPASS\n", passed + "--- FAIL: other\n"]:
            with self.assertRaises(ValueError):
                validate_smoke(output)

    def test_reviewed_commit_is_embedded_in_elf_build_id(self):
        commit = "ab" * 20
        note = struct.pack("<III", 4, 20, 3) + b"GNU\x00" + bytes.fromhex(commit)
        raw = self.elf(segment=4)
        struct.pack_into("<Q", raw, 72, len(raw))
        struct.pack_into("<Q", raw, 96, len(note))
        raw.extend(note)
        validate_elf(raw, "amd64", commit)
        with self.assertRaises(ValueError):
            validate_elf(raw, "amd64", "cd" * 20)
        with self.assertRaises(ValueError):
            validate_elf(self.elf(), "amd64", commit)

    def test_workflow_exports_only_checked_native_cgo_build(self):
        root = pathlib.Path(__file__).resolve().parents[2]
        workflow = (root / ".github/workflows/online-update-release.yml").read_text()
        dockerfile = (root / "Dockerfile.updater").read_text()
        self.assertNotIn("CGO_ENABLED=0", workflow)
        self.assertIn("-f Dockerfile.updater --output type=local", workflow)
        self.assertIn("tools/update-release/check_updater.py", workflow)
        self.assertIn("CGO_ENABLED=1", dockerfile)
        self.assertIn("TestCheckpointPreservesWALAndSource", dockerfile)
        self.assertLess(dockerfile.index("/tmp/updater-sqlite-smoke -test.run"), dockerfile.index("FROM scratch AS export"))


if __name__ == "__main__":
    unittest.main()
