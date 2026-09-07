# Go 上传隔离本地验证记录

测试入口：`apps/core-go/internal/runner/upload_linux_integration_test.go`。本次在 Docker Desktop 的 Linux 内核内运行控制器，Docker daemon 通过专用 `/run/sedge-upload-isolation-*` 目录共享 Unix socket。测试不访问生产存储。

2026-09-07 的通过记录：

- 固定上传镜像：`sha256:474060cdb653554de72b49695116a9ff0121ec207884dd9a1f7bbb8f22635a12`。
- 测试派生镜像仅增加合成 TLS CA 和静态网络探针；上传仍使用原镜像的 Go 二进制。
- 6,500,000 字节经 AWS Go SDK 完成两个 multipart 分片、`If-None-Match: *` 条件完成、HEAD 元数据核对和 GET 摘要校验，共 8 个 HTTPS 请求。
- 执行器为 `network=none`、只读根文件系统、UID/GID 1000；直接 TCP 连接目标失败，镜像未发现 Node，元数据地址 CONNECT 返回 403。
- 两个分片检查点绑定完整输入摘要并持久化；控制器重启后同一任务仍返回 `succeeded`，内存密钥为空，没有重新执行。
- 最后一次重跑为 2.40 秒，包含当前密钥总内存预算及网络地址校验实现。原始本机日志位于 `.local/go-migration/upload-isolation/linux-isolation.log`，不入版本库。

本次网络测试使用 64 MiB tmpfs 工作区，以隔离验证 socket、网络策略、密钥和 SDK 传输。生产默认的 1 GiB disk pool 由独立磁盘限额验证覆盖；两者不应合并表述为一次完整生产资源配置测试。

Runner 与 resources 的 race 测试覆盖执行身份、冻结地址、特殊用途地址拒绝、密钥生命周期、无密钥排队、检查点单调性、持久流量配额，以及未清理终态容器继续占用资源预算。重跑基础检查：

```sh
cd apps/core-go
go test -race ./internal/runner ./internal/resources
```

Linux 集成测试需先准备专用控制器容器：包含 Go 编译的 runner 测试二进制及 Docker CLI，挂载 Docker socket，并将同一个专用 Linux 主机目录挂到 `/bridge`。设置 `SEDGE_UPLOAD_LINUX_TEST=1`、`SEDGE_UPLOAD_BRIDGE_HOST_ROOT` 和 `SEDGE_UPLOAD_IMAGE` 后运行 `TestUploadLinuxIsolationAndRecovery`。测试环境和测试 CA 应独立于站点配置。
