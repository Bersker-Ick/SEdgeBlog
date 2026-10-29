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
# --label 的值在制品库里可查，便于把服务器上跑的镜像对回提交。
docker build \
  -f "$dockerfile" \
  --label "org.opencontainers.image.revision=${CNB_COMMIT}" \
  --label "org.opencontainers.image.version=${release_version}" \
  --label "org.opencontainers.image.source=${CNB_REPO_URL_HTTPS:-unknown}" \
  --build-arg "SEDGE_RELEASE_VERSION=${release_version}" \
  --build-arg "SEDGE_RELEASE_COMMIT=${CNB_COMMIT}" \
  "${tag_args[@]}" \
  "$@" \
  .

for tag in "${tags[@]}"; do
  echo "pushing ${repository}:${tag}"
  docker push "${repository}:${tag}"
done

# 平台架构写进日志：镜像只在构建节点的架构上可用，服务器换架构时这一行是
# 第一手证据。
echo '--- published ---'
docker image inspect "${repository}:${tags[0]}" \
  --format 'image id: {{.Id}}
architecture: {{.Os}}/{{.Architecture}}
size: {{.Size}} bytes'
for tag in "${tags[@]}"; do
  echo "${repository}:${tag}"
done
