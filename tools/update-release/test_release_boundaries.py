import importlib.util
from pathlib import Path
import sys
import tempfile
import unittest

HERE = Path(__file__).parent
sys.path.insert(0, str(HERE))
from registry import Registry
from publish import repo_identity


class PublicationBoundaryTests(unittest.TestCase):
    def test_registry_location_and_digest_rejected_before_network(self):
        client = Registry.__new__(Registry)
        client.repository = 'owner/core'
        client.token = 'test-only'
        for url in ('https://evil.invalid/v2/owner/core/blobs/upload', 'http://ghcr.io/v2/owner/core', '/v2/owner/core\r\nX: bad'):
            with self.subTest(url=url), self.assertRaises(ValueError):
                client.request('PUT', url, data=b'')
        with tempfile.TemporaryDirectory() as temporary:
            file = Path(temporary) / 'blob'
            file.write_bytes(b'changed')
            with self.assertRaises(ValueError):
                client.verify_file(file, 'sha256:' + '0' * 64)

    def test_exact_repository_rejects_path_and_shell_syntax(self):
        for repo in ('owner/repo/extra', '../repo', 'owner/repo?token=x', 'owner/$(id)'):
            with self.subTest(repo=repo), self.assertRaises(ValueError):
                repo_identity(repo)


if __name__ == '__main__':
    unittest.main()
