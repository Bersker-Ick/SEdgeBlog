#!/usr/bin/env python3
"""Export exact local images into content-addressed OCI layouts without a registry.

This is a maintainer/test preparation tool. It never publishes, pulls, retags, or
changes the Docker daemon. Each archive layer is verified against config diff_ids
before deterministic gzip produces its release blob.
"""
import argparse
import gzip
import hashlib
import io
import json
from pathlib import Path
import subprocess
import tarfile
import tempfile
import os

ROLES = ('core', 'runner', 'executor', 'media', 'upload')
CHUNK = 256 * 1024


def digest(data):
    return 'sha256:' + hashlib.sha256(data).hexdigest()


def canonical(value):
    return json.dumps(value, ensure_ascii=False, sort_keys=True, separators=(',', ':')).encode()


def put(layout, data):
    identity = digest(data)
    target = layout / 'blobs' / 'sha256' / identity[7:]
    target.parent.mkdir(parents=True, exist_ok=True)
    if target.exists() and target.read_bytes() != data:
        raise ValueError('OCI object collision')
    target.write_bytes(data)
    target.chmod(0o600)
    return identity


def member(archive, name):
    parts = Path(name).parts
    if Path(name).is_absolute() or '..' in parts or '\\' in name:
        raise ValueError('unsafe Docker archive member')
    entry = archive.getmember(name)
    if not entry.isfile() or entry.size > 16 * 1024**3:
        raise ValueError('unsupported Docker archive member')
    return archive.extractfile(entry)


def small_member(archive, name):
    with member(archive, name) as stream:
        data = stream.read(8 * 1024**2 + 1)
    if len(data) > 8 * 1024**2:
        raise ValueError('Docker metadata too large')
    return data


def export_archive(archive_path, layout, logical_repository):
    layout.mkdir(parents=True, exist_ok=True)
    with tarfile.open(archive_path, 'r:') as archive:
        manifests = json.loads(small_member(archive, 'manifest.json'))
        if len(manifests) != 1:
            raise ValueError('each export must contain exactly one image')
        saved = manifests[0]
        config_bytes = small_member(archive, saved['Config'])
        config = json.loads(config_bytes)
        platform = f"{config['os']}/{config['architecture']}"
        if platform not in ('linux/amd64', 'linux/arm64'):
            raise ValueError('unsupported release platform')
        diff_ids = config['rootfs']['diff_ids']
        if len(diff_ids) != len(saved['Layers']):
            raise ValueError('Docker config and layer count differ')
        layers = []
        expanded_bytes = 0
        for name, expected in zip(saved['Layers'], diff_ids, strict=True):
            with member(archive, name) as raw:
                buffered = io.BufferedReader(raw)
                # Modern containerd Docker archives may retain a compressed blob.
                source = gzip.GzipFile(fileobj=buffered) if buffered.peek(2)[:2] == b'\x1f\x8b' else buffered
                with tempfile.NamedTemporaryFile(dir=layout, prefix='.layer-', delete=False) as temporary:
                    temporary_name = Path(temporary.name)
                    hashed = hashlib.sha256()
                    length = 0
                    with gzip.GzipFile(filename='', mode='wb', fileobj=temporary, mtime=0, compresslevel=6) as compressed:
                        while chunk := source.read(CHUNK):
                            length += len(chunk)
                            if length > 16 * 1024**3:
                                raise ValueError('expanded release layer exceeds limit')
                            hashed.update(chunk)
                            compressed.write(chunk)
                    temporary.flush()
                    os.fsync(temporary.fileno())
            if 'sha256:' + hashed.hexdigest() != expected:
                temporary_name.unlink()
                raise ValueError('Docker layer does not match config diff_id')
            expanded_bytes += length
            compressed_hash = hashlib.sha256()
            with temporary_name.open('rb') as stream:
                while chunk := stream.read(CHUNK):
                    compressed_hash.update(chunk)
            identity = 'sha256:' + compressed_hash.hexdigest()
            length = temporary_name.stat().st_size
            target = layout / 'blobs' / 'sha256' / identity[7:]
            target.parent.mkdir(parents=True, exist_ok=True)
            os.replace(temporary_name, target)
            target.chmod(0o600)
            layers.append({'mediaType': 'application/vnd.oci.image.layer.v1.tar+gzip', 'digest': identity, 'size': length})
        config_digest = put(layout, config_bytes)
        manifest = canonical({'schemaVersion': 2, 'mediaType': 'application/vnd.oci.image.manifest.v1+json',
                              'config': {'mediaType': 'application/vnd.oci.image.config.v1+json', 'digest': config_digest, 'size': len(config_bytes)}, 'layers': layers})
        manifest_digest = put(layout, manifest)
        os_name, architecture = platform.split('/')
        index = canonical({'schemaVersion': 2, 'mediaType': 'application/vnd.oci.image.index.v1+json', 'manifests': [
            {'mediaType': 'application/vnd.oci.image.manifest.v1+json', 'digest': manifest_digest, 'size': len(manifest),
             'platform': {'os': os_name, 'architecture': architecture}}]})
        index_digest = put(layout, index)
        (layout / 'index.json').write_bytes(index)
        (layout / 'oci-layout').write_bytes(b'{"imageLayoutVersion":"1.0.0"}')
        return {'repository': logical_repository, 'indexDigest': index_digest, 'platforms': {
            platform: {'manifestDigest': manifest_digest, 'configDigest': config_digest,
                       'downloadBytes': sum(item['size'] for item in layers) + len(config_bytes) + len(manifest) + len(index),
                       'expandedBytes': expanded_bytes}}}


def run_json(args):
    result = subprocess.run(args, check=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    return json.loads(result.stdout)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--image', action='append', required=True, help='role=exact-local-tag-or-ID (all five roles required)')
    parser.add_argument('--output', type=Path, required=True)
    parser.add_argument('--repository-prefix', default='ghcr.io/sorkai/sedgeblog-')
    parser.add_argument('--inspect-runtime', action='store_true', help='run isolated executor/media/upload --describe and core update-inspect')
    args = parser.parse_args()
    images = dict(item.split('=', 1) for item in args.image)
    if set(images) != set(ROLES):
        parser.error('provide all five unique image roles')
    args.output.mkdir(parents=True, exist_ok=True)
    results = {}
    with tempfile.TemporaryDirectory(prefix='sedge-image-export-') as temporary:
        for role in ROLES:
            source = images[role]
            inspected = run_json(['docker', 'image', 'inspect', source])
            if len(inspected) != 1:
                raise ValueError('image identity is ambiguous')
            exact_id = inspected[0]['Id']
            archive = Path(temporary) / f'{role}.tar'
            subprocess.run(['docker', 'image', 'save', '--output', str(archive), exact_id], check=True)
            result = export_archive(archive, args.output / role, args.repository_prefix + role)
            result.update(role=role, localImageID=exact_id)
            if args.inspect_runtime and role in ('executor', 'media', 'upload'):
                result['runtimeEvidence'] = run_json(['docker', 'run', '--rm', '--network', 'none', '--read-only', '--tmpfs', '/tmp:rw,nosuid,nodev,noexec,size=64m,mode=1777', exact_id, '--describe'])
            results[role] = result
    (args.output / 'images.json').write_bytes(canonical(results) + b'\n')
    print(args.output / 'images.json')


if __name__ == '__main__':
    main()
