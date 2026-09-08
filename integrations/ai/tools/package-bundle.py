#!/usr/bin/env python3
"""Build a portable, deterministic ZIP from the validated skill manifest."""
import argparse
import hashlib
import json
import subprocess
import sys
import zipfile
from pathlib import Path

base = Path(__file__).resolve().parents[1]
parser = argparse.ArgumentParser()
parser.add_argument("--output", type=Path, required=True)
args = parser.parse_args()
subprocess.run([sys.executable, str(base / "tools/check-bundle.py")], check=True)
digests = json.loads((base / "digests.json").read_text())
paths = ["README.md", "manifest.json", "digests.json", "profile.example.json", *sorted(digests)]
# Do not glob the directory: only declared skill files and explicit public
# connection templates may enter the archive.
args.output.parent.mkdir(parents=True, exist_ok=True)
with zipfile.ZipFile(args.output, "x", compression=zipfile.ZIP_DEFLATED) as archive:
    for relative in paths:
        data = (base / relative).read_bytes()
        if relative in digests:
            assert hashlib.sha256(data).hexdigest() == digests[relative], "Input changed while packaging"
        info = zipfile.ZipInfo("sedge-ai/" + relative, date_time=(2026, 1, 1, 0, 0, 0))
        info.compress_type = zipfile.ZIP_DEFLATED
        info.external_attr = 0o100644 << 16
        archive.writestr(info, data)
with zipfile.ZipFile(args.output) as archive:
    assert archive.testzip() is None, "Archive verification failed"
print(f"Created {args.output} ({len(paths)} files)")
