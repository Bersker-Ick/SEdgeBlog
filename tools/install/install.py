#!/usr/bin/env python3
"""Prepare and manage one isolated Linux Docker SEdgeBlog installation."""
import argparse
import fcntl
import http.client
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import socket
import stat
import subprocess
import sys
import time
import urllib.error
import urllib.request
from urllib.parse import urlsplit

FORMAT = 1
PROFILES = ('compact', 'standard', 'balanced', 'throughput')
KINDS = {'build': 'executor', 'render': 'executor', 'media': 'media', 'inspect': 'media', 'upload': 'upload'}
IMAGES = ('core', 'runner', 'executor', 'media', 'upload')
LIMIT = 1 << 30
INODES = 20000


class InstallError(Exception):
    pass


def encoded(value):
    return (json.dumps(value, ensure_ascii=False, indent=2) + '\n').encode()


def read_json(path):
    if path.is_symlink() or not path.is_file():
        raise InstallError(f'缺少或不安全的配置文件：{path}')
    return json.loads(path.read_text())


def atomic(path, data, *, owner=False):
    if path.is_symlink():
        raise InstallError(f'拒绝符号链接：{path}')
    temp = path.with_name('.' + path.name + '.' + secrets.token_hex(6))
    try:
        with temp.open('xb') as stream:
            stream.write(data)
            stream.flush()
            os.fsync(stream.fileno())
        temp.chmod(0o600)
        if owner:
            os.chown(temp, 1000, 1000)
        os.replace(temp, path)
        descriptor = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(descriptor)
        finally:
            os.close(descriptor)
    finally:
        temp.unlink(missing_ok=True)


def once(path, data, *, owner=False):
    if path.exists() or path.is_symlink():
        if path.is_symlink() or not path.is_file() or path.read_bytes() != data:
            raise InstallError(f'现有文件与安装配置不同，已保留：{path}')
    else:
        atomic(path, data, owner=owner)


def safe_root(value):
    path = Path(value)
    if not path.is_absolute() or not re.fullmatch(r'/[A-Za-z0-9_./-]+', value):
        raise InstallError('安装目录须为不含空格的绝对路径，仅可含英文、数字、点、短横线和下划线')
    if '..' in path.parts or len(path.parts) < 3 or path.resolve() != path:
        raise InstallError('安装目录不能是根目录、一级目录或经过符号链接')
    return path


def checked_origin(value):
    try:
        parsed = urlsplit(value)
        _ = parsed.port
    except ValueError as error:
        raise InstallError('管理地址格式无效') from error
    if parsed.scheme not in ('http', 'https') or not parsed.hostname or parsed.username or parsed.password or parsed.query or parsed.fragment or parsed.path:
        raise InstallError('管理地址必须是精确 origin，例如 https://admin.example.com，末尾不带斜杠')
    if parsed.scheme == 'http' and parsed.hostname not in ('localhost', '127.0.0.1', '::1'):
        raise InstallError('HTTP 仅允许本机地址，通过 SSH 隧道访问；公网域名需要 HTTPS')
    return value


class Installation:
    def __init__(self, root):
        self.root = root
        self.config = root / 'config'
        self.meta = None

    def command(self, arguments, *, capture=True):
        result = subprocess.run([str(x) for x in arguments], stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=False)
        if result.returncode:
            # Commands never carry credentials. Private diagnostics are not printed.
            log = self.root / 'last-command.log'
            if (self.root / 'installation.json').is_file():
                atomic(log, result.stdout + b'\n' + result.stderr)
                raise InstallError(f'{Path(str(arguments[0])).name} 执行失败；诊断保存在 {log}')
            raise InstallError(f'{Path(str(arguments[0])).name} 环境检查失败，尚未写入配置')
        return result.stdout

    def docker(self, *arguments):
        return self.command(['docker', *arguments])

    def run_image(self, kind, arguments, *, mounts=(), environment=None):
        command = ['run', '--rm', '--network=none', '--cap-drop=ALL', '--security-opt=no-new-privileges', '--read-only', '--tmpfs=/tmp:rw,nosuid,nodev,noexec,size=64m']
        for source, destination, readonly in mounts:
            command += ['--mount', f'type=bind,src={source},dst={destination}' + (',readonly' if readonly else '')]
        for key, value in (environment or {}).items():
            command += ['--env', f'{key}={value}']
        return self.docker(*command, self.images[kind], *arguments)

    def preflight(self):
        if sys.platform != 'linux' or os.geteuid() != 0:
            raise InstallError('此命令需由 Linux Docker 主机的 root 运行（sudo）；--plan 可在其他平台查看')
        for executable in ('docker', 'mount', 'umount', 'findmnt', 'mkfs.ext4', 'losetup'):
            if shutil.which(executable) is None:
                raise InstallError(f'缺少命令：{executable}；请先安装 Docker Compose、util-linux 和 e2fsprogs')
        if os.environ.get('DOCKER_HOST') not in (None, '', 'unix:///var/run/docker.sock'):
            raise InstallError('不支持远程 Docker；请在 daemon 所在 Linux 主机执行')
        endpoint = json.loads(self.docker('context', 'inspect'))[0]['Endpoints']['docker']['Host']
        if endpoint != 'unix:///var/run/docker.sock':
            raise InstallError('当前 Docker context 不是本机 /var/run/docker.sock')
        self.docker('compose', 'version')
        data_root = Path(self.docker('info', '--format', '{{.DockerRootDir}}').decode().strip()).resolve()
        if self.root == data_root or data_root in self.root.parents:
            raise InstallError('安装目录必须位于 Docker data-root 之外')
        sock = Path('/var/run/docker.sock').stat()
        if not stat.S_ISSOCK(sock.st_mode):
            raise InstallError('Docker socket 无效')
        self.docker_gid = sock.st_gid

    def load(self):
        self.meta = read_json(self.root / 'installation.json')
        if self.meta.get('format') != FORMAT or self.meta.get('root') != str(self.root) or not re.fullmatch(r'[a-f0-9]{12}', self.meta.get('id', '')):
            raise InstallError('目录没有有效安装归属标记；拒绝接管')
        self.images = read_json(self.root / 'images.json')
        for kind, image in self.images.items():
            if kind not in IMAGES or not re.fullmatch(r'sha256:[a-f0-9]{64}', image):
                raise InstallError('固定镜像清单无效')

    def provision(self, args):
        marker = self.root / 'installation.json'
        if marker.exists():
            self.load()
            if any(self.meta[key] != getattr(args, key) for key in ('origin', 'profile', 'port')):
                raise InstallError('重跑安装必须沿用原 origin、profile 与 port；配置变更通过维护页处理')
        else:
            if any(self.root.iterdir()):
                raise InstallError('安装目录非空且无归属标记；请指定新目录，已有数据不会被接管')
            self.meta = {'format': FORMAT, 'id': secrets.token_hex(6), 'root': str(self.root), 'origin': args.origin, 'profile': args.profile, 'port': args.port}
            atomic(marker, encoded(self.meta))
            self.images = {}
            atomic(self.root / 'images.json', encoded(self.images))
        for directory in ('config', 'console', 'data', 'credentials', 'runner-state', 'runner-socket', 'upload-bridges', 'upload-slot'):
            target = self.root / directory
            if target.is_symlink() or (target.exists() and not target.is_dir()):
                raise InstallError(f'目录不安全：{target}')
            target.mkdir(mode=0o700, exist_ok=True)
            if directory != 'upload-slot' or not os.path.ismount(target):
                os.chown(target, 1000, 1000)
                target.chmod(0o700)
        supplied = {}
        for pair in args.image:
            kind, separator, image = pair.partition('=')
            if separator != '=' or kind not in IMAGES or not image or image.startswith('-'):
                raise InstallError('--image 格式为 core=IMAGE；种类为 core/runner/executor/media/upload')
            supplied[kind] = image
        for kind in IMAGES:
            if kind in self.images:
                self.docker('image', 'inspect', self.images[kind])
                continue
            print(f'准备 {kind} 镜像…', flush=True)
            image = supplied.get(kind, f'sedge-install-{kind}:{self.meta["id"]}')
            if kind not in supplied:
                self.docker('build', '-f', str(args.repo / f'Dockerfile.{kind}'), '-t', image, str(args.repo))
            digest = self.docker('image', 'inspect', '--format', '{{.Id}}', image).decode().strip()
            if not re.fullmatch(r'sha256:[a-f0-9]{64}', digest):
                raise InstallError('镜像未返回完整 SHA256 ID')
            self.images[kind] = digest
            atomic(self.root / 'images.json', encoded(self.images))
        print('生成资源与执行器配置…', flush=True)
        mounts = [(self.config, '/run/config', True)]
        resource = self.config / 'resources.yaml'
        if not resource.exists():
            once(resource, self.run_image('core', ['resources', 'generate', '--profile', args.profile]), owner=True)
        self.run_image('core', ['resources', 'doctor', '--source=/run/config/resources.yaml'], mounts=mounts)
        resolved = json.loads(self.run_image('runner', ['--check', '--config=/run/config/resources.yaml'], mounts=mounts))
        if resolved['config']['profile'] != args.profile:
            raise InstallError('已有资源配置档位与安装参数不一致')
        once(self.root / 'compose.resources.yml', self.run_image('core', ['resources', 'compose', '--source=/run/config/resources.yaml'], mounts=mounts))
        token_path = self.config / 'core-token.txt'
        if not token_path.exists():
            once(token_path, (secrets.token_urlsafe(48) + '\n').encode(), owner=True)
        token = token_path.read_text().strip()
        if not re.fullmatch(r'[A-Za-z0-9_-]{64}', token):
            raise InstallError('实例通信 token 格式无效')
        instance_file = self.root / 'instance.json'
        if instance_file.exists():
            instance = read_json(instance_file)
        else:
            data_mounts = [(self.root / 'data', '/data', False)]
            if (self.root / 'data' / 'blog.sqlite').exists():
                prepared = read_json(self.root / 'data' / 'blog.sqlite.installation.json')
                instance = json.loads(self.run_image('core', ['instance', 'inspect', '--db=/data/blog.sqlite'], mounts=data_mounts))
                if not instance.get('prepared') or prepared.get('instanceId') != instance.get('instanceId'):
                    raise InstallError('已有数据库与本次初始化标记不匹配，拒绝接管')
            else:
                instance = json.loads(self.run_image('core', ['instance', 'init', '--db=/data/blog.sqlite'], mounts=data_mounts))
            if instance.get('adminCount') != 0 or not instance.get('instanceId'):
                raise InstallError('初始化未返回空实例标识')
            instance = {'instanceId': instance['instanceId'], 'adminCount': 0}
            once(instance_file, encoded(instance))
        once(self.config / 'runner-tokens.json', encoded({instance['instanceId']: token}), owner=True)
        once(self.config / 'targets.json', encoded([]), owner=True)
        if not (self.config / 'provider.env').exists():
            once(self.config / 'provider.env', b'', owner=True)
        once(self.config / 'upload-policies.json', encoded({}), owner=True)
        templates, bindings = self.bindings(resolved)
        once(self.config / 'templates.json', encoded(templates), owner=True)
        once(self.config / 'executors.json', encoded(bindings), owner=True)
        once(self.config / 'disk-slots.json', encoded([{'name': 'upload-0', 'pool': 'upload', 'path': '/upload-slot', 'hostPath': str(self.root / 'upload-slot'), 'maxBytes': LIMIT, 'maxInodes': INODES}]), owner=True)
        descriptor = json.loads(self.run_image('executor', ['--describe']))
        runtime = descriptor.get('runtimeDigest', '')
        if not re.fullmatch(r'[a-f0-9]{64}', runtime):
            raise InstallError('主题运行时没有返回有效摘要')
        version = self.run_image('media', ['--version']).decode().strip()
        if not version or '\n' in version:
            raise InstallError('原生图片处理器版本无效')
        once(self.root / 'compose.json', encoded(self.compose_document(runtime, version)))
        once(self.root / 'manage.py', Path(__file__).read_bytes())
        once(self.root / 'sedge.service', self.service_unit().encode())
        self.mount_slot(create=True)
        self.compose('config', '-q')
        self.start()
        if args.enable_service:
            self.enable_service()
        active = self.root / 'console' / 'active.json'
        if active.exists() and read_json(active).get('initialized'):
            print(f'安装实例已启动。后台：{args.origin}/admin/；维护：{args.origin}/maintenance/。')
        else:
            print(f'打开 {args.origin}/setup/ 完成安装。安装凭证保存在 {self.root}/console/setup-token.json。')
        print('端口仅监听服务器回环地址；远程访问请使用 HTTPS 反向代理或 SSH 隧道。')

    def bindings(self, resolved):
        templates, kinds = {}, {}
        for kind, image_kind in KINDS.items():
            digest = self.images[image_kind].removeprefix('sha256:')
            limits = resolved['config']['executors'][kind]
            templates[kind] = {'image': self.images[image_kind], 'executorDigest': digest, 'network': 'none'}
            kinds[kind] = {'executorDigest': digest, 'resourceRevision': resolved['resourceRevision'], 'maxInputBytes': limits['maxInputBytes'], 'maxOutputBytes': limits['maxOutputBytes']}
        return templates, {'root': '/data/executor-tasks', 'connections': [{'url': 'http://localhost', 'socket': '/runner-socket/controller.sock', 'tokenFile': '/run/config/core-token.txt', 'kinds': kinds}]}

    def compose_document(self, runtime, version):
        def bind(source, target, readonly=False):
            return {'type': 'bind', 'source': str(source), 'target': target, 'read_only': readonly, 'bind': {'create_host_path': False}}
        common = {'init': True, 'restart': 'unless-stopped', 'user': '1000:1000', 'read_only': True, 'cap_drop': ['ALL'], 'security_opt': ['no-new-privileges:true'], 'pids_limit': 128, 'logging': {'driver': 'local', 'options': {'max-size': '10m', 'max-file': '3'}}}
        core = dict(common, image=self.images['core'], stop_grace_period='45s', ports=[f'127.0.0.1:{self.meta["port"]}:3000'], command=['console', '--state-dir=/installation', '--listen=0.0.0.0:3000', '--upstream=127.0.0.1:3001', '--origin=' + self.meta['origin']], tmpfs=['/tmp:rw,nosuid,nodev,noexec,size=64m,mode=1777'])
        core['env_file'] = [str(self.config / 'provider.env')]
        core['environment'] = {'NODE_ENV': 'production', 'SEDGE_DB': '/data/blog.sqlite', 'SEDGE_DATA_DIR': '/data', 'SEDGE_CODE_ROOT': '/app', 'SEDGE_ADMIN_DIR': '/app/apps/admin/dist', 'SEDGE_RESOURCES_FILE': '/run/config/resources.yaml', 'SEDGE_EXECUTORS_FILE': '/run/config/executors.json', 'SEDGE_TARGETS_FILE': '/run/config/targets.json', 'SEDGE_STORAGE_SECRETS_FILE': '/storage-secrets/credentials.json', 'SEDGE_IMAGE_PROCESSOR_VERSION': version, 'SEDGE_THEME_RUNTIME_DIGEST': runtime, 'SEDGE_INSTALL_PROFILE': self.meta['profile']}
        core['volumes'] = [bind(self.root / 'console', '/installation'), bind(self.root / 'data', '/data'), bind(self.root / 'credentials', '/storage-secrets'), bind(self.config, '/run/config', True), bind(self.root / 'runner-socket', '/runner-socket', True)]
        runner = dict(common, image=self.images['runner'], stop_grace_period='30s', group_add=[str(self.docker_gid)], tmpfs=['/tmp:rw,nosuid,nodev,noexec,size=32m,mode=1777'])
        runner['command'] = ['--config=/run/config/resources.yaml', '--state-dir=/runner-state', '--tokens-file=/run/config/runner-tokens.json', '--templates-file=/run/config/templates.json', '--disk-slots-file=/run/config/disk-slots.json', '--upload-policies-file=/run/config/upload-policies.json', '--upload-bridge-root=/upload-bridges', '--upload-bridge-host-root=' + str(self.root / 'upload-bridges'), '--listen=unix:/runner-socket/controller.sock']
        runner['volumes'] = [bind(self.root / 'runner-state', '/runner-state'), bind(self.root / 'runner-socket', '/runner-socket'), bind(self.root / 'upload-bridges', '/upload-bridges'), bind(self.root / 'upload-slot', '/upload-slot'), bind(Path('/var/run/docker.sock'), '/var/run/docker.sock')]
        runner['volumes'] += [bind(self.config / name, '/run/config/' + name, True) for name in ('resources.yaml', 'runner-tokens.json', 'templates.json', 'disk-slots.json', 'upload-policies.json')]
        return {'name': 'sedge-' + self.meta['id'], 'services': {'core': core, 'controller': runner}}

    def mount_slot(self, *, create=False):
        image = self.root / 'upload.ext4'
        target = self.root / 'upload-slot'
        if image.is_symlink() or target.is_symlink():
            raise InstallError('上传工作盘路径不允许符号链接')
        if not image.exists():
            if not create:
                raise InstallError('上传工作盘丢失；已保留现场，请先恢复原工作盘文件')
            if any(target.iterdir()):
                raise InstallError('上传挂载目录非空；拒绝遮盖已有数据')
            temporary = self.root / 'upload.ext4.new'
            # A prior interrupted format is never reformatted or silently removed.
            with temporary.open('xb') as stream:
                stream.truncate(LIMIT)
            temporary.chmod(0o600)
            self.command(['mkfs.ext4', '-F', '-q', '-m', '0', '-N', '16384', str(temporary)])
            os.replace(temporary, image)
        if not image.is_file() or image.stat().st_size != LIMIT:
            raise InstallError('上传工作盘类型或大小不符合安装记录')
        if os.path.ismount(target):
            mounted = json.loads(self.command(['findmnt', '-J', '--mountpoint', target]))['filesystems'][0]
            source = mounted['source'].split('[')[0]
            loop = json.loads(self.command(['losetup', '--json', '--output', 'NAME,BACK-FILE', source]))['loopdevices']
            if len(loop) != 1 or Path(loop[0]['back-file']).resolve() != image or not {'nosuid', 'nodev', 'noexec'}.issubset(set(mounted['options'].split(','))):
                raise InstallError('上传目录已挂载其他文件系统或安全标志不符；拒绝改动')
        else:
            if any(target.iterdir()):
                raise InstallError('上传挂载点包含非挂载数据；拒绝遮盖')
            self.command(['mount', '-o', 'loop,nosuid,nodev,noexec', image, target])
        budget = os.statvfs(target)
        if budget.f_blocks * budget.f_frsize > LIMIT or budget.f_files > INODES or budget.f_files < 100:
            raise InstallError('上传工作盘容量或 inode 上限无效')
        os.chown(target, 1000, 1000)
        target.chmod(0o700)

    def compose(self, *arguments):
        active = self.root / 'updates' / 'active.json'
        registration = self.root / 'updates' / 'registration.json'
        compose_path = self.root / 'compose.json'
        project_args = []
        if registration.is_file():
            registered = read_json(registration)
            managed = read_json(active)
            compose_path = Path(managed['compose'])
            if registered['root'] != str(self.root) or registered['instanceId'] != managed['instanceId'] or compose_path.is_symlink() or not compose_path.is_relative_to(self.root / 'updates' / 'generations') or compose_path.resolve() != compose_path or hashlib.sha256(compose_path.read_bytes()).hexdigest() != managed['composeDigest']:
                raise InstallError('受管部署归属或摘要不一致，请先核对更新记录')
            project_args = ['--project-name', registered['project']]
        return self.docker('compose', *project_args, '-f', str(compose_path), '-f', str(self.root / 'compose.resources.yml'), *arguments)

    def start(self):
        self.compose('config', '-q')
        controller_error = None
        try:
            self.mount_slot()
            self.compose('up', '-d', 'controller')
            self.wait_controller()
        except InstallError as error:
            controller_error = error
        # Keep the installation/maintenance entry available even when the runner
        # cannot recover. It owns a separate process and has no Docker socket.
        self.compose('up', '-d', 'core')
        self.wait_console()
        if controller_error:
            raise InstallError('维护入口已启动，但执行控制器不可用；请检查 controller 日志后重试 start') from controller_error

    def wait_controller(self):
        class UnixConnection(http.client.HTTPConnection):
            def connect(connection):
                connection.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
                connection.sock.settimeout(connection.timeout)
                connection.sock.connect(str(self.root / 'runner-socket' / 'controller.sock'))
        expected = read_json(self.config / 'executors.json')['connections'][0]['kinds']
        instance = read_json(self.root / 'instance.json')['instanceId']
        token = (self.config / 'core-token.txt').read_text().strip()
        deadline = time.monotonic() + 35
        while time.monotonic() < deadline:
            connection = UnixConnection('localhost', timeout=2)
            try:
                connection.request('GET', '/v2/runtime', headers={'Authorization': 'Bearer ' + token, 'X-Sedge-Instance': instance})
                response = connection.getresponse()
                raw = response.read(1 << 20)
                if response.status == 200:
                    descriptor = json.loads(raw)['data']
                    actual = {item['kind']: item for item in descriptor['executors']}
                    if all(descriptor['resourceRevision'] == binding['resourceRevision'] and actual.get(kind, {}).get('executorDigest') == binding['executorDigest'] for kind, binding in expected.items()):
                        return
            except (OSError, ValueError, KeyError, http.client.HTTPException):
                pass
            finally:
                connection.close()
            time.sleep(1)
        raise InstallError('执行控制器未就绪，或镜像绑定/资源修订与核心不一致')

    def wait_console(self):
        deadline = time.monotonic() + 35
        while time.monotonic() < deadline:
            try:
                request = urllib.request.Request(f'http://127.0.0.1:{self.meta["port"]}/api/installation/status', headers={'Host': urlsplit(self.meta['origin']).netloc})
                with urllib.request.urlopen(request, timeout=3) as response:
                    body = json.loads(response.read(65536))
                    if response.status == 200 and isinstance(body.get('installed'), bool):
                        return
            except (OSError, ValueError, urllib.error.URLError):
                pass
            time.sleep(1)
        raise InstallError('安装维护入口尚未就绪；请查看 core 容器日志')

    def apply_resources(self):
        managed = None
        compose_path = self.root / 'compose.json'
        if (self.root / 'updates' / 'registration.json').exists():
            managed = read_json(self.root / 'updates' / 'active.json')
            compose_path = Path(managed['compose'])
            if hashlib.sha256(compose_path.read_bytes()).hexdigest() != managed['composeDigest']:
                raise InstallError('受管部署模板摘要变化，请先核对更新记录')
            self.config = Path(managed['configDirectory'])
            self.images = managed['images']
        active = read_json(self.root / 'console' / 'active.json')
        revision = active.get('revision', '')
        profile = active.get('settings', {}).get('profile')
        if not active.get('initialized') or not re.fullmatch(r'[a-f0-9]{64}', revision) or profile not in PROFILES:
            raise InstallError('尚未初始化或受管修订无效')
        candidate = self.root / 'console' / 'revisions' / revision / 'resources.yaml'
        if candidate.is_symlink() or candidate.resolve() != candidate or not candidate.is_file():
            raise InstallError('受管资源候选不可读')
        pending = self.root / ('resources-' + revision)
        if pending.is_symlink():
            raise InstallError('候选工作目录不安全')
        pending.mkdir(mode=0o700, exist_ok=True)
        os.chown(pending, 1000, 1000)
        once(pending / 'resources.yaml', candidate.read_bytes(), owner=True)
        mounts = [(pending, '/run/config', True)]
        self.run_image('core', ['resources', 'doctor', '--source=/run/config/resources.yaml'], mounts=mounts)
        resolved = json.loads(self.run_image('runner', ['--check', '--config=/run/config/resources.yaml'], mounts=mounts))
        if resolved['config']['profile'] != profile:
            raise InstallError('页面选择与受管资源候选不一致')
        overlay = self.run_image('core', ['resources', 'compose', '--source=/run/config/resources.yaml'], mounts=mounts)
        document = read_json(compose_path)
        document['services']['core']['environment']['SEDGE_INSTALL_PROFILE'] = profile
        _, bindings = self.bindings(resolved)
        if managed:
            existing_bindings = read_json(self.config / 'executors.json')
            for connection in existing_bindings['connections']:
                for kind, binding in connection['kinds'].items():
                    limits = resolved['config']['executors'][kind]
                    binding.update(resourceRevision=resolved['resourceRevision'], maxInputBytes=limits['maxInputBytes'], maxOutputBytes=limits['maxOutputBytes'])
                build_limits = resolved['config']['executors']['build']
                for binding in connection.get('legacyBuild', {}).values():
                    for key in ('maxInputBytes', 'maxOutputBytes'):
                        binding[key] = min(binding[key], build_limits[key])
            bindings = existing_bindings
        metadata = dict(self.meta, profile=profile)
        changes = {
            self.config / 'resources.yaml': candidate.read_bytes(),
            self.config / 'executors.json': encoded(bindings),
            self.root / 'compose.resources.yml': overlay,
            compose_path: encoded(document),
            self.root / 'installation.json': encoded(metadata),
        }
        if managed:
            managed = dict(managed, composeDigest=hashlib.sha256(changes[compose_path]).hexdigest(), resourceRevision=resolved['resourceRevision'])
            changes[self.root / 'updates' / 'active.json'] = encoded(managed)
            changes[self.root / 'updates' / 'generations' / managed['generation'] / 'generation.json'] = encoded(managed)
        if all(path.read_bytes() == body for path, body in changes.items()):
            print('宿主资源配置已与当前页面设置一致。')
            return
        # Preserve a complete deploy-only snapshot before stopping either process.
        backup = self.root / ('resource-backup-' + time.strftime('%Y%m%dT%H%M%S') + '-' + secrets.token_hex(4))
        backup.mkdir(mode=0o700)
        originals = {}
        for path in changes:
            if path.is_symlink():
                raise InstallError('拒绝替换符号链接配置')
            originals[path] = path.read_bytes()
            atomic(backup / (hashlib.sha256(str(path).encode()).hexdigest()[:12] + '-' + path.name), originals[path])
        atomic(backup / 'pending-revision.json', encoded({'revision': revision, 'profile': profile}))
        self.compose('stop')
        try:
            # Stop also serializes browser writes. A concurrent settings change must
            # be reviewed again instead of applying a stale candidate.
            current = read_json(self.root / 'console' / 'active.json')
            if current.get('revision') != revision:
                raise InstallError('停止服务前页面设置已更新，请重跑 apply-resources')
            for path, body in changes.items():
                atomic(path, body, owner=path.parent == self.config)
            self.compose('config', '-q')
            self.mount_slot()
            self.compose('up', '-d', '--force-recreate', 'controller')
            self.wait_controller()
            self.compose('up', '-d', '--force-recreate', 'core')
            self.wait_health()
        except (InstallError, OSError, ValueError, KeyError) as error:
            for path, body in originals.items():
                atomic(path, body, owner=path.parent == self.config)
            try:
                self.compose('up', '-d', '--force-recreate')
            except InstallError:
                raise InstallError(f'资源应用失败，旧配置已恢复；服务尚未恢复，请检查 {backup} 后执行 start') from error
            raise InstallError(f'资源应用失败，已恢复旧部署配置；页面保留待应用设置。备份：{backup}') from error
        self.meta = metadata
        print(f'资源配置已应用，业务核心健康检查通过。上一份部署配置保存在 {backup}。')

    def wait_health(self):
        deadline = time.monotonic() + 90
        while time.monotonic() < deadline:
            try:
                request = urllib.request.Request(f'http://127.0.0.1:{self.meta["port"]}/health', headers={'Host': urlsplit(self.meta['origin']).netloc})
                with urllib.request.urlopen(request, timeout=3) as response:
                    if response.status == 200 and json.loads(response.read(65536)).get('status') == 'ok':
                        return
            except (OSError, ValueError, urllib.error.URLError):
                pass
            time.sleep(1)
        raise InstallError('核心未在 90 秒内恢复健康')

    def service_unit(self):
        return f'''[Unit]\nDescription=SEdgeBlog {self.meta['id']}\nRequires=docker.service\nAfter=docker.service network-online.target\nWants=network-online.target\n\n[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=/usr/bin/python3 {self.root}/manage.py start {self.root}\nExecStop=/usr/bin/python3 {self.root}/manage.py stop {self.root}\nTimeoutStartSec=180\nTimeoutStopSec=180\n\n[Install]\nWantedBy=multi-user.target\n'''

    def enable_service(self):
        if shutil.which('systemctl') is None or not Path('/run/systemd/system').exists():
            raise InstallError('当前系统没有运行 systemd；服务文件已生成，可使用 start 手工启动')
        unit = 'sedge-' + self.meta['id'] + '.service'
        once(Path('/etc/systemd/system') / unit, self.service_unit().encode())
        self.command(['systemctl', 'daemon-reload'])
        self.command(['systemctl', 'enable', unit])
        self.start_service_unit = unit


def main():
    parser = argparse.ArgumentParser(description='在独立目录初始化或管理 SEdgeBlog Linux Docker 安装')
    parser.add_argument('action', choices=('install', 'start', 'stop', 'status', 'apply-resources', 'enable-service', 'enable-updates'))
    parser.add_argument('root', help='全新私有安装目录，例如 /opt/sedgeblog')
    parser.add_argument('--origin', default='http://localhost:3000')
    parser.add_argument('--profile', choices=PROFILES, default='compact')
    parser.add_argument('--port', type=int, default=3000)
    parser.add_argument('--repo', type=Path, default=next((parent for parent in Path(__file__).resolve().parents if (parent / 'Dockerfile.core').is_file()), Path.cwd()))
    parser.add_argument('--image', action='append', default=[], metavar='KIND=IMAGE', help='使用已准备镜像，未指定种类仍本地构建')
    parser.add_argument('--enable-service', action='store_true', help='显式安装并启用本实例 systemd 服务')
    parser.add_argument('--plan', action='store_true', help='只显示操作计划，不写文件或调用 Docker')
    parser.add_argument('--updater-binary')
    parser.add_argument('--updater-sha256')
    parser.add_argument('--update-config')
    parser.add_argument('--release')
    parser.add_argument('--progress-port', type=int, default=3041)
    args = parser.parse_args()
    root = safe_root(args.root)
    checked_origin(args.origin)
    if not 1024 <= args.port <= 65535:
        raise InstallError('宿主端口须在 1024–65535 范围')
    if args.plan:
        print(json.dumps({'action': args.action, 'root': str(root), 'origin': args.origin, 'profile': args.profile, 'port': args.port, 'images': list(IMAGES), 'uploadDiskBytes': LIMIT, 'uploadDiskInodes': INODES, 'enableService': args.enable_service}, ensure_ascii=False, indent=2))
        return
    if sys.platform != 'linux' or os.geteuid() != 0:
        raise InstallError('请在 Linux Docker 主机使用 sudo 运行；查看计划可添加 --plan')
    os.umask(0o077)
    if args.action == 'install':
        if not root.parent.is_dir():
            raise InstallError('安装目录的父目录必须已存在')
        root.mkdir(mode=0o700, exist_ok=True)
    if root.is_symlink() or not root.is_dir() or root.stat().st_uid != 0 or root.stat().st_mode & 0o077:
        raise InstallError('安装根目录必须归 root 所有且权限为 0700')
    installation = Installation(root)
    if args.action == 'install' and not (root / 'installation.json').exists() and any(root.iterdir()):
        raise InstallError('安装目录非空且无归属标记；请指定新目录')
    if (root / 'installation.json').exists():
        installation.load()
    installation.preflight()
    if args.action == 'enable-updates':
        from updates import enable_updates
        enable_updates(installation, args)
        return
    # Lock the directory without adding a file that would invalidate empty-root checks.
    lock_path = root / "updates" / "install.lock"
    descriptor = os.open(lock_path, os.O_RDWR) if (root / "updates" / "registration.json").is_file() else os.open(root, os.O_RDONLY | os.O_DIRECTORY)
    try:
        try:
            fcntl.flock(descriptor, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError as error:
            raise InstallError('另一安装管理命令正在运行') from error
        if args.action == 'install':
            installation.provision(args)
        else:
            installation.load()
            if args.action == 'start':
                installation.start()
            elif args.action == 'stop':
                installation.compose('stop')
            elif args.action == 'status':
                print(installation.compose('ps').decode())
            elif args.action == 'apply-resources':
                installation.apply_resources()
            elif args.action == 'enable-service':
                installation.enable_service()
    finally:
        os.close(descriptor)
    # The unit invokes manage.py, which must acquire the same directory lock.
    if getattr(installation, 'start_service_unit', None):
        installation.command(['systemctl', 'start', '--no-block', installation.start_service_unit])


if __name__ == '__main__':
    try:
        main()
    except (InstallError, OSError, ValueError, KeyError) as error:
        print(f'安装未继续：{error}', file=sys.stderr)
        sys.exit(1)
