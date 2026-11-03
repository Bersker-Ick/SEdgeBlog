# Go 上传执行器配置

上传任务由 Linux 上的 `sedge-runner` 启动。控制器和 Docker daemon 必须使用同一个 Linux 内核，并能访问同一份 Unix socket 目录；macOS 原生控制器不能跨 Docker Desktop 内核提供此通道。

## 模板与资源

构建 `Dockerfile.upload`，将镜像 ID 或仓库 digest 固定到 `templates.json` 的 `upload` 项。`executorDigest` 使用该版本约定的 64 位十六进制摘要。模板的 `network` 留空或填写 `none`。

上传默认限制为 256 MiB 内存、15 分钟执行时间、601 MiB 输入、2 MiB 输出和 1 GiB 磁盘工作区。为 `upload` disk pool 预先配置经过控制器校验的独立限额文件系统，并通过 `--disk-slots-file` 提供。容器退出并完成清理后才释放工作区和资源占用；清理失败时继续保留预算。

磁盘槽位与 `upload` 模板必须同时存在：控制器启动时为每个「有模板且声明 disk pool」的 kind 找一个容量与 inode 都够的槽位，找不到就退出（`executor upload: no verified disk slot fits its byte and inode ceilings`）。面板托管路线默认不启用上传——`tools/deploy/prepare-hosted.sh` 在 `disk-slots.json` 为空时不注册该模板，上传接口因此不可用而不是拖垮整个控制器。要启用就按上面准备限额文件系统，并把槽位写进 `disk-slots.json` 后重跑 `prepare`（它只补缺失文件，已有文件不动，因此需要手动补上 `templates.json` 的 `upload` 项或删掉该文件重跑）。


## 目标地址

`--upload-policies-file` 接收 JSON 对象，每个键是供核心引用的策略名称：

```json
{
  "primary-s3": {
    "instanceIds": ["blog-main"],
    "hosts": ["objects.example.com:443"],
    "privateCidrs": [],
    "maxConnections": 4,
    "maxBytes": 3221225472,
    "maxDuration": "15m"
  }
}
```

`hosts` 必须是精确的小写 `host:port`，不能填写 URL 或通配符。私有 S3 的 HTTPS 自定义端口可显式配置；私有地址还必须落在 `privateCidrs` 中列出的 RFC1918 或 ULA 网段。回环、链路本地、云元数据和其他特殊用途地址始终拒绝。

控制器在接收新任务时校验并冻结 DNS 地址。已接收任务继续使用冻结地址；更换配置不会改变同一执行尝试的目标。`maxConnections` 限制并发隧道，`maxBytes` 限制双向总传输，需计入上传、下载校验和 TLS 开销。流量按最多 1 MiB 的块先持久预留后传输，连接失败的未用预留不退回，防止重启重置配额。

## Unix 通道

准备专用目录，例如 Linux 主机的 `/run/sedge-upload-bridges`。目录必须位于 Docker data-root 之外；Docker 不接受 data-root 内目录用于此处的 `rprivate` 绑定。

- 控制器直接运行在主机上时，`--upload-bridge-root` 与 `--upload-bridge-host-root` 都填写该目录。
- 控制器运行在容器内时，把该目录挂载到控制器内的固定位置，前一个参数填容器内路径，后一个填 Docker daemon 看到的主机路径。
- 控制器需要创建 UID/GID 1000 可连接的 socket，并独占通道目录。每个执行器仅挂载自己的任务目录，挂载只读。

上传执行器没有 IP 网络。固定 Go 程序通过任务 socket 读取凭据和保存 multipart 检查点，再用 CONNECT 建立到冻结目标的 TLS 隧道。控制器不解密目标 TLS 流量。

## 密钥交付与恢复

核心在提交上传任务后，通过原有实例 bearer 与可选 mTLS 身份向 `PUT /v2/tasks/{key}/secrets` 交付凭据。请求必须绑定当前 `executionEpoch`、`fence`、`secretRef` 和不超过 15 分钟的 `expiresAt`；凭据 JSON 上限为 64 KiB。密钥不放入任务 blob、Docker 环境变量或持久回执。

缺少密钥的排队任务等待交付。控制器重启后，核心可为原执行尝试重新提供密钥，并查询已有回执和检查点。遇到未知结果时先核对同一任务及远端对象；不要通过更换任务身份绕过核对。终态任务重放返回原回执，不再次启动容器。
