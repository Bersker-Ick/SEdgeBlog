#!/usr/bin/env python3
"""Safety and resource transaction checks; never invokes Docker or mount."""
import contextlib
import importlib.util
import io
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location('sedge_install', Path(__file__).with_name('install.py'))
install = importlib.util.module_from_spec(spec)
spec.loader.exec_module(install)


class InstallerTests(unittest.TestCase):
    def test_copied_standalone_installer_can_show_plan(self):
        with patch.object(install, '__file__', '/install.py'), patch('sys.argv', ['install.py', 'install', '/opt/sedgeblog', '--plan']), contextlib.redirect_stdout(io.StringIO()) as output:
            install.main()
        self.assertEqual(json.loads(output.getvalue())['root'], '/opt/sedgeblog')

    def test_origins_and_root_reject_unsafe_inputs(self):
        for value in ('http://public.example', 'https://x.example/', 'https://u:p@x.example', 'https://x.example?token=x', 'file:///tmp/a'):
            with self.subTest(value=value), self.assertRaises(install.InstallError):
                install.checked_origin(value)
        self.assertEqual(install.checked_origin('http://localhost:3000'), 'http://localhost:3000')
        self.assertEqual(install.checked_origin('https://admin.example'), 'https://admin.example')
        for value in ('/', '/opt', '/opt/../etc', '/opt/my site', '/opt/$(cmd)', 'relative'):
            with self.subTest(value=value), self.assertRaises(install.InstallError):
                install.safe_root(value)

    def test_existing_files_and_symlinks_are_preserved(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve()
            path = root / 'config'
            install.once(path, b'old')
            install.once(path, b'old')
            with self.assertRaises(install.InstallError):
                install.once(path, b'new')
            link = root / 'link'
            link.symlink_to(path)
            with self.assertRaises(install.InstallError):
                install.atomic(link, b'new')
            self.assertEqual(path.read_bytes(), b'old')

    def fixture(self, root):
        instance = install.Installation(root)
        instance.config.mkdir()
        instance.meta = {'format': 1, 'id': 'a' * 12, 'root': str(root), 'origin': 'http://localhost:3000', 'profile': 'compact', 'port': 3000}
        instance.images = {kind: 'sha256:' + str(number + 1) * 64 for number, kind in enumerate(install.IMAGES)}
        instance.docker_gid = 999
        return instance

    def test_failed_enable_pointer_does_not_override_original_compose(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve()
            instance = self.fixture(root)
            (root / 'updates').mkdir()
            (root / 'updates' / 'active.json').write_text(json.dumps({'compose': '/failed-candidate/compose.json'}))
            with patch.object(instance, 'docker') as docker:
                instance.compose('up', '-d')
            self.assertEqual(docker.call_args.args[2], str(root / 'compose.json'))

    def test_registered_compose_requires_recorded_digest_and_root(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve()
            instance = self.fixture(root)
            generation = root / 'updates' / 'generations' / 'one'
            generation.mkdir(parents=True)
            compose = generation / 'compose.json'
            compose.write_text('{}')
            (root / 'updates' / 'registration.json').write_text(json.dumps({'root': str(root), 'instanceId': 'instance', 'project': 'sedge-test'}))
            active = root / 'updates' / 'active.json'
            active.write_text(json.dumps({'instanceId': 'instance', 'compose': str(compose), 'composeDigest': install.hashlib.sha256(b'{}').hexdigest()}))
            with patch.object(instance, 'docker') as docker:
                instance.compose('up', '-d')
                self.assertIn('--project-name', docker.call_args.args)
                compose.write_text('{"modified":true}')
                with self.assertRaises(install.InstallError):
                    instance.compose('up', '-d')

    def test_composition_separates_privileged_and_secret_mounts(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve()
            instance = self.fixture(root)
            composed = instance.compose_document('a' * 64, 'vips-test')
            core = composed['services']['core']
            controller = composed['services']['controller']
            self.assertEqual(core['ports'], ['127.0.0.1:3000:3000'])
            self.assertIn('--upstream=127.0.0.1:3001', core['command'])
            self.assertNotIn('/var/run/docker.sock', str(core))
            self.assertNotIn('/installation', str(controller))
            self.assertNotIn('/storage-secrets', str(controller))
            self.assertIn('/var/run/docker.sock', str(controller))
            self.assertFalse(any(volume.get('bind', {}).get('create_host_path') for service in (core, controller) for volume in service['volumes']))
            self.assertNotIn('privileged', controller)

    def test_start_preserves_maintenance_when_upload_mount_is_unavailable(self):
        with tempfile.TemporaryDirectory() as temporary:
            instance = self.fixture(Path(temporary).resolve())
            with patch.object(instance, 'compose') as compose, patch.object(instance, 'mount_slot', side_effect=install.InstallError('mount unavailable')), patch.object(instance, 'wait_console') as console, self.assertRaises(install.InstallError):
                instance.start()
            self.assertIn(unittest.mock.call('up', '-d', 'core'), compose.call_args_list)
            self.assertNotIn(unittest.mock.call('up', '-d', 'controller'), compose.call_args_list)
            console.assert_called_once()

    def test_failed_resource_recreate_restores_every_deployment_file(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve()
            instance = self.fixture(root)
            revision = 'f' * 64
            console = root / 'console'
            candidate = console / 'revisions' / revision
            candidate.mkdir(parents=True)
            (candidate / 'resources.yaml').write_bytes(b'new-resources')
            (console / 'active.json').write_bytes(install.encoded({'initialized': True, 'revision': revision, 'settings': {'profile': 'standard'}}))
            original = {root / 'installation.json': install.encoded(instance.meta), root / 'compose.json': install.encoded(instance.compose_document('a' * 64, 'vips-test')), root / 'compose.resources.yml': b'old-overlay', instance.config / 'resources.yaml': b'old-resources', instance.config / 'executors.json': b'old-bindings'}
            for path, body in original.items():
                path.write_bytes(body)
            resolved = {'resourceRevision': 'b' * 64, 'config': {'profile': 'standard', 'executors': {kind: {'maxInputBytes': 1, 'maxOutputBytes': 2} for kind in install.KINDS}}}
            def run_image(kind, arguments, **kwargs):
                if kind == 'runner':
                    return install.encoded(resolved)
                return b'new-overlay'
            operations = []
            def compose(*arguments):
                operations.append(arguments)
                if arguments == ('up', '-d', '--force-recreate', 'controller'):
                    raise install.InstallError('injected recreate failure')
            with patch.object(instance, 'run_image', side_effect=run_image), patch.object(instance, 'compose', side_effect=compose), patch.object(instance, 'mount_slot'), patch('os.chown'), self.assertRaises(install.InstallError):
                instance.apply_resources()
            for path, body in original.items():
                self.assertEqual(path.read_bytes(), body, path.name)
            self.assertIn(('up', '-d', '--force-recreate', 'controller'), operations)
            self.assertIn(('up', '-d', '--force-recreate'), operations)
            self.assertEqual(json.loads((console / 'active.json').read_bytes())['revision'], revision)
            self.assertEqual(len(list(root.glob('resource-backup-*'))), 1)

    def test_resource_candidate_must_be_validated_before_stop(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve()
            instance = self.fixture(root)
            console = root / 'console'
            candidate = console / 'revisions' / ('f' * 64)
            candidate.mkdir(parents=True)
            (candidate / 'resources.yaml').write_bytes(b'bad')
            (console / 'active.json').write_bytes(install.encoded({'initialized': True, 'revision': 'f' * 64, 'settings': {'profile': 'standard'}}))
            with patch.object(instance, 'run_image', side_effect=install.InstallError('invalid resources')), patch.object(instance, 'compose') as compose, patch('os.chown'), self.assertRaises(install.InstallError):
                instance.apply_resources()
            compose.assert_not_called()


if __name__ == '__main__':
    unittest.main()
