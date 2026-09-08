"""Local-only updater service enablement for an already managed Linux instance."""
import hashlib
import json
import os
from pathlib import Path
import pwd
import secrets


def enable_updates(installation, args):
    # Imported lazily to preserve the installer's existing initial-install path.
    from install import InstallError, atomic, encoded, read_json
    root = installation.root
    binary = Path(args.updater_binary or '')
    config_file = Path(args.update_config or '')
    if not binary.is_file() or binary.is_symlink() or not config_file.is_file():
        raise InstallError('需要已校验的 Linux 更新器二进制和离线信任配置文件')
    content = binary.read_bytes()
    if not args.updater_sha256 or hashlib.sha256(content).hexdigest() != args.updater_sha256:
        raise InstallError('更新器二进制与显式指定的 SHA-256 不符')
    if not args.release:
        raise InstallError('需要明确的当前签名发行 ID；本地镜像标签不能作为发行身份')
    cfg = read_json(config_file)
    if not cfg.get('rootFile') or not cfg.get('feed'):
        raise InstallError('离线配置必须包含受信根文件和发行获取配置')
    user = 'sedge-update-progress'
    try:
        account = pwd.getpwnam(user)
    except KeyError:
        installation.command(['useradd', '--system', '--no-create-home', '--shell', '/usr/sbin/nologin', user])
        account = pwd.getpwnam(user)
    identifier = installation.meta['id']
    service_dir = Path('/opt/sedge-updater') / identifier
    service_dir.mkdir(mode=0o700, parents=True, exist_ok=True)
    executable = service_dir / 'sedge-updater'
    atomic(executable, content)
    executable.chmod(0o700)
    version = installation.command([executable, 'self-test']).decode().strip()
    if not version or '\n' in version:
        raise InstallError('更新器独立自检未通过')
    private_dir = Path('/etc/sedge-updater/instances')
    private_dir.mkdir(mode=0o700, parents=True, exist_ok=True)
    gateway_dir = Path('/etc/sedge-updater/gateways')
    gateway_dir.mkdir(mode=0o750, parents=True, exist_ok=True)
    # Only the gateway configuration tree is traversable by this dedicated user.
    os.chmod(gateway_dir.parent, 0o751)
    os.chown(gateway_dir, 0, account.pw_gid)
    socket_dir = Path('/run/sedge-update-progress') / identifier
    socket_dir.mkdir(mode=0o750, parents=True, exist_ok=True)
    os.chmod(socket_dir.parent, 0o751)
    os.chown(socket_dir, 0, account.pw_gid)
    key = gateway_dir / (identifier + '.key')
    if not key.exists():
        atomic(key, secrets.token_hex(32).encode())
    os.chown(key, 0, account.pw_gid)
    key.chmod(0o640)
    cfg.update(readOnlyCredentialFile=str(key), readOnlySocket=str(socket_dir / 'progress.sock'), gatewayListen='127.0.0.1:' + str(args.progress_port), progressGid=account.pw_gid)
    cfg['feed']['TrustDir'] = str(root / 'updates' / 'trust')
    private_config = private_dir / (identifier + '.json')
    atomic(private_config, encoded(cfg))
    old_manager = root / 'manage.py'
    (root / 'updates').mkdir(mode=0o700, exist_ok=True)
    if old_manager.exists() and not (root / 'updates' / 'pre-enable-manage.py').exists():
        atomic(root / 'updates' / 'pre-enable-manage.py', old_manager.read_bytes())
    atomic(old_manager, Path(__file__).with_name('install.py').read_bytes())
    atomic(root / 'updates.py', Path(__file__).read_bytes())
    installation.command([executable, 'enable', '--instance', identifier, '--root', root, '--release', args.release])
    cfg = read_json(private_config)
    public = {key: cfg[key] for key in ('registration', 'readOnlyCredentialFile', 'readOnlySocket', 'gatewayListen', 'progressGid')}
    # Registration contains only host identity/routes; gateway never receives the
    # feed trust/download credentials or a usable control credential file.
    public['registration'] = {key: cfg['registration'][key] for key in ('instanceId', 'installationEpoch', 'gatewayOrigin', 'gatewayEpochFile')}
    gateway_config = gateway_dir / (identifier + '.json')
    atomic(gateway_config, encoded(public))
    os.chown(gateway_config, 0, account.pw_gid)
    gateway_config.chmod(0o640)
    state = root / 'updates'
    atomic(state / 'updater-active.json', encoded({'version': version, 'binary': str(executable), 'sha256': args.updater_sha256}))
    # The supervisor is deliberately a separately retained executable. Self-update
    # replaces only the child pointer and never changes this service command.
    supervisor = service_dir / 'supervisor'
    if not supervisor.exists():
        atomic(supervisor, content)
        supervisor.chmod(0o700)
    gateway_binary = Path('/usr/local/libexec') / ('sedge-update-progress-' + identifier)
    gateway_binary.parent.mkdir(mode=0o755, parents=True, exist_ok=True)
    atomic(gateway_binary, content)
    gateway_binary.chmod(0o755)
    units = {
        'sedge-updater-' + identifier: f'[Unit]\nAfter=docker.service\nRequires=docker.service\n[Service]\nExecStart={supervisor} supervise --instance {identifier}\nRestart=on-failure\nGroup={account.pw_gid}\nRuntimeDirectory=sedge-update-progress/{identifier}\nRuntimeDirectoryMode=0750\nRuntimeDirectoryPreserve=restart\nUMask=0077\n[Install]\nWantedBy=multi-user.target\n',
        'sedge-update-progress-' + identifier: f'[Unit]\nAfter=sedge-updater-{identifier}.service\n[Service]\nUser={user}\nGroup={account.pw_gid}\nExecStart={gateway_binary} gateway --instance {identifier}\nRestart=on-failure\nNoNewPrivileges=true\nProtectSystem=strict\nProtectHome=true\nPrivateTmp=true\n[Install]\nWantedBy=multi-user.target\n',
    }
    for name, unit in units.items():
        atomic(Path('/etc/systemd/system') / (name + '.service'), unit.encode())
    installation.command(['systemctl', 'daemon-reload'])
    for name in units:
        installation.command(['systemctl', 'enable', '--now', name + '.service'])
    # Proxy routes are presented for explicit installation, never overwrite an
    # existing reverse proxy or silently report browser connectivity as verified.
    proxy = f'location /maintenance/updates/ {{ proxy_pass http://127.0.0.1:{args.progress_port}; }}\nlocation /api/update-progress/ {{ proxy_pass http://127.0.0.1:{args.progress_port}; }}\n'
    atomic(root / 'update-progress.nginx.conf', proxy.encode())
    print('更新器与进度服务已安装。请将 update-progress.nginx.conf 的两条路由加入管理域名代理，并从浏览器检查进度页面。')
