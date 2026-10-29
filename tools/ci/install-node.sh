#!/usr/bin/env bash
# 在自带 Go、但没有 Node 的基础镜像里装 Node 24。
#
# 为什么需要它，而不是每步换一个更合适的镜像：
#   `go-core` 与「Go 多容器交付链」验收要在同一个容器里同时跑 Go 1.27 和
#   Node 24（`npm ci`、构建 admin SPA、`verify:go` 里调用 Node 工具）。官方
#   `golang` 镜像不带 Node，官方 `node` 镜像不带 Go 1.27，装一个比维护私有
#   合成镜像便宜。
#
# 为什么装到 /usr/local：官方 golang 镜像的 PATH 已经包含 /usr/local/bin，
#   解包到 /usr/local 之后后续 stage 不必再 source 任何环境文件，也不会出现
#   「脚本里能跑 node、下一个 stage 找不到 node」这种跨任务的路径丢失。
#
# 为什么优先用 npmmirror 再回落 nodejs.org：CNB 的构建节点在国内，官方源经常
#   慢到超时；两个源发布的是同一批文件，校验和对得上就说明拿到的是同一份产物。
#
# 用法：bash tools/ci/install-node.sh [major]，默认 24。
set -euo pipefail

major="${1:-24}"
arch="$(uname -m)"
case "$arch" in
  x86_64) arch="x64" ;;
  aarch64 | arm64) arch="arm64" ;;
  *)
    echo "unsupported architecture: $arch" >&2
    exit 1
    ;;
esac

command -v curl >/dev/null 2>&1 || {
  echo 'curl is required to install Node' >&2
  exit 1
}

sources=(
  "https://registry.npmmirror.com/-/binary/node/latest-v${major}.x"
  "https://nodejs.org/dist/latest-v${major}.x"
)

sums=''
base=''
for candidate in "${sources[@]}"; do
  if sums="$(curl -fsSL --retry 3 --connect-timeout 15 "${candidate}/SHASUMS256.txt")"; then
    base="$candidate"
    break
  fi
  echo "source unreachable, trying the next one: ${candidate}"
done

[ -n "$sums" ] || {
  echo 'no Node distribution source reachable' >&2
  exit 1
}

file="$(printf '%s\n' "$sums" | grep -o "node-v[0-9.]*-linux-${arch}\.tar\.gz" | head -1)"
[ -n "$file" ] || {
  echo "no linux-${arch} tarball in ${base}/SHASUMS256.txt" >&2
  exit 1
}

expected="$(printf '%s\n' "$sums" | awk -v f="$file" '$2 == f { print $1 }')"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

curl -fsSL --retry 3 --connect-timeout 15 -o "${work}/node.tar.gz" "${base}/${file}"
printf '%s  %s\n' "$expected" "${work}/node.tar.gz" | sha256sum -c -

tar -xzf "${work}/node.tar.gz" --strip-components=1 -C /usr/local
echo "node $(node -v), npm $(npm -v) from ${base}"
