#!/usr/bin/env python3
"""Check exported native updater identity, static ELF and SQLite build evidence."""
import argparse
import hashlib
import json
import pathlib
import re
import struct
import subprocess


def validate_elf(raw, arch, commit=None):
    if len(raw) < 64 or raw[:6] != b"\x7fELF\x02\x01":
        raise ValueError("updater must be a little-endian ELF64 executable")
    machine = struct.unpack_from("<H", raw, 18)[0]
    if machine != {"amd64": 62, "arm64": 183}[arch]:
        raise ValueError("updater architecture mismatch")
    offset = struct.unpack_from("<Q", raw, 32)[0]
    size, count = struct.unpack_from("<HH", raw, 54)
    if size != 56 or count == 0 or offset + size * count > len(raw):
        raise ValueError("invalid ELF program table")
    build_ids = []
    for i in range(count):
        kind = struct.unpack_from("<I", raw, offset + i * size)[0]
        if kind in (2, 3):  # PT_DYNAMIC or PT_INTERP
            raise ValueError("host updater must not require a dynamic loader")
        if kind == 4:  # PT_NOTE, including standard GNU build identity
            start = struct.unpack_from("<Q", raw, offset + i * size + 8)[0]
            length = struct.unpack_from("<Q", raw, offset + i * size + 32)[0]
            end = start + length
            if end > len(raw):
                raise ValueError("truncated ELF notes")
            while start + 12 <= end:
                namesz, descsz, note_type = struct.unpack_from("<III", raw, start)
                start += 12
                name = raw[start:start + namesz]
                start += (namesz + 3) & ~3
                desc = raw[start:start + descsz]
                start += (descsz + 3) & ~3
                if start > end:
                    raise ValueError("invalid ELF note length")
                if name == b"GNU\x00" and note_type == 3:
                    build_ids.append(bytes(desc).hex())
    if commit is not None and build_ids != [commit]:
        raise ValueError("updater ELF build identity does not match reviewed commit")


def validate_smoke(text):
    if "--- PASS: TestCheckpointPreservesWALAndSource" not in text or not re.search(r"^PASS$", text, re.M):
        raise ValueError("SQLite WAL/checkpoint smoke did not pass")
    if "--- SKIP:" in text or "--- FAIL:" in text:
        raise ValueError("SQLite checkpoint evidence contains skip or failure")


def check(binary, arch, version, commit, evidence):
    raw = binary.read_bytes()
    validate_elf(raw, arch, commit)
    actual = subprocess.run([str(binary.resolve()), "self-test"], check=True, text=True,
                            capture_output=True, timeout=30).stdout.strip()
    if actual != version:
        raise ValueError("updater self-test version mismatch")
    build = subprocess.run(["go", "version", "-m", str(binary)], check=True, text=True,
                           capture_output=True, timeout=30).stdout
    required = ["CGO_ENABLED=1", "GOOS=linux", "GOARCH=" + arch,
                "-tags=netgo,osusergo,sqlite_omit_load_extension"]
    if any(value not in build for value in required):
        raise ValueError("updater embedded build identity or static CGO flags mismatch")
    smoke = (evidence / ("updater-sqlite-smoke-" + arch + ".txt")).read_text()
    validate_smoke(smoke)
    result = {"schemaVersion": 1, "platform": "linux/" + arch, "version": version,
              "commit": commit, "sha256": hashlib.sha256(raw).hexdigest(),
              "staticELF": True, "selfTest": "passed", "sqliteCheckpointSmoke": "passed"}
    (evidence / ("updater-check-" + arch + ".json")).write_text(json.dumps(result, indent=2) + "\n")
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", required=True, type=pathlib.Path)
    parser.add_argument("--arch", required=True, choices=["amd64", "arm64"])
    parser.add_argument("--version", required=True)
    parser.add_argument("--commit", required=True)
    parser.add_argument("--evidence-directory", required=True, type=pathlib.Path)
    args = parser.parse_args()
    if not re.fullmatch(r"\d+\.\d+\.\d+(?:-rc\.\d+)?", args.version) or not re.fullmatch(r"[a-f0-9]{40}", args.commit):
        raise ValueError("exact release version and commit are required")
    print(json.dumps(check(args.binary, args.arch, args.version, args.commit, args.evidence_directory)))


if __name__ == "__main__":
    main()
