#!/usr/bin/env python3
"""Combine already-built platform layouts without changing config/layer bytes."""
import argparse
import hashlib
import json
from pathlib import Path
import shutil
from export_images import canonical, put, ROLES


def merge(inputs, output):
    output.mkdir(parents=True, exist_ok=True)
    images = {}
    for role in ROLES:
        platforms, manifests, repository = {}, [], None
        layout = output / role
        for source in inputs:
            info = json.loads((source / 'images.json').read_text())[role]
            if repository is not None and repository != info['repository']:
                raise ValueError('logical repository changed between platforms')
            repository = info['repository']
            for platform, mapping in info['platforms'].items():
                if platform in platforms:
                    raise ValueError('duplicate platform candidate')
                platforms[platform] = mapping
            index_bytes = (source / role / 'index.json').read_bytes()
            if 'sha256:' + hashlib.sha256(index_bytes).hexdigest() != info['indexDigest']:
                raise ValueError('candidate index changed')
            manifests.extend(json.loads(index_bytes)['manifests'])
            for blob in (source / role / 'blobs' / 'sha256').iterdir():
                if not blob.is_file() or blob.is_symlink():
                    raise ValueError('unsafe OCI candidate blob')
                hashed = hashlib.sha256()
                with blob.open('rb') as stream:
                    while chunk := stream.read(256 * 1024):
                        hashed.update(chunk)
                if hashed.hexdigest() != blob.name:
                    raise ValueError('candidate OCI blob digest mismatch')
                destination = layout / 'blobs' / 'sha256' / blob.name
                destination.parent.mkdir(parents=True, exist_ok=True)
                if not destination.exists():
                    shutil.copyfile(blob, destination)
                    destination.chmod(0o600)
        if set(platforms) != {'linux/amd64', 'linux/arm64'}:
            raise ValueError('both release platforms are required')
        index = canonical({'schemaVersion': 2, 'mediaType': 'application/vnd.oci.image.index.v1+json', 'manifests': sorted(manifests, key=lambda item: item['platform']['architecture'])})
        index_digest = put(layout, index)
        (layout / 'index.json').write_bytes(index)
        (layout / 'oci-layout').write_bytes(b'{"imageLayoutVersion":"1.0.0"}')
        images[role] = {'role': role, 'repository': repository, 'indexDigest': index_digest, 'platforms': platforms}
    (output / 'images.json').write_bytes(canonical(images) + b'\n')


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--input', type=Path, action='append', required=True)
    parser.add_argument('--output', type=Path, required=True)
    args = parser.parse_args()
    merge(args.input, args.output)
