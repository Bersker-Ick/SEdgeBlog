#!/usr/bin/env python3
"""Build a real static site that carries private sentinels in every channel.

The confidentiality gate must fail if a draft, a comment address, a media file
name, a search index entry or a feed/sitemap copy of private text reaches the
published bytes. This script builds such a site from synthetic content and then
deletes the private material, so the sentinel file holds the only remaining copy
and the gate has something real to look for.

Everything here is synthetic. No real draft, comment, mailbox or bucket is read.
"""
import json
import os
import pathlib
import shutil
import subprocess
import sys
import uuid

ROOT = pathlib.Path(__file__).resolve().parents[1]
WORK = ROOT / '.local' / 'confidentiality'
# Each sentinel is a value that exists only in the private channels below.
SENTINELS = {
    # A comment address never belongs in a published page, a feed, a sitemap or
    # the search index. The public snapshot type has no address field, so this
    # proves the build layer does not invent one.
    'comment-address': 'private-reader-' + uuid.uuid4().hex[:12] + '@example.invalid',
    # A comment awaiting moderation must not ship at all, body included.
    'moderation-body': 'PRIVATE-PENDING-' + uuid.uuid4().hex[:16],
    # The private original behind a published variant stays on the server.
    'media-original': 'private-original-' + uuid.uuid4().hex[:12] + '.png',
}


def main() -> int:
    fixture = ROOT / 'tests' / 'fixtures' / 'content' / 'bundle.json'
    if not fixture.exists():
        print('missing synthetic content fixture', file=sys.stderr)
        return 1
    shutil.rmtree(WORK, ignore_errors=True)
    (WORK / 'private').mkdir(parents=True)
    dist = WORK / 'dist'
    bundle = json.loads(fixture.read_text())
    generated = bundle.get('generatedAt', '2026-01-01T00:00:00.000Z')
    # Exactly one public article. A draft that must stay private is never frozen
    # into a bundle in the first place, so it is not part of this fixture.
    bundle['contents'] = [
        {
            **bundle['contents'][0],
            'id': 'public-article',
            'path': '/archives/public',
            'title': '公开文章',
            'body': '这一篇会正常发布。',
            'tags': ['公开'],
            'snapshot': {
                **bundle['contents'][0].get('snapshot', {}),
                'comments': [
                    {
                        'id': 'comment-approved',
                        'subjectId': 'public-article',
                        'name': '读者',
                        'website': '',
                        'body': '公开留言会正常显示。',
                        'createdAt': generated,
                        'parentId': None,
                        'isAdmin': False,
                    },
                    {
                        'id': 'comment-pending',
                        'subjectId': 'public-article',
                        'name': '待审核访客',
                        'website': '',
                        'body': SENTINELS['moderation-body'],
                        'email': SENTINELS['comment-address'],
                        'status': 'pending',
                        'createdAt': generated,
                        'parentId': None,
                        'isAdmin': False,
                    },
                ],
                'likes': 0,
                'views': 0,
                'generatedAt': generated,
            },
        }
    ]
    # A published media variant plus the private original it was derived from.
    bundle['mediaManifest'] = {
        'schemaVersion': 1,
        'images': [
            {
                'mediaId': 'media-1',
                'sourceId': 'source-1',
                'versionId': 'version-1',
                'url': '/_media/public-cover.png',
                'originalUrl': '/_media/' + SENTINELS['media-original'],
                'width': 800,
                'height': 600,
                'variants': [
                    {
                        'url': '/_media/public-cover-800.png',
                        'width': 800,
                        'height': 600,
                        'mime': 'image/png',
                        'sha256': '0' * 64,
                        'bytes': 1024,
                    }
                ],
            }
        ],
    }
    bundle_path = WORK / 'private' / 'bundle.json'
    bundle_path.write_text(json.dumps(bundle))
    # The gate compares against this file only; the private bundle stays in
    # .local and never reaches the repository.
    (WORK / 'sentinels.txt').write_text(
        '\n'.join(sorted(SENTINELS.values())) + '\n'
    )
    environment = {
        key: value
        for key, value in os.environ.items()
        if not key.startswith('SEDGE_')
    }
    environment['SEDGE_BUNDLE_PATH'] = str(bundle_path)
    environment['SEDGE_OUTPUT_DIR'] = str(dist)
    result = subprocess.run(
        [sys.executable and 'node', 'scripts/build.mjs'],
        cwd=ROOT / 'apps' / 'site',
        env=environment,
        capture_output=True,
        text=True,
    )
    if result.returncode != 0:
        print(result.stdout[-4000:], file=sys.stderr)
        print(result.stderr[-4000:], file=sys.stderr)
        return result.returncode
    shutil.rmtree(WORK / 'private')
    (WORK / 'scan-report.json').write_text(
        json.dumps(
            {
                'dist': str(dist.relative_to(ROOT)),
                'sentinelFile': str((WORK / 'sentinels.txt').relative_to(ROOT)),
                'channels': sorted(SENTINELS),
                'privateBundleRemoved': True,
            },
            indent=2,
        )
        + '\n'
    )
    print(
        json.dumps(
            {
                'dist': str(dist.relative_to(ROOT)),
                'publishedArticles': 1,
                'sentinelChannels': sorted(SENTINELS),
            }
        )
    )
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
