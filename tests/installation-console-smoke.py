#!/usr/bin/env python3
"""Exercise the installation console using an actual CLI and loopback HTTP.

Each case owns a fresh private directory and process group. Nothing is sent to
production, and credentials or HTTP response bodies are never written to logs.
"""

from __future__ import annotations

import argparse
import concurrent.futures
import copy
import hashlib
import http.cookiejar
import io
import json
import os
from pathlib import Path
import secrets
import shutil
import signal
import socket
import sqlite3
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
import urllib.error
import urllib.request


REPOSITORY = Path(__file__).resolve().parents[1]
FORBIDDEN_PORTS = {53820, 53821}
HTTP_TIMEOUT = 90
CLI_TIMEOUT = 45
START_TIMEOUT = 45


class CheckFailure(RuntimeError):
    pass


def ensure(condition, message):
    if not condition:
        raise CheckFailure(message)


def private_json(path: Path, value):
    raw = (json.dumps(value, ensure_ascii=False, indent=2) + "\n").encode()
    fd = os.open(path, os.O_CREAT | os.O_WRONLY | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "wb") as file:
        file.write(raw)
        file.flush()
        os.fsync(file.fileno())


def digest(path: Path):
    value = hashlib.sha256()
    with path.open("rb") as file:
        for part in iter(lambda: file.read(1024 * 1024), b""):
            value.update(part)
    return value.hexdigest()


_port_lock = threading.Lock()
_issued_ports = set()


def free_ports(count):
    """取 count 个空闲端口。

    用例并发跑时，两个线程可能各自 bind(0) 拿到同一个端口再各自 close——
    探测与使用之间有窗口。这里用锁把分配串行化，并记住本次进程已发出去的
    端口，重复的一律跳过，把这个窗口关掉。
    """
    with _port_lock:
        held = []
        try:
            while len(held) < count:
                sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
                sock.bind(("127.0.0.1", 0))
                port = sock.getsockname()[1]
                if port in FORBIDDEN_PORTS or port in _issued_ports:
                    sock.close()
                    continue
                held.append(sock)
            ports = [sock.getsockname()[1] for sock in held]
            _issued_ports.update(ports)
            return ports
        finally:
            for sock in held:
                sock.close()


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


class Client:
    def __init__(self, case):
        self.case = case
        self.cookies = http.cookiejar.CookieJar()
        self.opener = urllib.request.build_opener(
            urllib.request.ProxyHandler({}),
            urllib.request.HTTPCookieProcessor(self.cookies),
            NoRedirect(),
        )
        self.csrf = ""

    def request(self, method, path, body=None, *, origin=None, headers=None,
                csrf=None, expected=None, timeout=HTTP_TIMEOUT):
        request_headers = {"Accept": "application/json", "User-Agent": "SEdgeBlog-installation-smoke/1"}
        if method not in {"GET", "HEAD"} or origin is not None:
            request_headers["Origin"] = self.case.origin if origin is None else origin
        if csrf is not None:
            request_headers["X-CSRF-Token"] = csrf
        if body is not None:
            request_headers["Content-Type"] = "application/json"
        if headers:
            request_headers.update(headers)
        data = None if body is None else json.dumps(body, ensure_ascii=False).encode()
        request = urllib.request.Request(self.case.origin + path, data=data,
                                         headers=request_headers, method=method)
        start = time.monotonic()
        try:
            response = self.opener.open(request, timeout=timeout)
        except urllib.error.HTTPError as error:
            response = error
        with response:
            status, response_headers = response.code, response.headers
            raw = response.read(64 * 1024 * 1024 + 1)
        ensure(len(raw) <= 64 * 1024 * 1024, "HTTP response exceeded test limit")
        value = None
        if "application/json" in response_headers.get("Content-Type", ""):
            try:
                value = json.loads(raw)
            except json.JSONDecodeError:
                raise CheckFailure(f"{method} {path} returned malformed JSON") from None
        event = {"method": method, "path": path, "status": status,
                 "seconds": round(time.monotonic() - start, 3)}
        if isinstance(value, dict) and isinstance(value.get("error"), dict):
            event["errorCode"] = value["error"].get("code", "")
        self.case.events.append(event)
        private_json(self.case.root / "http-events.json", self.case.events)
        if expected is not None:
            allowed = {expected} if isinstance(expected, int) else set(expected)
            ensure(status in allowed, f"{method} {path}: expected {sorted(allowed)}, got {status}; code={event.get('errorCode', '')}")
        return status, value, response_headers, raw

    def status(self):
        return self.request("GET", "/api/installation/status", expected=200)[1]

    def login(self):
        value = self.request("POST", "/api/auth/login",
                             {"username": self.case.username, "password": self.case.password}, expected=200)[1]
        self.csrf = value.get("data", {}).get("csrfToken", "")
        ensure(self.csrf, "real owner login did not return CSRF")
        session = self.request("GET", "/api/admin/session", expected=200)[1]["data"]
        ensure(session["role"] == "owner" and session["username"] == self.case.username,
               "created account is not the owner")
        self.case.check("owner_login_and_session")
        return self

    def action(self, action, *, expected=200):
        return self.request("POST", "/api/installation/action", {"action": action},
                            csrf=self.csrf, expected=expected)[1]

    def site(self):
        return self.request("GET", "/api/admin/settings", expected=200)[1]["data"]

    def unlock(self, purpose):
        token = json.loads((self.case.config / f"{purpose}-token.json").read_text())["token"]
        value = self.request("POST", "/api/installation/unlock", {"token": token}, expected=200)[1]
        ensure(value.get("purpose") == purpose, "wrong unlocked credential purpose")
        self.csrf = value.get("csrfToken", "")
        ensure(self.csrf, "unlock did not return CSRF")
        return self


class Case:
    def __init__(self, name, root, binary, extra_env=None):
        self.name, self.binary = name, binary
        self.root = Path(tempfile.mkdtemp(prefix=name + "-", dir=root))
        self.config, self.data = self.root / "config", self.root / "data"
        self.config.mkdir(mode=0o700)
        self.data.mkdir(mode=0o700)
        self.db = self.data / "blog.sqlite"
        self.port, self.upstream = free_ports(2)
        self.origin = f"http://localhost:{self.port}"
        self.username = "smoke-owner"
        self.password = "synthetic-installation-" + secrets.token_hex(16)
        self.settings = {"adminOrigin": self.origin, "siteTitle": "安装回归站点",
                         "siteUrl": "https://reader.example.com",
                         "previewOrigin": f"http://{{id}}.localhost:{self.port}", "profile": "compact"}
        denied = ("SEDGE_", "OSS_", "AWS_", "CLOUDFLARE_", "EDGEONE_", "COS_", "TENCENT_")
        self.env = {key: value for key, value in os.environ.items()
                    if not key.startswith(denied) and key not in {
                        "NODE_ENV", "PORT", "HOST", "ALLOWED_ORIGINS", "TRUST_PROXY",
                        "SNAPSHOT_INTERVAL_SECONDS", "GORACE"}}
        self.env.update({"SEDGE_DB": str(self.db), "SEDGE_DATA_DIR": str(self.data),
                         "SEDGE_CODE_ROOT": str(REPOSITORY),
                         "SNAPSHOT_INTERVAL_SECONDS": "0",
                         "GORACE": "halt_on_error=1"})
        if extra_env:
            self.env.update(extra_env)
        self.process = None
        self.process_log = None
        self.events, self.checks, self.process_groups = [], [], []
        self.sequence = 0

    def check(self, name, **metadata):
        self.checks.append({"name": name, **metadata})
        print(json.dumps({"case": self.name, "check": name, "passed": True}), flush=True)

    def cli(self, *args, payload=None, expect_success=True):
        start = time.monotonic()
        command = subprocess.run([str(self.binary), *args], cwd=REPOSITORY, env=self.env,
                                 input=None if payload is None else payload.encode(),
                                 stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                 timeout=CLI_TIMEOUT)
        self.events.append({"cli": args[0], "operation": args[1] if len(args) > 1 else "",
                            "status": command.returncode,
                            "seconds": round(time.monotonic() - start, 3)})
        if expect_success:
            ensure(command.returncode == 0, f"CLI {args[0]} {args[1] if len(args) > 1 else ''} failed ({command.returncode})")
        if command.returncode:
            return None
        try:
            return json.loads(command.stdout)
        except json.JSONDecodeError:
            return None

    def start(self):
        ensure(self.process is None, "test tried to duplicate a console")
        self.sequence += 1
        path = self.root / f"console-{self.sequence}.log"
        fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        self.process_log = os.fdopen(fd, "wb")
        self.process = subprocess.Popen([
            str(self.binary), "console", "--state-dir=" + str(self.config),
            f"--listen=127.0.0.1:{self.port}", "--origin=" + self.origin,
            f"--upstream=127.0.0.1:{self.upstream}"],
            cwd=REPOSITORY, env=self.env, stdout=self.process_log,
            stderr=self.process_log, start_new_session=True)
        self.process_groups.append(self.process.pid)
        deadline = time.monotonic() + START_TIMEOUT
        client = Client(self)
        while time.monotonic() < deadline:
            ensure(self.process.poll() is None, "console exited before listening")
            try:
                client.request("GET", "/api/installation/status", expected=200, timeout=2)
                return
            except (urllib.error.URLError, TimeoutError, ConnectionError):
                time.sleep(0.1)
        raise CheckFailure("console did not listen before timeout")

    def stop(self):
        if self.process is None:
            return
        process = self.process
        if process.poll() is None:
            process.send_signal(signal.SIGTERM)
            try:
                process.wait(timeout=55)
            except subprocess.TimeoutExpired:
                os.killpg(process.pid, signal.SIGKILL)
                process.wait(timeout=5)
                raise CheckFailure("owned console did not stop gracefully")
        code = process.returncode
        self.process = None
        if self.process_log:
            self.process_log.close()
            self.process_log = None
        ensure(code == 0, f"owned console exited with status {code}")

    def close(self):
        try:
            self.stop()
        finally:
            # Every process group was created by this test. Never kill by name,
            # user-wide search or a port belonging to another session.
            for group in self.process_groups:
                try:
                    os.killpg(group, signal.SIGTERM)
                except ProcessLookupError:
                    continue
            if self.process_log:
                self.process_log.close()
            private_json(self.root / "http-events.json", self.events)

    def wait_mode(self, client, mode):
        deadline = time.monotonic() + START_TIMEOUT
        last = None
        while time.monotonic() < deadline:
            last = client.status()
            if last.get("mode") == mode and (mode != "ready" or last.get("processRunning", True)):
                return last
            time.sleep(0.2)
        raise CheckFailure(f"console never reached {mode}; last mode={last.get('mode') if last else None}")

    def setup(self, expected_mode="ready"):
        self.start()
        installer = Client(self)
        initial = installer.status()
        ensure(initial.get("mode") == "setup" and not initial.get("authenticated"), "fresh instance not in anonymous setup")
        installer.unlock("setup")
        payload = {"username": self.username, "password": self.password, "settings": self.settings}
        result = installer.request("POST", "/api/installation/setup", payload,
                                   csrf=installer.csrf, expected=200)[1]
        ensure(result.get("installed") is True, "setup did not initialize instance")
        self.wait_mode(installer, expected_mode)
        ensure(not (self.config / "setup-token.json").exists(), "completed setup retained install token")
        self.check("browser_setup_created_owner", mode=expected_mode)
        return installer

    def recovery(self):
        self.cli("console-token", "--state-dir=" + str(self.config), "--purpose=recovery", "--ttl=5m")
        return Client(self).unlock("recovery")

    def backup(self, client):
        result = client.request("POST", "/api/admin/backups", {}, csrf=client.csrf, expected=201)[1]["data"]
        backup_id = result.get("id")
        ensure(isinstance(backup_id, str) and backup_id, "backup creation returned no ID")
        listing = client.request("GET", "/api/admin/backups", expected=200)[1]["data"]
        entry = next((item for item in listing if item.get("id") == backup_id), None)
        ensure(entry is not None and entry.get("format") == "tar.gz", "backup not present in actual listing")
        _, _, headers, raw = client.request("GET", "/api/admin/backups/" + backup_id, expected=200)
        ensure("attachment" in headers.get("Content-Disposition", ""), "backup download lacks attachment header")
        ensure(len(raw) == entry["size"], "download size differs from stored backup")
        with tarfile.open(fileobj=io.BytesIO(raw), mode="r:gz") as archive:
            names = {item.name.removeprefix("./") for item in archive.getmembers()}
            ensure("blog.sqlite" in names and "metadata.json" in names, "download is not a full backup archive")
        path = self.root / "downloaded-backup.tar.gz"
        fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(fd, "wb") as file:
            file.write(raw)
        self.check("backup_created_listed_downloaded", bytes=len(raw), sha256=hashlib.sha256(raw).hexdigest())


def full_lifecycle(case):
    case.start()
    anonymous = Client(case)
    initial = anonymous.status()
    ensure(initial == {"installed": False, "mode": "setup", "authenticated": False}, "anonymous setup exposed unexpected fields")
    setup = {"username": case.username, "password": case.password, "settings": case.settings}
    anonymous.request("POST", "/api/installation/setup", setup, expected=403)
    anonymous.request("GET", "/api/installation/status", origin="https://unrelated.example", expected=403)
    anonymous.request("POST", "/api/installation/unlock", {"token": "x" * 64},
                      origin="https://unrelated.example", expected=403)
    installer = Client(case).unlock("setup")
    installer.request("POST", "/api/installation/setup", setup, csrf="wrong-csrf", expected=403)
    result = installer.request("POST", "/api/installation/setup", setup,
                               csrf=installer.csrf, expected=200)[1]
    ensure(result.get("installed") is True and result.get("applied") is True, "setup did not apply real core configuration")
    installer.request("POST", "/api/installation/setup", setup, csrf=installer.csrf, expected=403)
    ensure(not (case.config / "setup-token.json").exists(), "setup credential survived completion")
    case.check("setup_anonymous_origin_csrf_and_replay_rejected")
    owner = Client(case).login()
    current = owner.site()
    ensure(current["title"] == case.settings["siteTitle"] and current["siteUrl"] == case.settings["siteUrl"]
           and current["apiUrl"] == case.origin, "setup settings missing from actual business API")
    case.check("setup_settings_applied_to_database")
    reader = Client(case)
    _, visitor, headers, _ = reader.request("POST", "/api/public/visitor", {},
                                          origin=case.settings["siteUrl"], expected=201)
    ensure(visitor.get("data", {}).get("token"), "visitor API did not create visitor")
    ensure(headers.get("Access-Control-Allow-Origin") == case.settings["siteUrl"], "reader origin lost CORS response")
    _, _, headers, _ = reader.request("OPTIONS", "/api/public/visitor", origin=case.settings["siteUrl"],
                                      headers={"Access-Control-Request-Method": "POST"}, expected=204)
    ensure(headers.get("Access-Control-Allow-Origin") == case.settings["siteUrl"], "reader preflight origin denied")
    case.check("reader_origin_business_cors")
    preview_host = f"synthetic-preview.localhost:{case.port}"
    _, _, headers, raw = owner.request("GET", "/", headers={"Host": preview_host}, expected={401, 404})
    ensure("sandbox allow-scripts" in headers.get("Content-Security-Policy", ""), "preview host did not reach isolated core preview handler")
    ensure(b"installation-assets" not in raw, "preview exposed console HTML")
    owner.request("GET", "/api/installation/status", headers={"Host": preview_host}, expected=403)
    _, preview_admin, _, _ = owner.request("GET", "/api/admin/settings", headers={"Host": preview_host}, expected={401, 404})
    ensure(not isinstance(preview_admin, dict) or "data" not in preview_admin, "preview host exposed owner API")
    case.check("preview_host_reaches_core_and_cannot_reach_console_or_admin")
    anonymous.request("POST", "/api/installation/action", {"action": "stop"}, expected=401)
    owner.request("POST", "/api/installation/action", {"action": "stop"}, csrf="wrong-csrf", expected=403)
    owner.request("POST", "/api/installation/action", {"action": "stop"}, csrf=owner.csrf,
                  origin="https://unrelated.example", expected=403)
    case.check("owner_control_origin_csrf_and_anonymous_rejected")
    case.backup(owner)
    # Include a workbench edit between installation revisions; rollback must
    # restore these real current metadata values rather than stale file values.
    metadata = owner.site()
    metadata["title"], metadata["siteUrl"], metadata["footer"] = "工作台标题", "https://reader.example.com/base", "保留作者页脚"
    owner.request("PUT", "/api/admin/settings", metadata, csrf=owner.csrf, expected=200)
    old_status = owner.status()
    changed = copy.deepcopy(old_status["settings"])
    changed["siteTitle"], changed["siteUrl"] = "维护页新标题", "https://updated-reader.example.com"
    result = owner.request("PUT", "/api/installation/settings",
                           {"baseRevision": old_status["revision"], "settings": changed},
                           csrf=owner.csrf, expected=200)[1]
    ensure(result.get("applied") is True, "metadata configuration was only saved, not applied")
    actual = owner.site()
    ensure(actual["title"] == changed["siteTitle"] and actual["siteUrl"] == changed["siteUrl"]
           and actual["footer"] == metadata["footer"], "configure did not preserve actual DB metadata")
    owner.request("PUT", "/api/installation/settings",
                  {"baseRevision": old_status["revision"], "settings": changed}, csrf=owner.csrf, expected=409)
    ensure(owner.action("rollback").get("applied") is True, "rollback did not apply")
    actual = owner.site()
    ensure(actual["title"] == metadata["title"] and actual["siteUrl"] == metadata["siteUrl"]
           and actual["footer"] == metadata["footer"], "rollback did not restore pre-change business metadata")
    case.check("metadata_saved_conflict_rejected_and_database_rollback")
    ensure(owner.action("stop").get("applied") is True, "stop failed")
    stopped = owner.status()
    ensure(stopped.get("processRunning") is False and stopped.get("authenticated") is True,
           "stopped core lost short owner control lease")
    ensure(owner.action("start").get("applied") is True, "owner lease could not restart core")
    case.wait_mode(owner, "ready")
    case.check("owner_lease_starts_stopped_core")
    owner.action("stop")
    case.stop()
    case.start()
    owner.request("POST", "/api/installation/action", {"action": "start"}, csrf=owner.csrf, expected=401)
    ensure(Client(case).request("GET", "/health", expected=503)[1]["status"] == "maintenance", "parent restart ignored persistent manual stop")
    recovery = case.recovery()
    status = recovery.status()
    ensure(status.get("processRunning") is False, "parent restart resumed intentionally stopped core")
    case.cli("console-token", "--state-dir=" + str(case.config), "--purpose=recovery", "--ttl=5m")
    recovery.action("start", expected=401)
    time.sleep(1.1)
    recovery = Client(case).unlock("recovery")
    ensure(recovery.action("start").get("applied") is True, "fresh recovery credential could not start core")
    Client(case).login()
    case.check("manual_stop_survives_parent_restart_and_token_rotation_revokes_session")


def missing_admin(case):
    case.env["SEDGE_ADMIN_DIR"] = str(case.root / "missing-admin")
    case.setup()
    owner = Client(case).login()
    _, _, headers, _ = owner.request("GET", "/admin/", expected=302)
    ensure(headers.get("Location") == "/maintenance/", "missing admin did not redirect to maintenance")
    ensure(owner.status().get("adminAvailable") is False, "missing admin reported available")
    case.check("missing_vue_redirects_to_maintenance")


def unsafe_admin(case):
    directory = case.root / "admin-unsafe"
    directory.mkdir(mode=0o700)
    sentinel = case.root / "private-sentinel.txt"
    sentinel.write_text("synthetic-private-admin-index-must-not-be-served")
    sentinel.chmod(0o600)
    (directory / "index.html").symlink_to(sentinel)
    case.env["SEDGE_ADMIN_DIR"] = str(directory)
    case.setup()
    owner = Client(case).login()
    status, _, headers, raw = owner.request("GET", "/admin/")
    ensure(sentinel.read_bytes() not in raw, "unsafe index exposed a file outside admin directory")
    ensure(status == 302 and headers.get("Location") == "/maintenance/",
           f"unsafe index did not redirect to maintenance (status {status})")
    ensure(owner.status().get("adminAvailable") is False, "unsafe admin reported available")
    case.check("unsafe_vue_index_redirects_without_exposing_file")


def invalid_executor(case):
    bad = case.root / "invalid-executors.json"
    private_json(bad, {"invalid": "synthetic configuration"})
    case.env["SEDGE_EXECUTORS_FILE"] = str(bad)
    case.setup(expected_mode="maintenance")
    owner = Client(case).login()
    status = owner.status()
    ensure(status.get("authAvailable") is True and status.get("coreRunning") is False,
           "executor failure did not enter authenticated maintenance mode")
    owner.request("GET", "/maintenance/", expected=200)
    case.backup(owner)
    mutation = owner.request("POST", "/api/admin/contents", {}, csrf=owner.csrf, expected=503)[1]
    ensure(mutation.get("error", {}).get("code") == "CORE_MAINTENANCE", "business writes not blocked by maintenance handler")
    owner.request("PUT", "/api/admin/settings", owner.site(), csrf=owner.csrf, expected=503)
    case.check("invalid_executors_allow_login_backup_but_block_business_mutations")


def protected_database(case, kind):
    if kind == "unknown":
        with sqlite3.connect(case.db) as db:
            db.execute("CREATE TABLE unrelated_private_data(value TEXT)")
            db.execute("INSERT INTO unrelated_private_data VALUES('retain synthetic input')")
        case.db.chmod(0o600)
    elif kind == "corrupt":
        case.cli("instance", "init", "--db=" + str(case.db))
        with case.db.open("r+b") as file:
            file.write(b"CORRUPT-SQLITE!!!")
    else:
        case.cli("instance", "init", "--db=" + str(case.db))
        case.cli("setup", "--db=" + str(case.db), "--username=" + case.username,
                 "--password-file=/dev/stdin", payload=case.password)
    before = digest(case.db)
    case.start()
    client = Client(case)
    status = client.status()
    ensure(status.get("mode") == "maintenance", f"{kind} database mistaken for a new installation")
    ensure(not (case.config / "setup-token.json").exists(), f"{kind} database issued setup credential")
    client.request("POST", "/api/installation/setup", {"username": case.username,
                   "password": case.password, "settings": case.settings}, expected=403)
    ensure(not (case.config / "active.json").exists(), f"{kind} database adopted a managed installation")
    case.stop()
    ensure(digest(case.db) == before, f"{kind} database was modified by console inspection")
    case.check("existing_database_protected", kind=kind, sha256=before)


def interrupted_journal(case):
    case.setup()
    owner = Client(case).login()
    site = owner.site()
    site["footer"] = "配置中断前保存的页脚"
    owner.request("PUT", "/api/admin/settings", site, csrf=owner.csrf, expected=200)
    owner.action("stop")
    info = case.cli("instance", "inspect", "--db=" + str(case.db))
    before = info["siteSettings"]
    ensure(isinstance(before, dict) and before["footer"] == site["footer"], "inspect did not return actual site settings")
    base = json.loads((case.config / "active.json").read_text())
    target = copy.deepcopy(base["settings"])
    target["siteTitle"], target["siteUrl"] = "模拟中断后不应保留的标题", "https://interrupted.example.com"
    journal = {"version": 1, "base": base, "target": target, "instanceId": info["instanceId"],
               "siteBefore": before, "phase": "prepared", "revision": ""}
    private_json(case.config / "change-journal.json", journal)
    case.cli("instance", "configure", "--db=" + str(case.db), "--input-file=/dev/stdin",
             payload=json.dumps({"settings": target, "expectedTitle": before["title"],
                                 "expectedSiteUrl": before["siteUrl"]}, ensure_ascii=False))
    modified = case.cli("instance", "inspect", "--db=" + str(case.db))["siteSettings"]
    ensure(modified["title"] == target["siteTitle"], "fault injection did not actually change the database")
    private_json(case.config / "service-control.json", {"stopped": False})
    case.stop()
    case.start()
    # Real child startup, then login and API checks; a file-only replay cannot
    # satisfy these assertions.
    case.wait_mode(Client(case), "ready")
    owner = Client(case).login()
    ensure(owner.site()["title"] == before["title"] and owner.site()["siteUrl"] == before["siteUrl"],
           "startup journal recovery did not restore actual site metadata")
    ensure(not (case.config / "change-journal.json").exists(), "successful journal recovery was not acknowledged")
    owner.action("stop")
    after = case.cli("instance", "inspect", "--db=" + str(case.db))
    ensure(after["instanceId"] == info["instanceId"] and after["siteSettings"] == before,
           "journal recovery lost unrelated site fields or changed instance")
    ensure(json.loads((case.config / "active.json").read_text())["revision"] == base["revision"],
           "journal recovery changed the original configuration revision")
    case.check("interrupted_journal_restores_real_database_and_clears_receipt",
               settingsSha256=hashlib.sha256(json.dumps(before, sort_keys=True).encode()).hexdigest())


def pending_host_keeps_workbench_edits(case):
    case.env["SEDGE_INSTALL_PROFILE"] = "compact"
    case.setup()
    owner = Client(case).login()
    before = owner.site()
    status = owner.status()
    target = copy.deepcopy(status["settings"])
    target["profile"] = "standard"
    target["siteTitle"] = "待应用资源时请求的标题"
    target["siteUrl"] = "https://pending-host.example.com"
    result = owner.request("PUT", "/api/installation/settings",
                           {"baseRevision": status["revision"], "settings": target},
                           csrf=owner.csrf, expected=200)[1]
    ensure(result.get("applied") is False, "host resource change incorrectly reported applied")
    pending_status = owner.status()
    ensure(pending_status.get("coreRunning") is True and pending_status.get("authAvailable") is True
           and pending_status.get("processRunning") is True,
           "pending host change incorrectly reported its still-running old core as stopped")
    health = owner.request("GET", "/health", expected=503)[1]
    ensure(health.get("status") == "maintenance", "unapplied host candidate incorrectly passed health")
    case.check("pending_host_reports_old_core_running_but_candidate_unhealthy")
    still_current = owner.site()
    ensure(still_current["title"] == before["title"] and still_current["siteUrl"] == before["siteUrl"],
           "pending host configuration prematurely changed real site settings")
    edited = copy.deepcopy(still_current)
    edited["title"] = "等待宿主期间在工作台保存的标题"
    edited["siteUrl"] = "https://workbench-during-pending.example.com"
    edited["footer"] = "等待资源应用时新增的页脚"
    owner.request("PUT", "/api/admin/settings", edited, csrf=owner.csrf, expected=200)
    ensure(owner.action("rollback").get("applied") is True, "pending-host rollback did not resume old resources")
    actual = owner.site()
    ensure(actual["title"] == edited["title"] and actual["siteUrl"] == edited["siteUrl"]
           and actual["footer"] == edited["footer"],
           "rolling back unapplied host configuration overwrote later workbench metadata")
    ensure(json.loads((case.config / "active.json").read_text())["settings"]["profile"] == "compact",
           "pending-host rollback did not restore old resource profile")
    ensure(not (case.config / "change-journal.json").exists(), "pending-host rollback retained journal")
    case.check("pending_host_rollback_preserves_subsequent_workbench_metadata")


def pending_host_apply_conflict(case):
    case.env["SEDGE_INSTALL_PROFILE"] = "compact"
    case.setup()
    owner = Client(case).login()
    initial_site = owner.site()
    status = owner.status()
    target = copy.deepcopy(status["settings"])
    target["profile"] = "standard"
    target["siteTitle"] = "宿主应用候选标题"
    target["siteUrl"] = "https://host-apply-candidate.example.com"
    target["previewOrigin"] = f"http://{{id}}.next.localhost:{case.port}"
    result = owner.request("PUT", "/api/installation/settings",
                           {"baseRevision": status["revision"], "settings": target},
                           csrf=owner.csrf, expected=200)[1]
    ensure(result.get("applied") is False, "pending host change incorrectly reported applied")
    # Preview routing follows the actual old core until the host change applies.
    _, _, headers, _ = owner.request("GET", "/",
                                     headers={"Host": f"old-preview.localhost:{case.port}"},
                                     expected={401, 404})
    ensure("sandbox allow-scripts" in headers.get("Content-Security-Policy", ""),
           "pending profile change stopped routing the still-active preview host")
    owner.request("GET", "/", headers={"Host": f"new-preview.next.localhost:{case.port}"}, expected=403)
    case.check("pending_host_keeps_previous_preview_origin")
    edited = copy.deepcopy(initial_site)
    edited["title"] = "宿主应用前工作台合法更改"
    edited["siteUrl"] = "https://updated-before-host-apply.example.com"
    edited["footer"] = "不能被旧SiteBefore覆盖的页脚"
    owner.request("PUT", "/api/admin/settings", edited, csrf=owner.csrf, expected=200)
    case.stop()
    # This emulates the installer's profile signal, not Docker hard limits;
    # no container-resource acceptance claim is made by this local test.
    case.env["SEDGE_INSTALL_PROFILE"] = "standard"
    case.start()
    deadline = time.monotonic() + START_TIMEOUT
    status = None
    while time.monotonic() < deadline:
        status = owner.status()
        if status.get("mode") == "maintenance" and status.get("authAvailable") and status.get("processRunning"):
            break
        time.sleep(0.2)
    else:
        raise CheckFailure("conflicting host apply did not reach authenticated maintenance")
    actual = owner.site()
    ensure(actual["title"] == edited["title"] and actual["siteUrl"] == edited["siteUrl"]
           and actual["footer"] == edited["footer"],
           "host-apply conflict restored stale SiteBefore over workbench edits")
    ensure(any(item.get("id") == "recovery" and item.get("state") == "warning"
               for item in status.get("checks", [])), "host-apply conflict lacks a recovery action warning")
    journal = json.loads((case.config / "change-journal.json").read_text())
    ensure(journal["phase"] == "pending-host", "conflicting host apply lost its pending journal")
    result = owner.action("rollback")
    ensure(result.get("applied") is False, "rollback reported old host limits applied before their profile signal changed")
    ensure(json.loads((case.config / "active.json").read_text())["settings"]["profile"] == "compact",
           "host-apply rollback did not select the base profile")
    actual = owner.site()
    ensure(actual["title"] == edited["title"] and actual["siteUrl"] == edited["siteUrl"]
           and actual["footer"] == edited["footer"], "host-apply rollback overwrote actual metadata")
    case.stop()
    case.env["SEDGE_INSTALL_PROFILE"] = "compact"
    case.start()
    case.wait_mode(owner, "ready")
    actual = owner.site()
    ensure(actual["title"] == edited["title"] and actual["siteUrl"] == edited["siteUrl"]
           and actual["footer"] == edited["footer"], "base-profile restart lost workbench edits")
    ensure(not (case.config / "change-journal.json").exists(), "completed host rollback retained pending receipt")
    case.check("host_apply_conflict_and_rollback_preserve_workbench_metadata",
               hostProfileSignalOnly=True)


def initialized_database_loss(case):
    case.setup()
    Client(case).login()
    case.stop()
    original = case.root / "original-database"
    original.mkdir(mode=0o700)
    original_digest = digest(case.db)
    for suffix in ("", "-wal", "-shm"):
        source = Path(str(case.db) + suffix)
        if source.exists():
            source.rename(original / source.name)
    for replacement in ("missing", "corrupt", "unknown"):
        if replacement == "corrupt":
            fd = os.open(case.db, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
            with os.fdopen(fd, "wb") as file:
                file.write(b"synthetic corrupt replacement must remain unchanged")
        elif replacement == "unknown":
            with sqlite3.connect(case.db) as db:
                db.execute("CREATE TABLE replacement_private_data(value TEXT)")
                db.execute("INSERT INTO replacement_private_data VALUES('preserve this input')")
            case.db.chmod(0o600)
        replacement_digest = digest(case.db) if case.db.exists() else None
        case.start()
        client = Client(case)
        client.request("GET", "/maintenance/", expected=200)
        ensure(client.status().get("mode") == "maintenance", "lost initialized database was treated as a new setup")
        ensure(not (case.config / "setup-token.json").exists(), "initialized data loss issued a setup credential")
        recovery = case.recovery()
        deadline = time.monotonic() + START_TIMEOUT
        while time.monotonic() < deadline:
            code, result, _, _ = recovery.request("POST", "/api/installation/action", {"action": "start"},
                                                   csrf=recovery.csrf, expected={200, 409, 503})
            if code == 409 and result.get("error", {}).get("code") == "BUSY":
                time.sleep(0.2)
                continue
            ensure(code != 200 or result.get("applied") is False,
                   "recovery start claimed success against a missing or invalid initialized database")
            break
        else:
            raise CheckFailure("database-loss recovery start never completed")
        status = recovery.status()
        ensure(status.get("mode") == "maintenance" and status.get("processRunning") is False,
               "missing/invalid initialized database allowed a business or maintenance child")
        if replacement == "missing":
            ensure(not case.db.exists(), "console recreated a lost initialized database")
            ensure(not Path(str(case.db) + "-wal").exists() and not Path(str(case.db) + "-shm").exists(),
                   "console created SQLite sidecars after data loss")
        else:
            ensure(digest(case.db) == replacement_digest, "console rewrote an invalid replacement database")
        ensure(json.loads((case.config / "active.json").read_text())["initialized"] is True,
               "data loss reset the installation state")
        case.stop()
        if case.db.exists():
            case.db.rename(case.root / (replacement + "-replacement.sqlite"))
        case.check("initialized_database_loss_refuses_recreation", replacement=replacement)
    ensure(digest(original / "blog.sqlite") == original_digest, "test changed preserved original database")
    case.check("initialized_original_database_preserved", sha256=original_digest)


CASES = {
    "full-lifecycle": full_lifecycle,
    "missing-admin": missing_admin,
    "unsafe-admin": unsafe_admin,
    "invalid-executor": invalid_executor,
    "unknown-database": lambda case: protected_database(case, "unknown"),
    "corrupt-database": lambda case: protected_database(case, "corrupt"),
    "existing-owner": lambda case: protected_database(case, "initialized"),
    "interrupted-journal": interrupted_journal,
    "pending-host-edits": pending_host_keeps_workbench_edits,
    "pending-host-apply-conflict": pending_host_apply_conflict,
    "initialized-db-loss": initialized_database_loss,
}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, required=True, help="Freshly built sedge executable to exercise")
    parser.add_argument("--report", type=Path, default=REPOSITORY / ".local/installation-review/http/report.json")
    parser.add_argument("--case", action="append", choices=CASES, help="Run only selected independent cases")
    parser.add_argument("--jobs", type=int, default=4,
                        help="How many cases to run at once; each owns its own directory, ports and process group")
    args = parser.parse_args()
    binary, report_path = args.binary.resolve(), args.report.resolve()
    ensure(binary.is_file() and os.access(binary, os.X_OK), "--binary must name an existing executable")
    report_path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    run_root = Path(tempfile.mkdtemp(prefix="run-", dir=report_path.parent))
    frozen = run_root / "sedge"
    shutil.copyfile(binary, frozen)
    frozen.chmod(0o700)
    report = {"binary": str(binary), "binarySha256": digest(frozen),
              "startedAt": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
              "evidenceDirectory": str(run_root), "cases": [], "passed": False}
    report_lock = threading.Lock()

    def run_case(name):
        start = time.monotonic()
        case = Case(name, run_root, frozen)
        result = {"name": name, "passed": False, "evidenceDirectory": str(case.root)}
        try:
            CASES[name](case)
            result["passed"] = True
        except Exception as error:
            # Messages describe operations and statuses, never payloads,
            # password variables, cookies, credential files or raw responses.
            result["error"] = str(error) if isinstance(error, CheckFailure) else type(error).__name__
        finally:
            try:
                case.close()
            except Exception as error:
                result["passed"] = False
                result["cleanupError"] = str(error) if isinstance(error, CheckFailure) else type(error).__name__
            result["seconds"] = round(time.monotonic() - start, 3)
            result["checks"] = case.checks
            # 用例之间互不相干，但它们共用一个报告文件：追加与落盘都要串行。
            with report_lock:
                report["cases"].append(result)
                private_json(report_path, report)
        print(json.dumps({"case": name, "passed": result["passed"],
                          "error": result.get("error"), "seconds": result["seconds"]}), flush=True)

    selected = list(args.case or CASES)
    jobs = max(1, min(args.jobs, len(selected)))
    if jobs == 1:
        for name in selected:
            run_case(name)
    else:
        with concurrent.futures.ThreadPoolExecutor(max_workers=jobs) as pool:
            for future in [pool.submit(run_case, name) for name in selected]:
                future.result()
    # 并发下的完成顺序不固定，报告按名字排序，输出才可复现。
    report["cases"].sort(key=lambda case: case["name"])
    report["passed"] = all(case["passed"] for case in report["cases"])
    report["finishedAt"] = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
    private_json(report_path, report)
    print(json.dumps({"passed": report["passed"], "report": str(report_path)}), flush=True)
    return 0 if report["passed"] else 1


if __name__ == "__main__":
    try:
        sys.exit(main())
    except CheckFailure as error:
        print(str(error), file=sys.stderr)
        sys.exit(2)
