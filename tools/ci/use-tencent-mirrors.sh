#!/usr/bin/env bash
# 把 Debian 的 apt 源换成腾讯云镜像（CNB 跑在腾讯云，同区域拉取明显更快）。
#
# 只改 host：`deb.debian.org` 这一处替换同时覆盖 bookworm 的 `debian` 与
# `debian-security` 两个 URI，因为二者的 host 相同。实测 2026-11-28：
#   mirrors.cloud.tencent.com/debian/dists/bookworm/Release  0.11s
#   deb.debian.org/debian/dists/bookworm/Release             1.58s
#
# 只在 CI 与镜像构建里用，不改仓库的依赖声明。改了源之后 apt 仍会校验
# Release 的 GPG 签名，镜像源不可信时安装会直接失败，不会静默装错。
set -euo pipefail

mirror="${1:-mirrors.cloud.tencent.com}"
found=0

for file in /etc/apt/sources.list \
  /etc/apt/sources.list.d/*.list \
  /etc/apt/sources.list.d/*.sources; do
  [ -f "$file" ] || continue
  sed -i "s|deb\.debian\.org|${mirror}|g" "$file"
  found=1
done

if [ "$found" = 0 ]; then
  echo 'apt 源文件一个都没找到，换源没有生效' >&2
  exit 1
fi

# bookworm 的 deb822 源默认是 http，换成 https 省一次跳转。
for file in /etc/apt/sources.list.d/*.sources; do
  [ -f "$file" ] || continue
  sed -i "s|http://${mirror}|https://${mirror}|g" "$file"
done

echo "apt 源已指向 ${mirror}"
grep -rh 'URIs:\|^deb ' /etc/apt/sources.list /etc/apt/sources.list.d/ 2>/dev/null | head -4 || true
