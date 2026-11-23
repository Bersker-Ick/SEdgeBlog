#!/usr/bin/env python3
"""Collect cached Go license texts without downloads or module-file changes."""
from __future__ import annotations

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys

ROOT = Path(__file__).resolve().parent.parent
MODULE = ROOT / "apps/core-go"
TEXT_NAME = "go-third-party-notices.txt"
INDEX_NAME = "go-dependency-licenses.json"
LEGAL_NAME = re.compile(
    r"(?:LICENSE|LICENCE|COPYING|NOTICE|COPYRIGHT|AUTHORS|PATENTS)"
    r"(?:\.(?:txt|md|rst|text|apache|bsd|mit)|[-_](?:apache|bsd|mit|2\.0))?",
    re.IGNORECASE,
)


class NoticeError(Exception):
    pass


def go(*arguments: str, env_extra: dict | None = None) -> str:
    environment = {
        **os.environ,
        "GOPROXY": "off",
        "GOPRIVATE": "",
        "GONOPROXY": "none",
        "GONOSUMDB": "*",
        "GOVCS": "*:off",
        "GOTELEMETRY": "off",
        "GOSUMDB": "off",
        "GOTOOLCHAIN": "local",
        "GOWORK": "off",
        "GOFLAGS": "-mod=readonly",
    }
    if env_extra:
        environment.update(env_extra)
    result = subprocess.run(
        ["go", *arguments], cwd=MODULE, env=environment,
        stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, check=False,
    )
    if result.returncode:
        raise NoticeError("Go 离线读取失败；请先准备 go.mod 锁定的工具链与完整模块缓存。")
    return result.stdout


def selected_modules() -> list[dict]:
    # Fosite's historic module graph also lists tools/tests of its dependencies
    # which are never built here. Resolve every local package and test, including
    # the native executors, and preserve notices for the modules actually used.
    #
    # Resolve against linux/amd64, the platform CI builds on, instead of the
    # host. `klauspost/cpuid` is imported only on amd64, so generating on an
    # arm64 Mac silently dropped it and `--check` failed on CI with a module
    # count of 102 vs 103. `-e` keeps going when cgo cross-compilation has no
    # sysroot; missing C headers only affect package compilation, not the module
    # graph we read here. Revisit this if CI ever moves off amd64.
    remaining = go(
        "list", "-deps", "-test", "-tags", "native", "-e", "-json", "./...",
        env_extra={"GOOS": "linux", "GOARCH": "amd64", "CGO_ENABLED": "1"},
    )
    decoder = json.JSONDecoder()
    result = {}
    while remaining.strip():
        package, position = decoder.raw_decode(remaining.lstrip())
        remaining = remaining.lstrip()[position:]
        item = package.get("Module")
        if not item or item.get("Main"):
            continue
        if item.get("Replace") or not item.get("Version"):
            raise NoticeError(f"模块替换需先显式核对许可来源：{item['Path']}")
        result[item["Path"]] = item
    return sorted(result.values(), key=lambda item: item["Path"])


def cache_name(value: str) -> str:
    return "".join("!" + c.lower() if c.isupper() else c for c in value)


def legal_files(directory: Path) -> list[Path]:
    return sorted(
        (file for file in directory.rglob("*") if file.is_file() and LEGAL_NAME.fullmatch(file.name)),
        key=lambda file: file.relative_to(directory).as_posix(),
    )


def read_legal(file: Path, name: str) -> bytes:
    # Cached modules are immutable input. Never follow a substituted license
    # symlink or copy a non-text asset named after a copyright test fixture.
    if file.is_symlink() or file.stat().st_size > 2 * 1024 * 1024:
        raise NoticeError(f"许可文件不是可接受的文本输入：{name}")
    data = file.read_bytes()
    try:
        data.decode("utf-8")
    except UnicodeDecodeError as error:
        raise NoticeError(f"许可文件需要显式编码处理：{name}") from error
    if not data.strip() or b"\0" in data:
        raise NoticeError(f"许可文件为空或含二进制内容：{name}")
    return data


def generate() -> tuple[bytes, bytes, int]:
    modules = selected_modules()
    cache = Path(go("env", "GOMODCACHE").strip())
    toolchain = Path(go("env", "GOROOT").strip())
    version = go("env", "GOVERSION").strip()
    declared = re.search(r"(?m)^go\s+(\S+)\s*$", (MODULE / "go.mod").read_text())
    if not declared or version != "go" + declared.group(1):
        raise NoticeError("生成许可时须使用 go.mod 锁定的准确 Go 版本。")
    fragments = [
        b"SEdgeBlog Go third-party notices\n\n"
        b"This file preserves license, copyright, patent and NOTICE texts from\n"
        b"the Go packages used by all local builds and tests (including native),\n"
        b"and the Go standard library. Inclusion does not mean that every module\n"
        b"is linked into each executable. Native system libraries retain their\n"
        b"separate notices in the operating-system packages.\n",
    ]
    index = {
        "schemaVersion": 1,
        "moduleFile": "apps/core-go/go.mod",
        "scope": "local-build-and-test-package-graph-including-native",
        "goVersion": version,
        "modules": [],
        "standardLibrary": {"files": []},
    }

    def append_text(label: str, name: str, data: bytes, files: list) -> None:
        fragments.extend([
            ("\n" + "=" * 78 + "\n" + label + "\nSource: " + name + "\n" + "=" * 78 + "\n\n").encode(),
            data,
            b"" if data.endswith(b"\n") else b"\n",
        ])
        files.append({"path": name, "sha256": hashlib.sha256(data).hexdigest()})

    for module in modules:
        name, module_version = module["Path"], module["Version"]
        directory = cache / (cache_name(name) + "@" + cache_name(module_version))
        if not directory.is_dir() or directory.is_symlink():
            raise NoticeError(f"缺少固定版本源码缓存：{name}@{module_version}")
        files = legal_files(directory)
        if not any(file.name.upper().startswith(("LICENSE", "LICENCE", "COPYING")) for file in files):
            raise NoticeError(f"模块缺少独立许可文件，须人工核对：{name}@{module_version}")
        entry = {"path": name, "version": module_version, "files": []}
        for file in files:
            relative = file.relative_to(directory).as_posix()
            append_text(name + " " + module_version, relative, read_legal(file, name + "/" + relative), entry["files"])
        index["modules"].append(entry)

    # Homebrew keeps LICENSE one directory above GOROOT; official Go archives
    # keep it at GOROOT. Both map to the same portable upstream source name.
    go_license = toolchain / "LICENSE"
    if not go_license.is_file():
        go_license = toolchain.parent / "LICENSE"
    if not go_license.is_file():
        raise NoticeError("本地 Go 工具链缺少 LICENSE。")
    standard = [("LICENSE", go_license)]
    if (toolchain / "PATENTS").is_file():
        standard.append(("PATENTS", toolchain / "PATENTS"))
    for subtree in (toolchain / "src/vendor", toolchain / "src/crypto/internal/boring"):
        if subtree.is_dir():
            standard.extend((file.relative_to(toolchain).as_posix(), file) for file in legal_files(subtree))
    for name, file in sorted(standard):
        append_text("Go standard library " + version, name, read_legal(file, "Go/" + name), index["standardLibrary"]["files"])

    return b"".join(fragments), (json.dumps(index, indent=2, ensure_ascii=False) + "\n").encode(), len(modules)


def explain_mismatch(committed: bytes, name: str, generated: bytes) -> str:
    """Summarise why a committed artifact differs, without dumping license text.

    The check used to say only "stale", which is useless when the local platform
    and CI resolve slightly different module sets or file lists. Print the shape
    of the difference instead: added/removed modules, per-module file-count
    changes, and byte lengths as a last resort.
    """
    if name != INDEX_NAME:
        return f"{name}：{len(committed)} → {len(generated)} 字节"
    try:
        old = json.loads(committed)
        new = json.loads(generated)
    except ValueError:
        return f"{name}：无法解析比较（{len(committed)} → {len(generated)} 字节）"
    old_modules = {(m.get("path"), m.get("version")): m for m in old.get("modules", [])}
    new_modules = {(m.get("path"), m.get("version")): m for m in new.get("modules", [])}
    lines = [f"{name}：模块 {len(old_modules)} → {len(new_modules)}"]
    added = sorted(set(new_modules) - set(old_modules))
    removed = sorted(set(old_modules) - set(new_modules))
    if added:
        lines.append("  新增：" + ", ".join(f"{p}@{v}" for p, v in added[:8]))
    if removed:
        lines.append("  删除：" + ", ".join(f"{p}@{v}" for p, v in removed[:8]))
    changed = []
    for key in sorted(set(old_modules) & set(new_modules)):
        old_files = [f.get("path") for f in old_modules[key].get("files", [])]
        new_files = [f.get("path") for f in new_modules[key].get("files", [])]
        if old_files != new_files:
            only_new = sorted(set(new_files) - set(old_files))[:3]
            only_old = sorted(set(old_files) - set(new_files))[:3]
            changed.append(f"{key[0]}@{key[1]}" + (f" 多 {only_new}" if only_new else "") + (f" 少 {only_old}" if only_old else ""))
    if changed:
        lines.append("  文件清单变化：" + "; ".join(changed[:6]))
    if not (added or removed or changed):
        lines.append("  模块与文件清单一致，差异在许可正文或 Go 标准库部分")
    return "\n".join(lines)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--check", action="store_true", help="只核对已提交产物，不写文件")
    parser.add_argument("--output-dir", type=Path, default=ROOT / "docs", help="生成目录；默认 docs")
    args = parser.parse_args()
    try:
        text, manifest, count = generate()
        outputs = ((TEXT_NAME, text), (INDEX_NAME, manifest))
        if args.check:
            stale = [
                (name, data)
                for name, data in outputs
                if not (args.output_dir / name).is_file()
                or (args.output_dir / name).read_bytes() != data
            ]
            if stale:
                for name, data in stale:
                    committed = (
                        (args.output_dir / name).read_bytes()
                        if (args.output_dir / name).is_file()
                        else b""
                    )
                    print(explain_mismatch(committed, name, data), file=sys.stderr)
                raise NoticeError("Go 第三方许可产物已过期；请重新运行本工具并审核差异。")
        else:
            args.output_dir.mkdir(parents=True, exist_ok=True)
            for name, data in outputs:
                destination = args.output_dir / name
                if destination.is_symlink():
                    raise NoticeError(f"拒绝覆盖许可输出符号链接：{name}")
                destination.write_bytes(data)
        print(f"Go 许可{'检查' if args.check else '生成'}通过：{count} 个模块与 Go 标准库。")
        return 0
    except (NoticeError, OSError, ValueError) as error:
        # Do not include cache paths, home directories, or subprocess stderr in
        # distributable metadata or diagnostic output.
        print(str(error) if isinstance(error, NoticeError) else "Go 许可处理失败，请检查本地输入与输出权限。", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
