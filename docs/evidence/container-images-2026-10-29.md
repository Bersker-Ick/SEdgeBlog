# 镜像发布首次运行（2026-10-29）

对应提交 `0dea1de`（`ci: 在 CNB 构建并推送六个镜像，服务器只拉取不构建`），构建 `cnb-448-1k63iqvnr`。配置见 [`.cnb.yml`](../../.cnb.yml) 的 `image-*` 流水线，命令见 [`tools/ci/build-image.sh`](../../tools/ci/build-image.sh)。

## 结果：十一条流水线全部通过

| 流水线                      | 结果 | 耗时 | 产物大小 | 镜像摘要（前 12 位） |
| --------------------------- | ---- | ---- | -------- | -------------------- |
| `validate`                  | 通过 | 132s | —        | —                    |
| `container-node-compat`     | 通过 | 340s | —        | —                    |
| `go-core`                   | 通过 | 398s | —        | —                    |
| `browser-e2e`               | 通过 | 369s | —        | —                    |
| `confidentiality-output`    | 通过 | 31s  | —        | —                    |
| `image-core`                | 通过 | 338s | 50.2 MB  | `beb60fa3d22b`       |
| `image-runner`              | 通过 | 135s | 55.0 MB  | `6997346b752d`       |
| `image-executor`            | 通过 | 289s | 276.0 MB | `6b96f9e98d09`       |
| `image-media`               | 通过 | 255s | 220.9 MB | `ca77d02d5ab1`       |
| `image-upload`              | 通过 | 269s | 43.2 MB  | `fa7a46b4bacd`       |
| `image-node`                | 通过 | 404s | 475.5 MB | `551549aac3a2`       |

六条镜像流水线并行，最长的一条 `image-node` 404s；从推送到全部结束约 7 分钟。`validate` 这一轮是 497 项测试、496 通过、0 失败、1 跳过，站点构建 `8 page(s) built`，分包预算通过——与上一轮一致，说明这轮只加流水线、没有改检查项。

## 独立核对：标签确实进了制品库

构建日志里的 `digest:` 是服务端回执，但只看自己的日志等于自证。另取一次 registry 令牌，从外部列标签：

```text
sedge-core      200 {"tags":["latest","sha-0dea1de1"]}
sedge-runner    200 {"tags":["latest","sha-0dea1de1"]}
sedge-executor  200 {"tags":["latest","sha-0dea1de1"]}
sedge-media     200 {"tags":["latest","sha-0dea1de1"]}
sedge-upload    200 {"tags":["latest","sha-0dea1de1"]}
sedge-node      200 {"tags":["latest","sha-0dea1de1"]}
```

六个仓库都存在，两个标签都在。镜像架构统一是 `linux/amd64`——构建节点是 amd64，`docker image inspect` 的输出写在各流水线日志的 `--- published ---` 段里。

## 这轮**没有**证明的事

- **tag 构建路径一次都没跑**。`$: tag_push` 复用锚点的配置解析通过（`js-yaml` 展开后是六条），但没有推过 tag，所以「推 `v1.2.3` 会多出 `v1.2.3` 标签、且镜像里 `releaseVersion` 是 `1.2.3`」只是代码与脚本的行为，不是远端事实。首次打 tag 时要核对这一条。
- **没在真实服务器上拉过**。拉取命令、令牌权限、override 文件都是按 CNB 制品库文档与实际 registry 路径写的，但没有第二台机器执行过 `docker pull`。
- **没有启动冒烟**。镜像流水线只证明构建与推送成功；容器能否起来、`/health` 是否 200 仍由 `node tools/docker-smoke.mjs`（本机）与服务器上的首次部署验证。原因是 CNB 的 rootless 边车让发布端口在任务容器里不可达，见 [CNB 迁移证据](cnb-ci-2026-10-29.md)。
- **只出单架构**。没有 buildx 多架构构建，服务器若不是 amd64 需要另想办法。
- **没有构建缓存**。每条流水线都是冷构建，`npm ci` 与 `go mod download` 重复付出；六条并行时总耗时被最慢的一条（`image-node` 404s）决定，不是六条相加。

## `latest` 的语义边界

镜像流水线与 `validate` 并行、互不等待，所以 `latest` 指向的是「最新一次推送到 main 的构建」，不是「最新通过全部检查的构建」。要按后者部署，取 `sha-<8 位>`，并在同一次构建里确认 `validate` 的结论。这条写进了 `.cnb.yml` 的注释与 `docs/container-images.md`，因为它是这套方案里最容易被误读的一点。
