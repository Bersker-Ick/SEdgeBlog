import importlib.util
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("go_notices", ROOT / "tools/generate-go-notices.py")
notices = importlib.util.module_from_spec(spec)
spec.loader.exec_module(notices)


class GoNoticesTests(unittest.TestCase):
    def test_go_commands_are_offline_and_readonly(self):
        with patch.object(notices.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, "ok", "")) as run:
            self.assertEqual(notices.go("list", "-m", "-json", "all"), "ok")
        arguments = run.call_args.kwargs
        self.assertEqual(arguments["env"]["GOPROXY"], "off")
        self.assertEqual(arguments["env"]["GOPRIVATE"], "")
        self.assertEqual(arguments["env"]["GONOPROXY"], "none")
        self.assertEqual(arguments["env"]["GOVCS"], "*:off")
        self.assertEqual(arguments["env"]["GOTELEMETRY"], "off")
        self.assertEqual(arguments["env"]["GOSUMDB"], "off")
        self.assertEqual(arguments["env"]["GOTOOLCHAIN"], "local")
        self.assertEqual(arguments["env"]["GOFLAGS"], "-mod=readonly")
        self.assertEqual(arguments["env"]["GOWORK"], "off")

    def test_native_and_test_package_modules_are_collected_once(self):
        packages = [{"Module": {"Path": "local", "Main": True}}, {"Module": {"Path": "example.test/native", "Version": "v1.0.0"}}, {"Module": {"Path": "example.test/test-only", "Version": "v2.0.0"}}, {"Module": {"Path": "example.test/native", "Version": "v1.0.0"}}, {}]
        with patch.object(notices, "go", return_value="\n".join(json.dumps(p) for p in packages)) as read:
            selected = notices.selected_modules()
        # The module graph must be resolved for CI's linux/amd64, not the host:
        # `klauspost/cpuid` is imported only on amd64, so an arm64 host silently
        # produced a 102-module artifact that always failed `--check` on CI.
        read.assert_called_once_with(
            "list", "-deps", "-test", "-tags", "native", "-e", "-json", "./...",
            env_extra={"GOOS": "linux", "GOARCH": "amd64", "CGO_ENABLED": "1"},
        )
        self.assertEqual([m["Path"] for m in selected], ["example.test/native", "example.test/test-only"])

    def test_nested_notices_are_kept_without_binary_copyright_fixtures(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            for name in ("LICENSE", "NOTICE.txt", "internal/embedded/LICENSE", "PATENTS", "copyright.golden.jpeg", ".github/license-check.yml"):
                path = root / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text("fixture")
            self.assertEqual([file.relative_to(root).as_posix() for file in notices.legal_files(root)], ["LICENSE", "NOTICE.txt", "PATENTS", "internal/embedded/LICENSE"])
            self.assertEqual(notices.cache_name("github.com/Example/Thing"), "github.com/!example/!thing")

    def test_complete_graph_is_reproducible_and_tampering_fails_check(self):
        content, manifest, count = notices.generate()
        index = json.loads(manifest)
        selected = notices.selected_modules()
        self.assertEqual({(m["path"], m["version"]) for m in index["modules"]}, {(m["Path"], m["Version"]) for m in selected})
        self.assertEqual(count, len(selected))
        self.assertTrue(all(m["files"] for m in index["modules"]))
        self.assertEqual((content, manifest, count), notices.generate())
        self.assertNotIn(str(Path.home()).encode(), content + manifest)
        self.assertIn(b"AWS SDK for Go", content)
        self.assertIn(b"Go standard library go", content)
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            (root / notices.TEXT_NAME).write_bytes(content + b"changed")
            (root / notices.INDEX_NAME).write_bytes(manifest)
            result = subprocess.run(["python3", str(ROOT / "tools/generate-go-notices.py"), "--check", "--output-dir", temporary], capture_output=True, text=True)
            self.assertEqual(result.returncode, 1)
            self.assertIn("已过期", result.stderr)
            self.assertNotIn(temporary, result.stderr)

    def test_git_roundtrip_preserves_upstream_crlf_and_trailing_whitespace(self):
        # The generated text deliberately preserves upstream bytes. Git must not
        # normalize it between local --check and a fresh Linux CI checkout.
        original = b"Copyright fixture\r\nRedistribution terms.  \r\n"
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            repository = root / "repository"
            checkout = root / "checkout"
            repository.mkdir()
            checkout.mkdir()
            (repository / "docs").mkdir()
            (repository / ".gitattributes").write_bytes((ROOT / ".gitattributes").read_bytes())
            (repository / "docs" / notices.TEXT_NAME).write_bytes(original)
            commands = [
                ["init", "-q"],
                ["add", "--", ".gitattributes", "docs/" + notices.TEXT_NAME],
                ["checkout-index", "--all", "--prefix=" + str(checkout) + "/"],
            ]
            for command in commands:
                subprocess.run(["git", "-c", "core.autocrlf=true", *command], cwd=repository, check=True, capture_output=True)
            self.assertEqual((checkout / "docs" / notices.TEXT_NAME).read_bytes(), original)

    def test_missing_cache_or_license_fails_instead_of_omitting_module(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            cache, toolchain = root / "cache", root / "go"
            cache.mkdir()
            toolchain.mkdir()
            (toolchain / "LICENSE").write_text("synthetic Go license")
            version = notices.go("env", "GOVERSION").strip()
            values = {"GOMODCACHE": str(cache), "GOROOT": str(toolchain), "GOVERSION": version}
            modules = [{"Path": "example.test/required", "Version": "v1.0.0"}]
            with patch.object(notices, "selected_modules", return_value=modules), patch.object(notices, "go", side_effect=lambda _, key: values[key]):
                with self.assertRaisesRegex(notices.NoticeError, "缺少固定版本源码缓存"):
                    notices.generate()
                (cache / "example.test/required@v1.0.0").mkdir(parents=True)
                with self.assertRaisesRegex(notices.NoticeError, "缺少独立许可文件"):
                    notices.generate()


if __name__ == "__main__":
    unittest.main()
