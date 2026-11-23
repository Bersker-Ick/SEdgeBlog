# Node 兼容核心：容器运行与维护

本文用于保留的 Node 兼容实例。新服务器从[浏览器安装与维护](browser-installation.md)开始；手工 Go 部署见[Go 容器运行](go-container-deployment.md)。已纳管的系统更新、停机进度和宿主恢复按[系统与主题更新](online-update-guide.md)执行。以下 `compose.yaml` 与 Node 命令不能用于替换 Go 受管实例。

SEdgeBlog 核心在一个 Node.js 进程中提供管理界面、API 和持久发布任务。SQLite、备份及冻结发布产物保存在 `/data` 数据卷。主题构建交给独立 runner，由固定 Docker 镜像在无网络、只读、非 root 的一次性容器中执行。核心仅访问受鉴权的构建协议，不挂载 Docker socket。配置与镜像保存见 [主题构建器](theme-builder.md)。

## 准备配置

以下命令在仓库根目录执行。服务器需要 Node.js 24（与当前固定运行环境一致，见[主题构建器](theme-builder.md)）、Docker Engine 与 Compose；Node.js 用于下面的初始化命令和宿主 runner。管理入口通过 HTTPS 反向代理访问。默认核心端口只绑定宿主机 `127.0.0.1:3000`。

```sh
mkdir -p .local/deploy
chmod 700 .local/deploy
touch .local/deploy/server.env
node -e 'require("node:fs").writeFileSync(".local/deploy/targets.json","[]\n",{mode:0o600,flag:"wx"})'
chmod 600 .local/deploy/server.env .local/deploy/targets.json
# 仅首次初始化；wx 防止覆盖已有密钥环。已有密钥环应从独立安全备份恢复。
node --input-type=module -e 'import{randomBytes}from"node:crypto";import{writeFileSync}from"node:fs";writeFileSync(".local/deploy/security-keyring.json",JSON.stringify({active:"key-1",keys:{"key-1":randomBytes(32).toString("base64")}}),{mode:0o600,flag:"wx"});'
```

将服务端配置填入 `server.env`；没有发布目标时保留空数组，后台仍可保存草稿。`targets.json` 的目标结构见 [静态发布与恢复](deployment.md)。连接已有测试项目时填入准确项目身份，生产域名切换另行执行。

| 配置                                                         | 用途                                                                                                  |
| ------------------------------------------------------------ | ----------------------------------------------------------------------------------------------------- |
| `ALLOWED_ORIGINS`                                            | 允许读取公开 API 的完整站点来源，以逗号分隔，例如 `https://blog.example.com,https://core.example.com` |
| `OSS_ACCESS_KEY_ID`、`OSS_ACCESS_KEY_SECRET`                 | 后端上传图片使用的 OSS 密钥                                                                           |
| `OSS_BUCKET`、`OSS_ENDPOINT`、`OSS_PREFIX`、`OSS_PUBLIC_URL` | 兼容原 OSS 位置及公开地址；其他存储位置在后台配置，见[存储指南](storage-operations.md)                |
| `CLOUDFLARE_API_TOKEN`                                       | Cloudflare 发布目标密钥                                                                               |
| `EDGEONE_PAGES_API_TOKEN`                                    | EdgeOne 发布目标默认密钥变量；使用其他变量名时在目标配置中设置对应 `tokenEnv`                         |

在 `server.env` 中同时填写 `SEDGE_AUTH_ORIGINS=https://core.example.com` 和 `SEDGE_AUTH_RP_ID=core.example.com`，替换为实际管理域名；`ALLOWED_ORIGINS` 必须包含该管理来源及博客来源。生产模式缺少认证来源时拒绝登录。Compose 已将独立认证密钥环挂载到 `/run/secrets/security_keyring`，不应在 `server.env` 里覆盖其路径。密钥环需单独异地保管，详见[账号安全运维](security-operations.md)。

Compose 将这三个文件作为只读秘密文件挂载，不把内容写入镜像或 Compose 环境清单。容器以 UID/GID `1000:1000` 运行。Linux 服务器上，文件必须允许该 UID 或 GID 读取；Compose 的本地文件秘密挂载保留宿主文件权限，可在确认文件路径后设置：

```sh
sudo chgrp 1000 .local/deploy/server.env .local/deploy/targets.json .local/deploy/security-keyring.json
chmod 640 .local/deploy/server.env .local/deploy/targets.json .local/deploy/security-keyring.json
```

不要将密钥文件加入 Git，也不要把包含密钥的配置内容贴进日志。多存储加密凭据保存在独立 `storage_credentials` 卷的 `/storage-secrets/credentials.json`，不在 `/data` 或完整备份中；与认证密钥环一起单独安全保管，恢复后按[存储指南](storage-operations.md)重新核对策略。

搜索推送凭据（`baidu.token`、`indexnow.key`、`google-service-account.json`）放在数据目录的上一级 `credentials/search`（容器内 `/credentials/search`），同样不在 `/data` 与完整备份里。换主机恢复后这几条通道会显示「未配置」，需要重新放置文件；后台只读文件是否存在，改完不必重启。

如需上传音视频或 PDF，另按[素材处理配置](asset-operations.md)准备 ClamAV 病毒库并只读挂载到 `/var/lib/clamav`。镜像包含扫描命令，但默认 Compose 不提供病毒库；仅安装命令不能完成附件扫描。生产素材域的响应头也需按该指南检查。

## 构建、初始化与启动

```sh
docker compose build core
# 完成 theme-builder.md 中的宿主 runner 配置后启用主题构建与预览。
export SEDGE_THEME_RUNNER_DIR=/run/sedge-theme-runner
docker compose -f compose.yaml -f compose.theme-runner.yaml up -d core
docker compose ps
curl --fail http://127.0.0.1:3000/health
```

首次启动会创建空数据库。将至少 14 位管理员密码保存在 `.local/deploy/admin-password` 文件中，设置 `chmod 600`，然后用标准输入传入容器，避免密码出现在命令参数和命令历史中：

```sh
docker compose exec -T core node --import tsx --input-type=module -e 'import{readFileSync}from"node:fs";process.env.SEDGE_ADMIN_PASSWORD=readFileSync(0,"utf8").trim();process.argv=[process.execPath,"tools/manage.ts","setup","--username","admin"];await import("./tools/manage.ts");' < .local/deploy/admin-password
```

完成 HTTPS 配置后访问 `https://core.example.com/admin/` 登录。在网站设置中填写博客公开地址和公开 API 地址，在“主题”中选择外观、保存配置并生成预览。生产模式下会话 Cookie 带有 `Secure` 属性，日常管理使用 HTTPS。

`compose.yaml` 默认给核心最多 3 核和 6 GB 内存；runner 单次最多 2 核、1.5 GB 内存。4 核 8 GB 单机部署时应同时计算核心、构建器、扫描器及系统占用，再按实测调整预算。首次依赖安装需要网络，后台静态构建不再执行依赖安装。后续重建核心仍使用上面的两个 Compose 文件，避免丢失 runner 挂载。需要改变本地绑定端口时设置 `SEDGE_PORT`，例如 `SEDGE_PORT=3100 docker compose -f compose.yaml -f compose.theme-runner.yaml up -d core`，同步修改反代目标。

## HTTPS 入口

可使用已有 Nginx、Caddy 或其他可信反向代理。下面是宿主机 Caddy 的最小配置，将域名替换成已经指向服务器的管理/API 域名：

```caddyfile
core.example.com {
    reverse_proxy 127.0.0.1:3000 {
        header_up X-Forwarded-For {remote_host}
    }
}
```

Caddy 需要从公网接收 80/443 以申请证书并提供 HTTPS。核心 3000 端口继续仅监听宿主回环地址；Compose 的 `TRUST_PROXY=1` 以反代覆盖后的来源地址做限流，不应把核心端口直接暴露公网。若前面另有 CDN，应在反代层配置精确的可信代理网段，不能直接接受任意客户端的 `X-Forwarded-For`。

## 备份与恢复

创建 SQLite 一致性备份：

```sh
docker compose exec core node --import tsx tools/manage.ts backup
```

后台备份按钮默认生成完整 `.tar.gz` 归档；CLI 默认仅备份 SQLite。需要完整包时执行：

```sh
docker compose exec core node --import tsx tools/manage.ts backup --full
```

完整包包含一致性 SQLite、本系统登记的素材原件与派生文件、旧版媒体登记所需文件、最近 5 个已构建发布包、所有已登记主题及 ZIP 原件、主题配置修订、当前构建源码与依赖锁文件、所需环境摘要及校验清单；旧文章外部媒体保持原地址，不会自动抓取或重新上传。读取必需文件失败或摘要不符会使完整备份失败。备份位于 `/data/backups/`，`.sqlite` 和 `.tar.gz` 都有配套 `.json` 摘要。将备份及配套摘要一起复制到另一故障域；同一个数据卷中的备份不能覆盖磁盘损坏风险。不要直接复制正在写入的 `blog.sqlite` 主文件。备份时同时记录对应的 Git 提交并保留独立秘密文件；归档不包含云密钥，也不包含 `/credentials` 下的搜索推送令牌与服务账号。上线时将完整备份纳入每日调度和关键变更前操作，定期在隔离目录恢复验证。自动备份可按保留数量清理其自身创建且摘要一致的归档；手动备份、旧发布产物和异地副本不随此策略删除。按[日常维护与私有异地备份](operations-configuration.md)配置保留量与磁盘告警，避免磁盘耗尽。

```sh
docker compose cp core:/data/backups .local/backups
```

主题运行环境镜像单独保存一次，再与数据备份一同异地保留。完整包内的环境描述不等于 Docker 镜像；`runtimeRecovery.imagesIncluded` 为 `false`。使用 [构建器文档](theme-builder.md) 的 `preserve` 保存 `image.tar` 与 `descriptor.json`，恢复后按冻结摘要加载对应镜像。缺少旧产物且没有对应运行环境时，系统会明确拒绝历史重建。SQLite 单文件备份不携带主题包、图片和产物，恢复主题站点优先使用完整包。

恢复必须使用新的隔离路径，校验通过后再安排切换：

```sh
docker compose stop core
docker compose run --rm core node --import tsx tools/manage.ts restore --source /data/backups/BACKUP_ID.tar.gz --destination /data/restore-candidate
```

替换 `BACKUP_ID` 为已有备份文件名。完整归档恢复目标是全新目录，SQLite 单文件恢复则使用 `--destination /data/restore-candidate/blog.sqlite`；如果包含素材登记，还必须提供匹配的 `--assets-source`，见[素材恢复](asset-operations.md)。恢复命令验证摘要、SQLite 完整性及外键，并注销旧会话、使旧预览失效、校验主题原件、清理工作锁、将未知上传留待核对。

恢复候选默认处于安全检查锁定状态，不能直接登录或启动任务。由服务器所有者核对备份来源、独立密钥环、有效所有者和保留的登录方式后，执行以下离线确认；`OWNER` 替换为候选数据库中的所有者用户名：

```sh
docker compose run --rm core node --import tsx tools/recover-account.ts --database /data/restore-candidate/blog.sqlite --owner OWNER --local-owner-access --confirm-restore
```

然后使用本地 Compose 覆盖文件，将 `SEDGE_DB` 设为 `/data/restore-candidate/blog.sqlite`、`SEDGE_DATA_DIR` 设为 `/data/restore-candidate`、`SEDGE_DISABLE_WORKER` 设为 `1`，并将发布目标秘密文件换为空数组的候选配置。命令必须同时带上该覆盖文件与原有 runner 覆盖文件。核对内容、素材、主题和旧任务状态后再安排候选切换；外部存储策略、定时任务和自动备份按各自指南重新启用。详细解锁与撤销规则见[账号安全运维](security-operations.md)。

恢复不会自动重传素材或切换线上版本。保留原数据库、原秘密配置和对应 builder 镜像以便回退；不要执行 `docker compose down -v`，它会删除数据卷和独立存储凭据卷。

## 更新与排错

更新前先备份。拉取已审核代码后重新构建镜像，再通过 `docker compose -f compose.yaml -f compose.theme-runner.yaml up -d core` 替换应用容器；命名数据卷保持不变。默认停止宽限期为 6 分钟，让有限时长的发布构建结束。若仍被强制终止，上传结果由持久状态核对，不能盲目重复发布。

```sh
docker compose logs --tail=100 core
docker compose exec core node -e 'console.log(process.version,process.getuid())'
```

主题容器的详细构建日志位于宿主 runner 的 `SEDGE_THEME_RUNNER_LOG_DIR`（默认 `.local/theme-runner/logs`）；核心记录可恢复的错误码。开发模式本地构建错误详情位于产物旁的 `.build.log`，Cloudflare 上传失败可能有已脱敏的 `.cloudflare-upload.log`。这些文件仅供运维查看，不发布到博客。先处理未知部署与历史清理任务，再判断撤回是否完成。

撤回的清理发布成功，仅代表当前站已移除正文。Cloudflare 删除 API 返回成功或随后查询 404，也不能证明历史部署 URL 已停止提供内容：worker 继续按持久记录中的原 URL 检查 `/release.json` 和该冻结包 manifest 中的全部公开文件（包括 Pagefind 索引、原始 HTML 路径及目录别名）；全部返回 404/410 后才将清理任务记为 `deleted`，否则保留 `unknown`。API 记录已消失时仅重复读取验证，不重复删除。原发布 manifest 缺失或校验失败时保持 `unknown`，从备份恢复该清单后再继续核对。持续可访问时应检查对应测试／生产项目的历史部署与平台缓存传播情况，保留原 URL 证据，不通过改数据库状态来宣告完成。

EdgeOne 当前适配器尚无已验证的历史部署删除接口，任务保持 `blocked`。需要在对应项目控制台处理旧部署，并针对原部署域名逐项核对正文已不可读；生产撤回不能只以当前站 404 为完成依据。最近一次双平台验证及尚未闭合的边界见 [持久发布验证记录](evidence/cloud-worker-2026-09-05.md)。

## 本机容器检查

构建镜像后可以运行独立检查：

```sh
docker build -t sedgeblog:local .
node tools/docker-smoke.mjs
```

脚本创建带唯一标签的测试容器和临时卷，验证健康检查、管理页、登录与保存、显式 `trusted-local` 模式的镜像打包构建、完整备份恢复及重启后的 SQLite 内容持久化，然后只清理本次测试资源。它不加载云密钥、不部署到云、不修改生产数据库。此检查只覆盖核心镜像，不能替代独立 runner 的隔离构建验收。默认测试当前主机架构；在目标服务器上仍需运行同样的检查。

参考：[Docker Compose secrets](https://docs.docker.com/compose/how-tos/use-secrets/)、[Node 官方镜像](https://hub.docker.com/_/node)、[Caddy reverse_proxy](https://caddyserver.com/docs/caddyfile/directives/reverse_proxy)。
