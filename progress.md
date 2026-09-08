# SEdgeBlog 执行进度

## 镜像源与 AI 更新设计扩展（2026-09-08，设计完成）

以干净的 `6886ad6/main` 开始，读取当前更新设计、机器操作契约、plans.execute 与技能校验器。新增[来源与 AI 规格](docs/online-update-sources-ai.md)，同步总体设计、实施规格、依据、导航与交接。明确三类传输、全镜像路径、自定义静态布局、签名/身份不变、OCI 受控获取、来源测试/修订/故障切换，以及 AI 操作/scope、本人批准、停机进度、宿主回执和修复矩阵。

新增 17 项镜像及 AI 验收要求。`npm run check:repository` 通过（842 路径、93 份当前 Markdown），`npm run check:private` 通过（paths-only、0 违规），`git diff --check` 通过。一次补丁因同文件段落顺序定位失败，已按正文顺序重新应用并核对，无遗留阻塞。未修改业务代码、技能分发包、运行配置、下载凭据或 GitHub 设置；本轮未测试国内服务器或第三方镜像，不把新操作/skill 写成已实现。

## 在线更新设计（2026-09-08，设计完成）

以干净的 `main/9ce1349` 开始，核对安装控制台、主题版本及配置迁移、数据库/备份、执行器绑定和当前 CI。完成[设计](docs/online-update-design.md)、[实施规格](docs/online-update-spec.md)、[选型依据](docs/online-update-research.md)，更新文档导航与交接。范围包含 Actions/GHCR/Releases、TUF/制品签名、私有转公开、宿主更新器和独立进度、候选库迁移、写入提交点、主题在线安装、旧 runtime 恢复、接口状态机及实施分工。

`npm run check:repository` 通过（841 路径、92 份当前 Markdown），`npm run check:private` 通过（paths-only、0 违规，未读取本机秘密值），`git diff --check` 通过。已重新 fetch origin/main 核对保存基线；提交仅本轮文档。自查补齐跨数据库世代单写者锁、普通备份与升级检查点语义区分、私有元数据获取、网关只读授权和不回退新写入规则。源码路径初次探测的不存在项及一次 patch 定位失败均已定位更正，无遗留工具阻塞。

未修改业务代码、运行服务、用户数据、GitHub 设置或制品；未安装依赖、创建 Release/tag、公开仓库或升级生产。验收矩阵是待实现要求，未执行其 Docker/两架构/GitHub/浏览器运行验收，也未重跑无关业务测试。


## AI 操作能力集成（2026-09-07）

- 63 项共享操作、PAT/OAuth、HTTP/MCP/CLI、候选批准、12 类诊断、受控修复、后台管理与九个 skills 已集成。
- `npm run verify` 421 项测试通过；`verify:go` 包含 race、36 项真实 HTTP 差分及 3 阶段迁移恢复通过；native 全包通过。最后限流真实 HTTP/MCP race 回归也通过。
- 实际 Codex 0.153.4 通过本机 STDIO MCP 读取授权、写稿、分页正文回读及精确修订送审；使用当前 connect/write skills 的第二轮也通过。测试使用独立合成库与有限授权，无发布权限。
- 候选 Docker 验收 102 文件、批准前零部署、批准原产物入队、重放不重建、过期/撤权拒绝；新核心容器非 root/只读根/重启持久化通过。
- 浏览器验证权限分组、写作预设不带发布、375px 响应式和实际操作回执。Claude Code 未找到可执行客户端，未宣称第二客户端验收完成；未变更生产。
- 使用指南、许可清单与可分发技能 ZIP 已准备；仓库、私有路径与 diff 检查通过；实现 `91f9deb` 已推送私有 main。[Validate 34179816786](https://github.com/Sorkai/SEdgeBlog/actions/runs/34179816786) 的 validate/container/go-core 三项均通过。CI 的 Node 测试为 420 通过、1 项 ffprobe/ClamAV 环境跳过，该项本机通过。测试专属后台已停止，原有 warm executor 保留。

## AI 操作能力开发（2026-09-07，进行中）

已核对干净 main/db45e83、代码入口与独立运行环境，冻结实施契约。原有 warm 容器保持运行与归属不变；新增测试使用 `.local/ai-operations/` 和临时数据库。Node 基线 verify 正在执行，尚未宣称本轮实现通过。


## AI 操作接口与 skills 设计（2026-09-07，设计完成）

基线 `2272af2`、`main`，开始时工作区干净。完成现有认证、内容、发布、运维与安装维护入口的源码核对，以及 MCP / Agent Skills / Codex / Claude Code 官方资料调研。交付[设计](docs/ai-operations-design.md)与[调研依据](docs/ai-operations-research.md)，覆盖统一操作层、委托身份、候选发布与批准、持久回执、九个任务 skills、十二类排障流程及阶段验收。

已按文档变更矩阵通过 `npm run check:repository`（771 路径、75 份当前 Markdown）、`npm run check:private`（仅路径检查、0 违规）、`git diff --check`。三段 JSON 示例可解析，两份主文档各只有一个主标题；文档包含两幅架构/流程图。本轮没有执行新接口、AI 客户端或 OAuth 的运行验收，没有安装 skills、修改业务代码/运行配置或连接生产实例。

## 浏览器安装与维护开发（2026-09-07）

以干净的 `main`、`bd9b15d` 开始，完成[安装维护设计](docs/installation-console-design.md)与可运行入口。Linux 安装器准备独立目录、五种固定镜像和有界上传工作盘；内嵌 `/setup/` 建号、`/maintenance/` 配置与恢复、原有 `/admin/` 写作流程已接通。私有配置修订、初始化中断续接、owner/MFA、短期恢复凭证、完整备份、停止意图和跨文件/站点设置恢复日志均已实现。

真实 Chromium 已通过安装、登录、备份下载、配置保存、TOTP/恢复码、二次验证及取消、停启和375px检查。实际 CLI/HTTP 已覆盖正常与故障恢复，确认未知/损坏/丢失数据库不被重建，待应用资源期间的合法站点编辑不被回退覆盖。Linux Docker 已完成建号、正文渲染、PNG处理、PDF检查、Astro主题构建和独立预览，以及资源应用与幂等复跑。详细结果及不同验证层边界见[本轮证据](docs/evidence/browser-installation-2026-09-07.md)。

`npm run verify`、`npm run verify:go`、Node兼容镜像smoke、安装器单测及私有值检查通过；新增Linux CI安装回归步骤。实现 `4c06a3a` 已推送私有 main，[Validate 34174356642](https://github.com/Sorkai/SEdgeBlog/actions/runs/34174356642) 三项任务通过（含最终 11 场景安装回归）；测试浏览器、临时父子进程和 DinD 已停止，数据、卷与镜像保留。没有操作现有内容数据库、生产部署或域名切换。

## Go 集成验收更新（2026-09-07）

Go 核心、受限控制器、native 媒体、原生上传、内容/权限/互动/扩展/发布/备份已集成。真实 HTTP 差分 36 项、Node→Go→Node保留新数据回退、完整备份恢复、Linux素材/上传/容器检查通过。浏览器已完成登录、写作、公式/代码、双图按序插入、自动保存和本地生成发布；核心停止后静态文章/图片/导航可读。[本轮证据](docs/evidence/go-migration-development-2026-09-07.md)。

资源自动选档/配置生成/诊断/热更新、扫描切换/补扫和请求/指标边界已实现并验证。Go 全模块 vet、native race 与 36 项 HTTP 差分已通过，Node 最终完整 verify 413 项通过、无跳过。浏览器 Worker 打包选择 DOM 依赖的问题已修复，停止 runner 后实际预览通过（本次正文约 56 ms）。新增真实 TCP 素材深层路由回归，修复分片路由的通配适配；原 PDF 上传已通过浏览器继续同一次操作并完成处理，补扫设置入口与未扫描状态正确。Go 许可离线生成覆盖 65 模块，四镜像许可文件构建核对通过。实现提交 `354a7ba` 与许可 Git 换行修复 `131f7ba` 已推送；[Validate 34096611625](https://github.com/Sorkai/SEdgeBlog/actions/runs/34096611625) 的 Node、容器和 Go 三项任务全部通过。CI Node 为 412 通过、1 项 ffprobe/ClamAV 环境跳过，该项本机已通过；Go 综合和 native 校验成功。验收临时服务已停止，保留合成数据、工作盘与镜像。生产切换与实云验收仍单列，不因本地检查通过而执行。

## 2026-09-06 完整 Go 迁移开发（历史阶段记录）

以 `2af82c3` 开始，冻结并行归属后建立 `apps/core-go`。本轮基线 `npm run verify` 通过 397 项、无跳过。合成 Node 基线覆盖 109 表、157 endpoint，重复生成与 SQL 重建检查通过，真实 HTTP 13 场景通过 Node；尚未完成 Go HTTP 差分。

Go 数据库已有单写/有界读池、完整结构检查、WAL/FULL 与嵌套 savepoint，合成默认值在新实例重新生成随机身份及秘密，不引入原站 OSS 账号。认证编码与历史 JSON 字节兼容测试通过，包括 Node 交叉解密、scrypt、TOTP 及 4096 浮点向量。继续开发 Go 登录权限、内容修订、契约校验及受限执行控制器；此处不是整体迁移完成或切换结论。

新增进展：Go 写作接口已有 24 项真实 Node/Go HTTP 对照通过；认证服务已有真实 COSE、TOTP、恢复码、账户权限和会话失效测试。受限控制器通过实际 Docker 热实例复用、独立 ext4 字节/inode 配额、mTLS 绑定与 race 检查。四存储 SDK 已有本地 TLS 服务端对照，Go 图片执行器已在本机 libvips 完成实际图像测试；这不是厂商云端或生产验证。

扩展、订阅、通知和统计模块已完成模块级 race 测试，正在接入 HTTP 与后台任务。发布模块正在实现冻结、撤回与回滚；主题和媒体工作仍在集成。尚缺完整发布与恢复、容器分发、多配置压测和 M5 接管回退证据，M0–M5 不据局部通过提前勾选完成。

## 2026-09-06 扩大 Go 范围与可选病毒扫描设计

基线 `93dcf31`，用户要求更多服务端职责使用 Go、病毒检测设为可选。更新迁移方案和验收：Go + libvips 图片、Go 原生 Cloudflare 上传纳入 M0/M3；Node 最终保留 Astro 与统一渲染，Sharp/Wrangler 仅过渡或显式历史恢复。列明浏览器前端、SQLite、libvips、ffprobe、可选 ClamAV 与构建工具的非 Go 边界。

扫描设计新安装默认关闭、旧实例保留原要求并可显式关闭；数据库中的版本化策略为权威，模板默认不覆盖恢复数据。关闭时不准备扫描组件，skipped-policy 区分 clean；基础文件校验保留，开启后失败不放行。同步能力/上传/任务/交付/恢复及切换测试，历史补扫命中后的外部副本处置单独记录。只改设计文档，当前业务没有新增开关。

完成只读方案复核；`npm run check:repository`、`npm run check:private` 和 `git diff --check` 通过。没有运行业务测试、Go 性能测试或外部发布。

## 2026-09-06 Go 核心与按需执行器迁移设计

用户要求认真设计 Go 核心与按需 Node 改造，资源配置适配不同服务器，不因 2 核 2 GB 削减功能。基线 `8176e69`，`main`，工作区干净。只读核对现有代码、契约和官方技术资料，并行复核兼容与资源边界；本轮没有实施 Go 业务、变更依赖/Compose、迁移数据库或重启服务。

新增[迁移方案](docs/go-core-migration-design.md)及[实施验收](docs/go-core-migration-validation.md)，同步导航、发现、计划和交接。覆盖 Go/Node 职责、四档资源预算与覆盖、流式任务协议、按需预览/媒体/上传、SQLite/编码/认证兼容、M0–M5 阶段与 T0–T7 对应、实际 HTTP 差分、性能矩阵和保留新写入的回退。

设计复核修正任务唯一键与 fence 的区分、旧快照恢复后的 executionEpoch、嵌套事务/savepoint、minWarm 与 idle TTL 的关系、任务磁盘强制配额。2 GiB 构建与 ClamAV 内存预算仍是待实测条件，没有把参数表当作性能结果。

本轮 `npm run check:repository`、`npm run check:private` 与 `git diff --check` 通过；私有检查为路径模式，未读取私有资料或秘密。按文档变更矩阵未重跑业务测试或构建，未执行 Go 压测与目标服务器验收。

## 2026-09-06 发布前仓库整理

用户要求整理整个博客项目、合理清理和 Git 忽略、补齐文档与协作规范。基线 `2ebd119`，`main` 跟踪私有 `Sorkai/SEdgeBlog`，工作区干净。沿用既有契约并行核对文档及仓库检查，集成负责忽略、清理、发布入口和最终验收。

历史发现、计划和进度移入 `docs/archive/`，保留内容并修正相对文件链接；根文件改为当前状态。清除两个 `.DS_Store`，保留 `.local/`、依赖、阅读预览及恢复镜像。Git/Docker 忽略、协作指南、发布清单及配置文档已更新。

本轮 `npm run verify` 最终通过，397 项回归无失败无跳过、类型检查和后台构建通过。核心与 builder 镜像构建通过；核心 smoke 完成认证、只读非 root、重启和完整恢复，builder 实际摘要与源码及原保留环境一致。原始设计 8 份摘要和 3 份历史归档完整性核对通过，本机已知 4 个凭据精确比对无命中。新增 4 项仓库回归已包含在全量检查内。

详细证据见[仓库整理验证](docs/evidence/repository-preparation-2026-09-06.md)。此前 393 项回归和 GitHub Validate `34050804893` 属于上一轮结果，详见[全项目审查](docs/evidence/full-review-2026-09-06.md)。更早执行记录见[历史进度](docs/archive/progress-2026-09-06.md)。

实现提交 `aa8f27d` 已推送私有 `origin/main`，405 个已提交路径均通过私有/产物路径检查。[Validate 34051889295](https://github.com/Sorkai/SEdgeBlog/actions/runs/34051889295) 的 validate 与 container 均成功：Linux CI 396 项通过、1 项 OGA/Opus 的实际 ffprobe/ClamAV 环境测试跳过，该项本机已通过。此后只补充验收与交接记录，不改验证过的实现；生产及外部配置事项继续按发布准备文档执行。
