# SEdgeBlog 开发交接

文档维护：2026-11-23。最近实现状态见下文（按时间倒序）；根计划与进度已精简，旧过程保留在 `docs/archive/`。检查结果见[进度](../progress.md)。本机进程和端口为各轮记录，继续操作前必须重新核对。

## Windows 本机构建器（2026-11-29）

当前阶段：**P0–P5 完成，P6a 部分完成（服务端全链路已验，2 GiB 峰值与真实 Windows 构建未做），P6b 未做**。基线 `b248dc4/main`（fork 远端 `origin`），任务书 `prompt-windows-builder.md`。

- 已合并：P0 设计与契约、P1 设备配对/令牌、P2 任务队列与产物复验、P3 构建位置与 `awaiting_builder`、P4 `apps/builder` 客户端、P5 后台页面与发布记录 `builtBy`、P6a 的设备通道端到端测试。
- 下一步（按优先级）：① 在 2 GiB 目标机或 `--memory=2g` 容器里跑一次完整发布并记录核心峰值；② 在允许符号链接的 Windows 主机上真跑一次 `sedge-builder run`；③ 决定是否做 P6b 分发包与自更新；④ 若要做预览接入，需先冻结新的契约。
- 未闭合风险：**CI 结论未回填**（本机无 CNB 登录凭据，`ci:status` 读不到 token；七次推送均成功但流水线是否通过没有证据）；没有真实设备→服务器的端到端发布证据；`runtimeDigest` 跨平台一致性只由 `doctor` 的前提项覆盖，没有跨机器构建产物对照；主题预览不接入；`build.Retry` 不支持 builder 任务；严格模式（`trusted-local`）只写进设计文档；窄屏/键盘可达的人工核对留给 `browser-e2e`。

## Go 依赖升级（2026-11-23）

基线 `c58d6ca/main`。Go 工具链保持 1.27.4，只升依赖：18 项直接依赖到当前版本，`govips` 2.20、`sigstore` 1.11.4、`aws-sdk-go-v2` 1.48（`credentials` 1.21.3、`s3` 1.116）、`mcp go-sdk` 1.8、`cbor` 2.10、`blake3` 1.5.3，以及六个 `x/*`。`go get -u=patch` 实际按 major 升级，连带把 `gobuffalo/pop/v6` 换成了 `ory/pop/v6`；`sigstore` 1.11.4 引入 `go-jose/v4` 4.1.9，但 `fosite` 仍依赖 v3。

本机验证：`go build`/`vet`/`test -race`、`test:go:native`（新装 ffmpeg 9.0.2）、`govulncheck`（0 条可达）、`verify:go`（HTTP 差分 36 例、接管演练 3 阶段）、`test_updater.py` 全通过。**最终以 `go-core` 为准**：本机 libvips 8.18.7 与 CI 的 8.14 走不同条件编译分支。许可清单 101 → 102 个模块。

## 安全依赖升级（2026-11-23）

基线 `c4da6a1/main`。Go 无需改动——1.27.4 已是官方最高稳定版，与本机工具链、`go.mod`、六个 Dockerfile 摘要一致。实际修的是 npm 依赖：hono 4.13.14 → 4.13.20（CVE-2026-126358，RegExpRouter 在编码行终止符路径上跳过通配中间件，直指 `/api/*` 鉴权）、`@hono/node-server` → 2.1.11、astro 7.4.4 → 7.4.13（GHSA-mh32-jxcr-mh9f 标签名属性注入）、fast-xml-parser → 5.12.1。`npm audit` 从 4 条到 0。新增 `tests/hono-wildcard-middleware.test.ts`，在 4.13.14 上会红。

`.cnb.yml` 的审计注释已按当前公告重写：原文把 4 条 hono 公告记成了 KaTeX 的 4 条 low，数字对上但内容相反。

本机补装 Node 24.22.3、pkg-config 与 libvips 8.18.7，`go vet ./...` 与 `govulncheck` 可本地跑（后者 0 条符号可达，`go-jose/v3` 三条属于导入但不可达）；`test:go:native` 仍缺 ffmpeg，以 CI 为准。分阶段方案与未执行的 B–E 批次见[工具链升级方案](toolchain-upgrade-plan.md)。

## 旧站体验补齐（2026-11-23）

基线 `a41da5d/main`，四个提交推送至 GitHub 与 CNB，CI 11 条流水线全绿。方案与缺口清单见[旧站体验补齐方案](parity-upgrade-plan.md)，逐批说明见[进度](../progress.md)。

- **批次 1–3（阅读体验）**：列表与详情元信息、热度（`views/10 + likes*2 + comments*3 + 24`，与旧站逐位一致）、面包屑、上下篇、四渠道分享与 Canvas 海报（1080×1440，封面跨域自动降级）、页脚访客汇总与建站天数、`SiteSettings.adminUrl` 登录入口。主题选项新增列表指标与分享渠道，SDK 补 `Metrics`、`Breadcrumb`、`ShareBar`。
- **批次 4（搜索与留言）**：Pagefind 索引覆盖瞬间、相册与友链，结果带内容类型徽标；集合列表页不再重复索引同一批正文。评论框提供 24 个表情，插入光标处、Esc 收起并回焦。
- **批次 5（搜索推送）**：发布全部目标成功后，把本次新增与变更的地址推给百度、IndexNow 与 Google。Google 默认关闭并标注「不保证收录」，单次最多 5 条；凭据在 `/credentials/search`，不进数据库、备份与日志。入队是部署提交后的进程内回调，另有每 5 分钟一次的对账扫描补漏，窗口 7 天、每轮 5 条。
- **批次 6（迁移工具）**：导入器支持独立页面、友链与瞬间（清单输出 `kind`，Go 与 TS 两版同步）；`legacy_stats` 存旧站汇总计数并在读取时相加，`sedge content import-stats` 默认 dry-run、`--clear` 可撤销；`npm run media:recheck` 输出旧媒体的「状态 → 建议动作」。
- **批次 7（预留）**：`PublicComment` 增加可选 `provider`/`subject`（客户端提交会被契约丢弃，公开载荷不带），联系表单只落[设计草案](contact-form-design.md)。

当前边界：Go 1.27.4，Go schema v15；Node 兼容核心不实现搜索推送，`sedge content import-stats` 也是 Go CLI；回退期间发布不推送、没法写计数基线。但 `snapshot()` 两侧都读 `legacy_stats`，已经写入的基线不会因为回退归零。真实数据迁移、域名切换与旧站下线仍未执行；第三方登录与联系表单只预留契约字段。

## CI 死链修复（2026-10-29）

基线 `a0b58a2/main`，工作区干净。2026-09-27 之后 `main` 的 `Validate` 连续失败，原因不是运行器：`ci.yml` 中 `browser-e2e`（原第 150 行）与 `confidentiality-output`（原第 183 行）的 `actions/checkout` 写成了 `d23441a48e516b6b34aea4fa41551a30e30af803`，第 16 位应为 `c`；GitHub API 返回 `422 No commit found for SHA`，`refs/tags/v6` 指向 `d23441a48e516b6c34aea4fa41551a30e30af803`。两处已修，27 个固定版本全部校验可解析。

此前账本、changelog 与报告副本记的「运行器侧动作解析失败」已按事实更正，互换位置实验的解读也一并纠正：它只说明失败跟随作业定义，而这两个作业定义自身就写错了 SHA。P2-08（六个作业 checkout SHA 一致）改记为成立。

本轮未触发 CI：GitHub Actions 配额已用尽（站长 2026-10-29 告知）。本机用 fnm 临时安装 Node 24.22.2（未改默认版本）并 `npm ci` 后跑了部分 `verify`：仓库/私有/历史/AI 检查、`check`、`lint`、`check:themes`、`check:format`、后台构建与分包预算通过；`npm test` 497 项中 474 通过、22 失败、1 跳过，失败项逐条核对后均为 Windows 环境限制（无符号链接权限导致站点与主题构建失败、无 POSIX 权限位、缺 ClamAV、文件锁 `EBUSY`/`fsync` EPERM），不是代码缺陷；`build -w @sedge/site` 同样因符号链接权限无法在本机完成。A 组「Go 多容器交付链」「真实浏览器关键旅程」仍为未关闭，恢复配额后重跑回填；不要把「未运行」当作「失败」或「通过」。

同轮修掉两处只影响 Windows 的可移植性缺陷：`integrations/ai/tools/check-bundle.py` 的摘要键改用 `as_posix()`（原写法在 Windows 生成反斜杠键，`check:ai` 误报摘要变化），`apps/server/src/assets.ts` 与 `local-media-routes.ts` 的根目录判界改用 `path.sep`（原写法把合法素材路径误判越界）。Linux 行为与入库摘要不变。本轮未改用户数据、云资源或发布标签。

## 逐级安全修复（2026-09-25）

基于 `f2fba56/main` 开始处理审查报告中的高优先级问题，当前工作区包含未提交修改：H-01 恢复码会话敏感路由 step-up、H-02 Go 恢复执行 epoch fencing、H-03 更新 nonce 清理/容量与 Gateway 超时、H-04 Wrangler 依赖升级、M-01 扩展 worker lease fencing、M-02 停用更新来源隔离、M-03/M-04 anti-rollback 与 catalog 撤销刷新、M-05 updater worker 状态/锁释放竞态、M-06 Cloudflare/EdgeOne 发布身份绑定、M-07 产物/响应/分页边界、M-08 来源停用/恢复与 retry fencing、M-09 持久化分类 quarantine、M-10 来源 apply 提交窗口恢复。Node/Go 定向回归、完整 `verify`、`verify:go`、npm audit、仓库/私有检查均已通过。详细变更见[CHANGELOG](../CHANGELOG.md)，未创建提交、发布标签、镜像或生产变更。

## 最新实施：系统与主题在线更新（2026-09-08）

实现 `4147f05` 已推送私有 main，[Validate 34235905966](https://github.com/Sorkai/SEdgeBlog/actions/runs/34235905966) 三个任务通过。基础 CI 429 通过/1 项媒体工具环境跳过，本机 430 项无跳过。基线 `22e3076`，本轮实现可信源与签名验证、固定五类 OCI 镜像、独立宿主更新器/只读进度网关、安装接管、候选检查点迁移与恢复、后台系统/来源/主题更新、受限 AI 操作及 `sedge-update`。当前共 78 项共享能力、10 个技能。操作入口为[在线更新指南](online-update-guide.md)，接口与归属见[实施契约](online-update-implementation-contract.md)，真实业务结果见[集成验收](evidence/online-update-2026-09-08.md)、[宿主恢复证据](evidence/online-update-host-2026-09-08.md)及[来源证据](evidence/online-update-feed-2026-09-08.md)。

本地基础、Go race/差分/接管、native、双架构五类镜像及 updater 构建检查通过。隔离 Linux/arm64 实际通过系统升级、提交前自动回滚、兼容程序回退、提交确认持续丢失后 SIGKILL 恢复、新写入保留、停机 CLI 进度、主题升级预览与历史构建；移动端和核心停机静态阅读完成浏览器检查。最终合成实例在 rc.4，实际恢复使用最终 arm64 updater，详见证据。AMD64 使用本机模拟架构运行，尚不代表原生目标机器全矩阵。

本轮镜像来自含未提交修改的开发源，版本内嵌基线提交仅作验收身份，不能作正式可复现发行。正式 GitHub/GHCR 私有/公开下载、生产签名根与轮换、境内目标服务器、完整 systemd 自升级及其余故障组合仍按[发布准备](release-readiness.md)单独闭合。未创建 Release、推送镜像、公开仓库、安装全局 skill 或切换生产。CI 与本地测试分别记录于进度。

本机 `.local/online-update-review/`、`.local/online-update-ui/` 和 `.local/updater-release-receipt-final/` 保存日志与私有 fixture；Docker 容器 `sedge-update-e2e-dind` 是本轮合成实例，根目录 `/opt/sedge-update-test`。更新器 root 服务与 UID 1001 网关分离；不得把测试根或合成数据库配置到生产。维护现存实例前先核对进程、世代、来源修订及凭据有效期。不要删除旧检查点、builder 和仍有引用的下载缓存。

## 设计来源

在线更新与 AI 的实施前计划、假设及进度已保留在[历史计划](archive/task_plan-2026-09-08.md)、[历史发现](archive/findings-2026-09-08.md)和[历史进度](archive/progress-2026-09-08.md)。技术设计继续保留，当前使用与准确字段以操作指南、实施契约和共享模型为准。

## 最新实施：AI 操作能力与 skills（2026-09-07）

基线 `db45e83`，用户授权开发设计 A–D。实现 `91f9deb` 已推送私有 main；[Validate 34179816786](https://github.com/Sorkai/SEdgeBlog/actions/runs/34179816786) 三项通过。CI Node 420 通过/1 项媒体工具环境跳过，本机 421 无跳过；详情见证据。该轮实现 63 项共享能力（在线更新后共 78 项）、PAT/OAuth、HTTP/MCP/CLI、后台连接/本人批准、候选发布、诊断与管理接口，以及九个可分发 skills（在线更新后共十个）。操作见[管理员指南](ai-operations-guide.md)和[客户端配置](../integrations/ai/README.md)；验证与保留边界见[本轮证据](evidence/ai-operations-2026-09-07.md)。原[设计](ai-operations-design.md)与[研究](ai-operations-research.md)保留实施依据，不能把其中建议端点当成当前额外入口。

`npm run verify`、`verify:go`、native、真实候选 Docker、核心容器和实际 Codex 写作送审已通过。Claude Code 无可用客户端/登录环境，双客户端验收尚未闭合；九技能实际模型执行目前覆盖 connect/write，其他有边界场景与领域回归。不要将协议通过或静态技能检查描述成第二客户端实测。

新增接口只在 Go 核心中提供，Node 保留兼容/恢复并在恢复时撤销 Go 机器凭据。OAuth 需要明确 issuer/resource 和预注册 clients 文件，安装器不会替操作者配置外部客户端。机器身份不能进入旧 Cookie 管理路由或替本人批准。异步工作持久绑定原 grant/operation，撤权与恢复后不得继续旧写入。

新发布候选在批准后复用原物理产物；旧主题预览发布仍从冻结主题与内容创建新构建。输入、世代、媒体、目标与权限变化均须重新检查。外部动作中断保留 unknown/executing 并查询领域回执，不能以换操作号重试制造重复写入。

本轮使用 `.local/ai-operations/` 独立合成环境，当前验证日志、技能 ZIP、候选输出和私有凭据均不入库。后续先核对所属进程再复用；不能把本地测试库接入真实发布配置。没有生产导入、云发布、域名切换、发布标签或全局 skills 安装。

以下为 2026-09-06 仓库整理与 Node 环境历史交接。私有仓库 `Sorkai/SEdgeBlog`，当前协作分支 `main`。本轮整理仓库、忽略规则、文档入口和协作指南，执行结果见[仓库整理验证](evidence/repository-preparation-2026-09-06.md)及 [progress.md](../progress.md)。发布顺序和未闭合条件统一见[发布准备](release-readiness.md)，开发命令见[协作指南](../CONTRIBUTING.md)。

2026-09-06 一轮业务代码审查完成本地修复、393 项回归、核心容器和隔离构建恢复，见[全项目本地审查](evidence/full-review-2026-09-06.md)。更早记录保留在[证据目录](evidence/)和[历史进度](archive/progress-2026-09-06.md)。生产核心、域名、DNS 和旧 Halo 服务未据本轮操作切换；线上业务验收仍需单独执行。

## 当前可使用的部分

本节保留此前 Node 版本与真实本机内容的运行交接；Go 迁移实现和隔离验收见文末“Go 迁移实施交接”。两套数据与进程必须分别核对，禁止同实例双写。

静态前台包含文章、独立页面、归档、分类标签、搜索、RSS、亮暗、目录、代码复制、图片查看和分享。Markdown 与旧 HTML 共用渲染器，公式和代码高亮在构建时完成。后台提供登录、草稿修订、预览、图片上传插入、评论审核回复、发布记录、外观配置和完整备份下载。

SQLite 使用 WAL 与 FULL。发布冻结选定修订；草稿和私有评论信息不进入公开文件。持久 worker 分别处理两个目标，未知结果先核对；回滚建立新代次，撤回禁止恢复包含撤回内容的历史包。双平台实际发布验证见 [云端验收记录](evidence/cloud-worker-2026-09-05.md)。

主题系统提供 Paper、Column 与 Dream、独立 Astro 开发起步包、稳定 SDK、后台 ZIP 安装、配置修订、私有整站预览和主题恢复。发布冻结主题包、配置及构建环境；普通内容发布沿用最近明确发布的外观，不把仅保存的配置草稿带上线。历史外观恢复只改变外观草稿，需重新预览后发布。使用与部署见 [主题开发](theme-development.md)、[主题构建器](theme-builder.md)，本轮证据见 [主题验收记录](evidence/theme-system-2026-09-05.md)。

内容与主题扩展新增友链、瞬间、相册、RSS 动态、AI 摘要、确认式邮件订阅、音乐、连续导航和 PWA，以及嵌套配置、作者/语言关联、分类层级与聚合数据。七项业务扩展默认停用，需在后台按需启用并发布。外部 AI/SMTP 账户尚待配置。范围与操作见[扩展运维](extensions-operations.md)，分层证据及边界见[扩展验收](evidence/extensions-2026-09-05.md)。

本机已读取 34 份导出并保留原件，30 份公开文章加新留言页用于本地阅读预览，另 4 份继续私有。导入后的数据库没有合成评论，界面测试产生的临时草稿已清理。全量媒体与差量说明见 [迁移操作](migration.md)。

新增自动保存与跨标签页恢复、版本对照、SEO、内容批量整理；图片粘贴/多选/拖拽上传、失败恢复、媒体搜索分组与引用；定时发布、账号会话、计划备份和站内告警、反垃圾及读者自选回复通知。操作见[写作维护](writing-operations.md)、[媒体管理](media-management.md)和[私有备份配置](operations-configuration.md)。独立私有备份桶和 SMTP 尚未配置；不要将图片桶用作备份桶。

多存储支持 owner/admin 管理 OSS/COS/S3/本地策略、角色及素材类型范围、默认位置和连接测试。上传及重试固定绑定修订，转存生成新版本，文章不会自动换地址。本地发布只打包被引用的处理后文件；正文预览的图片通过鉴权读取后转为受预算限制的 data URL，副本不写入正文。正文沙箱中的本地音视频提供素材详情播放入口，完整站点预览和静态站点仍用原生媒体元素。

存储凭据文件与 keyring 独立于 `/data` 和整站备份；恢复禁用外部写入策略并清除 S3 能力回执，保留待清理探针信息。发布容量报告在任何目标上传前生成，硬超限阻断全部目标，警告需确认当前产物指纹；内容、目标、限制或确认者权限变更会使旧确认失效。COS/AWS 实云验收仍缺专用配置，不能用本地 TLS 协议测试代替；OSS 源站测试通过但现有公开媒体域对本次探针 HEAD 返回404，未修改桶和 CDN 配置。

## 本机入口与私有文件

以下为上轮交接保留的本机路径、端口与镜像快照，本轮整理没有重启这些服务。继续操作前核对实际进程、健康状态、配置和镜像身份。

- 前台预览：`http://localhost:4327/` 保留原外观；Dream 1.1.0 本地阅读预览 `http://localhost:4382/`（4381保留旧版），包含本机 31 条公开内容，没有上传到生产域名。
- 后台：`http://localhost:3000/admin/`。用户名 `admin`，密码只保存在 `.local/admin-password`；访问说明在 `.local/admin-access.md`。
- 本机服务配置：`.local/dev.env` 包含 OSS 配置和本机允许来源，目标文件 `.local/local-only-targets.json` 为空数组。核心 worker 可构建本地发布，不会向云端上传这些真实文章。启动命令：`SEDGE_ENV_FILE=.local/dev.env npm run dev`。
- 主题入口：`http://localhost:3000/admin/themes`。Paper/Column 1.1.0/1.1.1 与 Dream 1.0.0/1.1.0 已安装；Dream 1.1.0 已保存现站摄影封面与备案配置，原主题选择与发布配置保留。构建环境升级后，请选择支持扩展的版本、重新预览并发布外观，再发布新增内容；4 篇未发表内容仍保持私有。
- 本机独立 runner：`http://127.0.0.1:4371`，秘密配置 `.local/theme-runner.env`，启动命令 `node --env-file=.local/theme-runner.env --import tsx tools/theme-runner.ts serve`。Docker Desktop 需运行，核心与 runner 各保留一个进程。预览使用每任务独立的 `http://{id}.localhost:4340` 主机。
- 当前 builder 为 `sedgeblog-theme-builder:review-20260906`，配置内使用固定 image ID，环境摘要 `bc0125fc7da4a314c7f3ce63659c9a17954148b747bffbd4d1666703db492308`，Linux/arm64、Node 24.20.0。新镜像已实际检查身份并保存到 `.local/theme-runtimes/<runtimeDigest>/`；变更运行时源码或锁文件后须重新构建，旧镜像仍保留用于旧发布恢复。本轮核心镜像 `sedgeblog:review-20260906` 已完成非root、只读根、认证、重启与恢复验收；本机 Node 核心3000与runner4371已更新。镜像固定 ID 见全项目审查证据。
- 独立主题起步包 `.local/exports/sedge-theme-starter-extensions-20260906.tgz` 已在仓库外完成安装、开发热更新、检查和打包。可用 `npm run theme:bootstrap -- <输出文件>` 重新生成。
- 数据库和冻结产物：`.local/data/`。`.local/preview-bundle.json` 是本地预览输入。
- 云测试项目配置：`.local/targets.json`，密钥：`.local/cloud.env`。不要把这份目标配置直接连到真实文章数据库后启动自动发布。
- OSS 原始配置和文章导出：`资料/补充/`，不进入 Git、镜像、静态站点。
- 隔离互动、媒体和恢复测试数据在 `.local/fixture-api/`，合成双云流程在 `.local/cloud-worker-proof/`，主题联调与恢复证据在 `.local/theme-final-e2e/`，都不是生产迁移结果。扩展隔离证据在 `.local/extensions-e2e/`；验收临时服务在交付前停止，保留常用 3000、4327、4371 和 Dream 阅读预览 4381/4382。

重新打开项目后按 [README](../README.md) 启动核心。现有预览端口不保证仍有进程；静态宿主手工构建步骤见[站点开发说明](../apps/site/README.md)。v2 快照必须提供匹配其主题 ID/版本的 `SEDGE_THEME_DIR`，不要将开发直构目录视为已完成随站媒体组装和容量校验的发布包。正式主题预览通过后台和独立 runner 生成。

本地预览包是固定快照；后台新保存内容需重新选择发布并构建，已有预览目录不会仅因保存草稿而变化。

## 部署前仍需所有者决定

1. 腾讯云服务器的实际 SSH 入口、部署目录及可用管理/API 域名。Docker 在本机已演练，尚未在该服务器部署。
2. 正式前台域名、双平台流量安排、HTTPS、允许来源和生产切换时间。新建项目仅用于测试，旧站继续运行。
3. 原站停止写入后的最终导出，以及 4 份私有内容的去向。旧评论没有可用导出，本轮不伪造历史评论。
4. 72 个原来源失败的媒体链接如何恢复；不经确认批量换域名或向旧图床上传。
5. EdgeOne 可长期公开访问的域名和历史副本清理方式。其临时域需要访问凭据并可能注入平台提示脚本，不能作为正式公开入口。
6. 每日备份和异地保存位置、保留周期、磁盘告警。当前支持计划与手动完整备份、私有 OSS 异地保存和恢复；实际私有桶尚待配置，同盘备份不覆盖磁盘故障。主题镜像单独保存一次，再与数据归档一起异地保留；完整数据包内的环境描述不等于镜像 tar。
7. 测试结束后按原计划轮换已提供的云密钥，并为正式部署配置最小所需权限；私有文件中的旧值不会自动轮换。

Cloudflare 的历史部署即使在删除 API 中已不存在，旧 CDN 地址也可能继续可读；系统保持清理待核对。EdgeOne 历史删除暂需控制台处理。两者都不能据当前首页已替换推断全部历史内容已撤回。

## 验证与维护

```sh
npm ci
npm run check
npm test
npm run build -w @sedge/admin
docker build -t sedgeblog:local .
node tools/docker-smoke.mjs
npm run theme -- check themes/paper
npm run theme -- check themes/column
npm run theme -- check themes/dream
```

GitHub Actions 运行类型检查、全量回归、管理端构建，以及独立的核心 Docker 构建/smoke，不持有云发布密钥。核心 Docker smoke 明确使用 `trusted-local` 验证镜像打包，主题容器隔离、真实 runner 构建与备份重建另有本机实测。Linux 生产部署使用独立宿主 runner 与 `compose.theme-runner.yaml`，仍需在目标服务器验证用户权限、Unix socket 和 TLS；macOS Docker Desktop 不能直接通过目录挂载连接宿主 Unix socket，本机核心使用回环 HTTP。Docker 操作、HTTPS 配置与归档恢复详见 [运行维护](operations.md)。依赖许可和固定版本见 [第三方来源](../THIRD_PARTY_NOTICES.md)。

任何继续开发先核对 Git 分支与未提交改动，保护私有输入。不要重置数据库、覆盖原稿、强推、切换 DNS、删除原站、修改 OSS Bucket 策略，或将合成 fixture 当成历史数据导入。

## 五项进阶能力（已实施）

登录安全、素材处理、双模式编辑、原生统计和投稿审核已实现。共享接口见[实施契约](advanced-implementation-contract.md)，设计背景保留在[设计总览](advanced-capabilities-design.md)、[实施规格](advanced-capabilities-spec.md)和[选型研究](advanced-capabilities-research.md)。实际行为与验证边界以代码、操作指南和本轮验收为准。

主库迁移前后35条内容、31条选定修订、0评论保留，原账号成为所有者并已重新登录。统计默认关闭；没有为用户真实账号登记TOTP或通行密钥。独立认证密钥环位于 `.local/keys/security-keyring.json`，不在数据备份内，必须单独安全保管；恢复后的认证解锁步骤见[安全运维](security-operations.md)。本机认证来源和RP仅适用于localhost，正式域名须另行配置。

素材使用受保护原件与不可变派生版本，操作和扫描配置见[素材运维](asset-operations.md)。当前媒体域附件响应缺少nosniff，音视频/PDF仍不可交付，不能据图片上传成功判断附件已可用。编辑器无损切换支持范围见[编辑器支持矩阵](editor-support-matrix.md)。实体Passkey、输入法和辅助设备仍需对应设备验收。隔离数据和验收证据在 `.local/advanced-e2e/`，隔离服务已停止。

## 多存储设计来源

[多存储设计](multi-storage-design.md)是已实施能力的设计来源；当前行为与验收以[存储指南](storage-operations.md)和上文为准。新增策略不会自动切换默认位置或批量迁移历史媒体。

## Go 迁移实施交接（2026-09-07）

实现提交 `354a7ba`、许可检出修复 `131f7ba` 已推送私有 main；[Validate 34096611625](https://github.com/Sorkai/SEdgeBlog/actions/runs/34096611625) 的 `validate`、`container`、`go-core` 均成功。本机 Node 413 项无跳过，CI Node 412 通过加 1 项外部扫描工具环境跳过；Go 综合/native、Docker 和浏览器证据分别记录。本轮 52420/52933 临时服务及 runner 已停止，数据与镜像保留。

完整迁移开发基线为 main 的 `2af82c3`，当前 Go 核心、受限 Go 控制器、原生媒体/上传、全部业务模块与 Node 兼容回退已实现。入口为[容器部署](go-container-deployment.md)、[资源配置](go-resource-configuration.md)、[上传执行器](go-runner-uploads.md)，集中证据见[开发验收](evidence/go-migration-development-2026-09-07.md)。原始[迁移方案](go-core-migration-design.md)与[验收要求](go-core-migration-validation.md)继续作为目标，不把本地 compact 容器实测当作所有配置主机验收。

- 正常职责：Go 常驻核心/runner、Go + libvips 图片与 Go 云上传；Node 仅按需 Astro/服务端统一渲染，浏览器优先 Worker 预览。历史 Sharp 单独绑定固定运行时。
- 新安装扫描关闭；旧实例从数据库保留策略。所有者可在后台修改策略、对素材发起独立补扫或显式重试等待扫描的任务。已拒绝素材封锁下载、后续构建/部署，外部旧副本另行处理。
- 资源 CLI 自动探测 cgroup/宿主限制并生成具体配置，不覆盖已有文件。SIGHUP 仅支持并发和闲置 TTL 软调整，硬边界/镜像变更需排空后重启。现存任务保留冻结资源修订。
- 临时服务只使用 `.local/go-migration/browser-env/` 合成数据，目标为空；实际登录写作、双图上传、生成静态发布及核心离线阅读已验收。不得把它与上文真实导出预览库混用。
- 接管命令与回退要求见[演练](../tools/migration/takeover-rehearsal.md)：停止旧写者，使用完整备份和独立密钥恢复；回退镜像需由本轮包含扫描隔离检查的 Node 版本构建。未知部署结果仍保留每目标屏障。
- 请求有并发和 socket/deadline 上限；管理指标需 `settings.manage`。浏览器取消后的服务端预览会持久登记清理，执行器取消/确认丢失跨重启重试，清理只针对已登记预览。

统一检查：`npm run verify`；Go 用 `npm run verify:go` 与 `npm run test:go:native`，本机 native 依赖 libvips/ffmpeg。GitHub Actions 新增 Go 检查任务，容器 smoke、资源/上传/媒体真实 Docker 证据另列。提交前继续运行私有路径、仓库和 diff 检查。

尚缺真实 2/4/8/16 GiB 整机与 24 小时持续负载、实云 Cloudflare/EdgeOne/COS/S3、SMTP 投递及实体 Passkey 等环境验收。此次未执行生产内容接管、部署、域名切换或旧站下线。已有 Node 运行入口保留，是否采用 Go 上线仍按发布条件执行。


## 浏览器安装与维护交接（2026-09-07）

新实例从[浏览器安装与维护](browser-installation.md)开始。`tools/install/install.py` 准备独立 Linux 安装目录、五种固定镜像、Go 控制器和有容量/inode 上限的上传工作盘；`sedge console` 在业务核心前提供 `/setup/`、`/maintenance/`，Vue 工作台仍为 `/admin/`。首次凭证和认证/存储密钥位于私有安装目录，不能随数据备份公开。

正常维护复用所有者认证、MFA 和敏感操作二次验证；故障时由本机 `console-token` 显式签发短期恢复凭证。父进程不持有 Docker socket，也不打开活动数据库。业务依赖损坏时，维护子进程保留登录与一致性备份，写作、构建和发布暂停。未知或损坏数据库不能被当作首次安装。

配置保存带修订检查和持久恢复日志。标题/站点地址仍保存在原 settings 表；回退配置不回退文章、账号、媒体与任务。资源档位保存后由宿主 `manage.py apply-resources` 同步容器限制与执行器修订；应用前继续使用原配置。云目标由私有 targets.json/provider.env 配置，上传还需要授权精确主机，初装不默认启用云目标。

本轮浏览器、故障 HTTP、安装器与容器证据见[浏览器安装验收](evidence/browser-installation-2026-09-07.md)。私有合成环境均位于 `.local/installation-review/`；不要将其数据库或账号混入既有内容实例。新增安装器不会自动接管旧 Node/Go 数据；目标服务器部署、系统重启、生产内容与域名切换仍另行核对和授权。

实现 `4c06a3a` 已推送私有 main，[Validate 34174356642](https://github.com/Sorkai/SEdgeBlog/actions/runs/34174356642) 三项任务通过（含最终 11 场景安装回归）。测试浏览器及 53820/53821 已停止；本轮 DinD 容器已停止，专用 loop 已卸载，容器、卷、数据、密钥及镜像均保留。身份清单在 `.local/installation-review/linux/objects.json`，恢复前按其中归属逐项核对。
