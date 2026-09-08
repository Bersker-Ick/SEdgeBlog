#!/usr/bin/env python3
"""Validate portable skill dependencies and produce reproducible content digests."""
import argparse
import hashlib
import json
import re
from pathlib import Path

base = Path(__file__).resolve().parents[1]
repo = base.parents[1]
parser = argparse.ArgumentParser()
parser.add_argument("--write-digests", action="store_true")
args = parser.parse_args()
manifest_path = base / "manifest.json"
manifest = json.loads(manifest_path.read_text())
catalog = (repo / "packages/contracts/src/agent-operations.ts").read_text()
operations = set(re.findall(r"\[\s*'([^']+)'\s*,\s*'sedge_", catalog))
tools = set(re.findall(r"\[\s*'[^']+'\s*,\s*'(sedge_[^']+)'", catalog))
seen = set()
digests = {}
for skill in manifest["skills"]:
    name = skill["name"]
    assert name not in seen, f"Duplicate skill: {name}"
    seen.add(name)
    folder = base / skill["path"]
    assert folder.resolve().is_relative_to(base / "skills"), "Skill path escaped bundle"
    entry = folder / "SKILL.md"
    text = entry.read_text()
    assert text.startswith(f"---\nname: {name}\n"), f"Name mismatch: {name}"
    assert all(op in operations for op in skill["requiredOperations"]), f"Unknown operation: {name}"
    referenced_tools = set(re.findall(r"\bsedge_[a-z_]+\b", text))
    assert referenced_tools <= tools, f"Unknown tool in {name}: {referenced_tools - tools}"
    for link in re.findall(r"\]\(([^)]+)\)", text):
        if not link.startswith(("https://", "http://", "#")):
            target = (folder / link).resolve()
            assert target.is_relative_to(folder), f"Nonportable reference: {link}"
            assert target.is_file(), f"Missing reference: {link}"
    for path in sorted(folder.rglob("*")):
        if path.is_file():
            assert not path.is_symlink(), "Symlinks cannot be distributed"
            digests[str(path.relative_to(base))] = hashlib.sha256(path.read_bytes()).hexdigest()
assert len(seen) == 9, "Expected nine task skills"
digest_path = base / "digests.json"
if args.write_digests:
    digest_path.write_text(json.dumps(digests, ensure_ascii=False, indent=2) + "\n")
else:
    assert json.loads(digest_path.read_text()) == digests, "Skill content changed; regenerate digests"
print(f"Validated {len(seen)} portable skills and {len(operations)} catalog operations")
