#!/usr/bin/env python3
"""Synthetic acceptance for an explicitly isolated installation (no cloud targets)."""
import argparse
import hashlib
import http.client
import http.cookiejar
import json
from pathlib import Path
import secrets
import struct
import subprocess
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid
import zlib


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('root', type=Path)
    parser.add_argument('--report', type=Path, required=True)
    args = parser.parse_args()
    root = args.root.resolve()
    marker = json.loads((root / 'installation.json').read_text())
    if marker.get('root') != str(root) or json.loads((root / 'config/targets.json').read_text()) != []:
        raise RuntimeError('requires an isolated installer-owned instance without cloud targets')
    if marker['origin'] != 'http://localhost:3000' or marker['port'] != 3000:
        raise RuntimeError('acceptance uses the isolated localhost:3000 installation')
    report = {'checks': [], 'images': json.loads((root / 'images.json').read_text()), 'passed': False}
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
    csrf = ''
    def check(name):
        report['checks'].append(name)
        args.report.write_text(json.dumps(report, ensure_ascii=False, indent=2) + '\n')
        print(name, flush=True)
    def request(path, data=None, *, method=None, raw=None, headers=None, expected=200):
        h = {'Origin': marker['origin'], 'Accept': 'application/json'}
        if csrf:
            h['X-CSRF-Token'] = csrf
        if data is not None:
            raw = json.dumps(data).encode()
            h['Content-Type'] = 'application/json'
        h.update(headers or {})
        req = urllib.request.Request(marker['origin'] + path, data=raw, method=method, headers=h)
        try:
            response = opener.open(req, timeout=125)
        except urllib.error.HTTPError as error:
            response = error
        with response:
            body = response.read()
            if response.status != expected:
                try:
                    code = json.loads(body).get('error', {}).get('code', '')
                except ValueError:
                    code = 'non-json'
                raise RuntimeError(f'{method or ("POST" if raw else "GET")} {path}: expected {expected}, got {response.status}; code={code}')
            if response.headers.get('Content-Type', '').startswith('application/json'):
                return json.loads(body)
            return body
    state = request('/api/installation/status')
    credentials_file = args.report.parent / 'synthetic-owner.json'
    if not state['installed']:
        if credentials_file.exists():
            owner = json.loads(credentials_file.read_text())
        else:
            owner = {'username': 'install-review-owner', 'password': secrets.token_urlsafe(32)}
            credentials_file.write_text(json.dumps(owner))
            credentials_file.chmod(0o600)
        token = json.loads((root / 'console/setup-token.json').read_text())['token']
        unlocked = request('/api/installation/unlock', {'token': token})
        csrf = unlocked['csrfToken']
        setup = request('/api/installation/setup', {**owner, 'settings': {'adminOrigin': marker['origin'], 'siteTitle': '安装验收合成站点', 'siteUrl': 'https://site.example.test', 'previewOrigin': 'http://{id}.preview.localhost:3000', 'profile': marker['profile']}})
        if not setup.get('installed') or not setup.get('applied'):
            raise RuntimeError('owner created but business process did not become ready')
        check('browser API setup creates exactly one owner and starts business core')
    else:
        owner = json.loads(credentials_file.read_text())
    auth = request('/api/auth/login', owner)['data']
    csrf = auth['csrfToken']
    assert request('/api/admin/session')['data']['role'] == 'owner'
    assert request('/health')['status'] == 'ok'
    assert b'<html' in request('/admin/').lower()
    check('owner login, session, ready health, compiled admin page')
    request('/api/installation/setup', {'username': 'other-owner', 'password': secrets.token_urlsafe(32), 'settings': {}}, expected=403)
    check('closed initialization rejects replay')
    render = request('/api/admin/preview', {'format': 'markdown', 'body': '# Linux 安装验收\n\n公式：$x^2+y^2$\n\n```js\nconst answer = 42;\n```'})['data']
    if 'Linux 安装验收' not in json.dumps(render, ensure_ascii=False):
        raise RuntimeError('render executor returned no rendered source text')
    check('real Node render executor renders markdown, formula and code')
    policy = request('/api/admin/storage-policies', {'operationId': str(uuid.uuid4()), 'name': '验收随站素材', 'driver': 'local-bundle'}, expected=201)['data']
    width, height = 80, 60
    def chunk(kind, data):
        return struct.pack('!I', len(data)) + kind + data + struct.pack('!I', zlib.crc32(kind + data) & 0xffffffff)
    pixels = b''.join(b'\x00' + bytes((35, 105, 87)) * width for _ in range(height))
    png = b'\x89PNG\r\n\x1a\n' + chunk(b'IHDR', struct.pack('!IIBBBBB', width, height, 8, 2, 0, 0, 0)) + chunk(b'IDAT', zlib.compress(pixels)) + chunk(b'IEND', b'')
    operation = str(uuid.uuid4())
    boundary = 'sedge-' + uuid.uuid4().hex
    body = bytearray()
    for name, value in [('operationId', operation), ('storagePolicyId', policy['id']), ('alt', '合成绿色测试图片')]:
        body += f'--{boundary}\r\nContent-Disposition: form-data; name="{name}"\r\n\r\n{value}\r\n'.encode()
    body += f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="synthetic.png"\r\nContent-Type: image/png\r\n\r\n'.encode() + png + f'\r\n--{boundary}--\r\n'.encode()
    media = request('/api/admin/media', method='POST', raw=bytes(body), headers={'Content-Type': 'multipart/form-data; boundary=' + boundary}, expected=201)['data']
    report['mediaId'] = media['id']
    assert request('/api/admin/media/uploads/' + operation)['data']['state'] == 'succeeded'
    check('real native image executor processes uploaded PNG into ready local media')
    pdf = b'%PDF-1.7\n% Synthetic attachment only\n1 0 obj<</Type/Catalog>>endobj\n%%EOF\n'
    upload = str(uuid.uuid4())
    digest = hashlib.sha256(pdf).hexdigest()
    request('/api/admin/assets/uploads', {'operationId': upload, 'name': 'synthetic.pdf', 'mime': 'application/pdf', 'size': len(pdf), 'sha256': digest, 'storagePolicyId': policy['id']}, expected=201)
    request('/api/admin/assets/uploads/' + upload + '/parts/0', method='PUT', raw=pdf, headers={'Content-Type': 'application/octet-stream', 'X-Part-SHA256': digest})
    receipt = request('/api/admin/assets/uploads/' + upload + '/complete', {})['data']
    deadline = time.monotonic() + 120
    while time.monotonic() < deadline:
        job = request('/api/admin/assets/jobs/' + receipt['jobId'])['data']
        if job.get('state') == 'ready':
            break
        if job.get('state') in ('failed', 'unknown', 'cancelled'):
            raise RuntimeError('native attachment job failed: ' + str(job.get('state')))
        time.sleep(1)
    else:
        raise RuntimeError('native attachment inspection did not finish')
    check('resumable PDF upload completes real native inspection and local storage')
    article_path = '/installation-review-' + uuid.uuid4().hex[:8] + '/'
    content = request('/api/admin/contents', {'title': 'Linux 容器安装验收', 'path': article_path, 'kind': 'post', 'format': 'markdown', 'body': '# 合成文章\n\n正文与 $E=mc^2$。', 'publishedAt': '2026-09-07T00:00:00.000Z'}, expected=201)['data']
    themes = request('/api/admin/themes')['data']
    current = next(theme for theme in themes['themes'] if theme['packageDigest'] == themes['selectedDigest'])
    preview = request('/api/admin/theme-previews', {'packageDigest': themes['selectedDigest'], 'configRevision': current['config']['revision'], 'selectionRevision': themes['selectionRevision'], 'selections': [{'id': content['id'], 'revision': content['revision']}]}, expected=202)['data']
    preview_id = preview['id']
    deadline = time.monotonic() + 300
    while time.monotonic() < deadline:
        result = request('/api/admin/theme-previews/' + preview_id)['data']
        if result.get('state') == 'ready':
            break
        if result.get('state') in ('failed', 'expired', 'revoked'):
            raise RuntimeError('theme build failed: ' + str(result.get('state')) + '; ' + str(result.get('error', ''))[:200])
        time.sleep(2)
    else:
        raise RuntimeError('theme static build timed out')
    access = request('/api/admin/theme-previews/' + preview_id + '/access', {})['data']
    url = urllib.parse.urlsplit(access.get('url', access.get('previewUrl', '')))
    if not url.hostname or '.preview.localhost' not in url.hostname:
        raise RuntimeError('theme preview did not provide its isolated origin')
    connection = http.client.HTTPConnection('127.0.0.1', 3000, timeout=20)
    connection.request('GET', url.path + '?' + url.query, headers={'Host': url.netloc})
    response = connection.getresponse()
    assert response.status == 303
    cookie = response.getheader('Set-Cookie').split(';', 1)[0]
    response.read()
    connection.request('GET', article_path, headers={'Host': url.netloc, 'Cookie': cookie})
    response = connection.getresponse()
    html = response.read()
    assert response.status == 200 and '合成文章'.encode() in html
    report['previewHtmlBytes'] = len(html)
    report['previewHtmlSHA256'] = hashlib.sha256(html).hexdigest()
    connection.request('GET', '/api/admin/session', headers={'Host': url.netloc, 'Cookie': cookie})
    response = connection.getresponse()
    assert response.status in (401, 404)
    response.read()
    connection.close()
    check('real Astro static build and isolated preview render synthetic article; preview denies admin API')
    slots = json.loads((root / 'config/disk-slots.json').read_text())
    import os
    fs = os.statvfs(root / 'upload-slot')
    assert os.path.ismount(root / 'upload-slot') and fs.f_files <= slots[0]['maxInodes'] and fs.f_blocks * fs.f_frsize <= slots[0]['maxBytes']
    report['uploadFilesystem'] = {'bytes': fs.f_blocks * fs.f_frsize, 'inodes': fs.f_files, 'flags': fs.f_flag}
    check('installer upload work disk is a mounted hard-bounded filesystem accepted by live controller')
    report['passed'] = True
    args.report.write_text(json.dumps(report, ensure_ascii=False, indent=2) + '\n')
    print('Linux installation acceptance passed', flush=True)


if __name__ == '__main__':
    main()
