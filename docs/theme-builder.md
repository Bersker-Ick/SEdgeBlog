# 部署主题构建服务

主题构建服务运行在 Docker 宿主上。核心只通过经过认证的本机 HTTP 或独立 Unix socket 提交内容包与主题归档；每个任务使用固定 builder 镜像启动一个容器。核心容器不需要 Docker socket。

## 准备并固定镜像

在与核心相同源码和依赖锁文件的 checkout 中构建：

```sh
npm ci
docker build -f Dockerfile.theme-builder -t sedgeblog-theme-builder:local .
docker image inspect sedgeblog-theme-builder:local --format '{{.Id}}'
```

把输出的 `sha256:...` 写入 runner 配置中的 `SEDGE_THEME_RUNNER_IMAGE`。运行服务时使用这个固定镜像 ID；镜像标签只用于本次构建定位。

默认 profile 为 `astro-static-v1`，Node.js 固定为 24.20.0。`runtimeDigest` 覆盖实际架构、Linux profile、Node.js 版本、宿主、SDK、contracts、正文渲染器、主题工具与依赖锁文件。服务器、后台和文档编辑不改变该摘要。构建服务会在启动时实际运行镜像检查身份；任务中的环境摘要不一致则拒绝构建。

核心与 builder 的运行时源码必须来自同一版本。更改 SDK、宿主或依赖后重新构建镜像；已冻结的旧发布则使用保留的对应环境，不将它改写为新摘要。

## 本机 HTTP 接入

创建仅服务进程可读的环境文件，设置：

```dotenv
SEDGE_THEME_RUNNER_IMAGE=sha256:替换为实际镜像ID
SEDGE_THEME_RUNNER_TOKEN=替换为至少32字符的随机令牌
SEDGE_THEME_RUNNER_PORT=4371
SEDGE_THEME_RUNNER_LOG_DIR=/var/lib/sedge-theme-runner/logs
SEDGE_THEME_RUNTIME_STORE=/var/lib/sedge-theme-runtimes
```

令牌可用 `node -e "process.stdout.write(require('node:crypto').randomBytes(32).toString('base64url'))"` 生成后直接写入受保护文件。不要放进 Git、命令行参数或主题包。

使用 Node.js 的环境文件加载启动服务：

```sh
node --env-file=/etc/sedgeblog/theme-runner.env --import tsx tools/theme-runner.ts serve
```

核心进程使用相同令牌，并设置 `SEDGE_THEME_RUNNER_URL=http://127.0.0.1:4371`。HTTP 监听仅绑定 IPv4 回环；客户端也支持已配置的 IPv6 回环服务。Linux Docker 核心优先使用下一节的 Unix socket，避免将回环服务暴露到其他接口。macOS Docker Desktop 不能通过目录挂载直接连接 macOS 宿主 Unix socket；本机开发使用宿主 Node 核心和回环 HTTP runner，Linux socket 配置在目标服务器上验证。

## Linux 宿主服务与 Compose

以下示例让 runner 和核心都使用 UID/GID 1000。先确认宿主上这个身份对应预期的服务用户；若采用其他用户，给 socket 目录和核心配置匹配的组权限。runner 用户需要调用 Docker，核心用户只需要访问它自己的 Unix socket。

准备目录：

```sh
sudo install -d -o 1000 -g 1000 -m 0750 /var/lib/sedge-theme-runner
sudo install -d -o 1000 -g 1000 -m 0750 /var/lib/sedge-theme-runtimes
```

`/etc/sedgeblog/theme-runner.env` 中用 Unix socket 取代 HTTP 端口，并填写固定镜像 ID、令牌及日志目录：

```dotenv
SEDGE_THEME_RUNNER_IMAGE=sha256:替换为实际镜像ID
SEDGE_THEME_RUNNER_TOKEN=与核心server.env相同的随机令牌
SEDGE_THEME_RUNNER_SOCKET=/run/sedge-theme-runner/runner.sock
SEDGE_THEME_RUNNER_LOG_DIR=/var/lib/sedge-theme-runner/logs
SEDGE_THEME_RUNTIME_STORE=/var/lib/sedge-theme-runtimes
```

保存为 `/etc/systemd/system/sedge-theme-runner.service`；按实际 checkout 和 `command -v node` 调整路径：

```ini
[Unit]
Description=SEdgeBlog theme builder
After=docker.service
Requires=docker.service

[Service]
Type=simple
User=1000
Group=1000
SupplementaryGroups=docker
WorkingDirectory=/srv/SEdgeBlog
EnvironmentFile=/etc/sedgeblog/theme-runner.env
RuntimeDirectory=sedge-theme-runner
RuntimeDirectoryMode=0750
ExecStart=/usr/bin/node --import tsx tools/theme-runner.ts serve
UMask=0007
Restart=on-failure
TimeoutStopSec=300
NoNewPrivileges=true

[Install]
WantedBy=multi-user.target
```

启动服务：

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now sedge-theme-runner
sudo systemctl status sedge-theme-runner --no-pager
```

服务创建的 socket 权限为 `0660`。核心秘密文件 `server.env` 里设置相同令牌与容器内路径，并设置独立预览来源：

```dotenv
SEDGE_THEME_RUNNER_SOCKET=/run/theme-runner/runner.sock
SEDGE_THEME_RUNNER_TOKEN=与宿主runner相同的随机令牌
SEDGE_PREVIEW_ORIGIN=https://{id}.preview.example.com
```

在 Compose `.env` 中设置 `SEDGE_THEME_RUNNER_DIR=/run/sedge-theme-runner`，然后启动 [主题 runner 覆盖配置](../compose.theme-runner.yaml)：

```sh
docker compose -f compose.yaml -f compose.theme-runner.yaml up -d --build
```

该覆盖配置只把专用 socket 目录只读挂入核心，并把预览服务绑定宿主回环。预览域名、HTTPS 反向代理和票据入口按[主题工作流契约](theme-implementation-contract.md)配置；后台来源与预览来源保持分离。

## 保存与恢复构建环境

源码和锁文件便于维护，恢复一个已冻结发布还需要取得当时的 builder 镜像。发布前将固定镜像保存到按环境摘要寻址的目录：

```sh
node --env-file=/etc/sedgeblog/theme-runner.env --import tsx tools/theme-runner.ts preserve /var/lib/sedge-theme-runtimes
```

命令实际执行 Docker 镜像保存，生成 `<runtimeDigest>/image.tar` 和 `descriptor.json`。描述文件记录运行环境摘要、固定 image ID、Node.js profile 和归档 SHA-256；已有目录会先核对，不能被另一个镜像覆盖。把整个环境目录放入受控备份或镜像归档存储。完整数据备份可引用并保存描述文件，无需每次重复复制镜像 tar。

恢复时先校验并加载镜像：

```sh
npm run theme:runner -- restore /var/lib/sedge-theme-runtimes/实际runtimeDigest
```

恢复工具先检查 tar SHA-256，再执行 `docker image load`，最后实际运行固定镜像核对 runtimeDigest。将它的 image ID 配给 runner，恢复相同版本的构建源码、锁文件和主题目录，然后在新数据目录重建验证。缺少旧镜像或原主题包时保持明确失败，不能用当前环境冒充精确历史重建。

旧 `schemaVersion: 1` 发布已经保存的静态产物可按原摘要复用。当前构建器不使用新主题重建缺失的 v1 产物；恢复原版本软件与原构建环境后处理。`schemaVersion: 2` 产物 manifest 同时记录主题包与运行环境摘要。

## 协议与限额

| 接口              | 作用                                                                  |
| ----------------- | --------------------------------------------------------------------- |
| `GET /v1/runtime` | 返回实际固定镜像的环境描述                                            |
| `POST /v1/build`  | 接收 `{schemaVersion:1,bundle,archiveBase64}`，返回经过路径校验的 ZIP |

两种接口都要求 Bearer 令牌。请求最大 48 MiB；仅允许一个正在运行的任务，忙时返回可重试错误。服务不接受镜像、宿主路径、挂载、环境变量或任意命令参数。

每次构建固定为 UID 1000、无网络、只读根文件系统、全部 capabilities 删除、禁止新增权限；不挂载宿主目录、数据库、云密钥或 Docker socket。只提供该任务的标准输入、256 MiB `/work` 和 64 MiB `/tmp` tmpfs；内存 1536 MiB、2 CPU、128 个进程、256 个打开文件。构建子进程上限 240 秒，外层容器上限 270 秒，退出后只清理该任务的唯一容器。

返回 ZIP 上限 96 MiB，展开上限 160 MiB、单文件 25 MiB、15000 个文件。发布器再次检查路径、摘要、必要路由、HTML 文档结构与真实正文标记，再冻结产物。格式与隔离检查不能替代主题来源信任：主题浏览器代码仍会在网站中执行。

构建失败时先看任务错误，再查 runner 日志目录。容器日志可能包含所选私有预览内容，权限应保持仅运维可读。`THEME_RUNTIME_MISMATCH` 应恢复对应环境；`THEME_PACKAGE_MISSING` 或 `THEME_FILES_CHANGED` 应恢复原主题目录与 ZIP；不要修改冻结记录绕过校验。

仅在本机开发或明确可信的运维实验中，可设置 `SEDGE_THEME_BUILD_MODE=trusted-local`。该模式直接在本机执行主题，使用实际本机 Node.js 与平台生成不同的 runtimeDigest，不提供 Docker 隔离。生产部署保留默认 runner 模式。
