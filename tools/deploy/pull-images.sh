#!/usr/bin/env bash
# 在部署服务器上按标签拉取 Go 生产五镜像，并打印要填进配置的值。
#
# 用法：bash tools/deploy/pull-images.sh <标签>
#   标签取 sha-<8 位>（推荐，能对上提交）或 v1.2.3 这类版本标签。
#   镜像仓库默认是本仓库的制品库路径，可用 SEDGE_REGISTRY 覆盖。
#
# 为什么打印 ID 而不是只拉取：控制器按 templates.json 里的**镜像 ID** 起一次性
# 执行器，写标签会在标签被覆盖时改变已冻结任务的绑定。这里把 ID 直接算出来，
# 省掉手抄 `docker image inspect` 的环节，也避免抄错。
#
# 只用面板托管、想要一步到位时用 prepare-hosted.sh：它拉同样的五个镜像，并把
# 下面打印的这些值直接写成配置。本脚本保留为只拉取、只打印的对照工具。
#
# 拉取需要先登录私有制品库（令牌只需制品库读权限）：
#   docker login docker.cnb.cool -u <令牌所属账号> -p <访问令牌>
set -euo pipefail

tag="${1:-}"
if [ -z "$tag" ]; then
  echo "usage: bash tools/deploy/pull-images.sh <tag>" >&2
  echo "  e.g. bash tools/deploy/pull-images.sh sha-0dea1de1" >&2
  exit 1
fi

registry="${SEDGE_REGISTRY:-docker.cnb.cool/sorkai/sedgeblog}"
roles=(core runner executor media upload)

for role in "${roles[@]}"; do
  echo "pulling ${registry}/sedge-${role}:${tag}"
  docker pull "${registry}/sedge-${role}:${tag}"
done

echo
echo '--- compose.env ---'
echo "SEDGE_CORE_IMAGE=${registry}/sedge-core:${tag}"
echo "SEDGE_RUNNER_IMAGE=${registry}/sedge-runner:${tag}"

echo
echo '--- templates.json: image 存 ID，不存标签 ---'
for role in executor media upload; do
  id="$(docker image inspect --format '{{.Id}}' "${registry}/sedge-${role}:${tag}")"
  printf '%-9s %s\n' "$role" "$id"
done

# 媒体处理器的版本号由镜像自己报告，不能从标签推断：标签相同、libvips 不同的
# 镜像会给出不同的值，而它要写进 SEDGE_IMAGE_PROCESSOR_VERSION。
echo
echo '--- SEDGE_IMAGE_PROCESSOR_VERSION ---'
docker run --rm --network=none "${registry}/sedge-media:${tag}" --version

# 渲染/构建执行器的运行时摘要随主题发布一起冻结，同样只能问镜像本身。
echo
echo '--- executor --describe ---'
docker run --rm --network=none "${registry}/sedge-executor:${tag}" --describe

echo
echo '其余字段（executorDigest、限额、任务模板）的填法见 docs/go-container-deployment.md。'
echo '要把这些值直接写成配置，改用：sudo bash tools/deploy/prepare-hosted.sh --tag '"$tag"' --origin <管理站地址>'
