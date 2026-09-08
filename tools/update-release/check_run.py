#!/usr/bin/env python3
"""Require exact repository/commit provenance before consuming a prepared artifact."""
import json
import re
import subprocess
import sys


def check(repo, run_id, commit):
    if not re.fullmatch(r'[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+', repo) or not run_id.isdecimal() or not re.fullmatch(r'[a-f0-9]{40}', commit):
        raise ValueError('invalid release artifact provenance input')
    protected = subprocess.run(['gh', 'api', f'repos/{repo}/environments/online-update-publication'], check=True, stdout=subprocess.PIPE)
    environment = json.loads(protected.stdout)
    if not any(rule.get('type') == 'required_reviewers' and rule.get('reviewers') for rule in environment.get('protection_rules', [])):
        raise ValueError('publication environment lacks required reviewers; use the separate reviewed maintainer promotion procedure')
    result = subprocess.run(['gh', 'api', f'repos/{repo}/actions/runs/{run_id}'], check=True, stdout=subprocess.PIPE)
    run = json.loads(result.stdout)
    if run['head_sha'] != commit or run['conclusion'] != 'success' or run['event'] != 'workflow_dispatch' or run['repository']['full_name'] != repo or run.get('head_repository', {}).get('full_name') != repo:
        raise ValueError('prepared artifact run does not match reviewed source and successful manual workflow')


if __name__ == '__main__':
    check(*sys.argv[1:])
