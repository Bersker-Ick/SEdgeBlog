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

used_cache=0
if docker buildx version >/dev/null 2>&1; then
  if docker buildx build \
    "${build_args[@]}" \
    --cache-from "type=registry,ref=${cache_ref}" \
    --cache-to "$cache_to" \
    "${tag_args[@]}" \
    --push \
    "$@" \
    .; then
    used_cache=1
  else
    # 走到这里说明这条路在当前构建环境里不通（最典型的是 builder 不支持
    # cache export）。此时镜像还没推出去，退回无缓存构建，并留下诊断信息。
    echo 'warning: 带 registry 缓存的 buildx 构建失败，回退到无缓存的 docker build' >&2
    docker buildx ls >&2 || true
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
