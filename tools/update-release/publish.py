#!/usr/bin/env python3
"""Explicit maintainer draft preparation and signed-catalog promotion.

No command is invoked by main-branch CI. GitHub authentication stays in GH_TOKEN;
no credential is placed in command arguments, release metadata or tool output.
"""
import argparse
import base64
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
from urllib.parse import quote
from plan import load_plan
from registry import Registry

ROOT = Path(__file__).resolve().parents[2]


def gh_api(endpoint, method='GET', payload=None, binary=False, allow_missing=False):
    args = ['gh', 'api', endpoint, '--method', method]
    if binary:
        args += ['-H', 'Accept: application/octet-stream']
    with tempfile.TemporaryDirectory(prefix='sedge-gh-input-') as temporary:
        if payload is not None:
            file = Path(temporary) / 'body.json'
            file.write_text(json.dumps(payload))
            file.chmod(0o600)
            args += ['--input', str(file)]
        result = subprocess.run(args, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if result.returncode:
        if allow_missing and b'HTTP 404' in result.stderr:
            return None
        raise RuntimeError('GitHub release API failed; reconcile the existing tag before retrying')
    return result.stdout if binary else json.loads(result.stdout)


def repo_identity(repo):
    if not re.fullmatch(r'[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+', repo) or any(part in ('.', '..') for part in repo.split('/')):
        raise ValueError('invalid exact repository')
    return str(gh_api(f'repos/{repo}')['id'])


def signed_descriptors(prepared):
    index = json.loads((prepared / 'index.json').read_text())
    snapshot = index['snapshotId']
    if not re.fullmatch(r'(?:[a-f0-9]{40,64}|[a-f0-9-]{36})', snapshot):
        raise ValueError('invalid signed snapshot')
    base = prepared / 'snapshots' / snapshot
    timestamp = json.loads((base / 'metadata' / 'timestamp.json').read_text())
    version = timestamp['signed']['meta']['snapshot.json']['version']
    snap = json.loads((base / 'metadata' / f'{version}.snapshot.json').read_text())

    def target(role, name):
        if '..' in name or Path(name).is_absolute() or '\\' in name:
            raise ValueError('invalid signed target path')
        info = role['signed']['targets'][name]
        location = base / 'targets' / Path(name).parent / (info['hashes']['sha256'] + '.' + Path(name).name)
        data = location.read_bytes()
        if len(data) != info['length'] or hashlib.sha256(data).hexdigest() != info['hashes']['sha256']:
            raise ValueError('signed target changed after TUF verification')
        return json.loads(data)

    result = []
    for kind in ('system', 'theme', 'updater'):
        role_version = snap['signed']['meta'][kind + '.json']['version']
        role = json.loads((base / 'metadata' / f'{role_version}.{kind}.json').read_text())
        for name in target(role, kind + '/catalog.json'):
            result.append(target(role, name))
    return result


def local_object(prepared, descriptor):
    digest = descriptor['sha256']
    if not re.fullmatch(r'[a-f0-9]{64}', digest):
        raise ValueError('invalid release object digest')
    file = prepared / 'objects' / 'sha256' / digest
    data = file.read_bytes()
    if len(data) != descriptor['length'] or hashlib.sha256(data).hexdigest() != digest:
        raise ValueError('prepared object changed')
    return data


def prepare_draft(args):
    repo_identity(args.repo)
    if not re.fullmatch(r'\d+\.\d+\.\d+(?:-rc\.\d+)?', args.version) or not re.fullmatch(r'[a-f0-9]{40}', args.commit):
        raise ValueError('invalid release version or commit')
    tag = 'system/v' + args.version
    release = gh_api(f'repos/{args.repo}/releases/tags/{quote(tag, safe="")}', allow_missing=True)
    if release is None:
        release = gh_api(f'repos/{args.repo}/releases', 'POST', {'tag_name': tag, 'target_commitish': args.commit, 'name': args.version, 'body': args.notes.read_text(), 'draft': True, 'prerelease': '-rc.' in args.version})
    if not release['draft']:
        raise ValueError('existing published release cannot be modified')
    if release['target_commitish'] != args.commit:
        raise ValueError('existing draft belongs to another source commit')
    existing = {item['name']: item for item in release['assets']}
    for file in sorted(args.assets.iterdir()):
        if not file.is_file() or file.is_symlink() or not re.fullmatch(r'[A-Za-z0-9._-]{1,160}', file.name):
            raise ValueError('unsafe release asset')
        if file.name in existing:
            remote = gh_api(f'repos/{args.repo}/releases/assets/{existing[file.name]["id"]}', binary=True)
            if remote != file.read_bytes():
                raise ValueError('existing draft asset differs; refusing replacement')
            continue
        subprocess.run(['gh', 'release', 'upload', tag, str(file.resolve()), '--repo', args.repo], check=True)
    release = gh_api(f'repos/{args.repo}/releases/{release["id"]}')
    locators = {}
    for asset in release['assets']:
        data = gh_api(f'repos/{args.repo}/releases/assets/{asset["id"]}', binary=True)
        locators[asset['name']] = {'assetId': str(asset['id']), 'length': len(data), 'sha256': hashlib.sha256(data).hexdigest()}
    args.output.write_text(json.dumps(locators, indent=2) + '\n')


def push_images(args):
    images = json.loads((args.images / 'images.json').read_text())
    if set(images) != {'core', 'runner', 'executor', 'media', 'upload'}:
        raise ValueError('five release images required')
    for role, image in images.items():
        if not image['repository'].startswith('ghcr.io/'):
            raise ValueError('publisher origin must remain GHCR')
        if set(image['platforms']) != {'linux/amd64', 'linux/arm64'}:
            raise ValueError('both release architectures required')
        registry = Registry(image['repository'][8:], push=True)
        registry.upload_layout(args.images / role, image['indexDigest'])


def promote(args):
    plan = load_plan(ROOT, args.plan, args.version, args.commit, args.channel)
    root_file = ROOT / plan['trustedRootFile']
    subprocess.run(['python3', str(ROOT / 'tools/update-release/release.py'), 'verify', str(args.prepared.resolve()), str(root_file)], check=True)
    descriptors = signed_descriptors(args.prepared)
    matches = [item for item in descriptors if item['kind'] == 'system' and item['version'] == args.version and item['commit'] == args.commit]
    if len(matches) != 1:
        raise ValueError('prepared catalog does not contain one exact requested system release')
    descriptor = matches[0]
    if descriptor['repository'] != args.repo or descriptor['repositoryId'] != repo_identity(args.repo):
        raise ValueError('publisher repository identity changed')
    manifest = json.loads(local_object(args.prepared, descriptor['manifest']))
    if manifest['publisherId'] != plan['publisherId'] or manifest['publisherId'] == 'sedge-local-test':
        raise ValueError('prepared publisher does not match protected plan')
    tag = descriptor['tag']
    release = gh_api(f'repos/{args.repo}/releases/tags/{quote(tag, safe="")}')
    assets = {str(asset['id']): asset for asset in release['assets']}
    objects = [descriptor['manifest'], descriptor['manifest']['signature']]
    for artifact in [*manifest['artifacts'], *(image['signature'] for image in manifest['images'])]:
        objects.extend([{'assetId': artifact['assetId'], 'length': artifact['length'], 'sha256': artifact['sha256']}, {'assetId': artifact['signatureAssetId'], 'length': artifact['signatureLength'], 'sha256': artifact['signatureSha256']}])
    for obj in objects:
        if obj['assetId'] not in assets:
            raise ValueError('signed asset is absent from exact draft release')
        actual = gh_api(f'repos/{args.repo}/releases/assets/{obj["assetId"]}', binary=True)
        if len(actual) != obj['length'] or hashlib.sha256(actual).hexdigest() != obj['sha256']:
            raise ValueError('uploaded release asset does not match signed object')
    for image in manifest['images']:
        if not image['repository'].startswith('ghcr.io/'):
            raise ValueError('system publication requires original GHCR identity')
        registry = Registry(image['repository'][8:])
        repo = image['repository'].split('/', 1)[1]
        # Verify every copied platform manifest/config/layer, not response headers.
        source = args.prepared / 'v2' / repo
        for kind in ('manifests', 'blobs'):
            for file in (source / kind).iterdir():
                registry.verify(kind, file.name)
    if release['draft'] and release['target_commitish'] != args.commit:
        raise ValueError('draft source commit changed')
    if release['draft']:
        gh_api(f'repos/{args.repo}/releases/{release["id"]}', 'PATCH', {'draft': False, 'prerelease': args.channel != 'stable'})
    release = gh_api(f'repos/{args.repo}/releases/{release["id"]}')
    tag_ref = gh_api(f'repos/{args.repo}/git/ref/tags/{quote(tag, safe="")}')
    obj = tag_ref['object']
    while obj['type'] == 'tag':
        obj = gh_api(f'repos/{args.repo}/git/tags/{obj["sha"]}')['object']
    if obj['type'] != 'commit' or obj['sha'] != args.commit:
        raise ValueError('release tag points to another source commit')
    if not release.get('immutable'):
        raise RuntimeError('release was published but is not immutable; signed catalog was not promoted')
    pointer = json.loads((args.prepared / 'index.json').read_text())
    snapshot = args.prepared / 'snapshots' / pointer['snapshotId']
    ref = gh_api(f'repos/{args.repo}/git/ref/heads/update-metadata', allow_missing=True)
    parent = ref['object']['sha'] if ref else None
    base_tree = gh_api(f'repos/{args.repo}/git/commits/{parent}')['tree']['sha'] if parent else None
    entries = []
    for directory in ('metadata', 'targets'):
        for file in sorted((snapshot / directory).rglob('*')):
            if not file.is_file() or file.is_symlink():
                continue
            blob = gh_api(f'repos/{args.repo}/git/blobs', 'POST', {'encoding': 'base64', 'content': base64.b64encode(file.read_bytes()).decode()})
            entries.append({'path': directory + '/' + file.relative_to(snapshot / directory).as_posix(), 'mode': '100644', 'type': 'blob', 'sha': blob['sha']})
    tree_input = {'tree': entries}
    if base_tree:
        tree_input['base_tree'] = base_tree
    tree = gh_api(f'repos/{args.repo}/git/trees', 'POST', tree_input)
    commit = gh_api(f'repos/{args.repo}/git/commits', 'POST', {'message': f'Promote signed catalog for system/v{args.version}', 'tree': tree['sha'], 'parents': [parent] if parent else []})
    if ref:
        gh_api(f'repos/{args.repo}/git/refs/heads/update-metadata', 'PATCH', {'sha': commit['sha'], 'force': False})
    else:
        gh_api(f'repos/{args.repo}/git/refs', 'POST', {'ref': 'refs/heads/update-metadata', 'sha': commit['sha']})
    print('immutable release and signed catalog promoted at', commit['sha'])


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest='action', required=True)
    draft = sub.add_parser('prepare-draft')
    for flag in ('repo', 'version', 'commit'):
        draft.add_argument('--' + flag, required=True)
    for flag in ('assets', 'notes', 'output'):
        draft.add_argument('--' + flag, type=Path, required=True)
    images = sub.add_parser('push-images')
    images.add_argument('--images', type=Path, required=True)
    promotion = sub.add_parser('promote')
    for flag in ('repo', 'version', 'commit', 'channel', 'plan'):
        promotion.add_argument('--' + flag, required=True)
    promotion.add_argument('--prepared', type=Path, required=True)
    args = parser.parse_args()
    {'prepare-draft': prepare_draft, 'push-images': push_images, 'promote': promote}[args.action](args)


if __name__ == '__main__':
    main()
