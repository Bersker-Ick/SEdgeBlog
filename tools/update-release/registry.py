"""Digest-preserving GHCR release I/O for explicit maintainer commands."""
import base64
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
from urllib.parse import urlencode, urlsplit

HOST = 'ghcr.io'
DIGEST = re.compile(r'sha256:[a-f0-9]{64}')


class Registry:
    def __init__(self, repository, push=False):
        if not re.fullmatch(r'[a-z0-9_.-]+/[a-z0-9_./-]+', repository) or '..' in repository:
            raise ValueError('invalid exact GHCR repository')
        self.repository = repository
        user, secret = os.environ.get('GITHUB_ACTOR', ''), os.environ.get('GH_TOKEN', '')
        authorization = 'Basic ' + base64.b64encode(f'{user}:{secret}'.encode()).decode() if secret else ''
        query = urlencode({'service': HOST, 'scope': f'repository:{repository}:' + ('pull,push' if push else 'pull')})
        status, _, body = self.request('GET', '/token?' + query, authorization=authorization)
        if status != 200:
            raise RuntimeError('GHCR token request failed')
        self.token = json.loads(body).get('token')
        if not self.token or '\n' in self.token or '\r' in self.token:
            raise RuntimeError('invalid GHCR token')

    def request(self, method, path, data=None, content_type=None, authorization=None, output_hash=None):
        if any(ord(character) <= 32 for character in path):
            raise ValueError('registry path contains control characters')
        parsed = urlsplit(path)
        if parsed.netloc and (parsed.scheme != 'https' or parsed.netloc != HOST):
            raise ValueError('registry redirect origin denied')
        request_path = parsed.path + ('?' + parsed.query if parsed.query else '')
        if not request_path.startswith('/') or '\r' in request_path or '\n' in request_path:
            raise ValueError('invalid registry path')
        connection = http.client.HTTPSConnection(HOST, timeout=120)
        headers = {'Authorization': authorization if authorization is not None else 'Bearer ' + self.token, 'Accept': 'application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json'}
        if content_type:
            headers['Content-Type'] = content_type
        stream = None
        if isinstance(data, Path):
            headers['Content-Length'] = str(data.stat().st_size)
            stream = data.open('rb')
            body = stream
        else:
            body = data
        try:
            connection.request(method, request_path, body=body, headers=headers)
            response = connection.getresponse()
            collected = bytearray()
            while chunk := response.read(256 * 1024):
                if output_hash is not None:
                    output_hash.update(chunk)
                else:
                    collected.extend(chunk)
                    if len(collected) > 8 * 1024**2:
                        raise RuntimeError('registry metadata limit exceeded')
            return response.status, dict(response.getheaders()), bytes(collected)
        finally:
            if stream:
                stream.close()
            connection.close()

    def verify(self, kind, digest):
        if not DIGEST.fullmatch(digest):
            raise ValueError('invalid OCI digest')
        hashed = hashlib.sha256()
        status, _, _ = self.request('GET', f'/v2/{self.repository}/{kind}/{digest}', output_hash=hashed)
        if status != 200 or 'sha256:' + hashed.hexdigest() != digest:
            raise RuntimeError('GHCR returned missing or different OCI bytes')

    def upload_blob(self, file, digest):
        self.verify_file(file, digest)
        status, _, _ = self.request('HEAD', f'/v2/{self.repository}/blobs/{digest}')
        if status == 200:
            self.verify('blobs', digest)
            return
        if status != 404:
            raise RuntimeError('GHCR blob existence query failed')
        status, headers, _ = self.request('POST', f'/v2/{self.repository}/blobs/uploads/', data=b'')
        if status != 202:
            raise RuntimeError('GHCR upload initialization failed')
        location = next((value for key, value in headers.items() if key.lower() == 'location'), None)
        if not location:
            raise RuntimeError('GHCR upload location missing')
        parsed = urlsplit(location)
        if parsed.netloc and (parsed.scheme != 'https' or parsed.netloc != HOST):
            raise RuntimeError('GHCR upload location escaped registry')
        if not parsed.path.startswith(f'/v2/{self.repository}/blobs/uploads/'):
            raise RuntimeError('GHCR upload location escaped repository')
        separator = '&' if parsed.query else '?'
        status, _, _ = self.request('PUT', location + separator + urlencode({'digest': digest}), data=file, content_type='application/octet-stream')
        if status != 201:
            raise RuntimeError('GHCR blob upload failed; retry reconciles by digest')
        self.verify('blobs', digest)

    @staticmethod
    def verify_file(file, digest):
        if not DIGEST.fullmatch(digest) or file.is_symlink() or not file.is_file():
            raise ValueError('invalid local OCI object')
        hashed = hashlib.sha256()
        with file.open('rb') as stream:
            while chunk := stream.read(256 * 1024):
                hashed.update(chunk)
        if 'sha256:' + hashed.hexdigest() != digest:
            raise ValueError('local OCI bytes changed')

    def upload_layout(self, layout, index_digest):
        visited = set()

        def walk(identity, depth=0):
            if identity in visited:
                return
            if depth > 4 or len(visited) > 2000:
                raise ValueError('OCI graph limit exceeded')
            visited.add(identity)
            source = layout / 'blobs' / 'sha256' / identity[7:]
            self.verify_file(source, identity)
            manifest = json.loads(source.read_bytes())
            for child in manifest.get('manifests', []):
                walk(child['digest'], depth + 1)
            for child in [*manifest.get('layers', []), *([manifest['config']] if 'config' in manifest else [])]:
                blob = layout / 'blobs' / 'sha256' / child['digest'][7:]
                if blob.stat().st_size != child['size']:
                    raise ValueError('OCI blob length differs from manifest')
                self.upload_blob(blob, child['digest'])
            status, _, _ = self.request('PUT', f'/v2/{self.repository}/manifests/{identity}', source, manifest['mediaType'])
            if status != 201:
                raise RuntimeError('GHCR manifest upload failed')
            self.verify('manifests', identity)

        walk(index_digest)
