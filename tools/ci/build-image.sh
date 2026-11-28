#!/usr/bin/env bash
# 构建一个生产镜像并推送到 CNB 制品库。
#
# 用法：bash tools/ci/build-image.sh <role> <Dockerfile 路径> [额外的 docker build 参数...]
#   role       制品名后缀；镜像地址为 <registry>/<repo slug>/sedge-<role>
#   Dockerfile 仓库根目录下的文件，例如 Dockerfile.core
#
# 依赖 CNB 注入的变量：CNB_DOCKER_REGISTRY、CNB_REPO_SLUG_LOWERCASE、CNB_TOKEN、
# CNB_COMMIT，以及 tag 构建时的 CNB_IS_TAG=true 与 CNB_BRANCH(=tag 名)。
# 在 CNB 之外跑会立刻失败，这样比推到一个猜出来的地址安全。
#
# 标签策略（与 docs/container-images.md 一致，改一边要同步另一边）：
#   sha-<前 8 位>   每个提交都有，部署用这个，能精确对应代码
#   latest          跟着默认分支最新一次成功推送前移；它是「最新构建」，
#                   不是「最新通过检查」——两者在 CI 失败时并不相同
#   <tag 名>        仅 tag 构建追加，给人工发版用
#
# 版本号与标签分开：标签是检索用的，镜像里烧进去的 identity 来自
# SEDGE_RELEASE_VERSION / SEDGE_RELEASE_COMMIT（internal/version 读取）。
# 非 tag 构建写 development + 完整 commit，不伪造成 semver。
set -euo pipefail

role="${1:?missing image role, e.g. core}"
dockerfile="${2:?missing Dockerfile path, e.g. Dockerfile.core}"
shift 2

: "${CNB_DOCKER_REGISTRY:?this script only runs inside CNB}"
: "${CNB_REPO_SLUG_LOWERCASE:?this script only runs inside CNB}"
: "${CNB_TOKEN:?this script only runs inside CNB}"
: "${CNB_COMMIT:?this script only runs inside CNB}"

repository="${CNB_DOCKER_REGISTRY}/${CNB_REPO_SLUG_LOWERCASE}/sedge-${role}"
short_commit="${CNB_COMMIT:0:8}"

if [ "${CNB_IS_TAG:-false}" = "true" ]; then
  # tag 构建：镜像里记真实版本号，标签也用 tag 名。
  # 版本号要过 executor 的自检（tools/executor-entry.ts 的 --describe）：
  # 只接受 `development` 或 `X.Y.Z` / `X.Y.Z-rc.N`，带前导 `v` 会被判
  # EXECUTOR_RELEASE_INVALID。因此先剥掉一个 `v`，不匹配就退回 development
  # 并明确告警——宁可让镜像自称开发版，也不写一个自检会拒绝的字符串。
  tag="${CNB_BRANCH:?tag build without a tag name}"
  candidate="${tag#v}"
  if [[ "$candidate" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?$ ]]; then
    release_version="$candidate"
  else
    release_version="development"
    echo "warning: tag ${tag} is not a release version, embedding 'development'" >&2
  fi
  tags=("${tag}" "sha-${short_commit}" "latest")
else
  release_version="development"
  tags=("sha-${short_commit}" "latest")
fi

[ -f "$dockerfile" ] || {
  echo "Dockerfile not found: $dockerfile" >&2
  exit 1
}

# 推送账号固定是令牌对应的用户名（CNB 上是 cnb）；密码走 stdin，不进日志、
# 不进进程参数。
printf '%s' "${CNB_TOKEN}" |
  docker login "${CNB_DOCKER_REGISTRY}" \
    -u "${CNB_TOKEN_USER_NAME:-cnb}" --password-stdin

tag_args=()
for tag in "${tags[@]}"; do
  tag_args+=(-t "${repository}:${tag}")
done

echo "building ${repository} from ${dockerfile}"
echo "release version=${release_version} commit=${CNB_COMMIT}"

# 构建参数只写一份，带缓存与回退两条路径共用，避免只改一边。
# --label 的值在制品库里可查，便于把服务器上跑的镜像对回提交。
build_args=(
  -f "$dockerfile"
  --label "org.opencontainers.image.revision=${CNB_COMMIT}"
  --label "org.opencontainers.image.version=${release_version}"
  --label "org.opencontainers.image.source=${CNB_REPO_URL_HTTPS:-unknown}"
  --build-arg "SEDGE_RELEASE_VERSION=${release_version}"
  --build-arg "SEDGE_RELEASE_COMMIT=${CNB_COMMIT}"
)

# ── registry layer cache ──────────────────────────────────────────────────
# 构建节点的 docker 存储是一次性的，不导出缓存的话 apt 与 npm ci 每次都要从
# 零跑（实测 image-media 三段 apt 分别是 33s / 46s / 23s，image-node 的 apt
# 与 npm ci 是 38s 与 24s）。每个镜像一个独立的 cache tag，互不干扰。
#
# mode=max 而不是默认的 min：这几个 Dockerfile 都是多阶段构建，最贵的 npm ci
# 与 go build 在 build 阶段，只缓存最终阶段等于白搭。
# ignore-error=true：缓存推不上去不该连坐镜像本身——缓存是加速手段，不是产物。
#
# 用 --push 而不是 --load + docker push：镜像直接从 buildkit 进制品库，少一次
# 「导出成 tar 再导入本地 docker」的往返；media 那种上 GB 的镜像这一趟就是
# 十几秒，正好把缓存省下的时间还回去。
cache_ref="${repository}:buildcache"
registry_host="${CNB_DOCKER_REGISTRY#*//}"
registry_host="${registry_host%%/*}"
buildkit_container=sedge-buildkitd
builder_name=sedge-cache

# CNB 制品库只认「用镜像 manifest 存的缓存」。buildx 0.21 起默认如此，更早的
# 版本写的是它自有的 cache manifest 类型，在这个制品库上会 404
# （docs/container-images.md 的已知限制记过这条）。所以老版本上必须显式打开
# image-manifest，版本解析不出来就按老版本处理。
buildx_supports_image_manifest() {
  local version major minor
  version=$(docker buildx version 2>/dev/null |
    sed -n 's/.*v\([0-9][0-9]*\)\.\([0-9][0-9]*\).*/\1 \2/p' | head -1)
  [ -n "$version" ] || return 1
  major=${version%% *}
  minor=${version##* }
  [ "$major" -gt 0 ] && return 0
  [ "$minor" -ge 21 ]
}

cache_to="type=registry,ref=${cache_ref},mode=max,ignore-error=true"
if buildx_supports_image_manifest; then
  cache_to="${cache_to},image-manifest=true"
fi

# buildx 默认连的是 docker 驱动的内嵌 buildkit。实测（cd5817e）它有两条硬
# 限制：不支持 cache export；推送时不认 dockerd 里配好的制品库 CA，直接报
# `x509: certificate signed by unknown authority`。所以自己起一个 buildkitd
# 容器，用 remote 驱动连它，并把根证书显式挂进去。
#
# 证书来源取容器自己的系统信任库：`docker login` 能过，说明这套根证书对
# 制品库是对的。不采用「连上去把证书抓下来」——那样信任的是对端自报的身份，
# 中间人一样能通过。
# 缓存这条路的诊断写到文件、在结尾统一打印。直接 echo 在这里会被平台截掉：
# 镜像构建的日志超过 100KB，超出时保留的是尾部，头部连同这些提示一起消失
# （9be494b 那次就是这么丢掉全部告警的）。
cache_log=/workspace/.local/ci/buildcache.log
mkdir -p "$(dirname "$cache_log")"
: >"$cache_log"

used_cache=0

# 结论用 trap 收尾，而不是写在脚本末尾：回退的 docker build 自己也可能失败
# （8ov 那轮就是 docker.io 拉层偶发失败），那样脚本直接退出，末尾那几行根本
# 打不出来，等于又把「缓存为什么没生效」丢了一次。
print_cache_summary() {
  echo '--- build cache ---'
  if [ "$used_cache" = 1 ]; then
    echo 'registry layer cache: 生效'
  else
    echo 'registry layer cache: 未生效，本次按无缓存构建'
    tail -n 25 "$cache_log" 2>/dev/null | sed 's/^/  /' || true
  fi
}
trap print_cache_summary EXIT

setup_build_cache() {
  local work=/workspace/.local/ci
  local candidate bundle=''
  local mount_args=()

  {
    echo "docker server: $(docker version --format '{{.Server.Version}}' 2>&1)"
    echo "buildx: $(docker buildx version 2>&1 | head -1)"
  } >>"$cache_log" 2>&1

  for candidate in "${SSL_CERT_FILE:-}" /etc/ssl/certs/ca-certificates.crt \
    /etc/pki/tls/certs/ca-bundle.crt; do
    if [ -n "$candidate" ] && [ -r "$candidate" ]; then
      bundle="$candidate"
      break
    fi
  done

  if [ -n "$bundle" ]; then
    cp "$bundle" "$work/ca-bundle.crt"
    printf '[registry."%s"]\n  ca = ["/etc/buildkit/ca-bundle.crt"]\n' \
      "$registry_host" >"$work/buildkitd.toml"
    mount_args=(-v "$work/ca-bundle.crt:/etc/buildkit/ca-bundle.crt:ro")
    echo "证书: 系统信任库 $bundle" >>"$cache_log"
  else
    printf '[registry."%s"]\n  insecure = true\n' "$registry_host" >"$work/buildkitd.toml"
    echo "证书: 没有系统信任库，对 ${registry_host} 关闭 TLS 校验" >>"$cache_log"
  fi

  docker rm -f "$buildkit_container" >>"$cache_log" 2>&1 || true
  # 不能加 --privileged：rootless docker 里 runc 直接拒绝
  # （887f7c7 实测 `runc create failed: unable to start container process`）。
  # 细粒度放开 seccomp/apparmor/systempaths 就够容器起来，66f5d37 验证过。
  # --addr 显式指到 buildx 的 docker-container:// 传输查找的位置：镜像默认的
  # addr 在 /run/user/1000 下，两边对不上就是那次 `waiting for connection`。
  if ! docker run -d --name "$buildkit_container" \
    --security-opt seccomp=unconfined \
    --security-opt apparmor=unconfined \
    --security-opt systempaths=unconfined \
    -v "$work/buildkitd.toml:/etc/buildkit/buildkitd.toml:ro" \
    "${mount_args[@]}" \
    moby/buildkit:rootless \
    --config /etc/buildkit/buildkitd.toml \
    --addr unix:///run/buildkit/buildkitd.sock >>"$cache_log" 2>&1; then
    echo 'buildkitd 容器起不来' >>"$cache_log"
    return 1
  fi

  if ! docker buildx create --name "$builder_name" --driver remote \
    "docker-container://${buildkit_container}" --use >>"$cache_log" 2>&1; then
    echo 'buildx create 失败' >>"$cache_log"
    return 1
  fi

  if ! docker buildx inspect --bootstrap "$builder_name" >>"$cache_log" 2>&1; then
    {
      echo 'buildx inspect --bootstrap 失败，诊断:'
      docker ps -a --filter "name=${buildkit_container}" 2>&1
      echo 'buildkitd 日志:'
      docker logs --tail 30 "$buildkit_container" 2>&1
      echo 'socket 候选:'
      docker exec "$buildkit_container" sh -c \
        'ls -l /run/buildkit/ /run/user/*/buildkit/ 2>&1' 2>&1
    } >>"$cache_log"
    return 1
  fi
}

# 先拿一个两行的 Dockerfile 探一次「能不能把缓存写进制品库」。探针失败就
# 直接走无缓存路径，不必让真正的镜像白构建一遍再倒在同一处。
probe_build_cache() {
  local work=/workspace/.local/ci/probe
  mkdir -p "$work"
  echo probe >"$work/probe.txt"
  printf 'FROM scratch\nCOPY probe.txt /probe.txt\n' >"$work/Dockerfile"
  if docker buildx build --builder "$builder_name" \
    -f "$work/Dockerfile" \
    --output type=cacheonly \
    --cache-to "type=registry,ref=${cache_ref}-probe,mode=min" \
    "$work" >>"$cache_log" 2>&1; then
    return 0
  fi
  echo '缓存探针失败，buildkitd 输出:' >>"$cache_log"
  docker logs --tail 15 "$buildkit_container" 2>&1 |
    sed 's/^/  buildkitd: /' >>"$cache_log" || true
  return 1
}

if ! docker buildx version >/dev/null 2>&1; then
  echo '这个节点没有 buildx' >>"$cache_log"
elif setup_build_cache && probe_build_cache; then
  if docker buildx build --builder "$builder_name" \
    "${build_args[@]}" \
    --cache-from "type=registry,ref=${cache_ref}" \
    --cache-to "$cache_to" \
    "${tag_args[@]}" \
    --push \
    "$@" \
    .; then
    used_cache=1
  else
    echo '带缓存的构建失败，buildkitd 输出:' >>"$cache_log"
    docker logs --tail 15 "$buildkit_container" 2>&1 |
      sed 's/^/  buildkitd: /' >>"$cache_log" || true
  fi
fi

if [ "$used_cache" = 0 ]; then
  docker build "${build_args[@]}" "${tag_args[@]}" "$@" .
  for tag in "${tags[@]}"; do
    echo "pushing ${repository}:${tag}"
    docker push "${repository}:${tag}"
  done
fi

# 平台架构写进日志：镜像只在构建节点的架构上可用，服务器换架构时这一行是
# 第一手证据。走 buildx 时本地不留镜像，改读制品库里的清单。
echo '--- published ---'
if [ "$used_cache" = 1 ]; then
  if manifest=$(docker buildx imagetools inspect "${repository}:${tags[0]}" 2>&1); then
    printf '%s\n' "$manifest"
  else
    echo 'warning: 读取远端清单失败（镜像已推送，不影响拉取）' >&2
  fi
else
  docker image inspect "${repository}:${tags[0]}" \
    --format 'image id: {{.Id}}
architecture: {{.Os}}/{{.Architecture}}
size: {{.Size}} bytes'
fi
for tag in "${tags[@]}"; do
  echo "${repository}:${tag}"
done
