#!/usr/bin/env bash
# 启动后自检：把只在运行期才暴露的问题一次性列出来。
#
# 用法：sudo bash tools/deploy/verify-hosted.sh --root /opt/sedgeblog
#
# 只读：不改配置、不重启容器、不创建对象。每一项独立判定，某一项失败不影响后面继续跑，
# 最后汇总退出码——这样一次就能看到全部问题，而不是修一个跑一次。
set -uo pipefail

root='/opt/sedgeblog'
project='sedgeblog-go'

while [ $# -gt 0 ]; do
  case "$1" in
    --root) root="${2:-}"; shift 2 ;;
    --project) project="${2:-}"; shift 2 ;;
    -h | --help)
      echo "用法：bash tools/deploy/verify-hosted.sh [--root /opt/sedgeblog] [--project sedgeblog-go]" >&2
      exit 0
      ;;
    *) echo "未知参数：$1" >&2; exit 1 ;;
  esac
done

# 权限与属主的判定用 GNU 的 stat -c、socket 新鲜度用 date -d，macOS 的 BSD 工具没有这些
# 写法；与其在第一个 stat 上报一句看不懂的错，不如在这里说清楚。
if [ "$(uname -s)" != 'Linux' ]; then
  echo "verify-hosted.sh 面向 Linux 部署主机（依赖 GNU coreutils 与 1000:1000 的 uid 语义）；当前是 $(uname -s)。" >&2
  exit 1
fi

config="$root/config"
failures=0
ok() { printf '  [ok]   %s\n' "$*"; }
bad() {
  printf '  [fail] %s\n' "$*"
  failures=$((failures + 1))
}
warn() { printf '  [warn] %s\n' "$*"; }
section() { printf '\n%s\n' "$*"; }

container_id() {
  docker ps -q --filter "label=com.docker.compose.project=$project" \
    --filter "label=com.docker.compose.service=$1" 2>/dev/null | head -n 1
}

section "环境变量"
env_file="$root/.env"
if [ -f "$env_file" ]; then
  ok "$env_file 存在"
  for name in SEDGE_ROOT SEDGE_CORE_IMAGE SEDGE_RUNNER_IMAGE SEDGE_AUTH_ORIGINS SEDGE_AUTH_RP_ID SEDGE_DOCKER_GID SEDGE_IMAGE_PROCESSOR_VERSION; do
    # 面板可能把变量存在自己的环境变量页而不是文件里，缺失只提示，由后面的实际检查兜底。
    grep -q "^$name=" "$env_file" || warn "$env_file 缺少 $name（若已在面板环境变量页填写可忽略）"
  done
  # 内存必须带单位：写成字节数也「能跑」，但与 resources.yaml 的档位和 resourceRevision
  # 对不上——档位改了这里没改是很典型的手改事故，值得单独判一次。
  core_memory="$(sed -n 's/^SEDGE_CORE_MEMORY=//p' "$env_file" | head -n 1)"
  if [ -n "$core_memory" ]; then
    case "$core_memory" in
      *[kKmMgG]) ok "SEDGE_CORE_MEMORY=$core_memory" ;;
      *) bad "SEDGE_CORE_MEMORY=$core_memory 没有单位，compose 会当成字节数（应为 384m 这类 MiB 值）" ;;
    esac
  fi
else
  warn "$env_file 不存在（面板可能把变量存在自己的环境变量页里）"
fi

section "目录与权限"
for name in config data credentials runner-state runner-socket bridges; do
  path="$root/$name"
  if [ ! -d "$path" ]; then
    bad "缺少目录 $path"
    continue
  fi
  owner="$(stat -c '%u:%g' "$path")"
  [ "$owner" = '1000:1000' ] && ok "$name 属主 1000:1000" || bad "$name 属主是 $owner，容器内进程写不进去"
done
if [ -d "$config" ]; then
  mode="$(stat -c '%a' "$config")"
  [ "$mode" = '700' ] && ok "config 权限 700" || bad "config 权限是 $mode，应收紧到 700"
fi
# 父目录必须是 755：UID 1000 要靠这一层穿进路径，改成 700 root 会直接挂载失败。
if [ -d "$root" ]; then
  parent_mode="$(stat -c '%a' "$root" 2>/dev/null)"
  [ "$parent_mode" = '755' ] || warn "$root 权限是 $parent_mode，容器需要 755 才能穿过这一层"
else
  bad "缺少根目录 $root：prepare-hosted.sh 还没有在这里跑过"
fi

section "私有配置"
if [ -d "$config" ]; then
  for name in resources.yaml runner-tokens.json templates.json executors.json targets.json \
    disk-slots.json upload-policies.json security-keyring.json core-token.txt; do
    path="$config/$name"
    if [ ! -f "$path" ]; then
      bad "缺少 $name"
      continue
    fi
    mode="$(stat -c '%a' "$path")"
    owner="$(stat -c '%u:%g' "$path")"
    if [ "$mode" = '600' ] && [ "$owner" = '1000:1000' ]; then
      ok "$name 0600 1000:1000"
    else
      bad "$name 是 $mode $owner，应为 0600 1000:1000"
    fi
  done

  # 密钥环格式错不会阻止启动，只会让两步验证在运行期返回 503，静默到用户去点它才暴露。
  if [ -f "$config/security-keyring.json" ]; then
    # 容忍手写时带空格与换行；只取第一个密钥做解码长度校验（Go 侧要求每个都是 32 字节）。
    key="$(tr -d '\r\n' <"$config/security-keyring.json" \
      | sed -n 's/.*"keys"[[:space:]]*:[[:space:]]*{[^}]*"[^"]*"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' \
      | head -n 1)"
    encoded="$(printf '%s' "$key" | base64 -d 2>/dev/null | wc -c | tr -d ' ')"
    if [ "$encoded" = '32' ]; then
      ok "密钥环可解码为 32 字节（两步验证可用）"
    else
      bad "密钥环里的密钥不是标准 base64 的 32 字节，两步验证会返回 503"
    fi
  fi

  # 模板里的镜像 ID 必须仍在本机：面板「清理未使用镜像」会删掉没有容器持有的执行器镜像。
  if [ -f "$config/templates.json" ] && command -v docker >/dev/null 2>&1; then
    for id in $(grep -o 'sha256:[a-f0-9]\{64\}' "$config/templates.json" | sort -u); do
      if docker image inspect "$id" >/dev/null 2>&1; then
        ok "执行器镜像仍在本地 ${id:0:19}…"
      else
        bad "执行器镜像 ${id:0:19}… 已不在本地，渲染与构建会失败"
      fi
    done
  fi
fi

section "容器"
core_id="$(container_id core)"
controller_id="$(container_id controller)"
if [ -z "$core_id" ]; then
  bad "没有找到 core 容器（项目 $project）；编排是否已启动"
else
  state="$(docker inspect --format '{{.State.Status}}' "$core_id")"
  [ "$state" = 'running' ] && ok "core $state" || bad "core 状态是 $state"
  health="$(docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' "$core_id")"
  case "$health" in
    healthy) ok "core 健康检查通过" ;;
    none) warn "core 镜像没有健康检查，跳过 /health 探测" ;;
    *) bad "core 健康检查是 $health（start_period 内可能仍是 starting）" ;;
  esac
  # 核心不该看到 docker socket：能访问它等于宿主 root。看挂载表比进容器执行 test 更可靠，
  # 因为核心镜像里未必有 test 二进制，探测失败会被误读成「隔离正常」。
  if docker inspect --format '{{range .Mounts}}{{.Source}}{{"\n"}}{{end}}' "$core_id" 2>/dev/null | grep -q 'docker\.sock'; then
    bad "core 挂载了 docker.sock，隔离被破坏"
  else
    ok "core 未挂载 docker socket"
  fi
fi
if [ -z "$controller_id" ]; then
  bad "没有找到 controller 容器（项目 $project）"
else
  state="$(docker inspect --format '{{.State.Status}}' "$controller_id")"
  [ "$state" = 'running' ] && ok "controller $state" || bad "controller 状态是 $state"
  # socket 在控制器取得排他状态锁并读完全部配置后才创建，所以它就是就绪信号。
  # 但 compose down 不会删掉这个文件，控制器若在本次启动里因配置校验失败而没建新 socket，
  # 残留的旧文件会让「已建立」假通过。比一次 mtime 与容器启动时间才靠得住。
  sock="$root/runner-socket/controller.sock"
  if [ -S "$sock" ]; then
    sock_mtime="$(stat -c '%Y' "$sock" 2>/dev/null || echo 0)"
    started="$(docker inspect --format '{{.State.StartedAt}}' "$controller_id" 2>/dev/null || true)"
    started_epoch="$(date -d "$started" +%s 2>/dev/null || echo 0)"
    if [ "$started_epoch" -gt 0 ] && [ "$sock_mtime" -lt $((started_epoch - 5)) ]; then
      bad "控制器 socket 早于本次启动（$(date -d "@$sock_mtime" '+%F %T')），是上次遗留的文件，不能当作就绪"
    else
      ok "控制器 socket 已建立"
    fi
  else
    bad "控制器 socket 未建立：配置未通过校验时它不会创建 socket，先看 controller 日志"
  fi
fi

section "数据"
if [ -f "$root/data/blog.sqlite" ]; then
  ok "数据库存在"
else
  warn "$root/data/blog.sqlite 不存在：core 首次启动会建空库"
fi

printf '\n'
if [ "$failures" -eq 0 ]; then
  echo "自检通过。"
  exit 0
fi
echo "自检发现 $failures 项问题。"
exit 1
