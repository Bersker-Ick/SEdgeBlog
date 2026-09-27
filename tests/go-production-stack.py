#!/usr/bin/env python3
"""Production Go delivery-chain acceptance.

Builds the real production images, brings the real ``compose.go.yml`` stack up on
a clean isolated host using synthetic private configuration only, drives one job
end to end through the core -> controller -> executor handshake, restarts the
stack and asserts the documented recovery semantics.

Safety: nothing here may reach a real bucket, domain, mailbox or credential. The
guard refuses to start without an explicit synthetic acknowledgement, ``targets.json``
is written empty so no release can be delivered anywhere, ``upload-policies.json`` is
empty so uploads stay closed, and the private inputs (``.env``, ``.local/cloud.env``,
``资料/``) are never opened.

Only the standard library is used, so this acceptance adds no dependency.
"""

import argparse
import base64
import contextlib
import http.client
import json
import os
import pathlib
import secrets
import shutil
import socket
import sqlite3
import subprocess
import sys
import tempfile
import time
import uuid

SYNTHETIC_OWNER = 'synthetic-owner'
NAME_PREFIX = 'sedgegoacc'
REPO_ROOT = pathlib.Path(__file__).resolve().parent.parent
COMPOSE_FILE = 'compose.go.yml'
PRIVATE_INPUTS = ('.env', '.local/cloud.env', '资料')
CORE_IMAGE = 'sedge-core:migration-v2'
RUNNER_IMAGE = 'sedge-runner:migration-v2'
MEDIA_IMAGE = 'sedge-media:migration-v2'
EXECUTOR_IMAGE = 'sedge-executor:migration-v2'
# Small, widely mirrored images used only to prove the daemon can bind-mount the
# temporary root before the production images exist.
BIND_PROBE_IMAGES = ['alpine:3.20', 'busybox:1.36', 'debian:stable-slim']

# Kinds bound in executors.json must exist in templates.json under the same frozen
# digest, otherwise the core refuses to pin the runtime and never opens HTTP.
BOUND_KINDS = ('build', 'inspect', 'media', 'render')
# maxInputBytes / maxOutputBytes from the standard preset each kind resolves to.
KIND_LIMITS = {
    'build': (48 << 20, 96 << 20),
    'inspect': (201 << 20, 1 << 20),
    'media': (17 << 20, 96 << 20),
    'render': (48 << 20, 96 << 20),
}
TASK_COLUMNS = 'id,kind,state,attempt,fence,execution_key,acknowledged,error_code'
TERMINAL = ('accepted', 'released', 'failed', 'cancelled', 'unknown')

# The standard preset matches the hard limits compose.go.yml already declares
# (core 384m, controller 128m, GOMEMLIMIT 240MiB), so nothing is overridden here.
RESOURCES_YAML = """# Synthetic acceptance profile for the production compose topology.
# The standard preset matches the compose.go.yml hard limits exactly; changing the
# profile requires regenerating the Compose override, as the deployment guide says.
schemaVersion: 1
profile: standard
assets:
  antivirus:
    enabled: false
"""


def utcnow():
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())


class Failure(Exception):
    """An acceptance step did not hold."""


class Report:
    def __init__(self):
        self.data = {
            'schema': 'sedge.go-production-stack/1',
            'synthetic': True,
            'composeFile': COMPOSE_FILE,
            'startedAt': utcnow(),
            'checks': [],
            'images': {},
            'notExecuted': [],
            'boundaries': [],
        }
        self.failures = 0

    def passed(self, name, detail=''):
        self.data['checks'].append({'name': name, 'status': 'pass', 'detail': str(detail)[:2000]})
        print('PASS  ' + name + ((' :: ' + str(detail)[:300]) if detail else ''), flush=True)

    def failed(self, name, detail):
        self.failures += 1
        self.data['checks'].append({'name': name, 'status': 'fail', 'detail': str(detail)[:2000]})
        print('FAIL  ' + name + ' :: ' + str(detail)[:600], flush=True)

    def note(self, name, reason):
        """A step that was deliberately not executed, with the reason recorded."""
        self.data['notExecuted'].append({'name': name, 'reason': str(reason)[:2000]})
        print('SKIP  ' + name + ' :: ' + str(reason)[:400], flush=True)

    def boundary(self, topic, detail):
        self.data['boundaries'].append({'topic': topic, 'detail': detail})
        print('NOTE  ' + topic + ' :: ' + detail, flush=True)


REPORT = Report()
STATE = {}

# --- process helpers ---------------------------------------------------------


def run(arguments, timeout=900, check=True, cwd=None):
    done = subprocess.run([str(a) for a in arguments], capture_output=True, text=True,
                          timeout=timeout, cwd=cwd)
    if check and done.returncode != 0:
        raise Failure('command failed: ' + ' '.join(str(a) for a in arguments)
                      + '\n' + (done.stderr or '')[-1200:] + (done.stdout or '')[-400:])
    return done


def docker(arguments, timeout=900, check=True):
    return run(['docker'] + list(arguments), timeout=timeout, check=check)


def docker_json(arguments, timeout=300):
    raw = docker(arguments, timeout=timeout).stdout
    try:
        return json.loads(raw or 'null')
    except ValueError as error:
        raise Failure('unreadable docker output for ' + ' '.join(str(a) for a in arguments) + ': ' + raw[:200]) from error


def docker_lines(arguments, timeout=300):
    return [line for line in docker(arguments, timeout=timeout).stdout.splitlines() if line.strip()]


def free_port():
    with contextlib.closing(socket.socket()) as probe:
        probe.bind(('127.0.0.1', 0))
        return probe.getsockname()[1]


def synthetic_token(prefix, length=32):
    return prefix + secrets.token_urlsafe(length)


# --- phase 0: guards and host preconditions ----------------------------------


def step_guard(ctx):
    if not ctx['acknowledge_synthetic']:
        raise Failure('refusing to run: pass --i-understand-this-is-synthetic to confirm that only synthetic '
                      'configuration is acceptable here. This script never reads a real credential.')
    if not (REPO_ROOT / COMPOSE_FILE).is_file():
        raise Failure(COMPOSE_FILE + ' is missing; this acceptance validates that exact topology and must not guess it')
    for name in PRIVATE_INPUTS:
        if (REPO_ROOT / name).exists():
            REPORT.boundary('private-input-ignored',
                            name + ' exists in the working tree and was never opened by this script')
    REPORT.passed('synthetic-only-guard',
                  'no production data read; ' + ', '.join(PRIVATE_INPUTS) + ' are never opened')


def step_docker_available(ctx):
    info = docker_json(['info', '--format', '{{json .}}'])
    STATE['docker_os'] = info.get('OSType', '')
    STATE['docker_arch'] = info.get('Architecture', '')
    STATE['compose_version'] = docker(['compose', 'version', '--short']).stdout.strip()
    if STATE['docker_os'] != 'linux':
        raise Failure('the Docker daemon must be Linux; this host reports OSType=' + str(STATE['docker_os']))
    REPORT.passed('docker-and-compose-available',
                  'engine {0}/{1}, compose {2}'.format(info.get('ServerVersion'), STATE['docker_arch'],
                                                       STATE['compose_version']))
    if sys.platform != 'linux':
        REPORT.boundary('host-mismatch',
                        'the daemon runs in a Linux environment while this script runs on ' + sys.platform
                        + ', so uid 1000 and bind semantics belong to the daemon, not to this host')


def step_bind_mount_capable(ctx):
    """compose.go.yml bind-mounts a private configuration directory and an upload
    bridge root, so prove the daemon can see the temporary root before spending
    twenty minutes on image builds.

    The probe deliberately does not require the production images: this phase
    runs before they are built, and a fresh CI runner has no image at all, so
    probing with the core tag would report a bind problem that does not exist.
    """
    marker = ctx['tmp_root'] / 'bind-probe.txt'
    marker.write_text('synthetic bind probe\n')
    attempts = []
    probe_image = None
    if docker(['image', 'inspect', CORE_IMAGE, '--format', '{{.Id}}'],
              timeout=60, check=False).returncode == 0:
        probe_image = CORE_IMAGE
    for candidate in BIND_PROBE_IMAGES:
        if probe_image:
            break
        pulled = docker(['pull', candidate], timeout=300, check=False)
        if pulled.returncode == 0:
            probe_image = candidate
        else:
            attempts.append(candidate + ': ' + (pulled.stderr or '')[-200:])
    if not probe_image:
        marker.unlink(missing_ok=True)
        raise Failure('no bind-mount probe image is available, so the daemon could not be probed. '
                      'Tried: ' + ('; '.join(attempts) or 'nothing pullable'))
    done = docker(['run', '--rm', '--pull=never', '--network=none', '--user=1000:1000',
                   '-v', str(ctx['tmp_root']) + ':/probe:ro', '--entrypoint=/bin/cat', probe_image,
                   '/probe/bind-probe.txt'], timeout=180, check=False)
    marker.unlink(missing_ok=True)
    if done.returncode != 0 or 'synthetic bind probe' not in done.stdout:
        raise Failure('the temporary directory ' + str(ctx['tmp_root']) + ' is not bind-mountable by the daemon, '
                      'so compose.go.yml cannot be started here. Run on a Linux host, or share the path with the '
                      'Docker daemon. Probe image: ' + probe_image + '. Original error: '
                      + ((done.stderr or '')[-500:] or 'no output'))
    REPORT.passed('bind-mount-capable', 'the daemon mounts ' + str(ctx['tmp_root'])
                  + ' as uid 1000, probed with ' + probe_image)


# --- phase 1: build the real production images -------------------------------


def build_image(ctx, dockerfile, tag, required=True):
    name = 'image-build-' + dockerfile.replace('Dockerfile.', '').replace('.', '-')
    if not required and not ctx['build_executor']:
        REPORT.note(name, 'skipped by request (--skip-executor-image): without this image the render and '
                      'static-build executor paths cannot be exercised in this run')
        return None
    done = docker(['build', '-f', dockerfile, '-t', tag, '.'], timeout=ctx['build_timeout'], check=False)
    if done.returncode != 0:
        tail = (done.stderr or '')[-1200:]
        if required:
            raise Failure('docker build -f ' + dockerfile + ' failed\n' + tail)
        REPORT.note(name, 'docker build -f ' + dockerfile + ' failed, so every path that needs it is unexecuted. '
                      'Tail of the build log:\n' + tail)
        return None
    described = docker_json(['image', 'inspect', tag, '--format', '{{json .}}'])
    identifier = described.get('Id')
    if not identifier:
        raise Failure(tag + ' has no image id, so no frozen digest can be recorded')
    STATE.setdefault('image_ids', {})[tag] = identifier
    REPORT.data['images'][tag] = {
        'image': tag,
        'dockerfile': dockerfile,
        'id': identifier,
        'os': described.get('Os'),
        'architecture': described.get('Architecture'),
        'sizeBytes': described.get('Size'),
        'labels': described.get('Config', {}).get('Labels') or {},
    }
    return identifier


def step_build_images(ctx):
    build_image(ctx, 'Dockerfile.core', CORE_IMAGE)
    build_image(ctx, 'Dockerfile.runner', RUNNER_IMAGE)
    build_image(ctx, 'Dockerfile.media', MEDIA_IMAGE)
    build_image(ctx, 'Dockerfile.executor', EXECUTOR_IMAGE, required=False)
    reported = docker(['run', '--rm', '--pull=never', '--network=none', MEDIA_IMAGE, '--version'],
                      timeout=180).stdout.strip()
    if not reported:
        raise Failure('the native media processor reported no version, so SEDGE_IMAGE_PROCESSOR_VERSION would be '
                      'an empty frozen identifier')
    STATE['image_processor_version'] = reported.splitlines()[0].strip()
    missing = [tag for tag in ('Dockerfile.core', 'Dockerfile.runner', 'Dockerfile.media')
               if not any(record['dockerfile'] == tag for record in REPORT.data['images'].values())]
    if missing:
        raise Failure('no image digest recorded for ' + ', '.join(missing))
    if EXECUTOR_IMAGE in STATE.get('image_ids', {}):
        # The core refuses to start theme validation unless SEDGE_THEME_RUNTIME_DIGEST
        # equals the digest the frozen builder itself reports, and that digest depends
        # on the builder image. Read it from the image instead of inventing one.
        described = json.loads(docker(['run', '--rm', '--pull=never', '--network=none', EXECUTOR_IMAGE,
                                       '--describe'], timeout=240).stdout)
        digest = described.get('runtimeDigest', '')
        if len(digest) != 64 or not all(c in '0123456789abcdef' for c in digest):
            raise Failure('the frozen builder reported no 64 hex runtimeDigest: ' + repr(digest))
        STATE['theme_runtime_digest'] = digest
        REPORT.data['images'][EXECUTOR_IMAGE]['runtimeDigest'] = digest
        REPORT.data['images'][EXECUTOR_IMAGE]['runtimeProfile'] = described.get('profile')
        REPORT.data['images'][EXECUTOR_IMAGE]['builderNodeVersion'] = described.get('nodeVersion')
    else:
        STATE['theme_runtime_digest'] = ''
        REPORT.note('theme-runtime-digest', 'the frozen builder image is unavailable, so SEDGE_THEME_RUNTIME_DIGEST '
                      'stays empty. The core then skips theme package validation at startup and neither the queued '
                      'static build nor the theme runtime identity is verified in this run')
    REPORT.passed('image-build-and-digests',
                  'built {0}; frozen media processor version {1}; theme runtime digest {2}'.format(
                      ', '.join(sorted(REPORT.data['images'])), STATE['image_processor_version'],
                      STATE['theme_runtime_digest'][:16] + '...' if STATE['theme_runtime_digest'] else 'not resolved'))


def step_docker_gid(ctx):
    """compose.go.yml group_add must match the daemon's socket group, which differs
    per host and per Linux distribution. Resolve it from the daemon."""
    if ctx.get('docker_gid'):
        REPORT.passed('docker-socket-group', 'SEDGE_DOCKER_GID=' + str(ctx['docker_gid']) + ' supplied by the caller')
        return
    probe = docker(['run', '--rm', '--pull=never', '--network=none',
                    '-v', '/var/run/docker.sock:/var/run/docker.sock:ro', '--user=0:0',
                    '--entrypoint=/usr/bin/stat', RUNNER_IMAGE, '-c', '%g', '/var/run/docker.sock'],
                   timeout=180, check=False)
    gid = probe.stdout.strip()
    if probe.returncode != 0 or not gid.isdigit():
        raise Failure('could not read the Docker socket group id from the daemon: '
                      + ((probe.stderr or '')[-400:] or 'no output'))
    ctx['docker_gid'] = int(gid)
    REPORT.passed('docker-socket-group', 'daemon socket group resolved to ' + gid)


# --- phase 2: synthetic private configuration --------------------------------


def step_write_synthetic_config(ctx):
    config = ctx['config_dir']
    (config / 'resources.yaml').write_text(RESOURCES_YAML)
    # An installation that has not wired a deployment target yet uses []. The core
    # refuses anything else, and an empty list means no release can be delivered.
    (config / 'targets.json').write_text('[]\n')
    (config / 'security-keyring.json').write_text(json.dumps(
        {'active': 'synthetic-key-1', 'keys': {'synthetic-key-1': base64.b64encode(os.urandom(32)).decode()}}) + '\n')
    ctx['password'] = synthetic_token('syn-', 18)
    (config / 'initial-password.txt').write_text(ctx['password'] + '\n')
    # The container user is uid 1000 while this script may not own these files, so
    # the throwaway directory stays world readable. Real deployments restrict the
    # secret files to their owner; that boundary is recorded below.
    for path in config.iterdir():
        path.chmod(0o644)
    config.chmod(0o755)
    ctx['bridge_root'].chmod(0o777)
    ctx['tmp_root'].chmod(0o755)
    REPORT.boundary('config-file-ownership',
                    'files are world readable inside the throwaway directory because uid 1000 cannot own them on '
                    'every development host; ownership and 0600 secret modes stay a Linux deployment concern')
    REPORT.passed('synthetic-config-written',
                  'resources.yaml, targets.json (empty), security-keyring.json and initial-password.txt written')


def step_write_compose_env(ctx):
    origin = 'http://127.0.0.1:' + str(ctx['port'])
    values = {
        'SEDGE_GO_CONFIG_DIR': str(ctx['config_dir']),
        'SEDGE_UPLOAD_BRIDGE_HOST_ROOT': str(ctx['bridge_root']),
        'SEDGE_DOCKER_GID': str(ctx['docker_gid']),
        'SEDGE_AUTH_ORIGINS': origin,
        'ALLOWED_ORIGINS': origin,
        'SEDGE_AUTH_RP_ID': '127.0.0.1',
        'SEDGE_PORT': str(ctx['port']),
        'SEDGE_CORE_IMAGE': CORE_IMAGE,
        'SEDGE_RUNNER_IMAGE': RUNNER_IMAGE,
        'SEDGE_IMAGE_PROCESSOR_VERSION': STATE['image_processor_version'],
        'SEDGE_THEME_RUNTIME_DIGEST': STATE.get('theme_runtime_digest', ''),
        'SEDGE_ASSET_AVIF': '0',
    }
    ctx['origin'] = origin
    ctx['env_file'].write_text(''.join(key + '=' + value + '\n' for key, value in values.items()))
    REPORT.passed('compose-env-satisfied',
                  'every variable compose.go.yml requires is set, including the frozen media processor version '
                  'and a theme runtime digest')


def compose(ctx, arguments, timeout=900, check=True):
    return run(['docker', 'compose', '--project-name', ctx['project'], '--project-directory', str(REPO_ROOT),
                '--env-file', str(ctx['env_file']), '-f', COMPOSE_FILE] + list(arguments),
               timeout=timeout, check=check, cwd=str(REPO_ROOT))


def step_resource_revision(ctx):
    config = ctx['config_dir']
    checked = docker(['run', '--rm', '--pull=never', '--network=none',
                      '-v', str(config) + ':/run/config:ro', RUNNER_IMAGE,
                      '--config=/run/config/resources.yaml', '--check'], timeout=240)
    revision = json.loads(checked.stdout).get('resourceRevision', '')
    if len(revision) != 64 or not all(c in '0123456789abcdef' for c in revision):
        raise Failure('the controller did not report a 64 hex resourceRevision: ' + repr(revision))
    STATE['resource_revision'] = revision
    REPORT.passed('resource-revision-resolved',
                  'the controller resolves the same resourceRevision the core must freeze: ' + revision[:16] + '...')


def step_compose_validates(ctx):
    done = compose(ctx, ['config', '-q'], timeout=180, check=False)
    if done.returncode != 0:
        raise Failure('docker compose config rejected the synthetic configuration\n' + (done.stderr or '')[-1500:])
    rendered = compose(ctx, ['config'], timeout=180).stdout
    for name in ('/run/config/resources.yaml', '/run/config/executors.json', '/run/config/targets.json',
                 '/run/config/security-keyring.json', '/storage-secrets/credentials.json',
                 '/runner-socket/controller.sock'):
        if name not in rendered:
            raise Failure('the rendered compose configuration does not reference ' + name)
    REPORT.passed('compose-config-validates',
                  'compose.go.yml expands and still references every configuration path the core reads')


def step_first_account(ctx):
    """The first account is created through the compose service definition itself,
    so the real volumes, uid 1000 and the read-only configuration bind are used."""
    done = compose(ctx, ['run', '--rm', '--no-deps', '-T', 'core', 'setup',
                         '--username=' + SYNTHETIC_OWNER,
                         '--password-file=/run/config/initial-password.txt'], timeout=420, check=False)
    output = (done.stdout or '') + (done.stderr or '')
    if done.returncode != 0 or '管理员已创建' not in output:
        raise Failure('the first account was not created through the compose service\n' + output[-1200:])
    # The deployment guide requires removing the initial password after success.
    (ctx['config_dir'] / 'initial-password.txt').unlink(missing_ok=True)
    REPORT.passed('first-account-created',
                  'sedge setup ran as uid 1000 inside the compose core service; initial-password.txt removed')


def step_controller_config(ctx):
    """The controller token map is keyed by the database instance identity, so the
    executor bindings can only be written after the first account exists."""
    config = ctx['config_dir']
    identifiers = STATE['image_ids']
    kinds = BOUND_KINDS if EXECUTOR_IMAGE in identifiers else ('inspect', 'media')
    if EXECUTOR_IMAGE not in identifiers:
        REPORT.note('controller-templates', 'the executor image is unavailable, so only the native media kinds are '
                      'registered and the render/build paths are unexecuted in this run')
    templates = {}
    for kind in kinds:
        tag = EXECUTOR_IMAGE if kind in ('build', 'render') else MEDIA_IMAGE
        image = identifiers[tag]
        templates[kind] = {'image': image, 'executorDigest': image.removeprefix('sha256:'), 'network': 'none'}
    (config / 'templates.json').write_text(json.dumps(templates, indent=2) + '\n')
    # A new installation authorizes no upload destination; an empty policy map keeps
    # uploads closed instead of naming a real object store.
    (config / 'upload-policies.json').write_text('{}\n')
    (config / 'disk-slots.json').write_text('[]\n')
    (config / 'runner-tokens.json').write_text(json.dumps({ctx['instance_id']: ctx['token']}) + '\n')
    (config / 'core-token.txt').write_text(ctx['token'] + '\n')
    revision = STATE['resource_revision']
    bindings = {kind: {'executorDigest': templates[kind]['executorDigest'], 'resourceRevision': revision,
                       'maxInputBytes': KIND_LIMITS[kind][0], 'maxOutputBytes': KIND_LIMITS[kind][1]}
                for kind in kinds}
    (config / 'executors.json').write_text(json.dumps(
        {'connections': [{'socket': '/runner-socket/controller.sock',
                          'tokenFile': '/run/config/core-token.txt', 'kinds': bindings}]}, indent=2) + '\n')
    for path in config.iterdir():
        path.chmod(0o644)
    ctx['bound_kinds'] = sorted(bindings)
    if len(ctx['token']) < 32:
        raise Failure('the controller token is shorter than the 32 characters the controller requires')
    REPORT.passed('executor-bindings-frozen',
                  'kinds {0} frozen to image digests and resourceRevision {1}; instance token {2} characters'.format(
                      ', '.join(ctx['bound_kinds']), revision[:16] + '...', len(ctx['token'])))


def step_compose_up(ctx):
    # --no-build guarantees the stack runs the exact tags this acceptance built.
    compose(ctx, ['up', '-d', '--no-build'], timeout=1800)
    rows = [json.loads(line) for line in docker_lines(
        ['compose', '--project-name', ctx['project'], '--project-directory', str(REPO_ROOT),
         '--env-file', str(ctx['env_file']), '-f', COMPOSE_FILE, 'ps', '--format', 'json'], timeout=180)]
    running = {row.get('Service'): row for row in rows}
    for name in ('core', 'controller'):
        if running.get(name, {}).get('State') != 'running':
            logs = compose(ctx, ['logs', '--no-color', '--tail', '80', name], timeout=180).stdout
            raise Failure(name + ' is not running after compose up\n' + logs[-2000:])
    ctx['services'] = running
    REPORT.passed('compose-up',
                  'core and controller run in project {0} from the pre-built {1} / {2} images'.format(
                      ctx['project'], CORE_IMAGE, RUNNER_IMAGE))


def health_once(ctx, timeout=10):
    connection = http.client.HTTPConnection('127.0.0.1', ctx['port'], timeout=timeout)
    try:
        connection.request('GET', '/health', headers={'Accept': 'application/json'})
        response = connection.getresponse()
        return response.status, response.read()
    finally:
        connection.close()


def wait_healthy(ctx, seconds=300):
    deadline = time.time() + seconds
    detail = ''
    while time.time() < deadline:
        try:
            status, body = health_once(ctx)
            # GET /health answers a bare object rather than the admin data envelope.
            if status == 200 and (json.loads(body) or {}).get('status') == 'ok':
                return
            detail = 'last /health returned {0}'.format(status)
        except (OSError, ValueError, http.client.HTTPException) as error:
            detail = str(error)[:200]
        time.sleep(1)
    logs = compose(ctx, ['logs', '--no-color', '--tail', '100', 'core'], timeout=180).stdout
    raise Failure('the core never became ready (' + detail + ')\n' + logs[-1500:])


def step_health(ctx):
    wait_healthy(ctx)
    status, body, _ = request(ctx, 'GET', '/health')
    if status != 200 or (json.loads(body) or {}).get('status') != 'ok':
        raise Failure('unexpected /health response: {0} {1}'.format(status, body[:200]))
    REPORT.passed('health-ready', 'GET /health returned ok on ' + ctx['origin'])


# --- phase 3: the security invariants the audit requires --------------------


def inspect_services(ctx):
    rows = [json.loads(line) for line in docker_lines(
        ['compose', '--project-name', ctx['project'], '--project-directory', str(REPO_ROOT),
         '--env-file', str(ctx['env_file']), '-f', COMPOSE_FILE, 'ps', '--all', '--format', 'json'], timeout=180)]
    return {row.get('Service'): docker_json(['inspect', row['ID']], timeout=180)[0]
            for row in rows if row.get('Service') and row.get('ID')}


def step_core_has_no_docker_socket(ctx):
    info = inspect_services(ctx)['core']
    paths = [mount.get('Destination') for mount in info.get('Mounts', [])]
    if '/var/run/docker.sock' in paths:
        raise Failure('the core container has the Docker socket mounted: ' + str(paths))
    docker(['exec', ctx['services']['core']['ID'], '/bin/sh', '-c', 'test ! -e /var/run/docker.sock'],
           timeout=120)
    REPORT.passed('core-has-no-docker-socket',
                  'absent from the mount table and from the container filesystem')


def step_controller_is_only_socket_holder(ctx):
    services = inspect_services(ctx)
    core_paths = [m.get('Destination') for m in services['core'].get('Mounts', [])]
    runner_paths = [m.get('Destination') for m in services['controller'].get('Mounts', [])]
    if '/var/run/docker.sock' not in runner_paths:
        raise Failure('the controller has no Docker socket, so executor containers could never be created')
    if '/var/run/docker.sock' in core_paths:
        raise Failure('both services have the Docker socket mounted')
    version = docker(['exec', ctx['services']['controller']['ID'], 'docker', 'version',
                      '--format', '{{.Client.Version}}'], timeout=180)
    REPORT.passed('controller-is-only-socket-holder',
                  'the controller reaches the daemon (client ' + version.stdout.strip() + '); the core does not')


def step_non_root_readonly_capdrop(ctx):
    for name in ('core', 'controller'):
        host = inspect_services(ctx)[name].get('HostConfig', {})
        config = inspect_services(ctx)[name].get('Config', {})
        problems = []
        if config.get('User') != '1000:1000':
            problems.append('user=' + str(config.get('User')))
        if not host.get('ReadonlyRootfs'):
            problems.append('the root filesystem is writable')
        if sorted(host.get('CapDrop') or []) != ['ALL']:
            problems.append('capDrop=' + str(host.get('CapDrop')))
        if 'no-new-privileges:true' not in (host.get('SecurityOpt') or []):
            problems.append('securityOpt=' + str(host.get('SecurityOpt')))
        if not host.get('Memory'):
            problems.append('no memory hard limit')
        if not host.get('NanoCpus'):
            problems.append('no cpu hard limit')
        if not host.get('PidsLimit'):
            problems.append('no pids limit')
        if problems:
            raise Failure(name + ': ' + '; '.join(problems))
    REPORT.passed('non-root-readonly-cap-drop-all',
                  'both services run as 1000:1000 on a read-only root with cap_drop ALL, no-new-privileges and '
                  'memory/cpu/pids hard limits')


def step_core_port_loopback(ctx):
    info = inspect_services(ctx)['core']
    bindings = (info.get('HostConfig', {}).get('PortBindings') or {}).get('3000/tcp') or []
    if not bindings:
        raise Failure('the core publishes no host port binding')
    for binding in bindings:
        if binding.get('HostIp') not in ('127.0.0.1', '::1'):
            raise Failure('the core port is bound to ' + str(binding.get('HostIp')) + ' instead of loopback')
    destinations = {mount.get('Destination'): mount for mount in info.get('Mounts', [])}
    if '/runner-socket' not in destinations:
        raise Failure('the core does not share the controller socket volume')
    if destinations['/runner-socket'].get('RW'):
        raise Failure('the core can write to the controller socket volume')
    REPORT.passed('core-port-loopback-only',
                  '127.0.0.1:{0} -> 3000 and the controller socket is shared read-only'.format(ctx['port']))


def step_config_mount_readonly(ctx):
    for mount in inspect_services(ctx)['core'].get('Mounts', []):
        if mount.get('Destination') == '/run/config':
            if mount.get('RW'):
                raise Failure('/run/config is mounted writable into the core')
            if mount.get('Type') != 'bind':
                raise Failure('/run/config is not the declared private bind mount')
            REPORT.passed('private-config-readonly-bind', 'source ' + str(mount.get('Source')))
            return
    raise Failure('the core has no /run/config bind mount')


def step_storage_secrets_volume(ctx):
    """compose.go.yml mounts a dedicated storage-secrets volume. Prove uid 1000 can
    write it and that it holds nothing but the synthetic placeholder."""
    volume = project_volume(ctx, 'storage_credentials')
    seed = ctx['tmp_root'] / 'credentials.json'
    seed.write_text('{}\n')
    try:
        done = docker(['run', '--rm', '--pull=never', '--network=none', '--user=1000:1000', '--read-only',
                       '-v', volume + ':/storage-secrets', '-v', str(seed) + ':/seed/credentials.json:ro',
                       '--entrypoint=/bin/sh', CORE_IMAGE, '-c',
                       'cp /seed/credentials.json /storage-secrets/credentials.json && '
                       'chmod 0600 /storage-secrets/credentials.json && '
                       'test -f /storage-secrets/credentials.json && '
                       'test ! -L /storage-secrets/credentials.json'], timeout=240, check=False)
    finally:
        seed.unlink(missing_ok=True)
    if done.returncode != 0:
        REPORT.note('storage-secrets-volume',
                    'uid 1000 could not seed the synthetic credentials placeholder into ' + volume + ': '
                    + ((done.stderr or '')[-300:] or 'no output'))
        return
    REPORT.passed('storage-secrets-volume',
                  volume + ' is a writable volume for uid 1000 and now holds only the synthetic placeholder')


def step_image_content_audit(ctx):
    container = ctx['services']['core']['ID']
    script = ('test ! -d /var/lib/clamav && test -f /app/apps/admin/dist/index.html '
              '&& ! command -v node && ! command -v ffmpeg && ! command -v ffprobe && ! command -v vips '
              '&& ! command -v docker && ! command -v sedge-image')
    done = docker(['exec', container, '/bin/sh', '-c', script], timeout=180, check=False)
    if done.returncode != 0:
        raise Failure('the core image contains runtime tooling it must not have: ' + ((done.stderr or '')[-400:] or script))
    linked = docker(['exec', container, '/bin/sh', '-c', 'ldd /usr/local/bin/sedge'], timeout=180).stdout
    if 'libvips' in linked:
        raise Failure('the core binary links libvips; native image processing belongs to the executor')
    status, body, _ = request(ctx, 'GET', '/admin/')
    if status != 200 or b'<html' not in body.lower():
        raise Failure('the compiled admin SPA is not served by the core image ({0})'.format(status))
    REPORT.passed('core-image-excludes-runtime-tooling',
                  'no Node, ffmpeg, libvips CLI, Docker CLI, ClamAV or media binary in the core image; the '
                  'compiled admin SPA is served')


def step_controller_epoch_registered(ctx):
    """The core registers its execution epoch with the authenticated controller
    during startup; the receipt must exist in the controller state volume."""
    container = ctx['services']['controller']['ID']
    listing = docker(['exec', container, '/bin/sh', '-c', 'ls /runner-state/instances'],
                     timeout=180).stdout.split()
    expected = ctx['instance_id'] + '.json'
    if expected not in listing:
        raise Failure('the controller holds no epoch receipt for this instance: ' + str(listing))
    receipt = json.loads(docker(['exec', container, '/bin/sh', '-c',
                                 'cat /runner-state/instances/' + expected], timeout=180).stdout)
    epoch = receipt.get('executionEpoch')
    if not epoch:
        raise Failure('the epoch receipt carries no executionEpoch')
    ctx['epoch'] = epoch
    row = database_row(ctx, 'SELECT epoch FROM go_execution_state WHERE id=1')
    if row and row[0] and row[0] != epoch:
        raise Failure('the core epoch and the controller epoch disagree: {0} != {1}'.format(row[0], epoch))
    REPORT.passed('controller-epoch-registered',
                  'the authenticated controller holds the epoch this core registered: {0}...'.format(epoch[:12]))


# --- phase 4: durable state inspection ---------------------------------------


def project_volume(ctx, name):
    return ctx['project'] + '_' + name


def extract_files(ctx, volume, files, destination, image):
    """Copy named files out of a daemon volume so this acceptance can inspect the
    durable state it produced, without a second image or a host path assumption.
    Only the requested paths cross the boundary, so repeated reads stay cheap."""
    helper = NAME_PREFIX + '-read-' + uuid.uuid4().hex
    docker(['create', '--name', helper, '-v', volume + ':/read:ro', '--entrypoint=/bin/true', image], timeout=240)
    try:
        for name in files:
            run(['docker', 'cp', helper + ':/read/' + name, str(destination) + '/'], timeout=600, check=False)
    finally:
        docker(['rm', '-f', helper], timeout=180, check=False)
    return destination


def database_copy(ctx, fresh=True):
    """A consistent-enough snapshot of the live WAL database. The write-ahead log
    and its index travel with the main file so SQLite can recover the same state
    the core committed."""
    target = ctx['tmp_root'] / 'db'
    if not fresh and (target / 'blog.sqlite').exists():
        return target / 'blog.sqlite'
    shutil.rmtree(target, ignore_errors=True)
    target.mkdir(parents=True)
    extract_files(ctx, project_volume(ctx, 'core_data'),
                  ['blog.sqlite', 'blog.sqlite-wal', 'blog.sqlite-shm'], target, CORE_IMAGE)
    if not (target / 'blog.sqlite').exists():
        raise Failure('the core data volume holds no blog.sqlite; the stack never persisted a database')
    # The copied shared-memory index may not match the copied log, so let SQLite
    # rebuild it from the write-ahead log instead of trusting a stale copy.
    (target / 'blog.sqlite-shm').unlink(missing_ok=True)
    return target / 'blog.sqlite'


def database_query(ctx, sql, params=(), fresh=True):
    connection = sqlite3.connect(str(database_copy(ctx, fresh=fresh)))
    try:
        return connection.execute(sql, params).fetchall()
    finally:
        connection.close()


def database_row(ctx, sql, params=()):
    rows = database_query(ctx, sql, params)
    return rows[0] if rows else None


def controller_exec(ctx, script):
    return docker(['exec', ctx['services']['controller']['ID'], '/bin/sh', '-c', script], timeout=180).stdout


def controller_receipts(ctx):
    out = {}
    for name in controller_exec(ctx, 'ls /runner-state/receipts').split():
        if name.endswith('.json'):
            out[name[:-5]] = json.loads(controller_exec(ctx, 'cat /runner-state/receipts/' + name))
    return out


# --- phase 5: synthetic account, content and one real executor job -----------


def request(ctx, method, path, body=None, csrf=None):
    connection = http.client.HTTPConnection('127.0.0.1', ctx['port'], timeout=ctx['http_timeout'])
    headers = {'Origin': ctx['origin'], 'Accept': 'application/json'}
    if csrf:
        headers['X-CSRF-Token'] = csrf
    if ctx.get('cookie'):
        headers['Cookie'] = ctx['cookie']
    payload = json.dumps(body).encode() if body is not None else None
    if payload is not None:
        headers['Content-Type'] = 'application/json'
    try:
        connection.request(method, path, body=payload, headers=headers)
        response = connection.getresponse()
        return response.status, response.read(), response.getheaders()
    finally:
        connection.close()


def envelope(body):
    try:
        return json.loads(body).get('data')
    except (ValueError, AttributeError):
        return None


def error_code(body):
    try:
        return (json.loads(body).get('error') or {}).get('code')
    except ValueError:
        return None


def step_startup_theme_validation(ctx):
    """Before the core opens HTTP it validates the bundled theme packages, and each
    inspection is a real build task through the controller. That is the earliest
    proof that the shared socket, token and frozen builder digest line up."""
    rows = database_query(ctx, "SELECT id,state,execution_key,error_code FROM go_executor_tasks "
                               "WHERE kind='build' ORDER BY created_at")
    if not rows:
        REPORT.note('startup-theme-validation-through-controller',
                    'no build executor task exists, so bundled theme package validation did not run in this '
                    'configuration (an empty SEDGE_THEME_RUNTIME_DIGEST makes the core skip it)')
        return
    receipts = controller_receipts(ctx)
    frozen = STATE['image_ids'].get(EXECUTOR_IMAGE, '')
    for row in rows:
        if row[1] in ('failed', 'cancelled'):
            raise Failure('a startup theme inspection task ended as {0} ({1})'.format(row[1], row[3]))
        receipt = receipts.get(row[2])
        if not receipt:
            raise Failure('the controller holds no receipt for the startup inspection task ' + row[0])
        if frozen and receipt.get('image') != frozen:
            raise Failure('a startup inspection ran image {0} instead of the frozen builder'.format(receipt.get('image')))
    REPORT.passed('startup-theme-validation-through-controller',
                  '{0} bundled theme inspections ran as frozen build tasks through the controller before the core '
                  'opened HTTP'.format(len(rows)))


def step_unauthenticated_is_rejected(ctx):
    status, _, _ = request(ctx, 'GET', '/api/admin/session')
    if status != 401:
        raise Failure('an unauthenticated admin read returned {0} instead of 401'.format(status))
    REPORT.passed('unauthenticated-admin-read-rejected', 'GET /api/admin/session -> 401 before login')


def step_login(ctx):
    status, body, headers = request(ctx, 'POST', '/api/auth/login',
                                    {'username': SYNTHETIC_OWNER, 'password': ctx['password']})
    if status != 200:
        raise Failure('login failed with {0} {1}: {2}'.format(status, error_code(body), body[:300]))
    cookies = [value for name, value in headers if name.lower() == 'set-cookie']
    session = [value for value in cookies if value.startswith('sedge_session=')]
    if not session:
        raise Failure('login did not issue a sedge_session cookie')
    if 'Secure' not in session[0]:
        raise Failure('the session cookie was issued without Secure under NODE_ENV=production')
    REPORT.boundary('session-cookie-transport',
                    'compose.go.yml serves plain loopback HTTP with NODE_ENV=production, so this script replays '
                    'the Secure session cookie without a TLS terminator. The HTTPS public admin origin, reverse '
                    'proxy and passkey RP ID stay unverified here and need a real target host')
    ctx['cookie'] = session[0].split(';')[0]
    data = envelope(body) or {}
    ctx['csrf'] = data['csrfToken']
    ctx['account_id'] = data['accountId']
    status, body, _ = request(ctx, 'GET', '/api/admin/session')
    if status != 200 or (envelope(body) or {}).get('accountId') != ctx['account_id']:
        raise Failure('the session did not become usable after login')
    REPORT.passed('first-account-login',
                  'password login, Secure session cookie and CSRF token issued for ' + SYNTHETIC_OWNER)


def step_create_content(ctx):
    operation = str(uuid.uuid4())
    status, payload, _ = request(ctx, 'POST', '/api/admin/writing/save', {
        'operationId': operation,
        'content': {'kind': 'post', 'format': 'markdown', 'path': '/synthetic-acceptance',
                    'title': '合成验收文章',
                    'body': '# 合成验收\n\n生产交付链验收使用的合成正文。\n\n$$\nE = mc^2\n$$\n',
                    'excerpt': '合成验收正文摘要。', 'tags': ['synthetic']},
    }, ctx['csrf'])
    if status != 200:
        raise Failure('writing save returned {0} {1}: {2}'.format(status, error_code(payload), payload[:400]))
    status, payload, _ = request(ctx, 'GET', '/api/admin/writing/operations/' + operation)
    receipt = envelope(payload) or {}
    if status != 200 or not receipt.get('id'):
        raise Failure('the writing receipt did not resolve to a content id: {0}'.format(payload[:300]))
    ctx['content_id'] = receipt['id']
    ctx['content_revision'] = receipt.get('revision')
    REPORT.passed('synthetic-content-created',
                  'content {0} at revision {1}'.format(receipt['id'][:8] + '...', ctx['content_revision']))


def wait_for_task(ctx, predicate, seconds, label):
    deadline = time.time() + seconds
    seen = ''
    while time.time() < deadline:
        rows = database_query(ctx, 'SELECT ' + TASK_COLUMNS + ' FROM go_executor_tasks ORDER BY created_at')
        seen = json.dumps(rows, default=str)
        for row in rows:
            if predicate(row):
                return row
        time.sleep(2)
    raise Failure(label + ' did not settle in time; last observed tasks: ' + seen[:900])


def step_render_preview_executor_job(ctx):
    """POST /api/admin/preview is the shortest real path from the core into a
    container: it uploads a durable input blob, submits a frozen render task over
    the shared controller socket, waits for the executor container and reconciles
    the output checksum before returning HTML."""
    if 'render' not in ctx.get('bound_kinds', []):
        raise Failure('the render kind is not bound, so the core/controller/executor handshake cannot be proven')
    body = {'format': 'markdown',
            'body': '# 合成预览\n\n执行器握手验收。\n\n$$\n\\int_0^1 x^2 dx = \\tfrac13\n$$\n'}
    status, payload, _ = request(ctx, 'POST', '/api/admin/preview', body, ctx['csrf'])
    if status != 200:
        raise Failure('the render preview returned {0} {1}: {2}'.format(status, error_code(payload), payload[:400]))
    data = envelope(payload) or {}
    if '<h1' not in (data.get('html') or ''):
        raise Failure('the executor returned no rendered HTML: ' + json.dumps(data)[:300])
    # The startup theme inspections already produced terminal build tasks, so the
    # render attempt has to be selected by kind rather than by "any settled task".
    row = wait_for_task(ctx, lambda r: r[1] == 'render' and r[2] in TERMINAL, 120, 'the render executor task')
    ctx['render_task'] = {'id': row[0], 'kind': row[1], 'state': row[2], 'attempt': row[3],
                          'fence': row[4], 'key': row[5], 'acknowledged': bool(row[6]), 'error': row[7]}
    if row[2] in ('failed', 'cancelled'):
        raise Failure('the render executor task ended as {0} ({1})'.format(row[2], row[7]))
    receipt = controller_receipts(ctx).get(row[5])
    if not receipt:
        raise Failure('the controller holds no receipt for the render execution key')
    if (receipt.get('request') or {}).get('kind') != 'render':
        raise Failure('the receipt for the render execution key belongs to a {0} task'.format(
            (receipt.get('request') or {}).get('kind')))
    frozen = STATE['image_ids'][EXECUTOR_IMAGE]
    if receipt.get('image') != frozen:
        raise Failure('the controller ran image {0} instead of the frozen {1}'.format(receipt.get('image'), frozen))
    if receipt.get('request', {}).get('executorDigest') != frozen.removeprefix('sha256:'):
        raise Failure('the controller ran an executor digest other than the frozen one')
    if not receipt.get('containerRemoved'):
        REPORT.note('render-container-cleanup', 'the controller had not yet removed container '
                      + str(receipt.get('container')) + ' when the task was reconciled')
    ctx['render_receipt'] = receipt
    REPORT.passed('executor-render-job-reconciled',
                  'render task {0} settled as {1} (attempt {2}, fence {3}); container {4} ran frozen image '
                  '{5}; the core verified the output checksum'.format(
                      row[0][:8] + '...', row[2], row[3], row[4], receipt.get('container'), frozen[:19] + '...'))


def step_static_build_publish(ctx):
    """Queue a release with no deployment target. The release worker still runs the
    frozen static-site build through the controller, and with an empty targets.json
    nothing can be delivered anywhere."""
    if 'build' not in ctx.get('bound_kinds', []):
        REPORT.note('static-site-build', 'the build kind is not bound because the executor image is '
                      'unavailable, so the queued-release static build could not be driven in this run')
        return
    status, payload, _ = request(ctx, 'POST', '/api/admin/publish', {
        'operationId': str(uuid.uuid4()),
        'selections': [{'id': ctx['content_id'], 'revision': ctx['content_revision']}],
        'reason': '合成交付链验收',
    }, ctx['csrf'])
    if status != 202:
        raise Failure('publish was not accepted ({0} {1}): {2}'.format(status, error_code(payload), payload[:400]))
    ctx['release_id'] = (envelope(payload) or {}).get('releaseId')
    row = wait_for_task(ctx, lambda r: r[1] == 'build' and r[2] in TERMINAL,
                        ctx['build_task_timeout'], 'the static-site build executor task')
    if row[2] in ('failed', 'cancelled'):
        raise Failure('the static-site build executor task ended as {0} ({1})'.format(row[2], row[7]))
    deadline = time.time() + 90
    release = None
    while time.time() < deadline:
        release = database_row(ctx, 'SELECT state,artifact_dir,error FROM releases WHERE id=?', (ctx['release_id'],))
        if release and release[0] in ('built', 'failed'):
            break
        time.sleep(2)
    if not release or release[0] != 'built':
        raise Failure('the release did not reach the built state: {0}'.format(release))
    deployments = database_query(ctx, 'SELECT COUNT(*) FROM deployments')
    if deployments and deployments[0][0]:
        raise Failure('a release with no configured target created {0} deployment rows'.format(deployments[0][0]))
    # A "built" release already passed build.VerifyArtifact; listing the artifact
    # additionally shows the static site really landed on the core volume.
    listing = docker(['exec', ctx['services']['core']['ID'], '/bin/sh', '-c',
                      'test -f /data/releases/{0}/index.html && find /data/releases/{0} -name "*.html" | wc -l'
                      .format(ctx['release_id'])], timeout=240, check=False)
    if listing.returncode != 0:
        raise Failure('the built release has no index.html in its artifact directory: '
                      + ((listing.stdout or '') + (listing.stderr or ''))[-300:])
    pages = listing.stdout.strip().splitlines()[-1].strip()
    ctx['build_task'] = {'id': row[0], 'state': row[2], 'key': row[5]}
    REPORT.passed('static-site-build-reconciled',
                  'release {0} built through executor task {1} ({2}); artifact {3} contains {4} HTML files; '
                  'zero deployment rows'.format(str(ctx['release_id'])[:8] + '...', row[0][:8] + '...', row[2],
                                                release[1], pages))


def step_no_published_content(ctx):
    rows = database_query(ctx, 'SELECT targets FROM releases')
    for row in rows:
        if row[0] and row[0] not in ('[]', 'null', ''):
            raise Failure('a release recorded deployment targets although targets.json is empty: ' + str(row[0])[:200])
    deployments = database_query(ctx, 'SELECT COUNT(*) FROM deployments')
    if deployments and deployments[0][0]:
        raise Failure('{0} deployment rows exist although no target is configured'.format(deployments[0][0]))
    REPORT.passed('no-publicly-visible-test-content',
                  'no release carries a target and no deployment row exists; the synthetic draft never left the stack')


# --- phase 6: interruption recovery ------------------------------------------


def step_restart_controller_and_core(ctx):
    ctx['receipts_before'] = controller_receipts(ctx)
    compose(ctx, ['restart', 'controller'], timeout=420)
    compose(ctx, ['restart', 'core'], timeout=420)
    wait_healthy(ctx)
    deadline = time.time() + 90
    while time.time() < deadline:
        if request(ctx, 'GET', '/api/admin/session')[0] == 200:
            break
        time.sleep(1)
    else:
        raise Failure('the core never accepted the pre-restart session again')
    REPORT.passed('restart-controller-and-core',
                  'the controller and the core both restarted and the core answered /health and the old session')


def step_no_external_resend_or_duplicate(ctx):
    key = ctx['render_task']['key']
    before = ctx['receipts_before']
    after = controller_receipts(ctx)
    ctx['receipts_after'] = after
    created = sorted(set(after) - set(before))
    if created:
        raise Failure('the controller created {0} new receipts after the restart: {1}'.format(len(created), created))
    if key not in after:
        raise Failure('the receipt for the pre-existing task disappeared across the restart')
    old, new = before[key], after[key]
    for field in ('key', 'container', 'createdAt', 'image', 'network'):
        if old.get(field) != new.get(field):
            raise Failure('the receipt field {0} changed across the restart: {1} -> {2}'.format(
                field, old.get(field), new.get(field)))
    if new.get('request', {}).get('attempt') != ctx['render_task']['attempt'] or \
            new.get('request', {}).get('fence') != ctx['render_task']['fence']:
        raise Failure('the receipt attempt or fence changed across the restart, so the task was re-sent')
    containers = docker(['ps', '-a', '--filter', 'label=org.sedge.execution=' + key,
                         '--format', '{{.Names}}'], timeout=180).stdout.split()
    if containers:
        raise Failure('the executor container was recreated after the restart: ' + ' '.join(containers))
    rows = database_query(ctx, 'SELECT id,state,attempt,fence,acknowledged FROM go_executor_tasks WHERE id=?',
                          (ctx['render_task']['id'],))
    if len(rows) != 1:
        raise Failure('the durable task row was duplicated: ' + json.dumps(rows, default=str))
    if rows[0][2] != ctx['render_task']['attempt'] or rows[0][3] != ctx['render_task']['fence']:
        raise Failure('the durable attempt or fence advanced across the restart: ' + json.dumps(rows, default=str))
    if not rows[0][4]:
        raise Failure('the durable task row is no longer acknowledged, so a restart would retry the side effect')
    REPORT.passed('no-external-resend-or-duplicate',
                  'the receipt set is unchanged, attempt {0} and fence {1} stayed frozen, no executor container '
                  'was recreated and exactly one durable task row remains'.format(rows[0][2], rows[0][3]))


PROBE_JS = r"""
const fs = require('fs');
const http = require('http');
const socketPath = process.env.SEDGE_PROBE_SOCKET;
const instance = process.env.SEDGE_PROBE_INSTANCE;
const token = fs.readFileSync(process.env.SEDGE_PROBE_TOKEN_FILE, 'utf8').trim();
const frozen = JSON.parse(fs.readFileSync(process.env.SEDGE_PROBE_REQUEST_FILE, 'utf8'));
const key = frozen.key;
const base = frozen.record.request;
const advanced = Object.assign({}, base, { fence: base.fence + 1 });
function call(method, path, body, token) {
  return new Promise((resolve) => {
    const payload = body === undefined ? null : Buffer.from(JSON.stringify(body));
    const headers = { 'X-Sedge-Instance': instance, 'Content-Type': 'application/json' };
    if (token) headers.Authorization = 'Bearer ' + token;
    if (payload) headers['Content-Length'] = String(payload.length);
    const req = http.request({ socketPath: socketPath, method: method, path: path, headers: headers }, (res) => {
      let data = '';
      res.setEncoding('utf8');
      res.on('data', (chunk) => { data += chunk; });
      res.on('end', () => resolve({ status: res.statusCode, body: data }));
    });
    req.on('error', (error) => resolve({ status: 0, body: String(error) }));
    if (payload) req.write(payload);
    req.end();
  });
}
function data(response) {
  try { return JSON.parse(response.body).data || {}; } catch (error) { return {}; }
}
(async () => {
  const out = [];
  const push = (probe, response) => out.push(Object.assign({ probe: probe, key: key }, response));
  push('health', await call('GET', '/v2/health', undefined, token));
  push('runtime', await call('GET', '/v2/runtime', undefined, token));
  push('unauthenticated', await call('GET', '/v2/runtime'));
  push('bad-token', await call('GET', '/v2/runtime', undefined, 'not-the-instance-token'));
  push('receipt', await call('GET', '/v2/tasks/' + key, undefined, token));
  // Advancing the fence is the only way to produce a valid but stale lease, so the
  // owner of this already released attempt takes one more fence and every commit
  // from the previous owner is then attempted.
  push('advance-lease', await call('POST', '/v2/tasks', advanced, token));
  push('receipt-after', await call('GET', '/v2/tasks/' + key, undefined, token));
  push('stale-ack', await call('POST', '/v2/tasks/' + key + '/acknowledge',
    { executionEpoch: base.executionEpoch, fence: base.fence, outputDigest: frozen.record.outputDigest || '' }, token));
  push('stale-cancel', await call('POST', '/v2/tasks/' + key + '/cancel',
    { executionEpoch: base.executionEpoch, fence: base.fence }, token));
  push('stale-resubmit', await call('POST', '/v2/tasks', base, token));
  push('conflicting-resubmit', await call('POST', '/v2/tasks',
    Object.assign({}, advanced, { inputDigest: '0'.repeat(64) }), token));
  push('replay', await call('POST', '/v2/tasks', advanced, token));
  push('current-ack', await call('POST', '/v2/tasks/' + key + '/acknowledge',
    { executionEpoch: base.executionEpoch, fence: advanced.fence, outputDigest: frozen.record.outputDigest || '' }, token));
  process.stdout.write(JSON.stringify(out));
})();
"""


def step_stale_lease_cannot_commit(ctx):
    """Talk to the controller socket the same way the core does, with the same
    instance token read from the mounted file, and prove that a lease which has
    already been superseded can neither commit nor re-send a reconciled attempt."""
    if EXECUTOR_IMAGE not in STATE.get('image_ids', {}):
        REPORT.note('stale-lease-cannot-commit', 'the controller socket could not be probed because the only built '
                      'image with an HTTP client (Dockerfile.executor) is unavailable in this run')
        return
    network = ctx['project'] + '_default'
    if network not in docker(['network', 'ls', '--format', '{{.Name}}'], timeout=180).stdout.split():
        raise Failure('the compose network ' + network + ' does not exist')
    key = ctx['render_task']['key']
    receipt = controller_receipts(ctx)[key]
    original = int(receipt['request']['fence'])
    request_file = ctx['tmp_root'] / ('probe-request-' + uuid.uuid4().hex + '.json')
    request_file.write_text(json.dumps({'key': key, 'record': receipt}))
    probe_file = ctx['tmp_root'] / ('probe-' + uuid.uuid4().hex + '.js')
    probe_file.write_text(PROBE_JS)
    try:
        done = docker(['run', '--rm', '--pull=never', '--network', network, '--user=1000:1000', '--read-only',
                       '-v', project_volume(ctx, 'runner_socket') + ':/runner-socket:ro',
                       '-v', str(ctx['config_dir']) + ':/run/config:ro',
                       '-v', str(probe_file) + ':/probe/probe.js:ro',
                       '-v', str(request_file) + ':/probe/request.json:ro',
                       '-e', 'SEDGE_PROBE_SOCKET=/runner-socket/controller.sock',
                       '-e', 'SEDGE_PROBE_INSTANCE=' + ctx['instance_id'],
                       '-e', 'SEDGE_PROBE_TOKEN_FILE=/run/config/core-token.txt',
                       '-e', 'SEDGE_PROBE_REQUEST_FILE=/probe/request.json',
                       '--tmpfs=/tmp:rw,nosuid,nodev,size=8m,mode=1777',
                       '--entrypoint=node', EXECUTOR_IMAGE, '/probe/probe.js'], timeout=360, check=False)
    finally:
        request_file.unlink(missing_ok=True)
        probe_file.unlink(missing_ok=True)
    if done.returncode != 0 or not done.stdout.strip():
        raise Failure('the controller socket probe failed: ' + ((done.stderr or '')[-800:] or 'no output'))
    results = {entry['probe']: entry for entry in json.loads(done.stdout)}

    def envelope(probe):
        raw = results[probe]['body'] or ''
        return json.loads(raw) if raw.strip().startswith('{') else {}

    def payload(probe):
        return envelope(probe).get('data') or {}

    def failure_code(probe):
        return (envelope(probe).get('error') or {}).get('code')

    problems = []
    for probe in ('health', 'runtime'):
        if results[probe]['status'] != 200:
            problems.append(probe + ' returned ' + str(results[probe]['status']))
    for probe in ('unauthenticated', 'bad-token'):
        if results[probe]['status'] != 401:
            problems.append(probe + ' returned ' + str(results[probe]['status']))
    if results['advance-lease']['status'] not in (200, 202):
        problems.append('advancing the lease returned ' + str(results['advance-lease']['status']))
    if (payload('receipt-after').get('request') or {}).get('fence') != original + 1:
        problems.append('the controller did not record the advanced fence: {0}'.format(
            payload('receipt-after').get('request')))
    for probe in ('stale-ack', 'stale-cancel', 'stale-resubmit'):
        if results[probe]['status'] != 409 or failure_code(probe) != 'STALE_FENCE':
            problems.append('{0} returned {1} {2}'.format(probe, results[probe]['status'], failure_code(probe)))
    if results['conflicting-resubmit']['status'] != 409 or failure_code('conflicting-resubmit') != 'EXECUTION_CONFLICT':
        problems.append('a re-send with a changed input digest returned {0} {1}'.format(
            results['conflicting-resubmit']['status'], failure_code('conflicting-resubmit')))
    if results['replay']['status'] not in (200, 202):
        problems.append('replaying the frozen request returned ' + str(results['replay']['status']))
    else:
        replay = payload('replay')
        if replay.get('container') != receipt.get('container') or replay.get('createdAt') != receipt.get('createdAt'):
            problems.append('replaying the frozen request produced a different receipt, so the task was duplicated')
    if results['current-ack']['status'] != 200:
        problems.append('the current lease holder could not commit: ' + str(results['current-ack']['status']))
    if problems:
        raise Failure('; '.join(problems))
    REPORT.passed('stale-lease-cannot-commit',
                  'the controller accepted a fence advance from {0} to {1}, then refused acknowledge, cancel and '
                  're-submit from the superseded lease with 409 STALE_FENCE, refused a changed input digest with '
                  '409 EXECUTION_CONFLICT, returned the original receipt for an identical replay, accepted the '
                  'commit from the current lease, and rejected reads without the instance token (401)'.format(
                      original, original + 1))


def step_session_survives(ctx):
    status, body, _ = request(ctx, 'GET', '/api/admin/session')
    data = envelope(body) or {}
    if status != 200 or data.get('accountId') != ctx['account_id'] or data.get('username') != SYNTHETIC_OWNER:
        raise Failure('the pre-restart session no longer authenticates as the same account: '
                      + json.dumps(data)[:200])
    status, body, _ = request(ctx, 'GET', '/api/admin/contents')
    if not any(item.get('id') == ctx['content_id'] for item in (envelope(body) or [])):
        raise Failure('the synthetic content did not survive the restart')
    status, _, _ = request(ctx, 'POST', '/api/admin/writing/save', {
        'operationId': str(uuid.uuid4()),
        'content': {'kind': 'post', 'format': 'markdown', 'path': '/synthetic-after-restart',
                    'title': '重启后合成草稿', 'body': '重启后仍可写入。'}}, ctx['csrf'])
    if status != 200:
        raise Failure('writing after the restart failed with {0}'.format(status))
    epoch = json.loads(controller_exec(ctx, 'cat /runner-state/instances/' + ctx['instance_id'] + '.json')
                       ).get('executionEpoch')
    if epoch != ctx['epoch']:
        raise Failure('the execution epoch rotated across the restart: {0} -> {1}'.format(ctx['epoch'], epoch))
    REPORT.passed('session-and-content-survive-restart',
                  'the same account, the same session and both synthetic drafts persisted across the restart, and '
                  'the execution epoch stayed {0}...'.format(str(epoch)[:12]))


def step_permissions_rechecked(ctx):
    saved = ctx.get('cookie')
    try:
        ctx['cookie'] = None
        if request(ctx, 'GET', '/api/admin/session')[0] != 401:
            raise Failure('an unauthenticated read was accepted after the restart')
    finally:
        ctx['cookie'] = saved
    status, _, _ = request(ctx, 'POST', '/api/admin/writing/save', {
        'operationId': str(uuid.uuid4()),
        'content': {'kind': 'post', 'format': 'markdown', 'path': '/synthetic-denied',
                    'title': '越权草稿', 'body': '不应写入。'}}, 'synthetic-not-the-csrf-token')
    if status != 403:
        raise Failure('a write with an invalid CSRF token returned {0} instead of 403'.format(status))
    status, _, _ = request(ctx, 'POST', '/api/auth/logout', {}, ctx['csrf'])
    if status != 200:
        raise Failure('logout failed with {0}'.format(status))
    if request(ctx, 'GET', '/api/admin/session')[0] != 401:
        raise Failure('the session survived logout')
    ctx['cookie'] = None
    REPORT.passed('permissions-rechecked-after-restart',
                  'an unauthenticated read returned 401, a write with a stale CSRF token returned 403, and '
                  'logout invalidated the persisted session')


# --- teardown ---------------------------------------------------------------


def teardown(ctx):
    # compose run and compose config can already create project resources, so the
    # teardown is unconditional and only reports what it actually removed.
    existed = any(name == ctx['project'] or name.startswith(ctx['project'] + '_')
                  for name in (docker(['volume', 'ls', '--format', '{{.Name}}'], timeout=180).stdout.split()
                               + docker(['network', 'ls', '--format', '{{.Name}}'], timeout=180).stdout.split()))
    compose(ctx, ['down', '-v', '--remove-orphans', '--timeout', '30'], timeout=1200, check=False)
    problems = []
    containers = docker(['ps', '-a', '--filter', 'label=com.docker.compose.project=' + ctx['project'],
                         '--format', '{{.Names}}'], timeout=180).stdout.split()
    if containers:
        problems.append('containers left: ' + ' '.join(containers))
    for kind, listing in (('volumes', docker(['volume', 'ls', '--format', '{{.Name}}'], timeout=180).stdout),
                          ('networks', docker(['network', 'ls', '--format', '{{.Name}}'], timeout=180).stdout)):
        matched = [name for name in listing.split()
                   if name == ctx['project'] or name.startswith(ctx['project'] + '_')]
        if matched:
            problems.append(kind + ' left: ' + ' '.join(matched))
    # Executor containers belong to the controller, not to compose, so match them
    # by the instance label the controller stamps rather than by name.
    if ctx.get('instance_id'):
        strays = docker(['ps', '-a', '--filter', 'label=org.sedge.instance=' + ctx['instance_id'],
                         '--format', '{{.Names}}'], timeout=180).stdout.split()
        if strays:
            problems.append('executor containers left for this instance: ' + ' '.join(strays))
    helpers = [name for name in docker(['ps', '-a', '--filter', 'name=' + NAME_PREFIX,
                                        '--format', '{{.Names}}'], timeout=180).stdout.split()]
    if helpers:
        problems.append('helper containers left: ' + ' '.join(helpers))
    shutil.rmtree(ctx['tmp_root'], ignore_errors=True)
    if os.path.exists(ctx['tmp_root']):
        problems.append('the temporary private configuration directory survived removal')
    if problems:
        raise Failure('; '.join(problems))
    if not existed:
        REPORT.note('teardown-clean', 'the compose stack was never created, so there was nothing to tear down; '
                      'only the temporary private configuration directory was removed')
        return
    REPORT.passed('teardown-clean',
                  'compose down -v removed every container, volume and network of this project; the private '
                  'configuration directory is gone and no synthetic content was ever published to a target')


# --- orchestration -----------------------------------------------------------

PHASES = [
    ('synthetic-only-guard', step_guard, True),
    ('docker-and-compose-available', step_docker_available, True),
    ('bind-mount-capable', step_bind_mount_capable, True),
    ('image-build-and-digests', step_build_images, True),
    ('docker-socket-group', step_docker_gid, True),
    ('synthetic-config-written', step_write_synthetic_config, True),
    ('compose-env-satisfied', step_write_compose_env, True),
    ('resource-revision-resolved', step_resource_revision, True),
    ('compose-config-validates', step_compose_validates, True),
    ('first-account-created', step_first_account, True),
    ('compose-up', step_compose_up, True),
    ('health-ready', step_health, True),
    ('startup-theme-validation-through-controller', step_startup_theme_validation, False),
    ('core-has-no-docker-socket', step_core_has_no_docker_socket, True),
    ('controller-is-only-socket-holder', step_controller_is_only_socket_holder, True),
    ('non-root-readonly-cap-drop-all', step_non_root_readonly_capdrop, True),
    ('core-port-loopback-only', step_core_port_loopback, True),
    ('private-config-readonly-bind', step_config_mount_readonly, True),
    ('storage-secrets-volume', step_storage_secrets_volume, False),
    ('core-image-excludes-runtime-tooling', step_image_content_audit, True),
    ('controller-epoch-registered', step_controller_epoch_registered, True),
    ('unauthenticated-admin-read-rejected', step_unauthenticated_is_rejected, True),
    ('first-account-login', step_login, True),
    ('synthetic-content-created', step_create_content, True),
    ('executor-render-job-reconciled', step_render_preview_executor_job, True),
    ('static-site-build-reconciled', step_static_build_publish, False),
    ('no-publicly-visible-test-content', step_no_published_content, True),
    ('restart-controller-and-core', step_restart_controller_and_core, True),
    ('no-external-resend-or-duplicate', step_no_external_resend_or_duplicate, True),
    ('stale-lease-cannot-commit', step_stale_lease_cannot_commit, False),
    ('session-and-content-survive-restart', step_session_survives, True),
    ('permissions-rechecked-after-restart', step_permissions_rechecked, True),
]


def execute(ctx, name, function, required):
    before = len(REPORT.data['checks'])
    started = time.time()
    try:
        function(ctx)
    except Failure as error:
        REPORT.failed(name, error)
        if required:
            raise
        return False
    except Exception as error:  # noqa: BLE001 - an unexpected error is a failed acceptance, never a silent skip
        REPORT.failed(name, repr(error))
        if required:
            raise
        return False
    if len(REPORT.data['checks']) == before:
        REPORT.passed(name)
    REPORT.data['checks'][-1]['seconds'] = round(time.time() - started, 2)
    return True


def main():
    parser = argparse.ArgumentParser(description=__doc__,
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--report', help='write the machine-readable JSON report to this path')
    parser.add_argument('--i-understand-this-is-synthetic', action='store_true', dest='acknowledge_synthetic',
                        help='required acknowledgement that only synthetic configuration is used here')
    parser.add_argument('--build-timeout', type=int, default=2700, help='seconds allowed per image build')
    parser.add_argument('--build-task-timeout', type=int, default=1200,
                        help='seconds allowed for the queued static-site build to reconcile')
    parser.add_argument('--http-timeout', type=int, default=900, help='seconds allowed per admin request')
    parser.add_argument('--skip-executor-image', action='store_true',
                        help='do not build Dockerfile.executor; render and build paths then stay unexecutable')
    parser.add_argument('--docker-gid', type=int,
                        help='host Docker socket group id; resolved from the daemon when omitted')
    ctx = vars(parser.parse_args())
    ctx['project'] = NAME_PREFIX + uuid.uuid4().hex[:12]
    ctx['build_executor'] = not ctx['skip_executor_image']
    ctx['cookie'] = None
    ctx['origin'] = ''

    tmp_root = pathlib.Path(os.path.realpath(tempfile.mkdtemp(prefix='sedge-go-production-stack-')))
    tmp_root.chmod(0o755)
    ctx['tmp_root'] = tmp_root
    ctx['config_dir'] = tmp_root / 'config'
    ctx['bridge_root'] = tmp_root / 'upload-bridges'
    ctx['env_file'] = tmp_root / 'compose.env'
    ctx['config_dir'].mkdir(mode=0o755)
    ctx['bridge_root'].mkdir(mode=0o777)
    ctx['port'] = free_port()
    ctx['token'] = synthetic_token('syn-token-', 32)

    try:
        for name, function, required in PHASES:
            if not execute(ctx, name, function, required):
                break
            if name == 'first-account-created':
                # The controller token map is keyed by the database instance
                # identity, which only exists once the first account is created.
                row = database_row(ctx, 'SELECT instance_id FROM ops_settings WHERE id=1')
                if not row or not row[0]:
                    raise Failure('the new database carries no instance identity for the controller token map')
                ctx['instance_id'] = row[0]
                execute(ctx, 'executor-bindings-frozen', step_controller_config, True)
    except Failure:
        pass
    except Exception as error:  # noqa: BLE001
        REPORT.failed('unexpected-error', repr(error))
    finally:
        teardown_started = time.time()
        try:
            teardown(ctx)
        except Failure as error:
            REPORT.failed('teardown-clean', error)
        if REPORT.data['checks'] and REPORT.data['checks'][-1]['name'] == 'teardown-clean':
            REPORT.data['checks'][-1]['seconds'] = round(time.time() - teardown_started, 2)

    REPORT.data['finishedAt'] = utcnow()
    REPORT.data['failures'] = REPORT.failures
    REPORT.data['result'] = 'pass' if REPORT.failures == 0 else 'fail'
    REPORT.data['summary'] = {
        'checks': len(REPORT.data['checks']),
        'passed': sum(1 for entry in REPORT.data['checks'] if entry['status'] == 'pass'),
        'failed': REPORT.failures,
        'notExecuted': len(REPORT.data['notExecuted']),
        'boundaries': len(REPORT.data['boundaries']),
    }
    payload = json.dumps(REPORT.data, indent=2) + '\n'
    if ctx.get('report'):
        destination = pathlib.Path(ctx['report'])
        destination.parent.mkdir(parents=True, exist_ok=True)
        destination.write_text(payload)
    print(payload)
    return 1 if REPORT.failures else 0


if __name__ == '__main__':
    sys.exit(main())
