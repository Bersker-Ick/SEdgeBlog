#!/usr/bin/env python3
"""Run the repository-pinned Go release preparation/verifier tool."""
from pathlib import Path
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[2]
if __name__ == '__main__':
    # Paths are kept relative to the invoking operator directory, not silently
    # reinterpreted after changing into the Go module.
    args = sys.argv[1:]
    if args and args[0] in {'catalog', 'verify', 'mirror', 'sign', 'fixture'}:
        args = [args[0], *(str(Path(item).resolve()) for item in args[1:])]
    raise SystemExit(subprocess.run(['go', 'run', './internal/updatefeed/cmd/release', *args], cwd=ROOT / 'apps/core-go').returncode)
