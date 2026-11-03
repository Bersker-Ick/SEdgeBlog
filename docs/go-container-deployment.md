# Go 容器运行

面向维护本地测试环境和部署配置的操作者。`compose.go.yml` 使用独立卷名；切换已有实例前，先按恢复流程准备数据副本。

新服务器可先用[浏览器安装入口](browser-installation.md)准备受管目录、镜像、执行器和上传工作盘，再在网页建号。下文保留手工部署及已有实例维护步骤；两种入口不要共用活动数据库或配置目录。

在线更新接管只支持安装工具生成且能匹配签名发行的实例；本页手工 Compose 不会自动纳管。需要日常在线更新时先阅读[启用条件](online-update-guide.md)，不要修改归属记录来绕过接管检查。

## 构建

生产镜像已经由 CNB 在每次推送时构建并推到制品库，服务器可以直接拉取，不必在这里构建，见[容器镜像](container-images.md)。下面的命令用于本机、离线环境或需要自己出镜像的场合。

```sh
docker build -f Dockerfile.core -t sedge-core:migration-v2 .
docker build -f Dockerfile.runner -t sedge-runner:migration-v2 .
docker build -f Dockerfile.executor -t sedge-executor:migration-v2 .
docker build -f Dockerfile.media -t sedge-media:migration-v2 .
docker build -f Dockerfile.media-legacy -t sedge-media-legacy:migration-v2 .
docker build -f Dockerfile.upload -t sedge-upload:migration-v2 .
```

保留被数据库中未完成任务或主题运行时引用的旧镜像。执行模板使用 `docker image inspect --format '{{.Id}}' IMAGE` 的完整摘要；更换标签不会改变已经冻结的任务。原生图片处理版本从 `docker run --rm --network=none sedge-media:migration-v2 --version` 读取，写入 `SEDGE_IMAGE_PROCESSOR_VERSION`。不同系统的 libvips 版本可能不同。

## 私有配置

手工部署时复制 `deploy/go/compose.env.example` 到私有目录，填写安装根目录、管理站 HTTPS 地址和 Docker socket 的宿主机组 ID；`SEDGE_ROOT` 之外不再有独立的路径变量，配置、数据、凭据、控制器状态、socket 与上传桥接都由它派生。复制 `resources.example.yaml` 为该目录下的 `resources.yaml`。配置目录、数据库和凭据必须允许容器 UID/GID `1000:1000` 访问；秘密文件只对所属用户可读，目录不要向其他用户开放。

面板托管路线不用手工做这一步：`tools/deploy/prepare-hosted.sh` 会从镜像自身推导出全部九份配置。下面的说明用于理解每个文件的作用，以及需要自己出镜像或排查时对照。

核心读取：

| 文件 | 内容 |
| --- | --- |
| `resources.yaml` | 实例资源预设和覆盖项 |
| `executors.json` | 控制器 Unix socket、token 文件路径、每类执行器摘要和字节限额 |
| `core-token.txt` | 至少 32 字符的随机 token，与本实例控制器配置一致 |
| `security-keyring.json` | 当前安全密钥及需要保留的历史解密密钥 |
| `targets.json` | 部署目标；尚未接入时使用 `[]` |

控制器读取单独挂载的文件：

| 文件 | 内容 |
| --- | --- |
| `runner-tokens.json` | `{ "实际 instance_id": "本实例 token" }` |
| `templates.json` | `build/render/media/inspect/upload` 的固定镜像与执行器摘要 |
| `disk-slots.json` | 已预置并限制容量和 inode 的上传工作盘列表；为空时不要注册 `upload` 模板 |
| `upload-policies.json` | 按实例授权的对象存储精确主机与端口列表 |

`disk-slots.json` 与 `upload` 模板必须同时成立或同时不成立：`resources.yaml` 里上传执行器声明了 disk pool，控制器启动时会为每个「有模板且用 disk pool」的 kind 找一个容量与 inode 都够的槽位，找不到就以 `executor upload: no verified disk slot fits its byte and inode ceilings` 退出。`prepare-hosted.sh` 因此在槽位为空时不写 `upload` 模板，并在发现旧模板里还留着 `upload` 时直接报错而不是让它启动失败。

`executors.example.json`、`templates.example.json` 展示单项格式，替换占位值后按实际启用的执行器扩展。`render/build` 使用 `Dockerfile.executor` 镜像；`media/inspect` 使用原生媒体镜像；`upload` 使用上传镜像。控制器不读取核心安全密钥、存储凭据或部署目标。上传通道与工作盘配置见 [上传执行器说明](go-runner-uploads.md)。工作盘在控制器内的路径要通过本地 Compose override 显式挂载，`hostPath` 则填写 Docker daemon 看到的同一文件系统路径。

核心首次建号使用 `sedge setup --username=ADMIN --password-file=/run/config/initial-password.txt`。密码文件通过只读挂载提供，成功后移除。已有管理员的数据库会拒绝重复初始化。这个命令必须在**核心启动之前**执行：`serve` 全程持 `blog.sqlite.core.lock`（`LOCK_EX`），核心起来之后 `setup` 会被拒（`another core or CLI owns this database`）。控制器 token 映射使用数据库 `ops_settings.instance_id`；读取停止状态的数据副本，避免直接复制活动 SQLite 文件。

取得资源修订：

```sh
docker run --rm --network=none \
  -v "$SEDGE_ROOT/config:/run/config:ro" \
  sedge-runner:migration-v2 --config=/run/config/resources.yaml --check
```

将输出的 `resourceRevision` 写入每个核心执行器绑定。修改资源设置后，重新校验并同步修订。Compose 中 core/controller 的内存硬限制应与同一资源文件一致；Go 软目标必须低于核心硬限制。

## 启动与停止

在 Docker daemon 所在的 Linux 主机上，预置 UID/GID `1000:1000` 可写的专用目录。编排里这个位置固定为 `$SEDGE_ROOT/bridges`（由 `SEDGE_ROOT` 派生，不再有独立变量），它必须位于 Docker data-root 之外；不能使用 `/var/lib/docker/volumes/.../_data`，Docker 会拒绝这里的 `rprivate` 绑定。Compose 将同一目录挂载至控制器 `/upload-bridges`，执行器再使用 daemon 可见的原路径。

Docker Desktop 的 daemon 位于 Linux 虚拟机中，桥接目录也必须在该 Linux 环境内准备；macOS 文件共享中的 Unix socket 不能代替此目录。具体步骤见 [上传执行器说明](go-runner-uploads.md)。

```sh
docker compose --env-file .local/deploy-go/compose.env -f compose.go.yml config -q
docker compose --env-file .local/deploy-go/compose.env -f compose.go.yml up -d
```

交给 1Panel 一类面板的「编排」托管时改用 [`deploy/go/compose.hosted.yml`](../deploy/go/compose.hosted.yml)：它与本文件只差「删掉 `build:`」，镜像同样来自 CNB 制品库。配置由 `tools/deploy/prepare-hosted.sh` 一次生成，启动后 `tools/deploy/verify-hosted.sh` 自检；两种入口共用同一个项目名与数据布局，但不要同时操作同一套容器或同一份配置目录，步骤见[容器镜像](container-images.md#用-1panel-编排托管)。

核心端口只绑定宿主机回环地址，管理站通过 HTTPS 反向代理访问。核心与控制器共享 Unix socket，Docker socket 只挂载到控制器。控制器没有 HTTP 端口，它只在 `/runner-socket` 里提供 Unix socket；该 socket 在控制器取得排他状态锁并读完全部配置后才创建，因此 Compose 用 `test -S` 作为控制器的健康检查，并让核心以 `condition: service_healthy` 等待它。核心镜像自带 `HEALTHCHECK`，用一次 bash `/dev/tcp` 请求探测自身的 `/health`。控制器重启后如果核心已经启动，核心会在重连后继续工作；控制器健康检查不通过本身不会触发重启。

使用 `docker compose ... stop` 正常停止。异常断电后若控制器报告 socket 已存在，先确认整个控制器服务已停止且没有其他进程持有该卷，再删除该服务遗留的 `controller.sock` 后启动；不要直接删除整个状态目录。任务记录和资源租约保存在控制器状态卷中。

默认配置不提供扫描能力，也不装载病毒库。启用扫描时另建 `Dockerfile.media` 的 `scan` target、提供固定数据库构建上下文、登记摘要，并在控制器增加 `--scan-capability`；后台扫描策略和执行器能力分别配置。旧版本已冻结的强制扫描要求仍会保留。完整的构建命令、签名库更新周期以及库过期时附件的实际处理见[附件扫描与病毒库](media-management.md#附件扫描与病毒库)。

## 回退到 Node 核心

回退使用本次 Go 迁移配套、包含附件拒绝隔离检查的 Node 兼容修订重新构建的镜像，并记录该提交和镜像摘要。先停止 Go 核心及控制器、保存数据库与素材备份，再按回退流程独占使用数据库；两个核心不能同时处理任务。

历史 Node 镜像不认识 Go 补扫策略，可能仅按版本 `ready` 状态继续发布已被补扫拒绝的附件，因此不能直接作为安全回退镜像。若手头只有历史镜像，应保持外发与素材下载关闭，直到替换为上述兼容镜像。兼容 Node 会保留 `rejected` 隔离，阻止新冻结、发布与素材下载；不会撤回已在站点或 CDN 上交付的字节。Go 独立补扫和所有者关闭扫描后的显式重试操作，仍需使用 Go 核心处理。

## 信任边界：控制器与 Docker socket

`compose.go.yml` 只把 `/var/run/docker.sock` 挂给控制器，核心不挂载它，核心镜像内也不存在该文件。能访问 Docker socket 等同于拥有宿主 root 权限，这是本部署的既定权衡，不是可以靠配置消除的缺陷：控制器必须用 Docker API 启动一次性执行器容器，除此之外没有替代通道。把它当作权衡记录，而不是当作已经解决的问题。

已采取的限制：

- 只有控制器挂载 socket，并额外 `group_add` Docker socket 的宿主 GID（`SEDGE_DOCKER_GID`），以便非 root 进程访问；控制器本身仍以 `1000:1000` 运行。
- 控制器与核心都是 `cap_drop: [ALL]`、`security_opt: [no-new-privileges:true]`、`read_only: true`、非 root、带内存/CPU/PID 硬上限。
- 控制器不读取核心安全密钥环、存储凭据或部署目标；这些只挂给核心。控制器只读自己的令牌、模板、资源、工作盘与上传策略文件。
- 控制器镜像只有 `sedge-runner`、静态 Docker CLI 和 CA 证书，没有 shell 工具链、Node 或编译器。
- 核心只能通过 `runner_socket` 卷里的 Unix socket 调用控制器，不能直接访问 Docker API；核心与控制器共用 `1000:1000`，因此 socket 权限是 `0600` 而非组可写。
- 执行器容器按 `templates.json` 中冻结的镜像摘要启动，不带宿主目录挂载、秘密或 Docker socket。

剩余风险与可选项：

- 控制器或其镜像被攻破时，攻击者可以用该 socket 启动特权容器并接管宿主。要进一步收窄，可以在控制器前面放一个只放行必要 API 路径与动作的 socket 代理；这会引入新的组件和新的失败模式，本方案目前不包含它。
- 宿主上任何能读写该 socket 的账号同样拥有该权限；请按常规管理 Docker 宿主成员。
- 冻结的执行器镜像是已交付字节的信任根。更换模板摘要会作废数据库中未完成任务的既有绑定，需按上文“构建”一节安排重建窗口。

## 本地验证

```sh
python3 tests/go-containers-smoke.py --report .local/go-container-smoke.json
python3 tests/media-executor-smoke.py --build-scan
```

第一条命令创建独立临时数据库、实例 token、控制器 socket 卷和容器，结束后按本次创建的名称清理。第二条使用合成病毒签名检验扫描流程；部署用病毒库由操作者另外准备。

## 交付链验收

```sh
python3 tests/go-production-stack.py --i-understand-this-is-synthetic \
  --report .local/go-production-stack.json
```

`tests/go-containers-smoke.py` 用 `docker run` 单独验证容器内容，不经过 `compose.go.yml`。上面的命令补上这一层：它按 Compose 期望的标签真实构建 `Dockerfile.core`、`Dockerfile.runner`、`Dockerfile.media` 和 `Dockerfile.executor`，生成一份合成的私有配置目录，把 `compose.go.yml` 整套拉起，走完一个任务，再验证中断恢复。它只使用合成数据，`targets.json` 固定为 `[]`、`upload-policies.json` 固定为空，因此不会联系任何真实 Bucket、域名或邮箱；不传 `--i-understand-this-is-synthetic` 会直接拒绝运行。脚本不读取 `.env`、`.local/cloud.env` 和 `资料/`，结束时始终执行 `compose down -v --remove-orphans` 并删除临时目录，可重复执行。

必须在 Docker daemon 所在的 Linux 主机（或能绑定挂载该目录的 daemon）上运行；bind 挂载不可用时脚本会明确失败而不是跳过。CI 的 `go-production-stack` 作业在 `ubuntu-24.04` 上执行同一条命令，作业超时 90 分钟（脚本对每个镜像构建和构建任务各有自己的超时上限，作业预算必须大于其最坏情况之和），并把 JSON 报告作为制品上传。

各步骤证明的内容：

| 步骤 | 证明 |
| --- | --- |
| 构建与摘要 | 四个生产镜像真实构建成功，报告记录 `Id`、平台、体积与 `SEDGE_IMAGE_PROCESSOR_VERSION`；主题运行时摘要从冻结的构建镜像 `--describe` 读取，不自行编造 |
| 合成私有配置 | 补齐核心与控制器实际读取的每一个文件：资源、目标、密钥环、实例 token、执行器绑定、模板、磁盘槽与上传策略，并从控制器解析出核心必须冻结的 `resourceRevision` |
| 首次建号 | `sedge setup` 通过 Compose 服务定义本身执行，随后删除初始密码文件 |
| 启动与就绪 | `compose up -d --no-build` 使用本次构建的镜像；`/health` 返回 ok 后继续 |
| 启动期主题校验 | 内置主题包在核心开放 HTTP 之前就以冻结的 `build` 任务经过控制器执行完毕 |
| 安全边界 | 核心没有 Docker socket 且容器内也不存在该文件；只有控制器挂载它并能访问 daemon；两个服务均以 `1000:1000`、只读根、`cap_drop ALL`、`no-new-privileges` 与内存/CPU/PID 硬限运行；核心端口只绑定回环；`/run/config` 为只读 bind；核心镜像内没有 Node、ffmpeg、libvips、ClamAV 或 Docker CLI，编译后的管理端 SPA 正常提供 |
| 端到端任务 | 建号、登录、创建合成草稿；`POST /api/admin/preview` 触发真实 `render` 任务，核心上传输入、提交冻结摘要、等待容器、校验输出校验和；再以零发布目标排队一次发布，release worker 真实产出静态站点产物且不产生任何部署记录 |
| 中断恢复 | 同时重启控制器与核心后，控制器收据集合不变、attempt 与 fence 未推进、执行器容器未被重建、数据库只有一条已确认的任务行；会话、账号与两篇合成草稿保留，执行 epoch 不轮换；重启后未登录读为 401、错误 CSRF 写入为 403、登出使会话失效 |
| 陈旧租约 | 以核心同样的方式连控制器 socket：先让该已收口任务的 fence 前进一格，再以旧 fence 提交 acknowledge、cancel 和重放，三者均被 `409 STALE_FENCE` 拒绝；改写输入摘要被 `409 EXECUTION_CONFLICT` 拒绝；完全相同的重放返回原收据，当前租约仍可提交；缺少实例 token 的读取为 401 |
| 清理 | 无论成败都断言没有残留容器、卷、网络，临时配置目录已删除，报告中的发布目标与部署记录为空 |

报告的 `notExecuted` 与 `boundaries` 是必须一起读的部分。以下内容仍只在目标机器上验证，不在本命令的覆盖范围内：

- 上传执行器（`Dockerfile.upload`）未构建，`upload-policies.json` 为空，因此上传任务与随站发布未执行；它们需要真实对象存储和按实例授权的 `host:port` 白名单。
- `compose.go.yml` 只提供回环 HTTP，脚本在没有 TLS 终止的情况下重放 `Secure` 会话 Cookie。公网 HTTPS 管理端地址、反向代理和通行密钥 RP ID 需要在目标主机核对。
- 上传桥接目录按文档要求位于 Docker data-root 之外，但本次没有上传任务经过它，桥接盘容量与 inode 限制未测量。
- 临时配置目录内的文件为全局可读，因为 uid 1000 无法在所有开发主机上拥有它们；正式部署的属主与 `0600` 秘密文件权限仍需按上文“私有配置”一节在 Linux 主机上核对。
- 浏览器安装入口、资源预设 `doctor` 的整机额度核对、媒体扫描数据库和 `2/4/8/16 GiB` 档位测量均不在此命令内。
