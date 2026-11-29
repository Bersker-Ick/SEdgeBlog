#!/usr/bin/env bash
# 在部署服务器上把一套 Go 实例的私有配置一次生成完，供 1Panel 等面板的「编排」接管。
#
# 用法：sudo bash tools/deploy/prepare-hosted.sh --tag sha-0dea1de1 --origin https://admin.example.com
#
# 为什么需要这个脚本：控制器按 templates.json 里的**镜像 ID**起一次性执行器，核心要
# 按 resources.yaml 算出的 revision 校验执行器绑定，两者之间还夹着一个只能从已初始化
# 数据库里读出的 instanceId。手工把这九份文件对齐一遍不仅累，而且错一处只在运行期才
# 暴露。这里把它们从镜像自身推导出来，人只需要提供三个值。
#
# 幂等：已存在的文件一律不覆盖（与安装器同一语义），重跑只补缺失项，不会冲掉在跑实例
# 的配置。要换版本请改 .env 里的两个镜像变量并重跑 pull-images.sh，不要删配置重来。
#
# 实例运行中也能重跑：第 9 步只在 runner-tokens.json 还不存在时才去读 instanceId，因为
# 核心在 serve 期间一直持着 blog.sqlite.core.lock（LOCK_EX），那时任何 instance 子命令
# 都会被拒（another core or CLI owns this database）。instanceId 的唯一用途就是这个文件。
#
# 建号必须在**启动编排之前**做：sedge setup 也要拿同一把锁，核心起来之后用 docker exec
# 建号必然失败。完成提示里给出的 compose run 命令就是为此准备的。
#
# 需要 root：目录必须建成 1000:1000 并收紧到 0600，否则容器内的非 root 进程读写不到。
set -euo pipefail

usage() {
  cat >&2 <<'EOF'
用法：sudo bash tools/deploy/prepare-hosted.sh --tag <镜像标签> --origin <管理站地址> [选项]

  --tag       sha-<8 位>（推荐）或 v1.2.3 这类版本标签
  --origin    管理站 HTTPS 地址，如 https://admin.example.com
  --root      安装根目录，默认 /opt/sedgeblog
  --profile   资源档位 auto/compact/standard/balanced/throughput，默认 standard
  --port      核心监听端口，默认 3000，只绑 127.0.0.1
  --registry  镜像仓库前缀，默认 docker.cnb.cool/sorkai/sedgeblog

例子：
  sudo bash tools/deploy/prepare-hosted.sh --tag sha-0dea1de1 --origin https://admin.example.com
EOF
  exit 1
}

tag=''
origin=''
root='/opt/sedgeblog'
profile='standard'
port='3000'
registry="${SEDGE_REGISTRY:-docker.cnb.cool/sorkai/sedgeblog}"

while [ $# -gt 0 ]; do
  case "$1" in
    --tag) tag="${2:-}"; shift 2 ;;
    --origin) origin="${2:-}"; shift 2 ;;
    --root) root="${2:-}"; shift 2 ;;
    --profile) profile="${2:-}"; shift 2 ;;
    --port) port="${2:-}"; shift 2 ;;
    --registry) registry="${2:-}"; shift 2 ;;
    -h | --help) usage ;;
    *) echo "未知参数：$1" >&2; usage ;;
  esac
done

fail() {
  echo "错误：$*" >&2
  exit 1
}
step() {
  echo
  echo "==> $*"
}

[ -n "$tag" ] || { echo "缺少 --tag" >&2; usage; }
[ -n "$origin" ] || { echo "缺少 --origin" >&2; usage; }

# 路径会原样进入 compose 的 bind source，含空格或冒号会让 YAML 悄悄解析成别的东西。
[[ "$root" =~ ^/[A-Za-z0-9._/-]+$ ]] || fail "--root 必须是绝对路径且只含字母、数字、. _ / -"
[ "$root" != '/' ] || fail "--root 不能是根目录"
[[ "$origin" =~ ^https://[A-Za-z0-9.-]+$ ]] || fail "--origin 必须是 https:// 开头的裸主机名（不带路径和端口）"
case "$profile" in
  auto | compact | standard | balanced | throughput) ;;
  *) fail "--profile 取 auto、compact、standard、balanced 或 throughput" ;;
esac
[[ "$port" =~ ^[0-9]+$ ]] || fail "--port 必须是数字"
[[ "$tag" =~ ^[A-Za-z0-9._-]+$ ]] || fail "--tag 格式无效"

host="${origin#https://}"
config="$root/config"

# 0. 前置条件：容器内进程以 1000:1000 运行，目录要由 root 建好并交给它。
step "检查环境"
# 脚本用的是 GNU coreutils 与 Linux 的 uid 语义：stat -c、date -d、install -o/-g，以及
# 「宿主上的 1000:1000 就是容器里的 1000:1000」。macOS 的 BSD 工具没有这些写法，
# 会停在 stat 或 install 上，报错还看不出是平台问题，所以先拦住。
[ "$(uname -s)" = 'Linux' ] ||
  fail "本脚本面向 Linux 部署主机（依赖 GNU coreutils 与 1000:1000 的 uid 语义）；当前是 $(uname -s)，请在 Linux 主机或 Linux 容器里执行"
[ "$(id -u)" -eq 0 ] || fail "请用 root 运行（sudo）；目录要建成 1000:1000 并收紧到 0600"
command -v docker >/dev/null 2>&1 || fail "缺少 docker 命令"
[ -S /var/run/docker.sock ] || fail "/var/run/docker.sock 不存在或不是 socket；请在本机 daemon 上执行"
data_root="$(docker info --format '{{.DockerRootDir}}')"
case "$root/" in
  "$data_root"/*) fail "--root 不能位于 Docker data-root（$data_root）内：Docker 会拒绝这里的绑定挂载" ;;
esac
echo "根目录 $root；data-root $data_root"

# 1. 目录必须先建：Docker 遇到不存在的 bind 源会以 root 建空目录，之后容器 1000:1000 写不进去。
step "创建目录"
install -d -m 755 "$root"
for name in config data credentials runner-state runner-socket bridges; do
  install -d -m 700 -o 1000 -g 1000 "$root/$name"
done
echo "已就绪：config data credentials runner-state runner-socket bridges"

# 2. 拉取五个镜像。仓库是私有的，未登录时下面的 pull 会明确失败。
step "拉取镜像 $tag"
for role in core runner executor media upload; do
  echo "--- sedge-$role"
  docker pull "$registry/sedge-$role:$tag"
done

image_id() { docker image inspect --format '{{.Id}}' "$registry/sedge-$1:$tag"; }
# 容器一律按安装器的同一姿态运行：无网络、无能力、只读根、独立 /tmp。
# 用法：run_frozen [docker 参数...] -- <镜像 ID> <容器命令...>
# `--` 不能省：docker run 的全部选项必须先于镜像名，选项排在镜像之后会被当成容器
# 命令，而第一个非选项词会被当成镜像名——写成 run_frozen "$id" --version 时 docker
# 会去找一个叫 --version 的镜像，报错很难和真实原因对上。
run_frozen() {
  local -a options=()
  while [ $# -gt 0 ] && [ "$1" != '--' ]; do
    options+=("$1")
    shift
  done
  [ "${1:-}" = '--' ] || fail 'run_frozen 用法：[docker 参数...] -- <镜像 ID> <命令...>'
  shift
  local image="${1:-}"
  [ -n "$image" ] || fail 'run_frozen 缺少镜像 ID'
  shift
  docker run --rm --network=none --cap-drop=ALL --security-opt=no-new-privileges \
    --read-only --tmpfs=/tmp:rw,nosuid,nodev,noexec,size=64m \
    ${options[@]+"${options[@]}"} "$image" "$@"
}

# 3. 三份 JSON 与非根进程共享的配置目录，都要按 1000:1000 落盘。
ids=''
id_core=''
id_runner=''
id_executor=''
id_media=''
id_upload=''
for role in core runner executor media upload; do
  id="$(image_id "$role")"
  [[ "$id" =~ ^sha256:[a-f0-9]{64}$ ]] || fail "sedge-$role 没有返回完整镜像 ID"
  ids="$ids $role=$id"
  printf -v "id_$role" '%s' "$id"
done
echo "镜像 ID 已固定：$ids"

# 4. 媒体处理版本由镜像自己报告，不能从标签推断（同标签不同 libvips 会给不同值）。
processor="$(run_frozen -- "$id_media" --version)"
[[ "$processor" =~ ^[A-Za-z0-9._+-]+$ ]] || fail "原生图片处理器版本无效：$processor"

# 5. 主题运行时摘要同样只能问镜像本身。
descriptor="$(run_frozen -- "$id_executor" --describe)"
json_field() { printf '%s' "$1" | sed -n "s/.*\"$2\":\"\([^\"]*\)\".*/\1/p" | head -n 1; }
runtime_digest="$(json_field "$descriptor" runtimeDigest)"
[[ "$runtime_digest" =~ ^[a-f0-9]{64}$ ]] || fail "执行器没有返回有效 runtimeDigest"

# 6. 资源档位。generate 用 O_EXCL 写文件，所以先判存在，重跑时保留已有档位。
step "生成资源配置"
if [ -f "$config/resources.yaml" ]; then
  echo "已存在，保留原档位：$config/resources.yaml"
else
  # 档位按容器内可见的额度推导，小机器上标准档会直接判不通过。
  if ! run_frozen -v "$config:/run/config" -- "$id_core" resources generate \
    --profile "$profile" --output=/run/config/resources.yaml; then
    fail "生成 resources.yaml 失败，见上面的输出；额度不足时改用 --profile compact 重跑"
  fi
  chown 1000:1000 "$config/resources.yaml"
  chmod 600 "$config/resources.yaml"
  echo "已生成：$config/resources.yaml（profile $profile）"
fi
# doctor 只看本机可见额度。面板机器常被 cgroup 限制，判不过时提示换档而不是中断。
if ! run_frozen -v "$config:/run/config:ro" -- "$id_core" resources doctor \
  --source=/run/config/resources.yaml >/dev/null 2>&1; then
  echo "警告：本机可见额度低于 $profile 档，建议改用 --profile compact 重跑（删掉 resources.yaml 后）" >&2
fi

# 7. compose 只吃单个文件，配额得回填进 .env 才和 resources.yaml 一致。
override="$(run_frozen -v "$config:/run/config:ro" -- "$id_core" resources compose --source=/run/config/resources.yaml)"
# 截取单个 4 空格缩进的服务块：遇到下一个同级键或顶格键就收尾，不依赖键的排序。
service_block() {
  printf '%s' "$1" | awk -v want="$2" '
    /^    [A-Za-z0-9_-]+:$/ {
      name = substr($0, 5); sub(/:$/, "", name)
      inside = (name == want)
      if (inside) { print; next }
    }
    /^[^ ]/ { inside = 0 }
    inside { print }
  '
}
core_block="$(service_block "$override" core)"
controller_block="$(service_block "$override" controller)"
to_mib() { echo "$(($1 / 1048576))m"; }
core_limit="$(printf '%s' "$core_block" | sed -n 's/^ *mem_limit: *\([0-9]\{1,\}\).*/\1/p' | head -n 1)"
controller_limit="$(printf '%s' "$controller_block" | sed -n 's/^ *mem_limit: *\([0-9]\{1,\}\).*/\1/p' | head -n 1)"
go_target="$(printf '%s' "$core_block" | sed -n 's/^ *GOMEMLIMIT: *\([^ ]*\).*/\1/p' | head -n 1)"
[[ "$core_limit" =~ ^[0-9]+$ ]] || fail "无法从资源覆盖里读出核心内存上限；镜像版本可能不匹配"
[[ "$controller_limit" =~ ^[0-9]+$ ]] || fail "无法从资源覆盖里读出控制器内存上限；镜像版本可能不匹配"
[[ -n "$go_target" ]] || fail "无法从资源覆盖里读出核心 Go 软目标"
core_memory="$(to_mib "$core_limit")"
controller_memory="$(to_mib "$controller_limit")"

# 8. 执行器绑定要用同一份资源算出的 revision，否则核心会拒绝这些绑定。
step "解析执行器绑定"
checked="$(run_frozen -v "$config:/run/config:ro" -- "$id_runner" --check --config=/run/config/resources.yaml)"
revision="$(json_field "$checked" resourceRevision)"
[[ "$revision" =~ ^[a-f0-9]{64}$ ]] || fail "控制器没有返回有效 resourceRevision"
# 每个 kinds 对象是扁平的，所以取到最近的右花括号即为该对象的结尾。
executor_limit() {
  local object
  object="$(printf '%s' "$checked" | grep -o "\"$1\":{[^}]*}" | head -n 1 || true)"
  [ -n "$object" ] || fail "在控制器输出里找不到执行器 $1 的限额"
  printf '%s' "$object" | sed -n "s/.*\"$2\":\([0-9]\{1,\}\).*/\1/p"
}

# 9. instanceId 只能从初始化过的数据库里读，而它是控制器令牌映射的键。
#    但核心运行期间独占数据库写锁，这里再 inspect 必然失败；而 runner-tokens.json 一旦
#    存在，instanceId 就没有别的用途了——跳过读取才能让「改 .env → 重跑本脚本」在实例
#    运行中完成。反过来，这个文件缺失时必须读到，否则控制器拿不到任何令牌。
step "准备数据库"
instance_id=''
if [ -f "$root/data/blog.sqlite" ]; then
  if [ -e "$config/runner-tokens.json" ]; then
    echo "沿用已有数据库（runner-tokens.json 已存在，跳过 instanceId 读取）"
  else
    instance_json="$(run_frozen -v "$root/data:/data" -- "$id_core" instance inspect --db=/data/blog.sqlite)"
    instance_id="$(json_field "$instance_json" instanceId)"
    echo "沿用已有数据库"
  fi
else
  instance_json="$(run_frozen -v "$root/data:/data" -- "$id_core" instance init --db=/data/blog.sqlite)"
  instance_id="$(json_field "$instance_json" instanceId)"
  echo "已初始化空数据库"
fi
# init 会一并写下 blog.sqlite.installation.json（0600），只 chown 主库会让核心在读安装标记时被拒。
chown -R 1000:1000 "$root/data"
if [ -n "$instance_id" ]; then
  [[ "$instance_id" =~ ^[A-Za-z0-9_-]{4,64}$ ]] || fail "数据库没有返回有效 instanceId"
fi

# 10. 核心与控制器共用这个 token；至少 32 字符，控制器按 0600 socket 校验。
write_once() {
  # $1 路径，$2 内容。已存在则跳过，返回 0 让调用方继续。
  if [ -e "$1" ]; then
    echo "已存在，保留：$1"
    return 0
  fi
  printf '%s' "$2" >"$1"
  chown 1000:1000 "$1"
  chmod 600 "$1"
  echo "已生成：$1"
}

step "生成私有配置"
if [ ! -e "$config/core-token.txt" ]; then
  # base64(48 字节) 正好 64 字符且无填充；换成 URL 安全字符集，与安装器同格式。
  head -c 48 /dev/urandom | base64 | tr '+/' '-_' | tr -d '\n=' >"$config/core-token.txt"
  chown 1000:1000 "$config/core-token.txt"
  chmod 600 "$config/core-token.txt"
  echo "已生成：$config/core-token.txt"
fi
token="$(cat "$config/core-token.txt")"
[[ "$token" =~ ^[A-Za-z0-9_-]{32,}$ ]] || fail "$config/core-token.txt 内容无效（至少 32 字符）"

if [ ! -e "$config/runner-tokens.json" ]; then
  [ -n "$instance_id" ] || fail "没有读到 instanceId，无法生成 runner-tokens.json"
fi
write_once "$config/runner-tokens.json" "{\"$instance_id\":\"$token\"}
"
# 迁移最常见的错序：先用新建的空库跑过一遍本脚本，再把旧库拷进 data。两边 instanceId
# 不同时控制器按 X-Sedge-Instance 一律 401，只在渲染和构建时才暴露。安装标记不用开库、
# 不占锁，所以能读到就顺手比一次——这是唯一能在启动前发现该错序的检查点。
marker="$root/data/blog.sqlite.installation.json"
if [ -f "$marker" ]; then
  marker_id="$(json_field "$(tr -d '\n' <"$marker")" instanceId)"
  if [ -n "$marker_id" ] && ! grep -q "\"$marker_id\"" "$config/runner-tokens.json"; then
    fail "数据库属于实例 $marker_id，而 $config/runner-tokens.json 里没有它的键：配置与数据不是同一实例。恢复旧库时请先删掉该文件再重跑本脚本"
  fi
fi
write_once "$config/targets.json" "[]
"
write_once "$config/upload-policies.json" "{}
"
write_once "$config/disk-slots.json" "[]
"

# 上传执行器在 resources.yaml 里声明了 diskPool，只要 templates.json 里还有 upload，
# 控制器就要求 disk-slots.json 至少登记一个通过校验、容量与 inode 都够的槽位；空数组会让
# 它启动即退出（executor upload: no verified disk slot fits its byte and inode ceilings）。
# 面板宿主上开 loop 设备风险高，所以默认不启用：没有槽位就不注册这个 kind，而不是留一个
# 必然启动失败的组合。
slots_enabled=0
if [ "$(tr -d ' \n' <"$config/disk-slots.json")" != '[]' ]; then
  slots_enabled=1
fi
kinds='build render media inspect'
if [ "$slots_enabled" = 1 ]; then
  kinds="$kinds upload"
else
  echo "未配置上传工作盘：本次不注册 upload 执行器（要启用请先按文档准备槽位并写入 $config/disk-slots.json）"
fi

# 同一执行器镜像服务多个 kind，模板按镜像 ID 冻结，改标签不会改变已冻结任务的绑定。
templates="{
  \"build\": {\"image\": \"$id_executor\", \"executorDigest\": \"${id_executor#sha256:}\", \"network\": \"none\"},
  \"render\": {\"image\": \"$id_executor\", \"executorDigest\": \"${id_executor#sha256:}\", \"network\": \"none\"},
  \"media\": {\"image\": \"$id_media\", \"executorDigest\": \"${id_media#sha256:}\", \"network\": \"none\"},
  \"inspect\": {\"image\": \"$id_media\", \"executorDigest\": \"${id_media#sha256:}\", \"network\": \"none\"}"
if [ "$slots_enabled" = 1 ]; then
  templates="$templates,
  \"upload\": {\"image\": \"$id_upload\", \"executorDigest\": \"${id_upload#sha256:}\", \"network\": \"none\"}"
fi
templates="$templates
}"
write_once "$config/templates.json" "$templates
"
# 换标签重跑时 templates.json 必须保留旧的镜像 ID（它按摘要冻结在跑任务的绑定），代价是
# 升级不会自动生效。不覆盖是对的，但静默保留会让「跑过 prepare 就以为升好了」——这里明说。
if [ -e "$config/templates.json" ]; then
  stale=''
  pairs="build/render=$id_executor media/inspect=$id_media"
  if [ "$slots_enabled" = 1 ]; then
    pairs="$pairs upload=$id_upload"
  fi
  for pair in $pairs; do
    kind="${pair%%=*}"
    want="${pair#*=}"
    grep -q "$want" "$config/templates.json" || stale="$stale $kind"
  done
  if [ -n "$stale" ]; then
    echo "警告：templates.json 里的执行器仍指向旧镜像——$stale（本次拉取的是 $tag）。模板按镜像 ID 冻结，升级要手改这几处并重启控制器，否则新任务仍用旧镜像。" >&2
  fi
  # 反向的一种脏状态：模板里留着 upload 但槽位是空的，控制器会直接拒绝启动。文件是
  # 只写一次的，脚本不会替你删，只能把原因和两条出路说清楚。
  if [ "$slots_enabled" = 0 ] && grep -q '"upload"' "$config/templates.json"; then
    fail "$config/templates.json 里注册了 upload 执行器，但 $config/disk-slots.json 是空的：控制器启动时会报
       executor upload: no verified disk slot fits its byte and inode ceilings
       两条出路：配置上传工作盘并把槽位写进 disk-slots.json；或者从 templates.json、executors.json 里删掉 upload 后重启控制器"
  fi
fi

bindings=''
for kind in $kinds; do
  case "$kind" in
    build | render) digest="${id_executor#sha256:}" ;;
    media | inspect) digest="${id_media#sha256:}" ;;
    upload) digest="${id_upload#sha256:}" ;;
  esac
  bindings="$bindings
      \"$kind\": {\"executorDigest\": \"$digest\", \"resourceRevision\": \"$revision\", \"maxInputBytes\": $(executor_limit "$kind" maxInputBytes), \"maxOutputBytes\": $(executor_limit "$kind" maxOutputBytes)},"
done
bindings="${bindings%,}"
executors="$(cat <<EOF
{
  "root": "/data/executor-tasks",
  "connections": [{
    "url": "http://localhost",
    "socket": "/runner-socket/controller.sock",
    "tokenFile": "/run/config/core-token.txt",
    "kinds": {$bindings
    }
  }]
}
EOF
)"
write_once "$config/executors.json" "$executors
"

# 11. 没有这个文件时 LoadKeyring 返回 503，两步验证永远失败且不报错——只能在这里补上。
if [ ! -e "$config/security-keyring.json" ]; then
  # 保留 base64 填充：Go 用 StdEncoding 解码，34 字节的密钥去掉 '=' 会直接解码失败。
  key="$(head -c 32 /dev/urandom | base64 | tr -d '\n')"
  write_once "$config/security-keyring.json" "{\"active\":\"k1\",\"keys\":{\"k1\":\"$key\"}}
"
fi

# 12. 面板环境变量页就是项目目录下的 .env，只保留人真正要决定的值。
step "写入 .env"
docker_gid="$(stat -c '%g' /var/run/docker.sock)"
env_file="$root/.env"
if [ -e "$env_file" ]; then
  echo "已存在，未改动：$env_file（换版本请改两个镜像变量后重跑）"
else
  cat >"$env_file" <<EOF
SEDGE_ROOT=$root
SEDGE_CORE_IMAGE=$registry/sedge-core:$tag
SEDGE_RUNNER_IMAGE=$registry/sedge-runner:$tag
SEDGE_AUTH_ORIGINS=$origin
SEDGE_AUTH_RP_ID=$host
SEDGE_DOCKER_GID=$docker_gid
SEDGE_IMAGE_PROCESSOR_VERSION=$processor
SEDGE_THEME_RUNTIME_DIGEST=$runtime_digest
SEDGE_PORT=$port
SEDGE_CORE_MEMORY=$core_memory
SEDGE_CONTROLLER_MEMORY=$controller_memory
SEDGE_GO_MEMORY_TARGET=$go_target
EOF
  chmod 600 "$env_file"
  echo "已生成：$env_file"
fi

# 13. 编排文件落到根目录：面板那边要粘贴内容，更重要的是建号要用它——`compose run`
#     继承服务定义的环境变量与挂载，手搓 docker run 会漏掉 config.Load 要求的
#     SEDGE_AUTH_ORIGINS 一类变量，报错指向配置而不是缺参数。
step "放置编排文件"
compose_src="$(cd -- "$(dirname -- "$0")/../.." 2>/dev/null && pwd)/deploy/go/compose.hosted.yml"
if [ -f "$compose_src" ]; then
  if [ -e "$root/compose.hosted.yml" ]; then
    echo "已存在，未改动：$root/compose.hosted.yml"
  else
    install -m 644 "$compose_src" "$root/compose.hosted.yml"
    echo "已就绪：$root/compose.hosted.yml"
  fi
else
  echo "警告：找不到 $compose_src，跳过编排文件复制（请手动放置，否则下面的建号命令用不了）" >&2
fi

# 14. 建号用的一次性密码。sedge setup 要求 14–2048 字符，这里直接给 32 字符随机值：
#     让人自己想密码是这条链上唯一没有校验的一步，短于 14 字符时容器只报一句
#     initial password must have 14 to 2048 characters。
step "准备建号密码"
password_file="$config/initial-password.txt"
if [ -e "$password_file" ]; then
  echo "已存在，保留：$password_file"
else
  head -c 24 /dev/urandom | base64 | tr -d '\n=' >"$password_file"
  chown 1000:1000 "$password_file"
  chmod 600 "$password_file"
  echo "已生成：$password_file（建号成功后请删除）"
fi

cat <<EOF

==> 完成。接下来四件事

1. 面板「容器 → 编排 → 创建编排」，名称填 sedgeblog-go，内容粘贴 $root/compose.hosted.yml。

2. 把下面这份环境变量填到面板的环境变量页（与 $env_file 内容一致）：

$(cat "$env_file")

3. **启动之前**先建号。核心在 serve 期间独占数据库写锁，编排起来之后 setup 会被拒
   （another core or CLI owns this database），所以这一步不能放到启动之后：

   docker compose --env-file $env_file -f $root/compose.hosted.yml run --rm --no-deps -T core \\
     setup --username=admin --password-file=/run/config/initial-password.txt

   -T 是关掉 TTY 申请：compose run 默认按终端自动判断，在面板的一次性任务、cron 或
   脚本里执行时会报 the input device is not a TTY，而 setup 不需要交互。
   密码在 $password_file（0600、属主 1000:1000），成功后删掉。已有管理员时这一步会报
   administrator already exists，属预期，跳过即可。

4. 在面板里启动编排，反代指向 127.0.0.1:$port，然后自检：

   sudo bash tools/deploy/verify-hosted.sh --root $root

面板上的三条纪律：不要清理「未使用镜像」（执行器镜像没有常驻容器持有）、不要停止
sedge-v2-* / sedge-warm-* 容器（那是正在跑的任务）、备份用 tools/manage.ts 而不是面板备份。
EOF
