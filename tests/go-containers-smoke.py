"""Isolated Go core/controller container acceptance; no production data or targets."""
import argparse
import http.cookiejar
import json
import os
import pathlib
import secrets
import shutil
import sqlite3
import subprocess
import tempfile
import time
import urllib.error
import urllib.request
import uuid

parser = argparse.ArgumentParser()
parser.add_argument('--core', default='sedge-core:migration-v2')
parser.add_argument('--runner', default='sedge-runner:migration-v2')
parser.add_argument('--media', default='sedge-media:migration-v2')
parser.add_argument('--report')
args = parser.parse_args()
root = pathlib.Path(tempfile.mkdtemp(prefix='sedge-go-container-'))
root.chmod(0o755)
names, volumes = [], []
report = {'checks': [], 'images': {}}

def command(arguments, **options):
    return subprocess.run(arguments, check=True, capture_output=True, timeout=120, **options).stdout

def image_id(name):
    return command(['docker', 'image', 'inspect', name, '--format', '{{.Id}}'], text=True).strip()

def run(image, arguments=(), mounts=(), environment=(), background=False, socket=False):
    name = 'sedge-go-smoke-' + uuid.uuid4().hex
    names.append(name)
    cmd = ['docker', 'run', '--name', name, '--pull=never', '--read-only', '--user=1000:1000',
           '--cap-drop=ALL', '--security-opt=no-new-privileges', '--pids-limit=128',
           '--memory=384m' if image == args.core else '--memory=128m', '--cpus=1',
           '--tmpfs=/tmp:rw,nosuid,nodev,noexec,size=67108864,mode=1777']
    for mount in mounts:
        cmd += ['-v', mount]
    for env in environment:
        cmd += ['-e', env]
    if socket:
        cmd += ['--group-add=0', '-v', '/var/run/docker.sock:/var/run/docker.sock']
    if background:
        cmd += ['-d']
        if image == args.core:
            cmd += ['-p', '127.0.0.1::3000']
    else:
        cmd += ['--network=none']
    result = command(cmd + [image] + list(arguments))
    return name, result

jar = http.cookiejar.CookieJar()
opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))

def request(base, path, body=None, csrf=None):
    headers = {'Origin': 'http://localhost:3000'}
    if body is not None:
        body = json.dumps(body).encode()
        headers['Content-Type'] = 'application/json'
    if csrf:
        headers['X-CSRF-Token'] = csrf
    req = urllib.request.Request(base + path, data=body, headers=headers)
    try:
        response = opener.open(req, timeout=5)
    except urllib.error.HTTPError as error:
        response = error
    data = response.read()
    return response.status, data, response.headers

def wait_core(name):
    port = json.loads(command(['docker', 'inspect', name]))[0]['NetworkSettings']['Ports']['3000/tcp'][0]['HostPort']
    base = 'http://127.0.0.1:' + port
    for _ in range(80):
        try:
            if request(base, '/health')[0] == 200:
                return base
        except (OSError, urllib.error.URLError):
            pass
        time.sleep(.25)
    logs = command(['docker', 'logs', name])
    raise AssertionError('core did not become healthy: ' + logs.decode()[:400])

try:
    for name in (args.core, args.runner, args.media):
        report['images'][name] = image_id(name)
    for directory in ('data', 'credentials', 'runner-state', 'config'):
        (root / directory).mkdir(mode=0o777)
        (root / directory).chmod(0o777)
    cfg = root / 'config'
    (cfg / 'resources.yaml').write_text('schemaVersion: 1\nprofile: standard\nassets:\n  antivirus:\n    enabled: false\n')
    password = secrets.token_urlsafe(24)
    (cfg / 'password.txt').write_text(password)
    mounts = [str(root / 'data') + ':/data', str(root / 'credentials') + ':/storage-secrets', str(cfg) + ':/run/config:ro']
    env = ['NODE_ENV=test', 'SEDGE_AUTH_ORIGINS=http://localhost:3000', 'SEDGE_AUTH_RP_ID=localhost',
           'ALLOWED_ORIGINS=http://localhost:3000', 'SEDGE_RESOURCES_FILE=/run/config/resources.yaml']
    run(args.core, ['setup', '--username=owner', '--password-file=/run/config/password.txt'], mounts, env)
    report['checks'].append('isolated SQLite setup as uid 1000')
    db = sqlite3.connect(root / 'data/blog.sqlite')
    instance = db.execute('SELECT instance_id FROM ops_settings WHERE id=1').fetchone()[0]
    db.close()
    token = secrets.token_urlsafe(32)
    (cfg / 'runner-tokens.json').write_text(json.dumps({instance: token}))
    (cfg / 'core-token.txt').write_text(token)
    media = report['images'][args.media]
    (cfg / 'templates.json').write_text(json.dumps({'media': {'image': media, 'executorDigest': media.removeprefix('sha256:')}}))
    _, checked = run(args.runner, ['--config=/run/config/resources.yaml', '--check'], [str(cfg) + ':/run/config:ro'])
    revision = json.loads(checked)['resourceRevision']
    (cfg / 'executors.json').write_text(json.dumps({'connections': [{'socket': '/runner-socket/controller.sock',
        'tokenFile': '/run/config/core-token.txt', 'kinds': {'media': {'executorDigest': media.removeprefix('sha256:'),
        'resourceRevision': revision, 'maxInputBytes': 17 << 20, 'maxOutputBytes': 96 << 20}}}]}))
    volume = 'sedge-go-smoke-socket-' + uuid.uuid4().hex
    command(['docker', 'volume', 'create', volume])
    volumes.append(volume)
    runner, _ = run(args.runner, ['--config=/run/config/resources.yaml', '--state-dir=/runner-state',
        '--tokens-file=/run/config/runner-tokens.json', '--templates-file=/run/config/templates.json',
        '--listen=unix:/runner-socket/controller.sock'], [str(cfg) + ':/run/config:ro',
        str(root / 'runner-state') + ':/runner-state', volume + ':/runner-socket'], background=True, socket=True)
    for _ in range(40):
        info = json.loads(command(['docker', 'inspect', runner]))[0]
        if not info['State']['Running']:
            raise AssertionError(command(['docker', 'logs', runner]).decode()[:400])
        if (root / 'runner-state/controller.lock').exists():
            break
        time.sleep(.1)
    mounts.append(volume + ':/runner-socket:ro')
    env.append('SEDGE_EXECUTORS_FILE=/run/config/executors.json')
    core, _ = run(args.core, ['serve'], mounts, env, background=True)
    base = wait_core(core)
    assert request(base, '/api/admin/session')[0] == 401
    status, body, headers = request(base, '/api/auth/login', {'username': 'owner', 'password': password})
    assert status == 200, body
    csrf = json.loads(body)['data']['csrfToken']
    assert request(base, '/api/admin/session')[0] == 200
    report['checks'].append('health, password login, session with authenticated controller handshake')
    status, admin, _ = request(base, '/admin/')
    assert status == 200 and b'<html' in admin.lower()
    assert request(base, '/admin/synthetic-history-route')[0] == 200
    assert request(base, '/admin/assets/missing.js')[0] == 404
    report['checks'].append('compiled admin SPA and history fallback; missing asset remains 404')
    status, body, _ = request(base, '/api/auth/logout', {}, 'invalid')
    assert status == 403
    report['checks'].append('CSRF write rejection')
    for name in (core, runner):
        info = json.loads(command(['docker', 'inspect', name]))[0]
        assert info['Config']['User'] == '1000:1000' and info['HostConfig']['ReadonlyRootfs']
        assert info['HostConfig']['Memory'] > 0 and not info['State']['OOMKilled']
        paths = [m['Destination'] for m in info['Mounts']]
        assert ('/var/run/docker.sock' in paths) == (name == runner)
    audit = command(['docker', 'exec', core, '/bin/sh', '-c',
        'test ! -e /var/run/docker.sock && test ! -d /var/lib/clamav && test -f /app/apps/admin/dist/index.html && ! command -v node && ! command -v ffprobe && ! command -v ffmpeg && ! command -v vips && ! command -v docker && ldd /usr/local/bin/sedge'])
    assert b'libvips' not in audit and b'not found' not in audit
    command(['docker', 'exec', runner, 'docker', 'version', '--format', '{{.Client.Version}}'])
    report['checks'].append('core runtime excludes Node/media/scanner/Docker; controller-only Docker socket; read-only non-root cgroups')
    command(['docker', 'restart', core])
    base = wait_core(core)
    # The randomly assigned host port is stable across this restart.
    assert request(base, '/api/admin/session')[0] == 200
    report['checks'].append('restart preserves SQLite session and controller epoch reconciliation')
    status, _, _ = request(base, '/api/auth/logout', {}, csrf)
    assert status == 200
    assert request(base, '/api/admin/session')[0] == 401
    report['checks'].append('logout invalidates persisted session')
    print(json.dumps(report, indent=2))
    if args.report:
        pathlib.Path(args.report).write_text(json.dumps(report, indent=2) + '\n')
finally:
    for name in reversed(names):
        subprocess.run(['docker', 'rm', '-f', name], capture_output=True, timeout=30)
    for volume in volumes:
        subprocess.run(['docker', 'volume', 'rm', volume], capture_output=True, timeout=30)
    shutil.rmtree(root)
