#!/usr/bin/env python3
"""Validate the explicit, reviewed release plan before building or signing."""
import argparse
import hashlib
import json
from pathlib import Path
import re
import subprocess


def load_plan(root, filename, version, commit, channel):
    if not re.fullmatch(r'\d+\.\d+\.\d+(?:-rc\.\d+)?', version) or not re.fullmatch(r'[a-f0-9]{40}', commit):
        raise ValueError('invalid exact release identity')
    plan_path = (root / filename).resolve()
    if not plan_path.is_relative_to(root.resolve()) or plan_path.suffix != '.json':
        raise ValueError('release plan must be a repository JSON file')
    plan = json.loads(plan_path.read_text())
    if plan.get('schemaVersion') != 1 or (plan.get('version'), plan.get('commit'), plan.get('channel')) != (version, commit, channel):
        raise ValueError('release plan does not match requested version, commit and channel')
    if plan.get('publisherId') in (None, '', 'sedge-local-test'):
        raise ValueError('a production release cannot use synthetic test trust')
    for field in ('manifestFile', 'acceptanceReceiptFile', 'artifactPolicyFile', 'trustedRootFile'):
        file = (root / plan[field]).resolve()
        if not file.is_relative_to(root.resolve()) or not file.is_file():
            raise ValueError(f'missing repository release input: {field}')
    receipt = (root / plan['acceptanceReceiptFile']).read_bytes()
    if hashlib.sha256(receipt).hexdigest() != plan['acceptanceReceiptSHA256']:
        raise ValueError('acceptance receipt bytes changed')
    evidence = json.loads(receipt)
    # A successful build alone cannot satisfy these separate observed results.
    if (evidence.get('releaseVersion'), evidence.get('commit')) != (version, commit):
        raise ValueError('acceptance evidence belongs to another build')
    required = {'upgrade', 'precommit-recovery', 'postcommit-preservation', 'theme-preview', 'both-platform-images'}
    checks = {item['id'] for item in evidence.get('checks', []) if item.get('state') == 'ok' and item.get('evidenceSHA256')}
    if not required.issubset(checks):
        raise ValueError('release acceptance evidence is incomplete')
    subprocess.run(['git', 'merge-base', '--is-ancestor', commit, 'origin/main'], cwd=root, check=True)
    manifest = json.loads((root / plan['manifestFile']).read_text())
    if manifest.get('version') != version or manifest.get('publisherId') != plan['publisherId'] or manifest.get('channel') != channel:
        raise ValueError('manifest identity differs from reviewed plan')
    if not isinstance(manifest.get('rollbackVersions'), list) or not isinstance(manifest.get('databaseMigration'), dict):
        raise ValueError('explicit schema and rollback compatibility are required')
    return plan


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--plan', required=True)
    parser.add_argument('--version', required=True)
    parser.add_argument('--commit', required=True)
    parser.add_argument('--channel', required=True)
    args = parser.parse_args()
    load_plan(Path(__file__).resolve().parents[2], args.plan, args.version, args.commit, args.channel)
    print('release plan identity and recorded acceptance validated')
