# SEdgeBlog 执行进度

## 设备产物复验：head 校验改用 HTML 解析（2026-11-29）

- **做了什么**：`internal/build` 的 `checkHTMLHeads` 从「在整页文本里数 `<html`/`<head`/`<title`」改为用 `golang.org/x/net/html` 解析文档，统计真实的 `html`/`head`/`title` 元素与带 `canonical` 的 `link`；另外补了一条「内联脚本里的标签样例不误报」的用例。
- **为什么**：真实设备构建上传后被服务端判成 `THEME_OUTPUT_HEAD`，但客户端自验通过——字符串计数会把内联脚本/JSON/代码片段里的 `<html` 当第二个标签，属于假阳性。
- **怎么验证的**：WSL 中 `go test -count=1 -race ./internal/build/...` 通过（含新用例）；随后在真实链路上重跑：Windows 构建器上传 106 个文件 / 1,797,909 字节 → 任务 `verified` → 发布 `built`，`builtBy` 记录「书房台式机 / win32 / x64 / Node 24.20.0」。
- **边界**：只影响设备产物复验；执行器产物路径不变。

## Windows 站点构建：无符号链接权限也能跑（2026-11-29）

- **做了什么**：`apps/site/scripts/build.mjs` 在 Windows 创建 `node_modules` 符号链接遇到 `EPERM` 时改用 **junction**（目录联接，不需要管理员权限）；临时目录清理改成最多 5 次退避重试，最终仍被占用时只告警、不把已产出静态站的构建判为失败。
- **怎么验证的**：`npx tsx --test tests/dream-site.test.ts` 6/6 通过（此前同一用例因 `EPERM: symlink` 与 `EBUSY: rmdir` 失败）；`npm run check`、`npm run lint`、`check:repository`、`check:private` 通过。
- **边界**：只改 Windows 分支行为，Linux 仍用符号链接；本机仍缺 ClamAV、POSIX 权限位等，那些失败与本次无关。

## Windows 本机构建器·P6 端到端验收（2026-11-29，部分完成）

- **做了什么**：新增 `internal/build` 的外部测试 `TestDeviceBuildEndToEnd`，用真实设备通道跑完「配对 → 冻结入队 → claim → 下载两份输入并核对 sha256 → 上传产物 → 服务端解包复验 → finalize」全链路，断言产物目录里有 `index.html`/`_headers`/`release.json`，且 manifest 的 `builtBy` 记录了设备名。四类场景中「重复上传」「设备超时」「租约回收」由 P2 的用例覆盖，「正常发布」由本用例覆盖。
- **怎么验证的**：WSL 中 `go test -count=1 -race -run TestDeviceBuildEndToEnd ./internal/build/` 通过（2.5s）。完整回归见 P1–P5 各节与证据文件。
- **没做的部分（明确标注，不当成通过）**：
  - 2 GiB 实例上的核心峰值内存实测：本机没有可用的 Docker 守护进程，也没有 2 GiB 目标机；
  - 真实 Windows 上的 Astro 构建：本机无符号链接权限，`apps/site/scripts/build.mjs` 创建 `node_modules` 链接时报 `EPERM`；
  - 主题预览接入本通道：本轮明确不做（预览仍走容器）；
  - P6b 分发包与自更新：未做，命令保持「从仓库检出运行」；
  - 四类场景的「断网」只在协议层用退避与幂等测试覆盖，没有在真实设备上拔网线复现。

## Windows 本机构建器·P5 后台管理界面（2026-11-29）

- **做了什么**：新增 `apps/admin/src/views/Builder.vue`：构建位置单选与回退开关（文案写明「关闭回退时设备离线会直接失败」）、一次性配对码生成与复制、设备列表（名称/平台/提交/状态/最近心跳/当前任务）与撤销、最近构建任务表（状态/尝试/设备/失败原因）。`routes.ts` 加 `/builder`，`App.vue` 导航加「本机构建器」（owner/admin）。`release-status.ts` 认识 `awaiting_builder`，`ReleaseRow.vue` 显示「本次由本机构建器「设备」（平台）构建」。Go 侧发布列表/详情新增 `builtBy`（读 `go_artifact_builds.built_by`），注意力筛选包含 `awaiting_builder`。
- **怎么验证的**：`npm run check` 通过；`npm run build -w @sedge/admin` 通过；`node tools/check-bundle-budget.mjs` 通过；`apps/admin/tests/*.test.ts` 118/118 通过；WSL 中 `go vet ./...` exit 0，`go test -count=1 -race ./internal/publishing/... ./internal/releaseworker/... ./internal/httpapi/...` 全过。
- **边界**：窄屏与键盘可达的 Playwright 人工核对未在本机执行（本机没有可用浏览器运行环境），留给 CI 的 `browser-e2e`；页面没有引入新状态库，沿用 `api.ts` 与全局样式。

## Windows 本机构建器·P4 客户端命令行与服务（2026-11-29）

- **做了什么**：新增 `apps/builder` workspace 包：`pair` / `run [--once]` / `status` / `doctor`。身份由 `git rev-parse HEAD` + `runtimeDigest()` 计算；`doctor` 逐项检查 node 24.20.0、x64、平台、`SEDGE_THEME_BUILD_MODE`、`core.autocrlf`、`node_modules`、commit 与 digest，并可选向服务器心跳确认在线状态。任务流程：校验任务 `runtimeDigest` → 下载 `bundle.json`/`theme.zip` 并验 sha256 → `installThemeArchive` → `validateBuildInput` → `executeSiteBuild` → `collectArtifact`/`validateArtifactFiles` → `writeZip` → 带 `X-Content-SHA256` 上传；失败按服务端允许的码上报并附 ≤1 MiB 日志。断网退避 1s→30s，令牌与日志写 `%LOCALAPPDATA%\sedge-builder`，不入库。`tsconfig.json` 加入 `apps/builder/**/*.ts`，测试放根 `tests/builder-client.test.ts`。
- **怎么验证的**：`npm run check` 通过；`node --test tests/builder-client.test.ts` 8/8 通过（参数解析、退避边界、sha256、doctor 六类漂移、状态文件、配对请求体、claim 204 与上传头、fail 日志截断）；本机用仓库外临时 Node 24.20.0 跑 `doctor` 全绿（node/arch/platform/build-mode/line-endings/node-modules/commit/digest 全 OK）。完整 `npm test`：531 项、503 通过、27 失败、1 跳过；失败项全部是本机限制（符号链接 EPERM、媒体/沙箱/邮件环境），没有 builder 相关失败，权威结论仍以 CI 的 `validate` 与 `go-core` 为准。
- **边界**：未做托盘、安装器与自更新（P6b）；主题预览不接入本通道；`npm ci` 在本机因 `better-sqlite3` 无预编译二进制改为 `--ignore-scripts`，不影响本轮客户端测试。

## Windows 本机构建器·P3 发布按构建位置选择执行环境（2026-11-29）

- **做了什么**：`SiteSettingsSchema` 新增可选 `build:{placement:'local'|'builder', allowLocalFallback:boolean}`；冻结前 `RequireBuildDevice` 检查在线且 commit/digest 一致的设备，没有就 `409 BUILDER_UNAVAILABLE`（`allowLocalFallback` 才回退，默认 false）；`releaseworker` 按 placement 把发布写成 `awaiting_builder`；`build.Build` 的单次设备等待有上限（默认 25 秒），超时返回 `BUILDER_PENDING`，job 回队后复用同一冻结任务继续等，不重复构建；Node 兼容核心的发布入口遇到 builder placement 直接 `409 BUILDER_UNSUPPORTED`。
- **怎么验证的**：WSL 中 `go vet ./...` exit 0；`go test -count=1 -race ./internal/builder/... ./internal/build/... ./internal/publishing/... ./internal/releaseworker/... ./internal/httpapi/...` 全过。新增用例：`Available` 只认在线且 digest/commit 一致的设备（离线、drifted 都拒绝）；`Queue` 在无设备时返回 `BUILDER_UNAVAILABLE`；`placement=builder` + `BUILDER_PENDING` 时发布停在 `awaiting_builder`、job 回队且没有部署记录。`npm run check`、`npm run lint` 通过。
- **边界**：后台界面仍是 P5；主题预览不走本通道；`build.Retry` 仍不支持 builder 任务。

## Windows 本机构建器·P2 任务队列与产物复验（2026-11-29）

- **做了什么**：`builder_tasks` 入队时把 `bundle.json` + `theme.zip` 冻结到 `DataDir/builder/<taskId>/input/` 并写 `manifest.json`（大小 + sha256）；`claim` 用条件更新抢占、长轮询每秒一次短事务；租约 15 分钟、可续到 60 分钟、过期回收（attempt+1，第 3 次 `failed`）；上传 96 MiB 上限、同 sha 幂等、异 sha `409`、可重试失败码最多 3 次；`build.Build` 按 `Placement` 选来源，builder 路径复用同一段 finalize（媒体合并、`_headers`、`release.json`、inventory、manifest），`go_artifact_builds` 记 `builder_task_id` 与 `built_by`，manifest 输出 `builtBy`；新增独立产物复验（zip 结构/大小、保留路径、私有文件、必需文件、内容路由、head 唯一、pagefind/PWA）；releaseworker 的「结果未定」判断同时看 `builder_tasks`。
- **怎么验证的**：WSL 中 `go vet ./...` exit 0；`go test -race ./internal/builder/... ./internal/build/... ./internal/releaseworker/... ./internal/httpapi/...` 全过（3.5s / 14.0s）。新增用例覆盖：claim 返回冻结输入且 sha 一致、过期回收后 attempt 递增至 `failed`、同 sha 幂等与异 sha 409、摘要不符 422 且保留 claim、校验失败置 `failed`、可重试 3 次停止、终态码立即停止、续租上限、后台任务列表不含载荷；build 集成用例证明 `placement=builder` 时产物仍走原 finalize 且 `builtBy` 落盘。`npm run check` 通过。
- **边界**：主题预览仍走容器；Node 兼容核心未实现 builder；`build.Retry` 仍只支持执行器任务，builder 任务的重试留到后续。

## Windows 本机构建器·P1 设备配对与令牌鉴权（2026-11-29）

- **做了什么**：Go 迁移 v16 建 `builder_devices`、`builder_tasks`，并给 `go_artifact_builds` 加 `built_by`/`builder_task_id`；新增 `internal/builder`：一次性 32 字符配对码（10 分钟、只存 sha256）、32 字节设备令牌（明文只返回一次、库内只存 sha256）、心跳与 `drifted` 判定、撤销立即生效并清理在建任务、`security_events` 审计。设备通道 `/api/builder/v1` 挂在外层 mux，不经过管理会话中间件、不进维护门禁；管理侧 `/api/admin/builder/*` 走 `settings.manage` + step-up。契约新增 `packages/contracts/src/builder.ts`（2 个请求 schema + 响应类型），生成器输出 155 schemas / 992 nodes。
- **怎么验证的**：WSL Ubuntu（go1.27.4 + gcc 13.3 + libvips 8.15.1）里 `go vet ./...` exit 0；`go test -race ./internal/builder/... ./internal/httpapi/...` 通过（builder 1.9s、httpapi 13.5s）；`npm run check` 19.8s 通过；`npm run check:repository`、`check:private` 通过。新增用例覆盖：配对码一次性/过期、令牌只存哈希、并发同码只成功一次、撤销后 401 且幂等、心跳 digest/commit 变更 → `drifted`、未认证与未知字段被拒。
- **边界**：本机 Windows 无法编译 Go 核心（`mattn/go-sqlite3` 需要 cgo，`internal/runner`/`updatefeed` 用 `unix.Flock`），上述 Go 结果来自 WSL，最终以 `go-core` 流水线为准；Node 兼容核心不实现 builder，返回 `409 BUILDER_UNSUPPORTED` 留到 P3。

## Windows 本机构建器·P0 冻结设计（2026-11-29）

- **做了什么**：新增 `docs/windows-builder-design.md`（问题与资源数据、独立 builder 通道的选型理由、`runtimeDigest` 兼容判断与「不声明逐字节相同」的诚实性边界、任务与发布状态机、信任模型、失败恢复矩阵、v16 表结构、非目标与未闭合项）与 `docs/windows-builder-implementation-contract.md`（设备侧 7 个端点、管理侧 4 组接口、任务对象、9 个约定错误码与 6 个辅助码、幂等与租约规则、服务端校验顺序）；`docs/README.md` 登记两份文档。
- **怎么验证的**：`npm run check:repository`、`npm run check:private`、`git diff --check` 通过（结果见 `docs/evidence/windows-builder-2026-11-29.md`）。本轮不含实现代码，所以没有 Go/TS 测试可跑。
- **边界**：只冻结设计与契约。主题预览仍走容器；Node 兼容核心不在本轮实现 builder；严格模式（`trusted-local`）列为后续选项。

## CI 效率优化（2026-11-28）

按 stage 耗时实测定位瓶颈后分三轮改，检查项一条没减：

| 改动 | 改前 | 改后 |
| --- | --- | --- |
| 只改 Markdown | 11 条 / 5m44s | **1 条 / 1m29s** |
| 只改 `Dockerfile*` | 11 条 / 5m44s | **8 条 / 2m39s** |
| 改业务代码 | 11 条 / 5m44s | **约 3m40s** |

- **两级路径过滤**：流水线按技术栈分组（`paths-node` / `paths-go` / `paths-full` / `paths-app` / `paths-web`），`validate` 内部再把「读全仓库」的检查（规则、隐私、审计、许可、AI、格式）与「读代码」的检查（tsc、lint、单测、前端构建）分开。
- **依赖走同区域镜像**：npm / apt / Go 全部指向 `mirrors.cloud.tencent.com`。go-core 的 apt 66.7→46.2s、browser-e2e 57.5→31.2s；镜像构建 `image-core` 3m13s→2m15s、`image-media` 3m25s→2m38s、`image-node` 3m06s→2m26s。
- **一个反直觉的坑**：apt 源不要升 https。`libvips-dev` 在 Debian 13 上拖 364 个包，每个包一条连接不复用握手，https 会让这一步从 67s 涨到 159s。

`npm ci` 不是瓶颈（7–9s，缓存本来就生效）。第三轮又试了两件「看起来还能再压一压」的事，结论都是不做：

- **镜像层缓存**：`type=registry` 缓存要求 buildkit 信任制品库的 CA，而默认 buildx 用的是 docker 驱动的内嵌 buildkit——它既不支持 cache export（日志 `skipping cache export for empty result`），取令牌时也报 `x509: certificate signed by unknown authority`。换成自建 `moby/buildkit:rootless` 容器再套一层 rootlesskit 起不来（`newuidmap: Could not set caps`）。两条路的具体报错都记在[容器镜像](docs/container-images.md)的已知限制里，别再重试。
- **加核**：`cpus: 16` 让六条镜像快 14–28%，但**端到端一秒没变**（276s，此前中位数 280s）。11 条流水线并行，总时长由最长的那条决定，而 `go-core` 加核后 270s vs 262s，等于没动——那一段是 `go build -race` 的链接加 Python 冒烟脚本，不吃并行。配额反而要多花约 65%（核时 = 核数 × 时间），已回退。

真正决定 CI 时长的只有 `go-core`，它那 4m30 里六成是 `安装 API 与账号恢复控制台冒烟`（160s）。这一段拆开看，140 多秒全花在 11 个用例串行执行上，而整段 CPU 占用只有 17%——时间在等进程启动、等 HTTP、等落库，不在算。改成 4 路并发后该阶段 61.5s，`go-core` 4m30 → **3m01**，构建总时长 280s → **220s**。检查项一条没减（11 用例 / 42 项检查，并发前后逐项比对一致）。

现在 `go-core`（3m01）与 `browser-e2e`（2m50）几乎并列为关键路径，再往下压要同时动这两条。

细节与三个「退回全跑」的情况见 [查询 CNB 的 CI 状态](docs/ci-cnb-status.md)。

## npm 行为变化项（2026-11-28，批次 D1–D4，已完成）

方案见[工具链升级方案](docs/toolchain-upgrade-plan.md)。一个包一个提交，避免产物变化时分不清来源。

**D1 `better-sqlite3` 13.0.3 → 13.2.0**：内置 SQLite 3.53.4 → 3.54.1；改用 `prebuilds/` 分发，不再触发 node-gyp rebuild，覆盖 8 个平台（含 CI 的 linux-x64/arm64）。

**D2 `pagefind` 1.5.2 → 1.6.0**：分词换 ICU4X，是这批唯一会改索引的风险项。用三篇受控中文语料建索引，在真实 Chromium 里跑 11 个查询（整词、词前缀、词中片段、英文、单字、多词），**两版命中总数与排序完全一致**；索引 hash 变了说明格式确实重写，但检索行为没变。索引数据 1868 → 2335 字节（3 篇），WASM 反而从 68199 降到 55400。真实站点构建产物做浏览器实拍，`?q=` 与「输入 + 回车」两条路径都正常。

**同时更正两处记载错误**：原文说「词中片段不命中」，实测 1.5.2 下 `发模`、`据库` 都命中；原文引用的 `tests/search-quality.test.ts` 不存在，实际是 `tests/theme-search.test.ts` 与 `tests/dream-search.test.ts`。

**D3 `@playwright/test` 1.63.0 → 1.65.1**：chromium 1243 → 1255、firefox 1543 → 1572、webkit 2359 → 2388。1.65 的 chromium 改用 Chrome for Testing，下载路径变成 `builds/cft/`；已逐条验证 npmmirror 镜像有对应包（5 个 linux 包 + 本机 arm64 全 200），CI 不会因下载失败而红。e2e 结果与 1.63 下逐项一致（7 通过 + 1 次重试后通过）。

**D4 `vite` 8.3.8 → 8.4.0**：被 astro 也 dedupe，站点与后台共用同一个 vite，两条构建都已验证。manifest 因 worker chunk 进入而从 103 涨到 412 条，但这些条目不带 `isEntry`，不进首屏计算；预算脚本的去重逻辑也防住了重复计数，首屏 142.6 KiB / 144.5 KiB 通过。`check-bundle-budget.mjs` 里「worker 不在 manifest」的过时注释已改准。新增 19 个 rolldown 平台绑定包，许可清单 911 → 930；三份 rolldown 并存（1.3.4 / 1.3.3 / 1.2.19），未做 dedupe。

批次 D 全部完成。批次 E 也已完成：`CONTRIBUTING.md` 补上 Node 切换方式、`libarchive` 的 keg-only 坑，以及「缺 libvips 时哪些检查必然失败、以 `go-core` 为准」；方案里 `parity-upgrade-plan.md` 状态行、go-jose 论证、本机 Node 与 libvips 安装已在前面各轮处理。工具链升级方案（A–E）到此收尾。

## npm 直接依赖升级（2026-11-28，批次 C）

方案见[工具链升级方案](docs/toolchain-upgrade-plan.md)。范围是补丁与兼容次版本，不含 major。

直接依赖 23 项：`hono` 4.13.23、`nodemailer` 10.6.1、`file-type` 22.3.0、`otplib` 13.6.0、`tar` 7.5.24、`@smithy/node-http-handler` 4.14.2、`shiki` 4.6.0、`hast-util-to-text` 4.0.5、`unist-util-visit` 5.2.0、`vue` 3.5.46、`@codemirror/state` 6.7.6、`hash-wasm` 4.13.0、`@vitejs/plugin-vue` 6.0.11、`vue-tsc` 3.3.14、`eslint` 10.16.0、`typescript-eslint` 8.74.0、`eslint-plugin-vue` 10.12.1、`prettier` 3.10.1、`tsx` 4.23.15、`globals` 17.14.0、`@types/node` 26.6.11、`@types/ali-oss` 6.23.5、`@types/nodemailer` 8.0.2；主题工具 `parse5-sax-parser` 8.0.1 与 `semver` 7.8.6。传递依赖 49 项变化，lock 从 909 到 911 个包（`vue-tsc` 新增的 volar 依赖链）。

两处刻意不升：`vite` 8.4.0 改了构建器行为，`tar` 8.0.2 是 major，都留给批次 D。`fast-xml-parser` 已在批次 A 升过。

`shiki` 是这批唯一会改渲染产物的，用同一段含中文注释、模板字符串与 HTML 转义的 TS 代码在 4.4.3 与 4.6.0 下各渲染一次，输出逐字节相同（5991 字节）。

验证：`npm audit` 0 条；523 项单测（522 通过、1 跳过、0 失败）；chromium e2e 8 项（7 通过、1 次重试后通过，仍是 `draft-recovery` 的既有时序 flaky）；`check`/`lint`/`check:format`/`check:repository`/`check:private`/`check:ai`/许可清单/admin 构建与分包预算/站点构建全过。

## Go 依赖升级（2026-11-23，批次 B）

方案见[工具链升级方案](docs/toolchain-upgrade-plan.md)。Go 工具链不动，只升依赖。

直接依赖 18 项：`govips` 2.18.0 → 2.20.0、`sigstore` 1.10.6 → 1.11.4、`aws-sdk-go-v2` 1.46.0 → 1.48.0（含 `credentials` 1.21.3、`s3` 1.116.0）、`mcp go-sdk` 1.7.0 → 1.8.0、`cbor` 2.10.0、`blake3` 1.5.3、`webauthn` 0.18.2、`sqlite3` 1.14.53、`aliyun-oss` 1.6.1、`cos` 0.7.77，以及 `x/crypto` 0.59、`x/net` 0.63、`x/sys` 0.50、`x/text` 0.44、`x/image` 0.48、`x/mod` 0.43。

**`go get -u=patch` 不等于「只动补丁号」**：Go 把 v0/v1 里的 minor 当兼容升级，所以 `aws-sdk` 直接从 1.46 到 1.48，`ory/x` 0.0.665 → 0.0.729 把 `gobuffalo/pop/v6` 换成了 `ory/pop/v6` 6.3.1。这也是为什么没有用 `go get -u ./...`——那会把 `cloud.google.com/go` 从 v0.110 抬到 v0.123，diff 不可审。

`sigstore` 1.11.4 把 `go-jose/v4` 4.1.9 带进依赖树；`fosite` 仍用 v3，所以 v3 不会消失，但将来 fosite 迁到 v4 时可以直接删。许可清单 101 → 102 个模块。

验证：`go build`/`go vet`/`go test -race` 全部通过；`npm run test:go:native` 通过（本机新装 ffmpeg 9.0.2，之前跑不了）；`govulncheck` 0 条符号可达；`npm run verify:go` 通过（HTTP 差分 36 例、接管演练 3 阶段）；`test_updater.py` 4 项通过。

**最终以 `go-core` 流水线为准**：本机 libvips 8.18.7、CI 8.14，govips 里 8.15+ 的接口走条件编译，本机通过不代表裁剪分支也通过。

**CI 抓出两个本机发现不了的问题，都已修**：

1. **许可清单平台相关**：`go-core` 报 102 → 103，多的是 `klauspost/cpuid/v2`（只在 amd64 被导入）。arm64 Mac 生成时静默漏掉，本地 `--check` 通过、CI 必红。改为固定 `GOOS=linux GOARCH=amd64` 解析 + `-e`，并给 `--check` 加差异摘要——这次定位就是靠它打印出「新增 cpuid」。
2. **测试硬编码 `/tmp`**：CI 的 `/workspace` 与 `/` 是两个设备，产物跨设备 rename 会 EXDEV（`.cnb.yml` 头部早有记录）。`dream-search` 与 `dream-site` 改用 `tmpdir()`，「临时目录在仓库外」的断言放宽到允许 `.local/`（已被忽略，CI 的 TMPDIR 正指向那里）。

最终 `933d692` 的 11 条流水线全绿：`validate` 1m49s、`go-core` 9m07s（含 govulncheck 与 native 测试）、其余 9 条通过。

顺带修了 `ci:status` 的一个缺陷：`--watch` 只在启动时取一次 token，跨过 24 小时有效期就 401 退出；现在 401 时会强制刷新并重试一次。

## 安全依赖升级（2026-11-23）

方案见[工具链与依赖升级方案](docs/toolchain-upgrade-plan.md)，本轮只做批次 A。

**Go 这条线不需要动。** 官方最高稳定版就是 1.27.4，与本机工具链、`go.mod`、六个 Dockerfile 摘要、`.cnb.yml` 的镜像一致，`generate-go-notices.py --check` 也通过。再改任何一处只会让三处声明失去一致性。

**真正要修的是依赖。** hono 4.13.14 落在 GHSA-h7mg-cq63-vhpq（CVE-2026-126358）影响区间 `<=4.13.15`：RegExpRouter 在带编码行终止符（`%0A`/`%0D`/`%E2%80%A8`/`%E2%80%A9`）的路径上跳过通配中间件，`app.use('/api/*')` 上的鉴权对这类请求不生效。升到 4.13.20，`@hono/node-server` 升到 2.1.11。用 4.13.14 做过对照：4 个路径中间件全部被跳过，4.13.20 全部生效。回归测试落在 `tests/hono-wildcard-middleware.test.ts`，断言真实 `createApp` 在这四种路径上仍输出第一层中间件的响应头且未认证不返回 200——这条在旧版上会红。

升完 hono 后 audit 才显出被遮住的两条：astro ≤7.4.6 的动态标签名属性注入（GHSA-mh32-jxcr-mh9f）与 fast-xml-parser ≤5.11.2 的二次方 CPU 消耗（GHSA-474x-hrwr-fgx4），分别升到 7.4.13 与 5.12.1。`npm audit` 从 4 条到 0。

**顺手修掉一处会误导人的注释**：`.cnb.yml` 原文写「剩 4 条 low 全出自 KaTeX 0.16 那条链」，实际那 4 条来自 hono，KaTeX 早已被 `overrides` 顶到 0.19.1。数字巧合对上、内容相反，会让人以为「修不了」而放过真正的洞。

**本机环境补齐**：Node 22.23.3 → 24.22.3（`engines` 要求 ≥24.16 <25），装 pkg-config 与 libvips 8.18.7，`go vet ./...` 与 `govulncheck` 首次在本机通过。后者报 0 条符号可达，`go-jose/v3` 的三条落在「导入但不可达」，与 10 月那轮的论证一致。libarchive 是 keg-only，需要 `PKG_CONFIG_PATH=/opt/homebrew/opt/libarchive/lib/pkgconfig`，否则 govips 的 `pkg-config --cflags vips` 会断在 `libarchive`。

验证：523 项单测（522 通过、1 跳过、0 失败）、chromium e2e 8 项（7 通过、1 次重试后通过）、`audit` 0 条、admin 构建与分包预算、站点构建、仓库/私有/历史/格式/许可清单全部通过。`test:go:native` 仍缺 ffmpeg，以 CI 为准。

## 文档全量对齐（2026-11-23）

批次 1–7 之后把文档按代码核了一遍，19 份有改动。

**修掉的不实陈述**：`theme-system-design.md` 列了 `SiteHead`，代码里从来没有这个组件，同段还漏掉了批次 1–4 新增的 `Metrics`/`Breadcrumb`/`ShareBar`；`go-core-migration-design.md` 的 Go 版本停在 1.27.3；`input-validation.md` 结尾「业务 API 尚未实现」是九月的记录，现在读起来像现状。

**补上缺的**：SDK 文档新增「分享、热度与面包屑」一节和全部新导出（海报绘制、搜索结果归一化、表情插入）；接口契约补四个搜索推送端点；根 README 补搜索推送与读者侧能力；写作文档补 `adminUrl` 登录入口与留言表情。

**一条运维边界此前三份文档都没写**：搜索推送凭据在数据目录的上一级 `credentials/search`，不在 `/data` 与完整备份里。换主机恢复后三条通道会显示「未配置」，文件要重新放置。这属于"恢复后才发现"的问题，写进了 operations、operations-configuration 与 deployment。

**顺带加固**：`import-stats --apply` 原本会为写错的 `--db` 新建空库，再以「写入 0 条」失败——报错看起来像数据问题，实际是路径写错。现在两种模式都要求库已存在。

`release-readiness.md` 补了两条未闭合项：搜索推送没对真实接口发过请求、后台页没做浏览器实拍；历史计数也还没写入真实数字。这些不是"待办清单"，是"别把它当成已验证"的提醒。

## 旧站体验补齐·批次 7：B3/B6 预留（2026-11-23）

计划里这两项本来就是"只预留、不实现"。做的时候把"预留"落成了可以验证的东西，而不是两个空字段。

**评论身份字段。** `PublicComment` 加了可选 `provider` / `subject`，Go 用 `omitempty` 序列化——匿名评论的载荷与现在逐字节相同，前端不需要判断"这个字段是不是空"。站点构建里有一层评论字段白名单（`publicCommentFields`），用来挡住审核状态、邮箱之类不该公开的列；这两个字段一并加进去了。不加的话，将来核心真写了 provider，构建期会把它悄悄裁掉，而且没有任何报错——这种"预留了但用不上"最费时间。

**能不能被伪造。** 客户端在 `CommentInput` 里塞 `provider: "github"` 会怎样？实测是契约接受、静默丢弃（zod 默认剥未知键）。测试把这条行为固定下来：要么拒绝、要么丢弃，但公开载荷里绝不能出现 `github`。这条断言比"字段存在"重要得多——身份字段一旦可被客户端声明，等于给全站评论发了一张任意身份的通行证。

**没有加存储列。** 想加来着，查了一下发现 `schema.sql`、`seeds.json`、`schema-model.json` 都是从 `tests/fixtures/migration/node-baseline/` 同步过来的结构基线，`checkSchema` 会逐列比对。为了两个暂时没人写的字段去动迁移基线，收益远小于风险，也超出"本轮不实现"的边界。所以 Go 侧永远返回空、Node 侧不发，等 OAuth 真做的时候连列带写入路径一起加。这个决定写进了 `docs/api-contract.md`。

**联系表单草案**（`docs/contact-form-design.md`）。按"独立内容类型 `form` + `form_submissions` 表"写，但把几个容易反悔的点定死了：

- 提交记录必存 `form_revision`。修订不可变，存了它才能还原"提交时表单长什么样"；只存 payload，博主改一次字段，历史提交就变成一堆没有标签的键值。
- 不存 IP，与评论一致只存访客令牌哈希。
- 提交永远不进 `ContentBundle`——表单页是公开内容，提交是私信，这两件事在任何快照、搜索索引、导出接口里都不该相遇。
- 通知走队列（镜像 `reply_notifications`），HTTP 响应不等 SMTP。

验证：`go test ./internal/content ./internal/interactions`、`npm test`、`tsc`、lint、`check:repository`（1070 路径 / 117 文档）、`check:private`、`check:format`。

## 旧站体验补齐·批次 6：迁移适配（2026-11-23）

这一批不搬数据，只把搬迁要用的三件工具补齐。

**导入器有两份实现，这是个隐患。** 文档里一直写的是 `npm run import:halo`（TypeScript），Go 侧还有一个 `sedge import-halo`。原先两份都把 `kind` 写死成 `post`，也就是说不管走哪条路，独立页面、友链、瞬间都会被导成文章。这次两边都改，但判定逻辑上移到清单——`tools/preflight/inventory.mjs` 输出每条内容的 `kind`（frontmatter 的 `type`/`kind`，其次正文 `data-content-type` 标记，都没有才按文章处理），两个导入器只负责同一张映射表。把「猜类型」的代码只留一处，两边就不可能给出不同答案。

**友链和瞬间会被扩展开关挡住，这是对的行为。** 第一次跑测试时四条记录里有两条报 `PLUGIN_DISABLED`，我一开始以为是 bug，查下来是 `content.Save` 在插件未启用时拒绝保存。没有改成「跳过检查」——静默降级会让人以为导入成功，而集合页永远空着。改成如实报错、文档写明先启用扩展，重跑同一份清单就能补齐，已导入的显示 `unchanged`。

**历史计数不造假数据。** 旧站只导出汇总（11,972 阅读 / 62 赞），没有逐条浏览记录。如果把它们写成 `views` 表的行，重建或恢复备份会把它们再算一遍。所以单独存 `legacy_stats`，读取时相加；Go 的 `content.Snapshot` 与 Node 的 `snapshot()` 都改，回退到兼容核心时数字也不会突然归零。撤销路径是 `--clear`，`--clear --file --apply` 等于整表替换。

`import-stats` 默认 dry-run，按严格 JSON 解析。这一条是刻意设计的：如果用宽松解析，把 `views` 写成 `view` 会被当成 0 写入，等于静默清空真实数字。未知字段、负数、重复 id、超过 10 亿的计数一律拒绝。

**媒体复核只给建议，不动地址。** `tools/preflight/media-recheck.mjs` 沿用 9 月那轮的方式（无 Referer、并发 6、Range 失败再普通 GET），输出 `url → status → 建议动作`。9 月的 72 个死链有一部分已经恢复，必须重测才能定方案，工具不自动替换。

顺带把上一轮说的对账扫描补上了：入队发生在部署事务提交之后，进程在间隙里退出就会漏推。核心每 5 分钟扫一次最近 7 天内「全部目标成功、没有推送记录」的发布补入队，每轮 5 条，同一条不重复处理。窗口收窄是刻意的——刚启用推送时不该把几个月前的历史地址一次性倒给搜索引擎。

测试过程中还发现一个真实缺陷：`tools/import-halo.ts` 用 `openDb` 打开库后没有调用 `ensureExtensions`，在全新数据库上插件表是空的，友链与瞬间会全部 `PLUGIN_DISABLED`。已在导入器里补上（幂等播种），测试也覆盖了「未启用 → 报错 → 启用后重跑成功」这条路径。

验证：新增 Go 单测 15 项（对账 7、快照基线 2、计数导入 6）、TS 单测 2 项（四类导入、未知类型与缺网址）；`go test ./internal/content ./internal/operations ./internal/searchsubmit ./internal/releaseworker ./internal/database` 全过；`npm test` 全量见提交说明。命令行端到端跑过 dry-run / apply / clear 三条路径，表内容与报告一致。

## 旧站体验补齐·批次 5：搜索推送（2026-11-23）

三条通道一起做：百度、必应（IndexNow）、Google。都走标准库 HTTP，不引第三方 SDK。

**触发点是"全部目标成功"而不是"构建完成"。** 放在 `recordDeploymentResult` 里判断该 release 的所有 deployment 是否都 `succeeded`；`superseded` 不算成功，有失败目标就一直不推。回调是 best-effort：推送出错不会把已经成功的发布改成失败，搜索推送再重要也不该反过来影响上线。

**Google 每次只提交最新的 5 条。** 官方口径 Indexing API 只保证招聘与直播类页面，普通文章可能返回 200 却不进索引，配额约 200 条/天。逐条调用意味着一次发布能产生上百个请求，既拖住共享 worker 租约又毫无意义。所以它默认关闭，启用时必须在后台确认这条限制，批量上限写死在代码里并在界面说明。

**凭据只从文件读。** `$SEDGE_ROOT/credentials/search` 下的三个文件，不进 settings、不进数据库、不进日志；`CredentialStatus` 只回答"有没有"。测试里专门断言返回值里不含令牌内容。Google 服务账号的 `token_uri` 被强制校验为 `https://oauth2.googleapis.com/token`，防止被改成任意地址外带 JWT。

**两处防御值得记。** 其一，所有请求的 endpoint 都要过主机白名单：生产传死表里的域名，测试注入自己的回环地址，任何别的 host 直接判永久失败。其二，IndexNow 的 429 被单独拎出来当瞬时失败——它落在 4xx 区间，按"4xx 不重试"会被误判成永久错误。

联调时还发现一个此前不知道的回归：批次 4 改了三个主题的 `Content.astro`，`apps/core-go/internal/themes/testdata/builtin-digests.json` 里的摘要没跟着更新，`go test ./internal/themes` 直接红。用 Node 侧 `inspectThemeDirectory` 与 Go 侧各算一遍，三个值完全一致后才改的 JSON——这样这条测试仍然守着"两边算法相同"，而不是变成自己验自己。

验证：`go test ./internal/...`（除 `imageprocess` 因本机缺 `pkg-config`/vips 无法编译，CI 有该依赖）、`npx vue-tsc`、`npm run build -w @sedge/admin`、`npm run check:bundles`。新增单测 20 项：JWT 公钥验签与过期、三通道请求体、4xx 与 429 的分类、Google 批量上限、白名单拒绝、URL 收集与截断、幂等入队、退避重试、跳过未配置凭据、重试重置、设置修订冲突、主题摘要一致性。App 级 401 断言也加了新路由。

## 旧站体验补齐·批次 4：搜索覆盖瞬间与评论表情（2026-11-22）

**B1 的前提在 spike 里被推翻了。** 我原以为 `/moments` 一页多条目只能整页命中，实际上每条瞬间本来就有独立页面（`/moments/<slug>`）、各自带 `data-pagefind-body`，早已被索引。真正的问题是列表页把同样的正文又索引了一遍，一次查询返回两条，其中一条的摘要还是整页拼接的。

修法因此变成“去重”而不是“加索引”：集合列表页的条目统一 `data-pagefind-ignore`，正文交给详情页；订阅（feeds）条目没有详情页，保持随列表页索引。分条锚点也验证可行（给标题加 `id` 后 Pagefind 会生成 `/moments#moment-a` 这样的 `sub_results`），但既然有详情页就不再用它，免得同一内容有两个入口。

类型标注踩了一个坑：最初把中文「瞬间」写进 `data-pagefind-meta="type"`，前端按 kind 查表映射，结果徽标全空——meta 里是中文，表里键是英文。改成 meta 存机器值（`moment`/`post`/`moments`）、前端映射中文；同时把元素文字改成内联形式 `type:moment`，否则那个英文词会混进正文摘录（实拍时看到“换了新的显示器. moment 测试作者…”）。

中文分词实测：整词与词前缀命中（`许可证`、`许可`），词中片段不命中（`可证`）。这是 Pagefind 的分词粒度，不是配置问题；它换来的是纯静态索引，核心停机时搜索仍然可用。

**B2 评论表情**：24 个 Unicode 表情，插入到光标处（有选区时替换选区），超出 5000 字上限时整段放弃而不是截断。Esc 收起并把焦点还给“表情”按钮，点击面板外也收起；document 级监听在元素被移除后自行解绑，避免局部导航反复挂载时越积越多。

验证：`npx tsc --noEmit`、`npm run lint`（0 error）、`npm run check:themes`（29 个 `.astro`）、`npm run theme -- check themes/dream`（26 页）、`tests/dream-search.test.ts`（真实构建 + 索引页数断言）、`tests/theme-search.test.ts` 5 项、`tests/theme-comments.test.ts` 5 项、`tests/theme-sdk.test.ts` 10 项、`tests/theme-site.test.ts` 2 项、`tests/dream-site.test.ts` 6 项、`tests/theme-share.test.ts` 6 项、`tests/extensions-contracts.test.ts` 8 项，共 43 项全过。仓库检查 1050 路径 / 116 文档，私有 0 违规。

**浏览器实拍**（Edge + Playwright，临时构建一份带瞬间的站点）：搜「显示器」只返回一条 `/moments/display/`，徽标「瞬间」，摘要干净；搜「ESP32」返回文章、徽标「文章」；表情面板展开、插入 😀、插入后自动收起、Esc 收起并回焦，控制台零错误。这次实拍直接抓出了上面两个 meta 问题，纯单测发现不了。

实拍还顺带修了两处既有缺陷：其一，文章摘录里混着“测试作者 / 1 分钟阅读 / 0 条评论”这类页面元信息，给 `.eyebrow` 与 `.post-meta` 加 `data-pagefind-ignore` 后才干净，三个主题同步；其二，`shared.css` 的全局输入框规则把 `checkbox`/`radio` 也设成 `width:100%; min-height:44px`，勾选框被撑成整行色块且与文字分行——改为只作用于文本输入，并给勾选框标签加 `.checkbox-field` 行内对齐。

## 旧站体验补齐·批次 3：分享海报与登录入口（2026-11-22）

本批是第一次改到 `packages/contracts`，因此连带再生了 Go 侧契约。

**A7 分享海报**：新增 `theme-sdk` 的 `share-poster.ts`，纯 Canvas 绘制 1080×1440 图片，含封面、标题、摘要、站点名、日期、二维码与短地址。没有引入 html2canvas 之类的截图库——那类库要遍历样式、还原字体，产物不稳且体积大；这里直接按坐标画，可控且只多 7 KB。

两处细节值得记：其一，封面按 `crossorigin="anonymous"` 加载，取不到或画布被污染时重绘无封面版，`renderPoster` 返回 `withCover` 让状态行如实说明，绝不让一张跨域图把按钮搞挂。其二，中文折行加了行首禁则——逗号、句号、右括号不许落到行首，宁可让上一行轻微溢出；这是实拍时发现摘要第二行以“，”开头才补的。二维码复用构建期生成的 SVG（提到 360px 再栅格化到 200px），避免客户端再打包一个二维码库。

**A10 登录入口**：`SiteSettings` 新增 `adminUrl`（可空，HTTP(S)、无查询参数与片段）。Go 侧站点设置本就是 `json.RawMessage` + Zod schema 校验，所以只需再生 `schema.generated.json` 与 `agent-catalog.generated.json`，没有手写 Go 结构体。后台“站点地址与互动服务”加输入框，旧实例加载时补空串。Dream 在导航右侧渲染“登录”（手机只留图标），`rel="noopener"`，地址为空则不显示。

顺手修了一处隐患：海报主色原本打算用站点 accent，但 Dream 的主题主色是 `page.options.accent`（默认 `#087f9c`），与站点 accent 无关。改成运行时读 `--theme-accent`，依次回退 `--accent` 与品牌青，第三方主题也能拿到正确颜色。

验证：`npx tsc --noEmit`、`npm run lint`（0 error）、`npm run check:themes`（29 个 `.astro`）、`npm run theme -- check themes/dream`（26 页）、Go `internal/contracts` 测试、`tests/theme-share.test.ts` 6 项（新增海报尺寸、文件名清理、短地址、折行与禁则）、`tests/dream-site.test.ts` 6 项（新增海报按钮数据、二维码内联、登录入口 href 与 rel）、`tests/theme-site.test.ts` + `tests/theme-sdk.test.ts` 12 项、`tests/core.test.ts` 16 项全过。仓库检查 1045 路径 / 116 文档，私有内容 0 违规。

**海报用真实浏览器实拍过**：用 esbuild 打包 `share-poster.ts`，在 Edge（Playwright `channel: 'msedge'`）里画含封面与无封面两版，导出 PNG 逐项核对标题折行、标点、二维码清晰度与底部署名对齐。产物留在 `.local/analysis/poster-with-cover.png`、`poster-no-cover.png` 与 `poster-preview.png`。

## 旧站体验补齐·批次 2：分享渠道、页脚统计与建站天数（2026-11-22）

在同一基线上继续 A6、A8、A9。

**分享**：新增 `theme-sdk` 的 `ShareBar.astro` 与 `share-links.ts`。渠道为 QQ、QQ空间、微博、微信（展开二维码）、复制链接；外链全部走固定模板并重新编码 URL 与标题，`noopener noreferrer nofollow` 齐全；微信没有分享地址，因此只给二维码；复制按钮用 `navigator.clipboard`，失败时把地址回显到状态行让读者手动复制。`ContentExtras` 增加可选 `shareChannels`，Dream 从主题配置传入，未配置时五渠道全开。原有的 `ShareCode`（纯二维码）保留在 SDK 里，第三方主题仍可用。

**页脚统计**：`footer.stats` 可选文章/留言/阅读/喜欢四项，数字取 `page.aggregates.stats`（构建期快照，与 A8 的决定一致），带 `tabular-nums`。

**建站天数**：`footer.startDateStyle` 选 `uptime` 时输出 `<span data-uptime data-start>`，静态 HTML 仍是“始于 2020.01.02”的 `<time>`（禁用 JS 时可用），`reading.ts` 挂载后改成“已运行 N 天 N 时 N 分”，按分钟刷新并在卸载时清理定时器。

验证：`npx tsc --noEmit`、`npm run lint`（0 error）、`npm run check:themes`（29 个 `.astro`）、`npm run theme -- check themes/dream`、`tests/theme-share.test.ts` 3 项、`tests/dream-site.test.ts` 6 项（新增分享渠道数量、微信不出现、页脚统计与 uptime 占位断言）、`tests/theme-site.test.ts` + `tests/theme-sdk.test.ts` 12 项全过。

## 旧站体验补齐·批次 1：列表与详情元信息、面包屑（2026-11-22）

基线 `791d82d`，方案见[旧站体验补齐方案](docs/parity-upgrade-plan.md)。本轮做 A1（列表四项元信息）、A2（详情评论数）、A3（热度）、A4（面包屑）。

**热度公式是反解出来的，不是猜的。** 抓现站首页 10 张卡片的 `(访问, 评论, 赞, 热度)` 做拟合，得到 `heat = views / 10 + likes * 2 + comments * 3 + 24`，10 组样本逐位命中（1296/0/11 → 175.6，2495/1/6 → 288.5，931/0/0 → 117.1）。公式与基础分放在 `packages/theme-sdk/src/heat.ts`，样本写成表驱动测试，改常量会立刻红。

**两处原判断被推翻。** 其一，现站没有“上一篇/下一篇”，文章页那个 `post-navigation` 块是**相关推荐**（两篇），主题配置里也没有对应开关；而新站 Dream 早已渲染 `page.previous/next`，所以 A5 不是补齐项，反向是新站多给的能力，本轮只补测试不写新代码。其二，现站的“热度”是服务端模板算好的，页面里没有前端计算逻辑，只能靠样本反解。

改动：新增 `theme-sdk` 的 `Metrics.astro`、`Breadcrumb.astro`、`heat.ts`、`metrics.ts`；Dream 的列表卡与文章页接入，`Layout` 输出三层面包屑（含 `BreadcrumbList` JSON-LD）；`settings.schema.json` 增加 `list.showMetrics`、`list.metrics`、`article.showCommentCount`、`article.breadcrumb`，全部给默认值，旧配置不受影响。

验证：`npm run check`、`npm run lint`（0 error）、`npm run check:themes`（28 个 `.astro`）、`npm run theme -- check themes/dream`、`tests/theme-metrics.test.ts` 3 项、`tests/dream-site.test.ts` 6 项（含新增的元信息四项与面包屑三层断言）全过。未做：浏览器实拍对照、主题版本号升级（等 A/B 全量完成统一升到 1.2.0 并同步文档）。

## 首次 Linux 真机彩排：整套编排跑起来了，并修掉一个必然起不来的配置（2026-11-03）

环境：WSL2 Ubuntu 26.04.1（x86_64，内核 6.18.54.1-microsoft-standard-WSL2），Docker 29.9.2 / Compose v5.7.0，仓库复制到 ext4 的 `~/SEdgeBlog`（不放 `/mnt/c`，那里 `chown` 静默无效）。镜像用 CNB 上已有的 `sha-ec3e3727`，不本地构建，因此绕开 `Dockerfile.media` 的 `apt-get` 长尾。

跑通的顺序：`prepare-hosted.sh` → 启动前 `compose run … -T core setup`（"管理员已创建"）→ `compose up -d` → controller healthy → `/health` 返回 `{"status":"ok"}`、`/admin/` 返回 200、监听只在 `127.0.0.1:3999` → `verify-hosted.sh` 全项通过（exit 0）。

真机才拿得到的数字与事实：

- `stat -c '%g' /var/run/docker.sock` = **986**，与示例里的 1000 不同——照抄示例会让控制器进不了 socket 组。
- 六个目录 `1000:1000 700`、十份配置 `1000:1000 600`、`blog.sqlite` 与安装标记 `1000:1000`，`stat -c` 读回的值与 `chown` 语义一致（这一层正是 Docker Desktop 上被 virtiofs 映射掉、证明不了的）。
- 密钥环解码 32 字节且保留 `=` 填充；`instanceId` 57f93d62-… 与 `runner-tokens.json` 的键一致；`core-token` 64 字符、初始密码 32 字符。
- `docker compose config -q` 通过；`mem_limit` 384/128 MiB、`GOMEMLIMIT` 240MiB/72MiB 与 `resources.yaml` 档位一致。

**修掉的阻断**：`prepare` 把 `disk-slots.json` 写成 `[]` 却照常注册 `upload` 执行器，控制器因此启动即退出（`executor upload: no verified disk slot fits its byte and inode ceilings`），`core` 因 `service_healthy` 不满足而不启动——按文档操作必然卡在这里。现在槽位为空就不注册 `upload` 模板，并在旧模板仍含 `upload` 时直接报错。`docs/container-images.md`、`docs/go-container-deployment.md`、`docs/go-runner-uploads.md` 同步更正了「空 `disk-slots.json` 允许启动」这句错的表述。

**另外两处**：`docker login docker.cnb.cool` 会报 `unauthorized`——CNB 的令牌端点在请求不带 `scope` 时返回空响应体，而 `docker login` 的探测恰好不带；`docker pull` 一定带，所以同一份令牌能拉不能登。已在文档里给出等效的写 `config.json` 做法。`prepare` 以 root 运行，凭据必须落在 `/root/.docker`，这是 `sudo` 换 HOME 带来的第二个坑。

**方法上的教训**：在 Git Bash 里用 `wsl.exe … -c 'cmd; echo $?'` 测退出码不可信——`$?` 会被宿主机提前展开，一度让我把「8 项失败却 exit 0」当成脚本 bug。改为一律取 `wsl.exe` 自身的退出码。

没做的：`npm run test:go:stack`（要本地构建五个镜像，`Dockerfile.media` 的 `apt-get` 仍慢）；上传执行器未启用，因此上传链路未这次验证；1Panel 面板侧（反代、面板镜像仓库、备份）仍未碰。

## 复核托管流程：修掉两个会直接卡死的顺序错误（2026-11-02）

对象是 `c1f43cb`（面板托管绑定目录）与 `8dc6750`（`run_frozen` 参数顺序）两个提交。上一轮记录写着「本机没有 Docker」「Python 解释器无法启动」，这次先纠正：那是开发机（Windows）；验证机是一台装了 Docker 的 Mac Mini（macOS + Docker Desktop，Docker 29.8.2 / Compose v5.6 / Python 3.15），所以下面多数结论是实测，不是静态审阅。本节凡称「本机」均指这台 Mac Mini，与开发机区分。

两个阻断级问题，都是锁造成的：

1. **实例运行中重跑 `prepare-hosted.sh` 必失败。** `sedge serve` 在进程整个生命周期持 `blog.sqlite.core.lock`（`LOCK_EX`），而脚本第 9 步用 `instance inspect` 读 `instanceId`，对同一文件用 `LOCK_NB`。用真实二进制实测：持锁时任何子命令都被拒（`another core or CLI owns this database`）。后果是文档的「更新」一节（先跑 prepare 换 tag，再改 `.env` 重启）根本走不到改 `.env`。
2. **「先启动再建号」建不了号。** `sedge setup` 同样要拿这把锁，实测报同一个错。`docs/container-images.md` 原第 3 步的 `docker exec sedgeblog-go-core-1 sedge setup …` 因此永远失败。

处置：第 9 步只在 `runner-tokens.json` 还不存在时才读 `instanceId`——这个 ID 唯一的用途就是该文件的键，文件在就无需再读，运行中重跑因此成立；建号改成启动前用 `compose run --rm --no-deps -T core setup`。用 `compose run` 而不是手搓 `docker run`，是因为 `setup` 之前会走 `config.Load`，漏掉 `SEDGE_AUTH_ORIGINS` 一类变量时报的是配置错误而非缺参数。为此 `prepare` 现在把 `compose.hosted.yml` 放到 `$SEDGE_ROOT`（面板粘贴与建号共用同一份），并生成 32 字符随机密码到 `config/initial-password.txt`（`sedge setup` 要求 14–2048 字符，让人自己想密码是链上唯一没有校验的一步）。

顺带修掉四处会让问题延后暴露的地方：

- `prepare` 发现 `templates.json` 里的镜像 ID 与新拉取的 tag 不一致时打警告。它仍然不覆盖（模板按摘要冻结在跑任务的绑定），但静默保留会让「跑过 prepare 就以为升好了」。
- `prepare` 在 `data/blog.sqlite.installation.json` 存在时比对 `instanceId` 与 `runner-tokens.json` 的键。这正是「先 prepare 再拷旧库」错序的后果——控制器会把每次执行器调用判成 401，且只在渲染或构建时暴露。
- `verify-hosted.sh` 三处：密钥环解析先 `tr -d '\r\n'`（原来单行 `sed` 对手写多行 JSON 误报 503）；`SEDGE_CORE_MEMORY` 必须带单位（纯数字会被 compose 当字节数）；`controller.sock` 的 mtime 与控制器启动时间比较（`compose down` 不删 socket 文件，残留会假通过）。
- `tests/go-production-stack.py` 的 `teardown` 去掉 `down -v`：绑定目录下没有命名卷可删。

文档：`docs/container-images.md` 的 1Panel 一节从三步改为四步（建号独立成步并写明为什么必须在启动前），新增「从命名卷迁移」一节（先把旧卷拷到 `/opt/sedgeblog/data` 并 `chown`，再删旧 `.env`，**然后**才跑 prepare），数据目录表补 `.env`、`compose.hosted.yml`、`initial-password.txt`；`docs/go-container-deployment.md` 的建号段补上同一前提。

实测：`docker compose config -q` 对脚本生成的 `.env` 与手写等价 `.env` 均 exit 0（在 Mac 的 Docker Desktop 上跑）；用替身 docker 在 Linux 容器里把 `prepare` 端到端跑过两遍（`--version` 单行、`--describe` 的 64 位 `runtimeDigest`、`resources compose` 的 4 空格缩进解析出 `384m / 128m / 240MiB`、九个文件 `0600` `1000:1000`、`instanceId` 成为令牌键、密码 32 字符），第二遍输出全部是「已存在，保留/未改动/保留原档位」；`verify-hosted.sh` 在无容器时按预期报缺少 core/controller；`tests/deploy-compose.test.ts` 通过；`shellcheck -S warning` 只剩 `printf -v` 动态赋值导致的 `SC2154` 误报（改动前就有）。

这些结论要按层分开看，因为验证机是 macOS 而不是部署用的 Linux 服务器：

- **容器内的行为可以直接搬。** 锁竞争（`LOCK_EX` / `LOCK_NB`）、`config.Load` 的报错、`instance init` 写下的安装标记，都发生在容器的 Linux 内核里，与宿主是 macOS 还是 Linux 无关。
- **宿主层的结论不能搬。** 目录属主 `1000:1000`、`stat -c '%g' /var/run/docker.sock` 推出的 `SEDGE_DOCKER_GID`、`chmod 0600` 的实际生效，在 Docker Desktop 上走的是 VM 里的文件共享（virtiofs/gRPC-FUSE），uid/gid 是被映射的；Linux 服务器上这些是真权限位。也就是说「容器内 UID 1000 能写宿主目录」这一条仍未被真实 Linux 证明。

没证明的事：`npm run test:go:stack` 只跑到 phase 3——core 与 runner 镜像构建完，`Dockerfile.media` 卡在 `apt-get install libvips-dev`（每包 8–40 秒，39 分钟未下完），因此 compose up 之后的中断恢复、陈旧租约两段仍未执行；这是验证环境里 `apt-get` 的下载速度，不是脚本问题。若这台 Mac Mini 是 Apple Silicon，本地构建的是 `linux/arm64` 镜像而 CNB 产出的是 `linux/amd64`，跨架构的通过结果也不能直接当作生产的通过结果。`prepare` / `verify` 也只在替身 `docker` 下跑过，没有对真实 daemon 执行过，两个脚本的真机结论以首次部署为准。

补正（同日两次）：建号命令补 `-T`（`compose run` 默认申请 TTY，在面板一次性任务、`cron` 或脚本里执行会报 `the input device is not a TTY`，而 `setup` 不需要交互），`prepare` 的完成提示、`docs/container-images.md`、`CHANGELOG` 三处同步；本节原先用「本机」同时指开发机（Windows）与验证机，已分别写明。**第一版补正把验证机写成了「Linux 验证机」，是错的——实际是装了 Docker 的 Mac Mini（macOS）**，判断依据只看到 `uname` 没写、就按「Docker daemon 29.8.2 跑得起来」推成了 Linux。两台脚本都依赖 GNU coreutils（`stat -c`、`date -d`、`install -o/-g`），在 macOS 上只会停在 `stat` 上报一句对不上原因的错误，因此两个脚本现在都在前置检查里要求 `uname -s = Linux` 并给出明确提示。

## 面板托管减负：一条命令生成全部配置（2026-11-01）

上一轮把 1Panel 托管跑通了，但操作者要手抄**九份私有配置 + 十一项环境变量**，其中 `templates.json` 的镜像 ID、`resourceRevision`、`instanceId` 都得从运行结果里反抄。用户的实际反馈是「我自己都嫌它用起来太复杂」。本轮只降低上手成本，不动内核架构：core 与 controller 仍是两个常驻容器，三个执行器仍是一次性容器。

诊断先纠正一个误判：能自动化的部分 `tools/install/install.py` 的 `provision()` 早已实现（`resources generate`、`image inspect` 取 ID、`runner --check` 拿 revision、`instance init` 拿 instanceId、`bindings()` 拼 templates/executors），繁琐的真正原因是**这些能力没有对「手工 Compose + 面板」路线开放**，文档于是让人手抄。研究过程中另发现三个真问题：

1. `security-keyring.json` 没有任何工具能生成。它只出现在受管安装流程里，手工路线上缺这个文件时 `config.LoadKeyring` 返回 503 `SECURITY_KEY_UNAVAILABLE`——**不报错、不阻止启动，只在用户去开两步验证时失败**。
2. 面板只能粘一个编排文件，吃不到 `compose.resources.yml`，于是 `.env` 里写死的内存与 `resources.yaml` 的档位可能互相矛盾，而 `resourceRevision` 按后者冻结。
3. 命名卷让「预建库」不可能：`runner-tokens.json` 需要 `instanceId` 作键，而这个 ID 只能从已初始化的库读出，命名卷在宿主上看不见。

处置：`compose.go.yml` 与 `deploy/go/compose.hosted.yml` 的四个命名卷改为 `SEDGE_ROOT` 下的绑定目录，同时删掉 `SEDGE_GO_CONFIG_DIR` 与 `SEDGE_UPLOAD_BRIDGE_HOST_ROOT` 两个独立路径变量（路径全部从 `SEDGE_ROOT` 派生）。绑定目录同时解决三件事：面板备份能覆盖数据、脚本可以预建库拿 `instanceId`、与安装工具的数据布局一致。新增 `tools/deploy/prepare-hosted.sh`（只问 `--tag`/`--origin`/`--root`，其余从镜像自身推导，**已存在文件一律不覆盖**）与 `tools/deploy/verify-hosted.sh`（配置齐全度与权限、密钥环可解码、执行器镜像 ID 是否仍在本机、容器状态、core 未挂 docker socket、controller socket 已建立）。`docs/container-images.md` 的 1Panel 一节从十二步手工改为三步，`deploy/go/compose.env.example` 重写为按 `SEDGE_ROOT` 派生的说明。

本机验证：`tests/deploy-compose.test.ts` 通过（两文件仍逐行一致，仅差 `build:` 与两个镜像默认值）；YAML 解析确认两个服务、无顶层 `volumes:`；单独构造假输出验证了 `resourceRevision`/`instanceId`/`runtimeDigest` 提取、每个 kind 的 `maxInputBytes`/`maxOutputBytes` 提取、`resources compose` 的 `mem_limit` 与 `GOMEMLIMIT` 回填（含服务块顺序颠倒的情形）、密钥环 base64 解码为 32 字节；`check:repository`（1035 路径、115 份文档）、`check:private`（0 违规）、`check:format`、`git diff --check` 均通过。

没证明的事：本机没有 Docker，`docker compose config -q` 没有真跑过，两个脚本也没有在真实 Linux 主机上执行过——`prepare-hosted.sh` 的每个 `docker run` 参数姿态（`--network=none`、只读根、`-v` 在镜像之前）是靠与 `install.py` 逐项对照保证的，不是实测结果。`tests/go-production-stack.py` 已同步改为绑定目录（`host_dir()` 取代 `project_volume()`、`database_copy` 直接读宿主目录、预建四个目录并 `chmod 0777`、`teardown` 把容器计入「是否创建过」），但**未能本地执行**：本机的 Python 解释器无法启动（`ModuleNotFoundError: No module named 'encodings'`，`-I`、`env -i`、`PYTHONHOME` 均无效），所以这份改动只有静态审阅，需要在 Linux 主机或 CI 上跑一次 `npm run test:go:stack` 才算验证。上传工作盘仍是默认关闭（`disk-slots.json` 为 `[]`），面板宿主上开 loop 设备的风险未评估。

## 面板编排托管部署：1Panel 用 CNB 镜像（2026-10-29）

基线 `b4f220b/main`。目标服务器用 1Panel 管，需求是「编排交给面板托管、镜像用 CNB 构建好的」。障碍在 `compose.go.yml` 的每个服务都带 `build:`——面板编排执行的是 `up -d`，一旦镜像不在本地就会就地构建，产物不可复现，正好与上一轮镜像流水线的目的相反。

处置：新增 `deploy/go/compose.hosted.yml`，与 `compose.go.yml` 只允许两处差异——删掉 `build:`，把 `SEDGE_CORE_IMAGE`/`SEDGE_RUNNER_IMAGE` 从「有本地默认值」改成缺失即报错（否则漏配时面板会去找服务器上不存在的 `sedge-core:migration-v2`，报错指向一个莫名其妙的镜像名）。其余逐行相同，`tests/deploy-compose.test.ts` 守着：剥掉 `build:` 块、只归一化那两个镜像变量后，两个文件的有效行必须完全一致，不一致时打出第一处差异的行号与两边内容。故意让装配后仍保留的其他默认值（`SEDGE_CORE_MEMORY:-384m`、`SEDGE_PORT:-3000`、`SEDGE_DOCKER_GID`）保持严格可比——把它们一起归一化会让「顺手改了个默认值」这种漂移静默通过，实测把 `384m` 改成 `512m` 现在会红。

只允许那两处差异、而不是直接改上游文件，是因为 `compose.go.yml` 也是本机构建与 `tests/go-production-stack.py` 的入口，删掉 `build:` 会断掉那条线。

文档：`docs/container-images.md` 新增「用 1Panel 编排托管」一节（编排目录与项目名、`.env` 必填项、配置目录与权限、首次启动与建号、升级、与面板共管同一个 Docker 时的五个注意点），`docs/go-container-deployment.md` 的「启动与停止」加了二选一指向。`check:format` 的枚举加入这个 compose 文件。

本机验证：`tests/deploy-compose.test.ts` 通过且对漂移敏感（注入改动后复跑确认变红，再恢复）；`tsc --noEmit` 无错；`check:repository` 1030 路径 / 114 份文档、`check:private` 0 违规、`check:format` 通过；用 YAML 解析确认两个服务、无 `build:`、端口仍只绑 `127.0.0.1`、四个命名卷齐全。

没证明的事：本机没有 Docker，`docker compose config` 没有真跑过，文件正确性只由「与已在用的上游文件逐行一致 + YAML 可解析」间接支撑；面板侧行为（编排目录是否被当作项目名、环境变量页是否确实写 `.env`、镜像清理两档的边界）来自 1Panel 官方文档与实现说明，**没有在真机上核对**，因此文档对这几处写成「面板没有环境变量页就直接建 `.env`」这类两种情形都成立的说法，没有当成已验证结论；也没有在真实服务器上拉起过这套编排。

## 镜像发布：CNB 构建、服务器只拉取（2026-10-29）

基线 `7a39a51/main`。此前部署要么在服务器上 `docker build`，要么在本机出镜像再搬。问题不在于慢，而在于**产物不可复现**：构建机的 Node/Go/libvips 一换，镜像摘要就变，而 Go 路线里执行器与主题运行时都按摘要冻结（`templates.json` 存 `sha256:` ID），摘要一漂移，已冻结任务的绑定就对不上。

处置：`.cnb.yml` 在 `main` 推送时并行跑六条镜像流水线，产出 `core`/`runner`/`executor`/`media`/`upload`/`node` 六个镜像推到 CNB 制品库（`docker.cnb.cool/sorkai/sedgeblog/sedge-*`）。前五个与发行工作流构建的是同一套五镜像，`node` 是兼容/回退路线。构建与推送逻辑收在 `tools/ci/build-image.sh`：登录用平台注入的 `CNB_TOKEN`（走 stdin，不进日志），标签按提交算，`--build-arg` 把 `SEDGE_RELEASE_VERSION`/`SEDGE_RELEASE_COMMIT` 烧进 `internal/version`。

标签语义：`sha-<8 位>` 每个提交都有、部署用它；`latest` 跟着最新一次 `main` 构建前移；`v*` 标签构建额外推版本号。**`latest` 只表示最新构建，不表示最新通过检查**——镜像流水线与 `validate` 并行、互不等待，这条写进了 `.cnb.yml` 注释与文档，避免把「刚推上去」当成「已验证」。

几处刻意不做的事：镜像流水线不打进 `pull_request`（PR 是不可信事件，临时令牌只有制品库只读权限，推送必然 401，也不该让 fork 的代码往制品库写东西）；不做启动冒烟（rootless 边车下发布端口在任务容器里不可达，已在容器冒烟里踩过）；不做多架构（只出构建节点原生架构，服务器换架构要先换节点）。三者都写进 `docs/container-images.md` 的「已知限制」，不假装覆盖。

顺带补一件旧账：`.gitignore` 增加 `.workbuddy/`。上一轮 `git add -A` 把工作区记忆扫进了暂存区，靠显式路径撤回；加上忽略规则后才不会重犯。

文档：新增 `docs/container-images.md`（六个镜像、标签语义、服务器登录拉取、Node 与 Go 两条路线的接法、已知限制），`docs/README.md` 索引与 `CONTRIBUTING.md` 的 CI 段落同步改为「十一条流水线」，「Go 容器运行」的构建一节加了指向。

### 首次远端结果（提交 `0dea1de`，sn `cnb-448-1k63iqvnr`）

十一条流水线全部通过，六条镜像并行构建，从推送到结束约 7 分钟：`image-core` 338s / 50.2 MB、`image-runner` 135s / 55.0 MB、`image-executor` 289s / 276.0 MB、`image-media` 255s / 220.9 MB、`image-upload` 269s / 43.2 MB、`image-node` 404s / 475.5 MB，架构均为 `linux/amd64`。五条检查也全绿，`validate` 仍是 497 项测试、496 通过、0 失败、1 跳过，站点构建 8 页，分包预算通过——说明这轮只加了流水线、没有动检查项。

标签不是只凭构建日志自证：另取一次 registry 令牌从外部列标签，六个仓库都能返回 `latest` 与 `sha-0dea1de1`。

没有证明的事如实记下：`tag_push` 那条路径一次都没跑（只是配置解析与脚本行为），没有在第二台机器上真的 `docker pull` 过，也没有启动冒烟。详见[镜像发布证据](docs/evidence/container-images-2026-10-29.md)。

## 依赖审计清零（2026-10-29）

基线 `811cacd/main`。上一轮留下的唯一红灯是 `validate` 的 `npm audit --audit-level=high`：20 条公告（4 low、6 moderate、9 high、1 critical）。本轮清到 4 条 low，high 与 critical 归零，**阈值没有动**。

处置：手工钉四个直接依赖（`astro` 7.3.1→7.4.4、`sharp` 0.35.4→0.35.5、`wrangler` 4.140.0→4.155.0、`happy-dom` 20.14.0→21.0.4），其余走 `npm audit fix`。唯一 critical 是 `dompurify` 3.4.14→3.4.17（上游 `@milkdown/kit`）；high 级还有 `nodemailer`、`vite`、`zod`、`undici`、`devalue`、`source-map-js`。`happy-dom` 没有停在审计建议的 20.14.6——那条 SSRF 公告的范围是 `<=20.14.6`，停在 20.14.6 等于没修，所以按大版本升到 21.0.4，`npm run test -w @sedge/admin` 118 项全过作为代价证明。锁文件共 135 个包版本变化。

保留 4 条 low：全部来自 KaTeX 0.16 链（`katex`、`rehype-katex`、`remark-math`、`micromark-extension-math`）。修复版本是 KaTeX 0.19.1，而 `rehype-katex@7.0.1` 的 peer 是 `katex: ^0.16.0`，npm 上也没有支持 0.19 的新版本；审计给出的「修复」实际是把 `rehype-katex` 降到 1.2.0、`remark-math` 降到 3.0.1，那是 2021–2022 年的旧版本，降下去会破坏现有渲染契约，不算修复。该公告的前提是已存在原型污染，本身不构成独立攻击面，`--audit-level=high` 也不会因此变红。

连带改一处预算：`*updates*` 分块（主体是 `packages/contracts` 生成的 zod 校验器）因 `zod` 4.5.4→4.6.7 涨了 3.0 KiB raw / 1.5 KiB gzip，超了 92.8 / 25.4 KiB 的上限。上限调到 `100000/28200` 并在 `apps/admin/bundle-budget.json` 的 note 里写明公告号与原因；没有动 `chunkSizeWarningLimit`，其余分块与首屏预算不变。zod 的最低修复版本是 4.6.6，与 4.6.7 体积相同，钉到 4.6.6 省不下字节。

本机验证：`npm ci`、`npm audit`、`tsc`、lint、admin 118 项测试、admin 构建、分包预算、`check:repository`/`check:private`/`check:format` 均通过；`npm test` 的失败项与升级前逐条比对一致、无新增（ClamAV 缺失、符号链接 `EPERM`、`EBUSY`、`0600` 权限位）。`npm run build -w @sedge/site` 在本机跑不了——`apps/site/scripts/build.mjs` 要 `symlink` 仓库 `node_modules`，Windows 没有该权限，astro 7.4.4 的站点构建只能由 CNB 证明。

本轮未修改用户数据、云资源、发布标签或镜像。逐条清单见[依赖审计证据](docs/evidence/dependency-audit-2026-10-29.md)。

### 远端结果（提交 `b4ed41b`，sn `cnb-073-1k63d9dsh`）

五条流水线全绿，`validate` 第一次完整跑完：`npm ci` 30s → `audit:dependencies` 通过（4 条 low 不触发）→ `verify` 108s（**497 项测试、496 通过、0 失败、1 跳过**，`tsc`、lint、主题 XSS、admin 构建、分包预算、站点构建 `8 page(s) built`）→ `check:format` 通过。`go-core` 395s、`container-node-compat` 228s、`confidentiality-output` 26s 均通过。`browser-e2e` 395s 通过但有一条 flaky：`draft-recovery.spec.ts` 的两页面并发编辑用例首次超时、`retry #1` 通过，记 23 passed / 1 flaky，不算全绿。逐阶段明细见[CNB 迁移证据](docs/evidence/cnb-ci-2026-10-29.md)。

## 日常 CI 迁到 CNB（2026-10-29）

基线 `f540b5c/main`。原因不是「换个平台试试」：GitHub 侧私有仓库额度已耗尽，`40828732809` 的六个作业全部未启动（注解为账单支付失败或支出上限需调整），在那之前两个作业又长期卡在写错的固定 SHA 上，这套门禁实际上很久没有产出可信结论。

处置：新增 `.cnb.yml`，五条并行流水线覆盖 Node `verify`、Go 检查与原生媒体、三引擎浏览器旅程、产物保密扫描、兼容镜像构建，`push`（main）与 `pull_request` 各一份，PR 复用 YAML 锚点。检查项没有重写，仍走 `package.json` 的同名脚本。删除 `.github/workflows/ci.yml`；两个 `online-update-*` 手动发行工作流留在 GitHub——只有 `workflow_dispatch` 能触发，且依赖 GitHub 侧密钥、TUF 根与 GHCR 制品，`tools/update-release/test_updater.py` 还要读该文件。补 `tools/ci/install-node.sh` 解决「golang 镜像没有 Node」；`check:format` 纳入 `.cnb.yml`。

首跑六个流水线全部被调度，说明配置解析正确，但有四处失败，其中三处是平台差异、一处是门禁如实报警：

- `/workspace` 与 `/` 是两个设备，Astro 产物 rename 跨设备 `EXDEV`；`TMPDIR` 改指 `/workspace/.local/tmp`。
- `services: [docker]` 是 rootless 边车，容器发布端口在任务容器里不可达（`docker port` 给 `127.0.0.1:32768`，`curl` 返回 000）。`go-production-stack` 因此不迁移，`container-node-compat` 只留镜像构建；两者都改为只在本机跑。
- `generate-go-notices.py --check` 要求 `GOVERSION` 与 go.mod 完全一致，`golang:1.27` 浮动标签的补丁号不符，改用 `golang:1.27.0`。
- `validate` 卡在 `npm audit --audit-level=high`：锁定树有 20 条公告（4 low、6 moderate、9 high、1 critical）。这是门禁第一次真正跑起来，不是配置错误；依赖升级另开一轮。

第二轮（提交 `70928f9`）五条流水线里四条全绿：`go-core` 776s、`browser-e2e` 416s、`confidentiality-output` 130s、`container-node-compat` 148s。`validate` 只停在 `npm audit`（20 条公告），排在其后的 `check:repository`、`check:private`、`check:history`、`check:ai`、`tsc`、lint、主题 XSS、单元测试与两个构建在这两轮里都还没被跑到——审计步骤在最前面且先失败。同一时间 GitHub 侧没有产生任何运行，Validate 工作流已从列表消失，只剩两个手动发行工作流。

远端按 CCUT 项目的习惯配成 `origin` 双 push（GitHub + CNB），另留一个 `cnb` 远程供单独推送。

能力差异如实记录：CNB 没有产物归档，`.local/` 下的验收报告不再随构建保存。GitHub Actions 若持续处于计费阻断，两个发行工作流同样跑不起来，在线更新发行为此处于不可用状态。

本轮未修改用户数据、云资源、发布标签或镜像。首次远程运行结果见[证据](docs/evidence/cnb-ci-2026-10-29.md)。

## CI 死链修复与结论更正（2026-10-29）

基线 `a0b58a2/main`，工作区干净。复核 2026-09-27 遗留的 CI 失败：根因是 `.github/workflows/ci.yml` 中 `browser-e2e` 与 `confidentiality-output` 两个作业的 `actions/checkout` 固定 SHA 第 16 位 `c` 写成 `b`（`d23441a48e516b6b34…`），该值在 GitHub 上不存在（API 返回 `422 No commit found for SHA`），而 `refs/tags/v6` 指向 `d23441a48e516b6c34…`。两个作业因此自 2026-09-27 起每次都在 `Set up job` 阶段失败，与运行器无关。已把两处改回真实 SHA；全部 27 个固定版本逐一经 GitHub API 校验可解析，其余 26 个未改动。

同步更正三处错误结论：[上线验收账本](docs/release-acceptance-ledger.md#2026-09-27-首次-ci-实跑记录)、[changelog](changelog/2026-09-27-full-audit-remediation.md) 与[报告副本](docs/evidence/audit-2026-09-27-report.md) 中原记的「运行器侧动作解析失败」及「六个 `uses:` 的 SHA 逐字节相同」均与文件实际内容不符（实际 4 同 2 不同）；当时的互换位置实验只证明失败跟随作业定义，恰好与这两个作业自身写错 SHA 一致，不能据此排除仓库侧原因。2026-09-27 报告判定不成立的 P2-08（六个作业 checkout SHA 完全一致）按此改记为成立。

本轮未触发 CI 运行：推送 `6e78c98` 后运行 `40828732809` 的六个作业全部「未启动」，注释为账单支付失败或支出上限需调整（`recent account payments have failed or your spending limit needs to be increased`），属计费侧阻断而非门禁失败。因此 A 组「Go 多容器交付链」与「真实浏览器关键旅程」仍为未关闭，需先在 Billing & plans 处理后重跑回填。

补跑本地验证时又发现两处可移植性缺陷，均只影响 Windows，不影响 Linux 生产与 CI，已一并修复：

- `integrations/ai/tools/check-bundle.py` 用 `str(path.relative_to(base))` 生成摘要键，在 Windows 上得到反斜杠，与入库的 `digests.json` 键全部不匹配，`check:ai` 报「Skill content changed」。改用 `as_posix()`，并把遍历排序键也换成 POSIX 形式、写入改为 `write_bytes`，避免本机重新生成摘要时产生键序与 CRLF 假 diff。修复后 `check:ai` 通过（10 个 skills、78 项操作），`--write-digests` 与入库文件字节一致。
- `apps/server/src/assets.ts` 与 `apps/server/src/local-media-routes.ts` 用字面 `'/'` 拼接根目录做越界判断，Windows 下 `resolve`/`realpathSync` 返回反斜杠，合法素材路径被误判为「Asset path escapes root」。改用 `path.sep`；两处入参仍受原有正则白名单约束，校验强度不变。素材测试由 11 条失败转为通过。

本机用 fnm 临时装 Node 24.22.2 跑 `npm run verify`（未改默认版本）：`check:repository`（1022 路径、111 份 Markdown）、`check:private`（0 违规）、`check:history`（390519 行、0 命中）、`check:ai`、`check`、`lint`（0 error，1 条既有 `vue/no-v-html` 警告）、`check:themes`（26 个 `.astro`）、`check:format`、后台构建与 `check:bundles` 均通过。`npm test` 497 项中 474 通过、22 失败、1 跳过；逐条核对后 22 条全部为 Windows 环境限制，不是代码缺陷：缺少创建符号链接的权限（站点/主题构建、安装与发布包的链接用例）、无 POSIX 权限位（0600/0604 断言）、未安装 ClamAV（附件扫描）、Windows 文件锁（`EBUSY`/`fsync` EPERM）。`npm run build -w @sedge/site` 同样因符号链接权限无法在本机完成。这些用例在 Linux CI 上由 `validate` 作业覆盖，本轮未取得新的 CI 记录。

本轮未修改用户数据、云资源、发布标签或镜像。

## 全方面排查整改（2026-09-27）

基线 `fad5aaf/main`。按 2026-09-27 的全方面排查报告处理 68 条 P1–P4 并关闭作者已知项遗留：51 条已修复、5 条部分修复、4 条经核实不成立、8 条本轮不处理。主要改动是内容与留言列表的服务端分页（Node/Go 同步，旧调用形状保留）、素材与媒体查询下推、Go 核心 panic recovery 与等时登录、限流与 CSRF 加固、Git 历史凭据扫描、ESLint 接入验证链，以及 Go 核心与 compose 的健康检查。逐条状态见 [报告副本与整改汇总](docs/evidence/audit-2026-09-27-report.md)，变更清单见 [changelog](changelog/2026-09-27-full-audit-remediation.md)。

判定不成立的 4 条：P2-08（六个作业 checkout SHA 完全一致）、P2-13（运行时只需已复制的 5 个 tools 文件）、P2-16（PWA 产物由构建生成且缺文件即阻止发布）、P2-06（空闲 keep-alive 不再阻塞关闭，真实卡死路径是有在途请求）。

本轮 `npm run verify`（497 项，含新增 ESLint、历史扫描、主题 XSS lint、site 构建）、`npm run verify:go`（Go vet/race、36 项 HTTP 差分、接管演练）、`npm run test:go:native`、`npm run test:go:stack`（34 项，含新的 controller 健康检查）、`npm run test:e2e`（Playwright 三引擎 8 条旅程）均通过。

仍未关闭：验收账本 B 组全部门槛（需生产环境授权）、新增 CI 作业在 GitHub 上的首次实跑、撤回事务与按路由交互延迟的真实基线、Node 迁移版本化、`Editor.vue` 拆分、全仓 Prettier 格式化。本轮未修改生产数据、云资源、发布标签或镜像。

## 全方面排查整改（2026-09-26）

基线 `1bf910aa/main`（审计固定提交）。已按报告逐条处理 F01–F14：普通单篇发布的幂等操作回执、克隆标签页的草稿恢复隔离、下载二次验证错误传播、评论游标分页、发布终态聚合、发布历史分页与轮询竞争、撤回关联索引、PWA 预缓存预算、保密门禁内容级扫描、Go 多容器全栈验收门禁、真实浏览器关键旅程、流式下载、后台分包预算与上线验收账本。逐条结论见 [审计报告副本](docs/evidence/audit-2026-09-26-report.md)，变更清单见 [changelog](changelog/2026-09-26-audit-remediation.md)，门槛与证据状态见 [上线验收账本](docs/release-acceptance-ledger.md)。

过程中由保密门禁直接暴露一处真实泄漏并已修复：静态构建此前会原样渲染快照里的留言，现已在渲染边界做公开字段投影并丢弃非 `approved` 留言。经评估未采纳「新增评论分页索引」的建议——实测既有 `comments_subject` 已是 covering index，新增索引收益为零却需要放宽 Go 侧 schema 漂移检查。

本轮 `npm run verify`（458 项）、`npm run verify:go`（Go vet/race、36 项 HTTP 差分、3 阶段接管）、`npm run test:go:native`、站点构建、保密内容级门禁（972 文件 0 命中）、构建产物哨兵扫描（101 文件 0 命中）、分包预算、Go 全栈验收（34 项本地通过）与真实浏览器三引擎旅程（各 8 条本地通过）均通过。`apps/admin/tests/visual-editor.test.ts` 的 ProseMirror 映射用例存在与本轮无关的偶发失败。

仍未关闭：Node 兼容路径的评论分页语义、Git 历史秘密扫描、撤回真实耗时基线、按路由的交互延迟基线、断点续传，以及验收账本 B 组的全部门槛（需要真实域名、对象存储、SMTP、实体设备、备份介质与旧站数据）。新增的四个 CI 作业尚未在 GitHub 上实际运行过。本轮未修改生产数据、云资源、发布标签或镜像。

## 逐级安全修复（2026-09-25）

基于 `f2fba56/main` 开始按审查优先级修复，尚未提交或发布。已完成 H-01 至 H-04、M-01 至 M-10：恢复码会话的敏感 Node/Go 路由统一要求近期 step-up；Go 检查点恢复轮换执行 epoch 并释放旧任务；更新 nonce 增加过期清理和容量边界，updater Gateway 增加 HTTP 超时；Wrangler 升级后 npm audit 清零；扩展 worker 增加 lease 到期和条件写回 fencing；停用更新来源不能继续检查或探测；普通更新/镜像/apply 增加 anti-rollback 与撤销刷新保护；修复 updater worker 状态/安装锁释放竞态；发布目标严格绑定 Cloudflare 分支、EdgeOne 项目/环境；发布产物、远端响应和部署分页增加硬边界；停用来源阻断后台任务与 retry-download，待恢复冻结 scheduler，活动来源配置 fail-closed；制品/OCI quarantine 按来源摘要和端点分类持久化；来源 apply 提交窗口可按活动来源头恢复。新增 Node/Go 回归测试，变更记录见 [CHANGELOG.md](CHANGELOG.md)。

本轮 `npm run verify`（437 项）、`npm run verify:go`（Go vet/race、36 项 HTTP 差分、3 阶段接管）、`npm ci`、`npm audit`（0 vulnerabilities）、`check:repository`、`check:private`、TypeScript 检查和 `git diff --check` 均通过。仍未修改生产数据、云资源、发布标签或镜像。

## 最近更新后的文档维护（2026-09-08）

基线 `2548fc2/main`，工作区干净。核对最近 Go 迁移、安装维护、AI 与在线更新提交，以及实际安装器、机器操作目录、后台预览实现和 CI 配置。更新当前入口与遗漏的使用/开发说明，保留旧过程到 `docs/archive/`；原始资料及历史验收数字不改写为本轮结果。

本轮 `check:repository`（957 路径、103 份当前 Markdown）、`check:private`（paths-only，0 违规）、`check:ai`（10 skills、78 操作）与 `git diff --check` 通过。三份归档与原正文逐项比对通过，仅调整移动后的相对链接。本轮文档保存到私有 `main`，提交见 Git 历史；没有发布标签或制品。未修改业务代码、用户数据或运行服务。

## 最近实现与验收索引

| 能力                  | 实现提交             | 证据                                                                                                                                                                  |
| --------------------- | -------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 系统与主题在线更新    | `4147f05`            | [集成验收](docs/evidence/online-update-2026-09-08.md)、[宿主](docs/evidence/online-update-host-2026-09-08.md)、[来源](docs/evidence/online-update-feed-2026-09-08.md) |
| 受限 AI 操作与 skills | `91f9deb`            | [AI 验收](docs/evidence/ai-operations-2026-09-07.md)                                                                                                                  |
| 浏览器安装维护        | `4c06a3a`            | [安装验收](docs/evidence/browser-installation-2026-09-07.md)                                                                                                          |
| Go 迁移与执行器       | `354a7ba`、`131f7ba` | [迁移验收](docs/evidence/go-migration-development-2026-09-07.md)、[资源实测](docs/evidence/go-resource-matrix-2026-09-07.md)                                          |

上表引用已有证据，本轮没有重跑业务测试。在线更新一轮本机基础 430 项无跳过，CI 为 429 通过与 1 项媒体工具环境跳过；两者不混为同一结果。实际外部环境与生产切换条件见[发布准备](docs/release-readiness.md)。

完整过程、当时失败与最终修复记录见[截至本轮前的进度](docs/archive/progress-2026-09-08.md)；继续工作前核对[开发交接](docs/codex-handoff.md)中的环境归属和实时状态。
