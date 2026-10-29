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
tool_operations = {tool: op for op, tool in re.findall(r"\[\s*'([^']+)'\s*,\s*'(sedge_[^']+)'", catalog)}
seen = set()
digests = {}
for skill in manifest["skills"]:
    name = skill["name"]
    assert name not in seen, f"Duplicate skill: {name}"
    seen.add(name)
    assert skill["path"] == f"skills/{name}", f"Unexpected skill path: {name}"
    dependencies = skill["requiredOperations"]
    assert len(dependencies) == len(set(dependencies)), f"Duplicate operation dependency: {name}"
    folder = base / skill["path"]
    assert folder.resolve().is_relative_to(base / "skills"), "Skill path escaped bundle"
    assert not folder.is_symlink(), "Skill folders cannot be symlinks"
    entry = folder / "SKILL.md"
    text = entry.read_text()
    assert text.startswith(f"---\nname: {name}\n"), f"Name mismatch: {name}"
    assert all(op in operations for op in skill["requiredOperations"]), f"Unknown operation: {name}"
    text = "\n".join(p.read_text() for p in sorted(folder.rglob("*.md")))
    referenced_operations = set(re.findall(r"`((?:updates|theme-updates|plans|operations|context|capabilities|themes)\.[a-z.-]+)`", text))
    assert referenced_operations <= set(dependencies), f"Undeclared operations in {name}: {referenced_operations-set(dependencies)}"
    referenced_tools = set(re.findall(r"\bsedge_[a-z_]+\b", text))
    assert referenced_tools <= tools, f"Unknown tool in {name}: {referenced_tools - tools}"
    assert {tool_operations[t] for t in referenced_tools} <= set(dependencies), f"Undeclared tool dependency: {name}"
    for document in folder.rglob("*.md"):
        for link in re.findall(r"\]\(([^)]+)\)", document.read_text()):
            if not link.startswith(("https://", "http://", "#")):
                target = (document.parent / link.split("#", 1)[0]).resolve()
                assert target.is_relative_to(folder), f"Nonportable reference: {link}"
                assert target.is_file(), f"Missing reference: {link}"
    # Path keys and traversal order must not depend on the host separator or
    # case folding, otherwise a Windows checkout reports every digest as changed
    # and regenerating the file produces a spurious reordering.
    for path in sorted(folder.rglob("*"), key=lambda p: p.as_posix()):
        if path.is_file():
            assert not path.is_symlink(), "Symlinks cannot be distributed"
            digests[path.relative_to(base).as_posix()] = hashlib.sha256(path.read_bytes()).hexdigest()
actual = {p.name for p in (base / "skills").iterdir() if p.is_dir()}
assert actual == seen, f"Skill set differs from manifest: missing={seen-actual}, unlisted={actual-seen}"
digest_path = base / "digests.json"
if args.write_digests:
    # Write bytes directly: text mode would translate LF to CRLF on Windows.
    digest_path.write_bytes((json.dumps(digests, ensure_ascii=False, indent=2) + "\n").encode())
else:
    assert json.loads(digest_path.read_text()) == digests, "Skill content changed; regenerate digests"
print(f"Validated {len(seen)} portable skills and {len(operations)} catalog operations")
