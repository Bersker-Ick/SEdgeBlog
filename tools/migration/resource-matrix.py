#!/usr/bin/env python3
"""Bounded, authenticated local Linux core benchmark on synthetic isolated data.

No existing database, browser fixture, controller, provider or secret is read.
The optional cross-build check only inspects generated ELF files; execution is
reported separately. JSON receipts retain each measurement and its boundary.
"""
import argparse
import concurrent.futures
import hashlib
import http.client
import json
import math
import os
import pathlib
import secrets
import shutil
import socket
import statistics
import struct
import subprocess
import tempfile
import threading
import time
import urllib.parse
import uuid

parser = argparse.ArgumentParser()
parser.add_argument('--core', default='sedge-core:migration-v2')
parser.add_argument('--runner', default='sedge-runner:migration-v2')
parser.add_argument('--output', default='.local/go-migration/resource-matrix.json')
parser.add_argument('--cross-binaries', default='.local/go-migration/resource-cross')
parser.add_argument('--sizes', default='100,1000')
parser.add_argument('--concurrency', default='1,4,16')
parser.add_argument('--phase-seconds', type=float, default=4)
parser.add_argument('--idle-seconds', type=float, default=5)
args = parser.parse_args()
sizes = [int(v) for v in args.sizes.split(',')]
levels = [int(v) for v in args.concurrency.split(',')]
if not sizes or any(n < 16 or n > 2000 for n in sizes) or levels != sorted(set(levels)) or any(n < 1 or n > 16 for n in levels):
    parser.error('sizes must be 16..2000 and concurrency unique sorted 1..16')
if not 2 <= args.phase_seconds <= 15 or not 2 <= args.idle_seconds <= 15:
    parser.error('phase/idle seconds must be 2..15')
root = pathlib.Path(tempfile.mkdtemp(prefix='sedge-resource-'))
root.chmod(0o755)
containers = []
report = {'schemaVersion': 1, 'createdAt': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()),
          'scope': 'local synthetic Linux core; no executor load or external provider', 'phases': [], 'passed': False}


def command(command_args, timeout=180):
    proc = subprocess.run(command_args, capture_output=True, timeout=timeout)
    if proc.returncode:
        # Never return command text: it can contain a mounted secret path or token.
        raise RuntimeError('local container command failed; see owned-container state in receipt')
    return proc.stdout


def docker_run(image, arguments=(), mounts=(), env=None, create=False, limit='256m', cpus=2, binary=None):
    name = 'sedge-resource-' + uuid.uuid4().hex
    containers.append(name)
    cmd = ['docker', 'create' if create else 'run', '--name', name, '--pull=never', '--network=bridge' if create else '--network=none',
           '--user=1000:1000', '--read-only', '--cap-drop=ALL', '--security-opt=no-new-privileges',
           '--pids-limit=128', '--cpus=' + str(cpus), '--memory=' + limit, '--memory-swap=' + limit,
           '--tmpfs=/tmp:rw,nosuid,nodev,noexec,size=32m,mode=1777']
    if create:
        cmd += ['-p', '127.0.0.1::3000']
    if binary:
        path, executable = binary
        cmd += ['-v', str(path.resolve()) + ':/usr/local/bin/' + executable + ':ro']
    for mount in mounts:
        cmd += ['-v', mount]
    for key, value in (env or {}).items():
        cmd += ['-e', key + '=' + value]
    return name, command(cmd + [image] + list(arguments))


class UnixConnection(http.client.HTTPConnection):
    def __init__(self, path):
        super().__init__('localhost', timeout=3)
        self.path = path

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(3)
        self.sock.connect(self.path)


class StatisticsStream:
    def __init__(self, docker_socket, name):
        self.samples = []
        self.error = None
        self.connection = UnixConnection(docker_socket)
        self.stop = threading.Event()
        self.thread = threading.Thread(target=self.read, args=(name,), daemon=True)
        self.thread.start()

    def read(self, name):
        try:
            self.connection.request('GET', '/containers/' + name + '/stats?stream=1')
            response = self.connection.getresponse()
            if response.status != 200:
                raise RuntimeError('Docker statistics endpoint unavailable')
            while not self.stop.is_set():
                line = response.readline()
                if not line:
                    break
                sample = json.loads(line)
                memory = sample.get('memory_stats', {})
                stats = memory.get('stats', {})
                cpu, previous = sample.get('cpu_stats', {}), sample.get('precpu_stats', {})
                delta = cpu.get('cpu_usage', {}).get('total_usage', 0) - previous.get('cpu_usage', {}).get('total_usage', 0)
                system_delta = cpu.get('system_cpu_usage', 0) - previous.get('system_cpu_usage', 0)
                percent = delta / system_delta * cpu.get('online_cpus', 1) * 100 if delta >= 0 and system_delta > 0 else None
                self.samples.append({'at': time.monotonic(), 'cpuPercent': percent, 'memoryCurrentBytes': memory.get('usage', 0),
                                     'workingSetBytes': max(0, memory.get('usage', 0) - stats.get('inactive_file', stats.get('total_inactive_file', 0))),
                                     'anonymousBytes': stats.get('anon', stats.get('rss'))})
        except Exception as error:
            if not self.stop.is_set():
                self.error = type(error).__name__

    def summary(self, start, end):
        values = [v for v in self.samples if start <= v['at'] <= end]
        cpu = [v['cpuPercent'] for v in values if v['cpuPercent'] is not None]
        return {'sampleCount': len(values), 'peakSampledCPUPercent': max(cpu) if cpu else None,
                'peakSampledWorkingSetBytes': max((v['workingSetBytes'] for v in values), default=None),
                'peakSampledCgroupMemoryBytes': max((v['memoryCurrentBytes'] for v in values), default=None)}

    def close(self):
        self.stop.set()
        self.connection.close()
        self.thread.join(timeout=4)


def process_snapshot(name):
    raw = command(['docker', 'exec', name, '/bin/cat', '/proc/1/status', '/sys/fs/cgroup/memory.events', '/sys/fs/cgroup/cpu.stat']).decode()
    result = {}
    for line in raw.splitlines():
        fields = line.replace(':', '').split()
        if fields and fields[0] in ['VmRSS', 'VmHWM', 'Threads', 'oom', 'oom_kill', 'high', 'max', 'nr_throttled', 'throttled_usec', 'usage_usec']:
            result[fields[0]] = int(fields[1]) * (1024 if len(fields) > 2 and fields[2] == 'kB' else 1)
    return result


def percentiles(values):
    sorted_values = sorted(values)
    def p(q):
        return sorted_values[min(len(sorted_values) - 1, max(0, math.ceil(q * len(sorted_values)) - 1))] if sorted_values else None
    return {'samples': len(values), 'p50Ms': p(.5), 'p95Ms': p(.95), 'p99Ms': p(.99), 'maxMs': max(values) if values else None}


stats_stream = None
try:
    info = json.loads(command(['docker', 'info', '--format', '{{json .}}']))
    report['dockerHost'] = {k: info.get(k) for k in ['NCPU', 'MemTotal', 'Architecture', 'OSType', 'ServerVersion']}
    report['images'] = {key: json.loads(command(['docker', 'image', 'inspect', image]))[0] for key, image in [('core', args.core), ('runner', args.runner)]}
    report['images'] = {key: {k: value[k] for k in ['Id', 'Architecture', 'Os', 'Size']} for key, value in report['images'].items()}
    report['clientPlatform'] = os.uname().sysname + '/' + os.uname().machine
    context = json.loads(command(['docker', 'context', 'inspect']))[0]
    endpoint = context['Endpoints']['docker']['Host']
    if not endpoint.startswith('unix://'):
        raise RuntimeError('this local benchmark requires a Unix Docker endpoint for exact statistics')
    report['crossCompilation'] = []
    for architecture, machine in [('amd64', 62), ('arm64', 183)]:
        for binary in ['sedge', 'sedge-runner']:
            path = pathlib.Path(args.cross_binaries) / ('linux-' + architecture) / binary
            item = {'target': 'linux/' + architecture, 'binary': binary, 'executedByThisCheck': False}
            if path.exists():
                data = path.read_bytes()
                actual = struct.unpack('<H' if data[5] == 1 else '>H', data[18:20])[0]
                item.update({'bytes': len(data), 'sha256': hashlib.sha256(data).hexdigest(), 'elfMachine': actual,
                             'passed': data[:4] == b'\x7fELF' and actual == machine})
            else:
                item.update({'passed': False, 'reason': 'binary absent; run Dockerfile.resource-cross first'})
            report['crossCompilation'].append(item)
    if not all(item['passed'] for item in report['crossCompilation']):
        raise RuntimeError('cross-compiled ELF verification failed; benchmark not started')
    architecture = report['images']['core']['Architecture']
    native = {'aarch64': 'arm64', 'x86_64': 'amd64'}.get(info.get('Architecture'), info.get('Architecture'))
    if architecture != native or report['images']['runner']['Architecture'] != native:
        raise RuntimeError('core and runner base images must match the native Docker architecture')
    binary_root = pathlib.Path(args.cross_binaries).resolve() / ('linux-' + architecture)
    core_binary, runner_binary = (binary_root / 'sedge', 'sedge'), (binary_root / 'sedge-runner', 'sedge-runner')
    report['executionMethod'] = 'native cross-built binaries mounted read-only into recorded Debian base images'
    report['otherRunningContainersBefore'] = command(['docker', 'ps', '--format', '{{.ID}} {{.Image}} {{.Status}}']).decode().splitlines()
    compact = None
    report['configurationMatrix'] = []
    for host_gib, profile in [(2, 'compact'), (4, 'standard'), (8, 'balanced'), (16, 'throughput')]:
        cfg = root / ('resources-' + profile + '.yaml')
        cfg.write_text('schemaVersion: 1\nprofile: ' + profile + '\n')
        _, raw = docker_run(args.runner, ['--config=/config.yaml', '--check'], [str(cfg) + ':/config.yaml:ro'], limit='128m', binary=runner_binary)
        resolved = json.loads(raw)
        budget = resolved['config']['resources']
        if profile == 'compact':
            compact = resolved['config']
        sum_bytes = sum(budget[key] for key in ['coreMemory', 'controllerMemory', 'taskMemoryPool', 'extraReserve'])
        report['configurationMatrix'].append({'hostGiB': host_gib, 'profile': profile, 'budget': budget,
            'resourceRevision': resolved['resourceRevision'], 'core': resolved['config']['core'], 'goMemoryTarget': resolved['config']['core']['goMemoryTarget'],
            'passed': sum_bytes == budget['memoryBudget'] and budget['memoryBudget'] + budget['hostReserve'] == host_gib << 30 and math.isclose(resolved['config']['core']['cpu'] + budget['controllerCpu'] + budget['taskCpuPool'], 2 if host_gib == 2 else 8 if host_gib == 16 else 4),
            'validation': 'configuration mathematics only; no high-capacity runtime load'})
    if not all(item['passed'] for item in report['configurationMatrix']):
        raise RuntimeError('profile memory/CPU mathematics failed; benchmark not started')
    assert compact is not None
    core_limit = str(compact['resources']['coreMemory'])
    core_cpus = compact['core']['cpu']
    core_soft = compact['core']['goMemoryTarget']
    for directory in ['data', 'credentials']:
        (root / directory).mkdir(mode=0o777)
        (root / directory).chmod(0o777)
    password = secrets.token_urlsafe(24)
    (root / 'password').write_text(password)
    mounts = [str(root / 'data') + ':/data', str(root / 'credentials') + ':/storage-secrets', str(root / 'resources-compact.yaml') + ':/resources.yaml:ro']
    env = {'NODE_ENV': 'test', 'SEDGE_RESOURCES_FILE': '/resources.yaml', 'SEDGE_AUTH_ORIGINS': 'http://localhost:3000',
           'SEDGE_AUTH_RP_ID': 'localhost', 'ALLOWED_ORIGINS': 'http://localhost:3000', 'GOMEMLIMIT': str(core_soft) + 'B', 'GOMAXPROCS': str(math.ceil(core_cpus))}
    docker_run(args.core, ['setup', '--username=owner', '--password-file=/password'], mounts + [str(root / 'password') + ':/password:ro'], env, limit=core_limit, cpus=core_cpus, binary=core_binary)
    core, _ = docker_run(args.core, ['serve'], mounts, env, create=True, limit=core_limit, cpus=core_cpus, binary=core_binary)
    start = time.monotonic()
    command(['docker', 'start', core])
    inspection = json.loads(command(['docker', 'inspect', core]))[0]
    port = int(inspection['NetworkSettings']['Ports']['3000/tcp'][0]['HostPort'])
    for _ in range(200):
        try:
            c = http.client.HTTPConnection('127.0.0.1', port, timeout=1)
            c.request('GET', '/health')
            r = c.getresponse(); r.read(); c.close()
            if r.status == 200:
                break
        except OSError:
            pass
        time.sleep(.01)
    else:
        raise RuntimeError('core cold start failed')
    report['coldStart'] = {'dockerStartToHealthMs': (time.monotonic() - start) * 1000, 'process': process_snapshot(core)}
    report['limits'] = {'referenceHostProfileBytes': 2 << 30, 'coreMemoryBytes': inspection['HostConfig']['Memory'],
                        'coreCPUQuota': inspection['HostConfig']['NanoCpus'] / 1e9, 'swapBytes': inspection['HostConfig']['MemorySwap'],
                        'coreSoftMemoryBytes': core_soft, 'maxRequests': compact['core']['maxRequests'], 'executorsConfigured': False}
    stats_stream = StatisticsStream(urllib.parse.urlparse(endpoint).path, core)
    idle_start = time.monotonic(); time.sleep(args.idle_seconds)
    report['idle'] = {'seconds': args.idle_seconds, 'process': process_snapshot(core), **stats_stream.summary(idle_start, time.monotonic())}
    session = http.client.HTTPConnection('127.0.0.1', port, timeout=30)
    session.request('POST', '/api/auth/login', json.dumps({'username': 'owner', 'password': password}), {'Content-Type': 'application/json', 'Origin': 'http://localhost:3000'})
    response = session.getresponse(); data = json.loads(response.read())
    if response.status != 200:
        raise RuntimeError('synthetic authentication failed')
    cookie = response.getheader('Set-Cookie').split(';')[0]
    csrf = data['data']['csrfToken']; session.close()
    headers = {'Content-Type': 'application/json', 'Origin': 'http://localhost:3000', 'Cookie': cookie, 'X-CSRF-Token': csrf}
    records = []
    failures = []
    # Fixed 4 KiB ASCII Markdown per article; body content does not change list topology.
    article_body = '# Synthetic resource test\n\n' + ('Paragraph for bounded local content workload.\n' * 100)
    article_body = article_body[:4096]
    report['dataset'] = {'bodyBytesPerArticle': len(article_body.encode()), 'sizes': sizes, 'seededThroughAuthenticatedHTTP': True}
    seed = http.client.HTTPConnection('127.0.0.1', port, timeout=30)
    for target in sizes:
        seed_start = time.monotonic()
        while len(records) < target:
            index = len(records)
            payload = {'title': 'Synthetic ' + str(index), 'path': '/resource-' + str(index), 'body': article_body}
            seed.request('POST', '/api/admin/contents', json.dumps(payload), headers)
            response = seed.getresponse(); raw = response.read()
            if response.status != 201:
                raise RuntimeError('authenticated seed write failed with HTTP ' + str(response.status))
            saved = json.loads(raw)['data']
            records.append({'id': saved['id'], 'revision': saved['revision'], 'payload': payload})
        seed_seconds = time.monotonic() - seed_start
        for concurrency in levels:
            begin = time.monotonic(); deadline = begin + args.phase_seconds
            before = process_snapshot(core)
            def worker(index):
                connection = http.client.HTTPConnection('127.0.0.1', port, timeout=30)
                record = records[index]
                latency = {'list': [], 'write': []}; received = 0; local_errors = []
                calls = 0
                try:
                    while (time.monotonic() < deadline or calls < math.ceil(96 / concurrency)) and calls < 2048:
                        kind = 'list' if calls % 2 == 0 else 'write'
                        started = time.monotonic()
                        if kind == 'list':
                            connection.request('GET', '/api/admin/contents', headers=headers)
                        else:
                            payload = dict(record['payload'], baseRevision=record['revision'])
                            connection.request('PUT', '/api/admin/contents/' + record['id'], json.dumps(payload), headers)
                        response = connection.getresponse(); body = response.read(); received += len(body)
                        elapsed = (time.monotonic() - started) * 1000
                        if response.status != 200:
                            local_errors.append({'operation': kind, 'status': response.status}); break
                        decoded = json.loads(body)['data']
                        if kind == 'list' and len(decoded) != target:
                            local_errors.append({'operation': kind, 'reason': 'unexpected authenticated list count'}); break
                        if kind == 'write':
                            record['revision'] = decoded['revision']
                        latency[kind].append(elapsed); calls += 1
                except Exception as error:
                    local_errors.append({'reason': type(error).__name__})
                finally:
                    connection.close()
                return latency, received, local_errors
            with concurrent.futures.ThreadPoolExecutor(max_workers=concurrency) as pool:
                values = list(pool.map(worker, range(concurrency)))
            end = time.monotonic()
            latency = {key: [x for v in values for x in v[0][key]] for key in ['list', 'write']}
            errors = [e for value in values for e in value[2]]
            after = process_snapshot(core)
            phase = {'contentCount': target, 'concurrency': concurrency, 'durationSeconds': end - begin,
                     'seedSeconds': seed_seconds, 'list': percentiles(latency['list']), 'write': percentiles(latency['write']),
                     'responseBytes': sum(v[1] for v in values), 'errors': errors, 'processAfter': after,
                     'averageCPUPercent': (after['usage_usec'] - before['usage_usec']) / ((end - begin) * 1e6) * 100,
                     'cpuThrottledMicroseconds': after['throttled_usec'] - before['throttled_usec'],
                     **stats_stream.summary(begin, end)}
            report['phases'].append(phase)
            failures += errors
            if errors:
                raise RuntimeError('authenticated workload failed; completed phases preserved')
    seed.close()
    report['finalProcess'] = process_snapshot(core)
    report['statisticsError'] = stats_stream.error
    for item in report['crossCompilation']:
        if item['target'] == 'linux/' + architecture:
            item['executedByThisCheck'] = True
    report['passed'] = not failures and not stats_stream.error and report['finalProcess']['oom_kill'] == 0 and all(v['sampleCount'] > 0 for v in report['phases']) and all(v['passed'] for v in report['configurationMatrix'] + report['crossCompilation'])
except Exception as error:
    report['error'] = str(error)
finally:
    if stats_stream:
        stats_stream.close()
    for name in reversed(containers):
        subprocess.run(['docker', 'rm', '-f', name], capture_output=True, timeout=30)
    shutil.rmtree(root)
    output = pathlib.Path(args.output)
    output.parent.mkdir(parents=True, exist_ok=True)
    output.write_text(json.dumps(report, indent=2) + '\n')
    print(json.dumps({'passed': report['passed'], 'report': str(output), 'phases': len(report['phases']), 'error': report.get('error')}))
if not report['passed']:
    raise SystemExit(1)
