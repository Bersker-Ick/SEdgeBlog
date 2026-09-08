import hashlib
import importlib.util
import io
import json
from pathlib import Path
import tarfile
import tempfile
import unittest

spec = importlib.util.spec_from_file_location('export_images', Path(__file__).with_name('export_images.py'))
export = importlib.util.module_from_spec(spec)
spec.loader.exec_module(export)


class ExportImagesTests(unittest.TestCase):
    def archive(self, directory, corrupt=False, link=False):
        layer = b'test release layer\0' * 100
        config = export.canonical({'os': 'linux', 'architecture': 'arm64', 'rootfs': {'type': 'layers', 'diff_ids': [export.digest(b'wrong' if corrupt else layer)]}, 'config': {}})
        target = directory / 'docker.tar'
        with tarfile.open(target, 'w') as archive:
            for name, data in {'manifest.json': export.canonical([{'Config': 'config.json', 'RepoTags': [], 'Layers': ['layer.tar']}]), 'config.json': config, 'layer.tar': layer}.items():
                item = tarfile.TarInfo(name)
                item.size = len(data)
                if name == 'layer.tar' and link:
                    item.type = tarfile.SYMTYPE
                    item.linkname = '/etc/passwd'
                archive.addfile(item, io.BytesIO(data))
        return target

    def test_deterministic_verified_oci(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            source = self.archive(root)
            first = export.export_archive(source, root / 'one', 'ghcr.io/test/core')
            second = export.export_archive(source, root / 'two', 'ghcr.io/test/core')
            self.assertEqual(first, second)
            for entry in (root / 'one' / 'blobs' / 'sha256').iterdir():
                self.assertEqual(entry.name, hashlib.sha256(entry.read_bytes()).hexdigest())
            self.assertIn('linux/arm64', first['platforms'])

    def test_bad_layer_and_link_rejected(self):
        for options in ({'corrupt': True}, {'link': True}):
            with self.subTest(options=options), tempfile.TemporaryDirectory() as temporary:
                root = Path(temporary)
                with self.assertRaises(ValueError):
                    export.export_archive(self.archive(root, **options), root / 'output', 'ghcr.io/test/core')


if __name__ == '__main__':
    unittest.main()
