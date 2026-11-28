# SEdgeBlog 当前工作计划

## Windows 本机构建器（2026-11-29）

任务书 `prompt-windows-builder.md`，设计与契约见[设计](docs/windows-builder-design.md)、[契约](docs/windows-builder-implementation-contract.md)。每阶段一次提交一次推送，日志与代码同提交。

- [x] P0 冻结设计：设计文档（选型理由、digest 决策与诚实性、状态机、信任模型、失败恢复矩阵）、实施契约（端点、任务对象、错误码）、文档导航登记。
- [x] P1 核心设备配对与令牌鉴权：`builder_devices`（v16）、一次性配对码、令牌只存哈希、心跳与 drifted、撤销立即生效。
- [x] P2 任务队列、租约与产物复验：`builder_tasks`、条件抢占、长轮询不持写事务、幂等上传、复用 `internal/build` 的产物校验、`built_by` 记账。
- [x] P3 发布状态机接线：冻结时按 placement 选设备、无设备 `409 BUILDER_UNAVAILABLE`、`awaiting_builder`、撤销/超时走既有失败收敛。
- [x] P4 Windows 客户端 `apps/builder`：`pair`/`run`/`--once`/`status`/`doctor`，自检前置、sha256 预校验、断网退避、日志不入库。
- [x] P5 后台 UI：设备列表、生成配对码、撤销、任务表、`build.placement` 设置、`awaiting_builder` 显示与 `built_by`。
- [ ] P6 端到端验收：服务端全链路测试已通过；**2 GiB 实例峰值内存与真实 Windows 上的完整构建未做**（本机无容器运行时、无符号链接权限），四类场景的断网只做了协议层覆盖；分发包与自更新未做。

边界：主题预览仍走容器；Node 兼容核心返回 `409 BUILDER_UNSUPPORTED`；严格模式（`trusted-local`）只写进设计文档，不在本轮实现。

## 工具链与依赖（2026-11-23）

方案与验证口径见[工具链升级方案](docs/toolchain-upgrade-plan.md)。

- [x] Go 版本核对：1.27.4 已是官方最高稳定版，`go.mod`、六个 Dockerfile 摘要与 CI 镜像一致，无需改动。
- [x] 批次 A 安全补丁：hono 4.13.20、`@hono/node-server` 2.1.11（CVE-2026-126358 通配中间件绕过）、astro 7.4.13（标签名属性注入）、fast-xml-parser 5.12.1；`npm audit` 从 4 条到 0；新增 `tests/hono-wildcard-middleware.test.ts`。
- [x] 本机环境：Node 24.22.3、pkg-config、libvips 8.18.7，`go vet ./...` 可本地跑。
- [x] 批次 B：Go 直接依赖 18 项（govips 2.20、sigstore 1.11.4、aws-sdk 1.48、六个 `x/*` 等）；本机 build/vet/race/native/govulncheck/verify:go 全过。
- [x] 批次 C：npm 直接依赖 23 项升到补丁与兼容次版本；`shiki` 高亮产物逐字节对照一致。
- [x] 批次 D1：`better-sqlite3` 13.0.3 → 13.2.0（改用 prebuilds，SQLite 3.54.1）。
- [x] 批次 D2：`pagefind` 1.5.2 → 1.6.0；ICU4X 分词下 11 个中文查询与旧版结果完全一致。
- [x] 批次 D3：`@playwright/test` 1.63.0 → 1.65.1；chromium 改用 Chrome for Testing，镜像源已逐条验证。
- [x] 批次 D4：`vite` 8.3.8 → 8.4.0；manifest 因 worker chunk 从 103 涨到 412 条，首屏计算与预算不受影响。
- [x] 批次 E：`CONTRIBUTING.md` 写清 Node 切换（`fnm use 24`）、libvips 的 keg-only 坑，以及缺组件时以 `go-core` 为准；升级记录收尾。
- [ ] 批次 E：`CONTRIBUTING.md` 写清 Node 切换与 libvips 前提。

## 旧站体验补齐（2026-11-23）

基线 `a41da5d`，四个提交已推送，CI 11 条流水线全绿。逐条方案见[旧站体验补齐方案](docs/parity-upgrade-plan.md)，实施记录见[进度](progress.md)。

- [x] 批次 1–3：元信息、热度、面包屑、上下篇、四渠道分享与海报、页脚汇总与建站天数、`adminUrl` 登录入口。
- [x] 批次 4：搜索覆盖瞬间/相册/友链并标注类型；评论表情。
- [x] 批次 5：搜索推送（百度、IndexNow、Google）＋发布对账扫描；凭据在 `/credentials/search`，不进备份。
- [x] 批次 6：导入器支持四类内容；`legacy_stats` 与 `sedge content import-stats`；`npm run media:recheck`。
- [x] 批次 7：评论身份字段预留、联系表单设计草案。
- [ ] 真实数据导入与域名切换：需要单独授权，工具已就绪但未执行。
- [ ] 第三方登录 OAuth 与联系表单实现：目前只有契约字段与草案。
- [ ] 搜索推送三通道各跑一次真实请求：需要站长提供凭据，当前只有单测与主机白名单校验。

CI 配额问题已随本轮推送解除：`validate`、`go-core`、五类镜像与 `browser-e2e` 均实际执行并通过。

## CI 死链修复（2026-10-29）

基线 `a0b58a2`。详见[进度](progress.md)与[上线验收账本](docs/release-acceptance-ledger.md#2026-09-27-首次-ci-实跑记录)。

- [x] 修正 `ci.yml` 中 `browser-e2e`、`confidentiality-output` 的 `actions/checkout` 死链 SHA（第 16 位 `b`→`c`）。
- [x] 逐个校验全部 27 个固定版本可解析；更正三处「运行器侧问题」的错误归因，P2-08 改记为成立。
- [x] `check-bundle.py` 摘要键与遍历顺序改为 POSIX 形式、写入改 `write_bytes`（Windows 上 `check:ai` 假失败）。
- [x] `assets.ts`、`local-media-routes.ts` 的根目录判界改用 `path.sep`（Windows 上合法素材路径被误判越界）。
- [ ] 配额恢复后重跑 `Validate`，把 `browser-e2e`、`confidentiality-output`、`go-production-stack` 的首次通过记录回填账本 A 组并关闭对应门槛。
- [ ] 配额受限期间的本机记录：`npm test` 474/497 通过、22 条为 Windows 环境限制；`build -w @sedge/site` 因符号链接权限未能完成。该记录不替代 CI。

> 2026-11-23 补记：CI 配额已恢复，`Validate`、`go-core`、五类镜像与 `browser-e2e` 在随后几轮推送中实际执行并通过（最近四次推送均 11/11）。账本 A 组的回填仍按[上线验收账本](docs/release-acceptance-ledger.md)逐条核对，不以本条代替。

## 全方面排查整改（2026-09-26）

基线 `1bf910aa`。逐项状态与证据见 [上线验收账本](docs/release-acceptance-ledger.md)。

- [x] F01：单篇发布 `operationId` + 同事务操作回执 + 后台待核对区块（Go/Node 同步）。
- [x] F02：草稿恢复的文档实例隔离，副本只由其生产者删除。
- [x] F03：下载与普通 API 共用结构化错误解析，恢复二次验证入口。
- [x] F04：公共评论复合键游标与有界读取（Go）；Node 兼容路径仍为全量读取。
- [x] F05：发布状态聚合修正混合终态。
- [x] F06：发布摘要读取、代次游标分页、待处理视图与单请求在途轮询。
- [x] F07：撤回改用冻结时写入的内容/留言关联索引。
- [x] F08：PWA 显式预缓存清单与体积预算。
- [x] F09：保密门禁升级为路径 + 内容，并扫描构建产物与压缩包条目；顺带修复渲染边界留言过滤。
- [x] F10：Go 多容器全栈验收脚本与 CI 作业。
- [x] F11：Playwright 真实浏览器关键旅程（本地三引擎通过）。
- [x] F12：备份下载流式读取、进度与取消。
- [x] F13：后台分包体积预算接入 `npm run verify`。
- [x] F14：上线验收账本（B 组门槛按事实保持未关闭）。
- [x] Node 兼容路径的评论游标语义与 Go 对齐（2026-09-27 轮：后台审核列表改为复合键游标分页）。
- [x] 对 Git 历史做一次性秘密扫描（2026-09-27 轮：`tools/scan-git-history.mjs`，0 命中，已进 `verify`）。
- [ ] 采集撤回事务与按路由交互延迟的真实基线。
- [ ] 在 GitHub 上实际运行新增的四个 CI 作业并把结果回填账本。

## 全方面排查整改（2026-09-27）

基线 `fad5aaf/main`（本轮开始时的 HEAD）。逐项状态见 [报告副本与整改汇总](docs/evidence/audit-2026-09-27-report.md)，变更清单见 [changelog](changelog/2026-09-27-full-audit-remediation.md)。

68 条 P1–P4：51 条已修复、5 条部分修复、4 条经核实不成立、8 条本轮不处理；F04/F09/F10/F11/F13 的遗留项同步处理。

- [x] P1-01 / P1-03：内容与留言列表的 SQL 过滤 + 服务端分页（Node/Go 同步，旧形状保留）。
- [x] P1-02 / P2-03 / P2-04 / P2-05 / P4-08：素材、媒体引用、媒体清单、发布通知的查询下推与批量读取。
- [x] P1-04：Go 核心 HEALTHCHECK 与 controller `service_healthy`。
- [x] P1-06：Git 历史凭据扫描。
- [x] P2-02 / P3-04 至 P3-07 / P4-10 至 P4-13：Go 核心健壮性。
- [x] P2-06 / P3-10 至 P3-13 / P4-02 / P4-09：Node 健壮性与可运维性。
- [x] P2-01 / P2-09 / P2-14 / P2-15 / P3-17 / P3-18 / P3-19 / P3-16：工程化与后台前端。
- [x] P2-12 / P2-17 至 P2-20 / P4-01 / P4-03 至 P4-07 / P4-14 至 P4-16：部署、文档与隐私边界。
- [x] P1-05：CI 作业超时预算与依赖自洽性（仍需 GitHub 实跑回填账本）。
- [ ] P1-07：生产验收 B 组门槛，需域名、数据迁移、实云存储、备份、SMTP、AI、通行密钥与更新发行根的授权与环境。
- [ ] P2-07：Node 迁移版本化（需与 Go schema 基线同步重生成）。
- [ ] P2-10：`Editor.vue` 按职责拆分。
- [ ] P4-18 / P4-19：窄屏自动化测试与后台跨类型全局搜索。
- [ ] P4-14 收尾：一次全仓 Prettier 格式化提交后把格式门禁扩到全仓。

## 逐级安全修复（2026-09-25）

- [x] H-01：恢复码会话敏感 Node/Go 路由统一 step-up，并增加回归测试。
- [x] H-02：Go 检查点恢复轮换执行 epoch，释放旧执行任务和缓存。
- [x] H-03：更新 nonce 过期清理/容量限制，Gateway 增加 HTTP 超时。
- [x] 更新 `CHANGELOG.md`、进度和交接，并完成 Node/Go/仓库检查。
- [x] H-04：升级 `@sedge/publisher` Wrangler 并清除 npm audit 高危传递依赖。
- [x] M-01：Node/Go 扩展 worker 增加 lease 到期校验和条件写回 fencing。
- [x] M-02：停用更新来源不能继续检查或探测，保留显式候选预检。
- [x] M-03：普通更新 anti-rollback、镜像 metadata 缺失/回退防护。
- [x] M-04：apply 阶段强制刷新 catalog，避免复用撤销缓存。
- [x] M-05：修正 updater worker 状态/安装锁释放竞态。
- [x] M-06：Cloudflare/EdgeOne Node 与 Go 适配器严格绑定发布分支、项目和环境身份。
- [x] M-07：为发布产物、远端响应和部署分页增加硬边界。
- [x] M-08：停用/切换来源与待恢复状态阻断后台任务，retry-download 绑定来源修订。
- [x] M-09：制品与 OCI 完整性 quarantine 按来源摘要和端点分类持久化。
- [x] M-10：来源 apply 提交窗口持久化 from/to 摘要并按活动来源头恢复。
- [ ] M 阶段：继续修复来源 apply 历史和其他持久任务问题。

## 最近更新后的文档核对（2026-09-08）

基线 `2548fc2`，`main`，开始时工作区干净。本轮核对 Go 迁移、浏览器安装、AI 操作和在线更新之后的文档；仅修改文档，保留原始设计与历史证据。

- [x] 核对最近提交、现行操作入口、共享契约与 CI 配置。
- [x] 补齐部署路线、安装到更新、AI 更新授权及开发验证入口。
- [x] 修正设计文档的实施状态，归档混杂的旧计划与过程。
- [x] 执行文档适用检查并复核差异。
- [x] 保存本轮文档到私有 GitHub（提交见 Git 历史）。

## 当前实现与后续验收

Go 核心与按需执行器、浏览器安装维护、受限 AI 操作、系统与主题在线更新均已完成对应本地实现及集成验收。当前操作从[文档导航](docs/README.md)进入，分层证据和环境归属见[开发交接](docs/codex-handoff.md)。

- Claude Code 实际客户端验收仍需可用客户端及登录环境。
- 目标 2/4/8/16 GiB 整机与持续负载、外部服务和实体设备按[发布准备](docs/release-readiness.md)验收。
- 正式签名根、GitHub/GHCR 私有与公开发行、境内网络、systemd 自升级及剩余故障矩阵仍需对应环境验证。
- 生产导入、域名切换、旧站下线和正式发行分别保留明确授权边界。

此前阶段、已完成清单及当时假设见[截至本轮前的计划](docs/archive/task_plan-2026-09-08.md)。原始任务仍用 T0–T7，不另建任务编号体系。
