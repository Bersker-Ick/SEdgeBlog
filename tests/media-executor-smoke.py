"""Local Docker media acceptance; requires Python Pillow and ffmpeg.

The optional scanner build uses a harmless, synthetic signature database. It
never downloads or changes production definitions and cannot certify coverage
of a production virus database. All task containers are removed by ownership.
"""
import argparse
import hashlib
import io
import json
import os
import pathlib
import shutil
import subprocess
import tempfile
import uuid
import zipfile
from PIL import Image

parser = argparse.ArgumentParser()
parser.add_argument('--media', default='sedge-media:migration-v2')
parser.add_argument('--legacy', default='sedge-media-legacy:migration-v2')
parser.add_argument('--baseline', default='sedgeblog:release-prep')
parser.add_argument('--build-scan', action='store_true')
args = parser.parse_args()
root = pathlib.Path(tempfile.mkdtemp(prefix='sedge-media-smoke-'))
containers = []
report = {'checks': [], 'images': {}}


def image_id(name):
    return subprocess.check_output(['docker', 'image', 'inspect', name, '--format', '{{.Id}}'], text=True).strip()


def docker(image, data=b'', extra=(), entrypoint=None, memory='768m'):
    name = 'sedge-media-test-' + uuid.uuid4().hex
    containers.append(name)
    cmd = ['docker', 'run', '--name', name, '--pull=never', '--network=none',
           '--user=1000:1000', '--read-only', '--cap-drop=ALL', '--security-opt=no-new-privileges',
           '--pids-limit=128', '--memory=' + memory, '--memory-swap=' + memory, '--cpus=.5',
           '--ulimit=nofile=256:256', '--tmpfs=/work:rw,nosuid,nodev,noexec,size=134217728,mode=1777',
           '--tmpfs=/tmp:rw,nosuid,nodev,noexec,size=33554432,mode=1777', '-i']
    if entrypoint:
        cmd += ['--entrypoint', entrypoint]
    result = subprocess.run(cmd + [image] + list(extra), input=data, capture_output=True, timeout=125)
    info = json.loads(subprocess.check_output(['docker', 'inspect', name]))[0]
    assert info['HostConfig']['NetworkMode'] == 'none'
    assert info['HostConfig']['ReadonlyRootfs']
    assert info['Config']['User'] == '1000:1000'
    assert not info['State']['OOMKilled'], result.stderr[:300]
    return result


def payload(kind, settings, source):
    document = json.dumps(settings, separators=(',', ':')).encode()
    files = [(kind + '.json', document), ('source.bin', source)]
    manifest = {'schemaVersion': 2, 'kind': kind, 'files': [
        {'name': name, 'size': len(body), 'sha256': hashlib.sha256(body).hexdigest()} for name, body in files]}
    return json.dumps(manifest, separators=(',', ':')).encode() + b'\n' + b''.join(body for _, body in files)


def output(result):
    assert result.returncode == 0, result.stderr[:600]
    assert result.stderr == b'', result.stderr[:600]
    header, body = result.stdout.split(b'\n', 1)
    h = json.loads(header)
    assert h['schemaVersion'] == 2 and h['size'] == len(body)
    assert h['sha256'] == hashlib.sha256(body).hexdigest()
    return body


def image_output(result, processor):
    body = output(result)
    archive = zipfile.ZipFile(io.BytesIO(body))
    manifest = json.loads(archive.read('result.json'))
    assert manifest['processorVersion'] == processor
    assert set(archive.namelist()) == {'result.json'} | {'files/' + f['name'] for f in manifest['files']}
    for f in manifest['files']:
        data = archive.read('files/' + f['name'])
        assert len(data) == f['size'] and hashlib.sha256(data).hexdigest() == f['sha256']
        decoded = Image.open(io.BytesIO(data))
        assert decoded.size == (f['width'], f['height'])
    return manifest, archive


try:
    media, legacy, baseline = map(image_id, (args.media, args.legacy, args.baseline))
    report['images'].update(media=media, legacy=legacy, baseline=baseline)
    report['architecture'] = subprocess.check_output(['docker', 'image', 'inspect', media, '--format', '{{.Architecture}}'], text=True).strip()
    assert subprocess.check_output(['docker', 'image', 'inspect', legacy, '--format', '{{.Architecture}}'], text=True).strip() == report['architecture']
    assert subprocess.check_output(['docker', 'image', 'inspect', baseline, '--format', '{{.Architecture}}'], text=True).strip() == report['architecture']
    media_version = docker(media, extra=['--version']).stdout.decode().strip()
    legacy_version = docker(legacy, extra=['--version']).stdout.decode().strip()
    assert media_version.startswith('govips-') and legacy_version.startswith('sharp-')
    report['processors'] = {'media': media_version, 'legacy': legacy_version}
    binaries = docker(media, entrypoint='/bin/sh', extra=['-c', 'test -x /usr/bin/ffprobe && test ! -x /usr/bin/clamscan && test ! -x /usr/local/bin/node'])
    assert binaries.returncode == 0, binaries.stderr
    report['checks'].append('native image contains no Node or ClamAV')
    image = Image.new('RGB', (960, 640))
    image.putdata([(x % 251, y % 241, (x + y) % 239) for y in range(640) for x in range(960)])
    encoded = io.BytesIO(); image.save(encoded, 'PNG'); png = encoded.getvalue()
    recipe = {'rotation': 90, 'crop': {'left': 0, 'top': 0, 'width': 600, 'height': 400},
              'widths': [320, 640], 'format': 'webp', 'quality': 82, 'colourSpace': 'srgb', 'metadata': 'strip'}
    current, _ = image_output(docker(media, payload('image', {'schemaVersion': 1, 'recipe': recipe}, png)), media_version)
    assert (current['width'], current['height']) == (600, 400)
    assert {f['role'] for f in current['files']} == {'original', 'responsive-320', 'responsive-600'}
    report['checks'].append('native PNG rotation crop responsive WebP and archive integrity')
    frames = [Image.new('RGB', (80, 60), c) for c in ('red', 'blue')]
    encoded = io.BytesIO(); frames[0].save(encoded, 'GIF', save_all=True, append_images=frames[1:], duration=[80, 120], loop=2)
    normal = {**recipe, 'rotation': 0, 'crop': None, 'widths': [320]}
    animation, archive = image_output(docker(media, payload('image', {'schemaVersion': 1, 'recipe': normal}, encoded.getvalue())), media_version)
    original = Image.open(io.BytesIO(archive.read('files/original.gif')))
    assert animation['animated'] and original.n_frames == 2 and original.info['loop'] == 2
    delays = []
    for frame in range(original.n_frames):
        original.seek(frame); delays.append(original.info['duration'])
    assert delays == [80, 120] and 'files/preview.webp' in archive.namelist()
    report['checks'].append('native animation frames durations loop and preview')
    encoded = io.BytesIO(); exif = Image.Exif(); exif[274] = 6; exif[270] = 'fixture-private-caption'
    image.save(encoded, 'JPEG', exif=exif)
    oriented, archive = image_output(docker(media, payload('image', {'schemaVersion': 1, 'recipe': {**normal, 'format': 'avif'}}, encoded.getvalue())), media_version)
    assert (oriented['width'], oriented['height']) == (640, 960)
    assert not Image.open(io.BytesIO(archive.read('files/original.jpg'))).getexif()
    assert any(f['mime'] == 'image/avif' for f in oriented['files'])
    report['checks'].append('native EXIF autorotation metadata removal and AVIF')
    audio = root / 'tone.mp3'
    subprocess.run(['ffmpeg', '-hide_banner', '-loglevel', 'error', '-f', 'lavfi', '-i', 'sine=frequency=900:duration=0.1', '-c:a', 'libmp3lame', str(audio)], check=True)
    inspected = json.loads(output(docker(media, payload('inspect', {'schemaVersion': 1, 'kind': 'audio', 'scanPolicyRevision': 1}, audio.read_bytes()))))
    assert inspected['mime'] == 'audio/mpeg' and inspected['playable']
    bad_audio = docker(media, payload('inspect', {'schemaVersion': 1, 'kind': 'audio', 'scanPolicyRevision': 1}, b'ID3not an actual audio stream'))
    assert bad_audio.returncode != 0 and not bad_audio.stdout
    report['checks'].append('native ffprobe valid audio and forged container rejection')
    legacy_input = {'schemaVersion': 1, 'processorVersion': legacy_version, 'recipe': recipe}
    historical, archive = image_output(docker(legacy, payload('image', legacy_input, png)), legacy_version)
    baseline_script = """
      import { processAssetImage, assetProcessorVersion } from './apps/server/src/asset-process.ts';
      import { writeFile } from 'node:fs/promises';
      let bytes=[];for await(const c of process.stdin)bytes.push(c);
      const input=JSON.parse(Buffer.concat(bytes).toString());
      await writeFile('/work/source.png',Buffer.from(input.source,'base64'));
      const result=await processAssetImage('/work/source.png','/work/files',input.recipe);
      console.log(JSON.stringify({processorVersion:assetProcessorVersion(),files:result.files}));
    """
    import base64
    previous = docker(baseline, json.dumps({'source': base64.b64encode(png).decode(), 'recipe': recipe}).encode(),
                      entrypoint='node', extra=['--import', 'tsx', '--input-type=module', '-e', baseline_script])
    assert previous.returncode == 0, previous.stderr[:600]
    reference = json.loads(previous.stdout)
    assert reference['processorVersion'] == legacy_version
    assert historical['files'] == reference['files']
    rejected = docker(legacy, payload('image', {**legacy_input, 'processorVersion': 'sharp-0.0.0-vips-0.0.0-recipe-1'}, png))
    assert rejected.returncode != 0 and not rejected.stdout
    report['checks'].append('legacy Sharp bytes identical to frozen original image; mismatched processor rejected')
    bad = payload('image', {'schemaVersion': 1, 'recipe': normal}, png)
    for executor in (media, legacy):
        invalid = docker(executor, bad[:-1])
        assert invalid.returncode != 0 and not invalid.stdout
    report['checks'].append('both executors reject truncated binary input')
    if args.build_scan:
        definitions = root / 'definitions'; definitions.mkdir()
        marker = b'SEdgeBlog harmless scanner contract fixture'
        (definitions / 'contract.ndb').write_text('SEdgeBlog.Contract:0:*:' + marker.hex() + '\n')
        tag = 'sedge-scan:synthetic-media-contract'
        with (root / 'scan-build.log').open('wb') as log:
            built = subprocess.run(['docker', 'build', '--target', 'scan', '--build-context', 'scan_database=' + str(definitions), '-f', 'Dockerfile.media', '-t', tag, '.'], stdout=log, stderr=subprocess.STDOUT)
        if built.returncode:
            raise RuntimeError((root / 'scan-build.log').read_text()[-5000:])
        scanner = image_id(tag); report['images']['syntheticScanner'] = scanner
        for data, expected in ((b'%PDF-1.7\nclean\n%%EOF', 'clean'), (marker, 'rejected')):
            result = json.loads(output(docker(scanner, payload('scan', {'schemaVersion': 1, 'scanPolicyRevision': 2}, data), memory='2048m')))
            assert result['state'] == expected and result['version'].startswith('ClamAV ')
        missing = json.loads(output(docker(media, payload('scan', {'schemaVersion': 1, 'scanPolicyRevision': 2}, b'%PDF-1.7\nclean\n%%EOF'))))
        assert missing['state'] == 'unavailable'
        report['checks'].append('optional ClamAV clean rejected and absent scanner unavailable')
    report['passed'] = True
    print(json.dumps(report, ensure_ascii=False, indent=2))
finally:
    for name in containers:
        subprocess.run(['docker', 'rm', '-f', name], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    shutil.rmtree(root)
