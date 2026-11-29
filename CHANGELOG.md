# Changelog

## 2026-11-29

### P2 七项：安全修复、两个大版本与 TypeScript 7 并存

七项一次性做完，四个提交。前置复核时发现原方案有两处理由是错的，先把事实纠正再做（见 `docs/toolchain-upgrade-plan.md` 的 P2 段）。

**安全（`5794711`）**：`@simplewebauthn/server` 14.0.1 → 14.1.0。我们一直缺 14.0.2 的修复——原 CRL 验证会对任何证书链上的 CRL 做密码学验证，包括不是由 RP 选定信任锚签发的（`GHSA-2g3p-m8c9-hhwh`，CVSS 5.4）。14.1.0 另让无效 `expectedRPID`/`expectedOrigin` 直接抛错，我们的配置校验更早拦截，不会走到。

**三项次版本（`d41f167`）**：`@aws-sdk/client-s3` 3.1179.0、`@milkdown/kit` 7.23.1、`wrangler` 4.169.1。`wrangler` 是通过 `require.resolve('wrangler/package.json')` 拼 `bin/wrangler.js` 调用的，升级后确认文件仍在且实跑 `--version` 返回 4.169.1。milkdown 连带把 prosemirror 家族升了 minor，VisualEditor chunk 765.6 → 751.9 KiB。

**`prettier-plugin-astro` 0.14.1 → 1.1.2（`e5db91b`）**：解析器换成 Rust 版 `@astrojs/compiler-rs`，与 astro 共用同一实现，JS 版 `@astrojs/compiler` 从依赖树移除。48 个 astro 文件里 29 个需要重排，差异只有换行与缩进。验证方式：8 个 HTML 归一化 CSS 文件名后逐字节相同；`page-model.css` 字节数完全相同（52987），归一化 `data-astro-cid-*` 后逐字符相同——26 处差异全是 scope 哈希 token。`format:audit` 数字 162 → 162，净变化为零（它本来就不是门禁）。

**`vue-router` 4.6.4 → 5.5.3（`ad3d609`）**：原方案写「路由守卫与滚动行为变化」是错的。官方原文：5.x 只是把 `unplugin-vue-router` 并进核心，不用它的项目无破坏性变更。我们只有 `createRouter` + `createWebHistory` + `scrollBehavior`，代码零改动。e2e 8 项全过（7 通过 + 1 个既有 flaky），首屏 **142.6 → 141.5 KiB**。代价是依赖树 +33 个包（unplugin 全家桶，纯构建期，不进 bundle）。

**TypeScript 7 并存**：`typescript` 锁 6.0.3，另装 `@typescript/native`（别名到 `typescript@7.0.2`）。7.0 不提供编程 API，直接升会让 `vue-tsc`（`ERR_PACKAGE_PATH_NOT_EXPORTED: './lib/tsc'`）、`typescript-eslint`（peer `<6.1.0`）与仓库内 18 个 `import ts from 'typescript'` 的文件同时断（33 个类型错误）。并存后 `check:ts` **2.19s → 0.41s（5.3x）**，`npm run check` 整体 0.83s，其余链条不变。`check:ts` 用显式路径而非 `tsc`——两个包都声明 `bin.tsc`，虽然实测稳定指向 7，但那是 npm 链接顺序，不该当契约。

## 2026-11-29 · 本机构建器（Windows 端）

### 设备产物复验修正

本机构建器上传的静态站曾被服务端误判为「重复生成 html/head/标题」。原因是复验用字符串计数判断标签，页面内联脚本里出现的 `<html` 字样会被当成第二个标签。现在改为按 HTML 文档结构统计真实标签，正常页面不再误报，真正重复的标签仍会被拒绝。

### Windows 站点构建兼容

Windows 未开启开发者模式时无法创建符号链接，站点构建会把 `node_modules` 链接到临时目录，因而失败。现在遇到这种情况自动改用目录联接（junction），普通权限即可；构建结束清理临时目录时若文件仍被占用，会退避重试，最终只告警而不再把已完成的构建判为失败。

### Windows 本机构建器（P6a，部分）

端到端测试跑通了「配对 → 冻结入队 → 设备领取 → 下载输入并校验摘要 → 上传产物 → 服务端复验 → 生成发布产物」的服务端全链路。2 GiB 实例上的内存峰值与真实 Windows 主机上的完整构建尚未执行：本机没有可用容器运行时，且 Windows 未开启符号链接权限，Astro 构建会失败；这两项与分发包（P6b）一起保留为未闭合项。

### Windows 本机构建器（P5）

后台新增「本机构建器」页面：选择构建位置（服务器执行器或本机构建器）、决定构建器不可用时是否回退、生成一次性配对码、查看设备状态与当前任务、撤销设备，以及最近构建任务。发布记录会显示「等待本机构建器」，并在完成后说明本次由哪台设备构建。

### Windows 本机构建器（P4）

新增本机构建器命令行：`sedge-builder pair` 用一次性配对码换取设备令牌，`doctor` 在本机逐项自检（Node 24.20.0、x64、换行设置、依赖、commit 与运行时摘要），`status` 查看在线状态与队列，`run` 常驻领取任务并在本机完成 Astro/Pagefind 构建后上传。构建日志与令牌只保存在本机用户目录，不进仓库；网络中断按 1 秒到 30 秒退避重试，任务输入先校验摘要再构建。

### Windows 本机构建器（P3）

站点设置新增「构建位置」：选本机构建器后，发布前会先确认有一台在线且版本一致的设备，没有就明确失败而不是悄悄回退到服务器构建（回退需要管理员显式打开）。等待设备期间发布显示为「等待本机构建器」，不会生成部署记录；设备超时或校验失败仍按原有失败路径收敛。Node 兼容核心不支持该模式，发布时会直接提示改用 Go 核心。

### Windows 本机构建器（P2）

发布构建现在可以排进设备队列：服务器把冻结的 `bundle.json` 与 `theme.zip` 落盘，设备领取后构建并上传一个 zip；服务器自己解包复验（大小、结构、保留路径、私有文件、必需文件、内容路由、head 唯一、搜索索引），通过后才走原有的媒体合并与部署流程。同一份产物重复上传不会产生第二份结果，租约过期会重新排队，第三次仍失败才判定发布失败。

### Windows 本机构建器（P1）

核心现在可以配对一台 Windows 设备：管理员在后台生成一次性配对码，设备用它换取长期令牌（明文只出现一次，库里只存哈希）。设备心跳会上报源码 commit 与构建运行时摘要，任何一项与服务器不一致就标记为 `drifted` 并停止派发；撤销即时生效。迁移 v16 新增设备与任务两张表，本阶段只启用设备侧，任务队列留给 P2。

### Windows 本机构建器（P0）

把发布构建从低配服务器移到用户自己的 Windows 电脑：服务器只冻结、校验、合并媒体、部署与记账，构建交给已配对的设备。P0 只冻结设计与接口契约——[设计](docs/windows-builder-design.md)说明为什么独立 builder 通道优于 controller 的 remote placement、`runtimeDigest` 在 Windows x64 + LF 下与容器一致的前提，以及「不声明产物逐字节相同」的边界；[实施契约](docs/windows-builder-implementation-contract.md)给出设备侧/管理侧端点、任务与发布状态机、错误码与幂等规则。本轮不含实现代码。

## 2026-11-28

### CI：检查项按改动范围执行，依赖下载走同区域镜像

前一版只让纯 Markdown 改动跳过构建类流水线，粒度不够：改一个 Dockerfile 仍会跑 tsc 与两个前端构建，改 Go 代码仍会重建 Node 兼容镜像。这一轮把粒度做到检查项与镜像组。

**两级过滤**（`.cnb.yml`）：

- 流水线级 `ifModify`：镜像按技术栈分 `paths-node` / `paths-go` / `paths-full` 三组，按各 Dockerfile 的 COPY 指令维护；`go-core` 与 `browser-e2e` 用 `paths-app`，`confidentiality-output` 用 `paths-web`。
- stage 级 `ifModify`：`validate` 的 `npm run verify` 拆成两组。仓库规则、隐私扫描、依赖审计、许可清单、AI 技能包、格式检查总是跑（读全仓库或锁文件，合计十几秒）；tsc、ESLint、主题 XSS、523 项单测、两个前端构建只在 `paths-web` 命中时跑。

实测（每轮都是真实 CI）：

| 改动 | 改前 | 改后 |
| --- | --- | --- |
| 只改 Markdown | 5m44s / 11 条 | **1m29s / 1 条** |
| 只改 `Dockerfile*` | 5m44s | **2m39s**（validate 只跑 43s） |
| 改业务代码（非文档） | 5m44s | 约 4m30s |

**镜像构建**：六条镜像共 10 处 apt、3 处 `npm ci`，此前全直连公网。加上腾讯云源后 `image-core` 3m13s→2m15s、`image-media` 3m25s→2m38s、`image-node` 3m06s→2m26s、`image-runner` 2m28s→1m42s。

**一个踩过的坑**：`tools/ci/use-tencent-mirrors.sh` 最初顺手把 http 改成了 https。`golang:1.27.4` 实际是 Debian 13 (trixie)，`libvips-dev` 在这一版拖 364 个依赖包，而 apt 拉 `.deb` 时每个包一条连接、不复用握手——go-core 的 apt 从 66.7s 涨到 158.8s。改回只换 host 后降到 **46.2s**，比官方源还快 20s。浏览器 E2E 的系统依赖同步从 57.5s 降到 31.2s。

**源的可信度**：npm 按 lock 的 sha512、apt 按 Release 的 GPG 签名、Go 按 `go.sum`，源不可信会直接失败。抽查了 npm 的 5 个 tarball（含 scoped 包与 rolldown 平台二进制）与 Go 的 `cpuid v2.0.14`（SHA256 与 `proxy.golang.org` 一致）。

`ci:status` 的跳过状态、路径组划分与三个「退回全跑」的情况都写进了 `.cnb.yml` 注释与 `docs/ci-cnb-status.md`。

### CI 按改动路径过滤，apt 加包缓存

按 stage 耗时实测（毫秒换算）定位瓶颈后只做两件事，检查项本身一条没减：

| 项 | 改前 | 改后 |
| --- | --- | --- |
| 只改 Markdown | 11 条，约 5 分钟 | **只有 `validate`，1.5–2.5 分钟** |
| go-core 的 apt | 73s | 命中 `.deb` 缓存后只解包 |
| browser-e2e 的 apt | 61s | 同上 |

**先说不是什么问题**：`npm ci` 在四条流水线各跑一次只要 7–9 秒，`/root/.npm` 的 cow 缓存本来就生效了。真正的时间在 apt（libvips-dev + ffmpeg 的依赖，webkit/firefox 的系统库）和六条镜像构建上。

**路径过滤**用 `**` 加 `!(**/*.md)`、`!*.md`，十条构建类流水线共用同一个 YAML 锚点。只排除 Markdown、不排除整个 `docs/`——许可清单的 `.json` 与 `.txt` 是门禁比对的产物，改它们必须重跑。`validate` 故意不加过滤，因为它跑的 `check:repository` 与 `check:private` 正是检查文档本身的规则。

三个会退回全跑的情况都写进了 `.cnb.yml` 注释与 `docs/ci-cnb-status.md`：新建分支的 push 没有对比基准、`tag_push` 不可统计变更、单次变更超过 300 个文件。

`ci:status` 同步认识跳过状态：新增 `skipped`/`skip` 标签，算作已结束（否则 `--watch` 一直转），统计行单列「跳过」，全部 `success` 或 `skipped` 时构建级状态显示成功。

已验证：改 `.cnb.yml` 的提交（非 md）跑满 11 条且全绿，说明配置能被平台正确解析、锚点展开无误。

### CONTRIBUTING 补环境前提（批次 E）

工具链升级方案的收尾项。`CONTRIBUTING.md` 的开发流程里补三件本机反复踩到的事：

- **Node 没有 `.nvmrc`，以 `engines` 为准**，用 `fnm use 24` 切换；版本低了 `npm ci` 会直接报 engines 不匹配，不必等到构建阶段。
- **`libarchive` 是 keg-only**，`PKG_CONFIG_PATH` 必须包含 `/opt/homebrew/opt/libarchive/lib/pkgconfig`，否则 `pkg-config --cflags vips` 会断在 libarchive 上。
- **缺 libvips 时的失效范围**：涉及 `imageprocess` 的 `go build`/`go vet`/`go test` 与 `test:go:native` 必然失败，其余包与 `govulncheck` 不受影响；这种情况以 `go-core` 流水线为准，不要据本机失败改断言。

方案里另外三项已在前面各批完成：`parity-upgrade-plan.md` 的状态行、go-jose 的可达性论证、本机 Node 与 libvips 的实际安装。

### vite 8.3.8 → 8.4.0（批次 D4）

这是从批次 C 挪过来的项——8.4.0 改构建器行为，不该混在补丁批里。

**影响面比预想大**：`vite@8.4.0` 被 astro 也 dedupe 了，站点构建与 admin 构建现在共用同一个 vite。两条都已验证：admin 构建 + 分包预算 + e2e 通过，站点构建 8 页正常，523 项单测全过。

**manifest 结构变了**：条目从 103 涨到 412，因为 8.4.0 把 worker 及其子 chunk 也写进 manifest（键带 `_worker_assets/` 前缀，涵盖 shiki 的全部语言/主题懒加载块）。关键是这些条目**不带 `isEntry`**，所以不会进首屏的 eager 计算；`tools/check-bundle-budget.mjs` 的 `record()` 也按文件名去重，manifest 与目录扫描两种来源不会重复计数。首屏实测 142.6 KiB / 144.5 KiB 上限，预算通过。

那份脚本里「Vite 不在 manifest 里列出 worker bundle」的注释已按新行为改准——注释写着过时的前提，比没有注释更容易误导。

**依赖树**：新增 19 个包，全是 rolldown 1.3.4 的跨平台二进制绑定（16 个平台 + `@oxc-project/types` + `napi-windows-process-start-time` + rolldown 本身），许可清单 911 → 930。现在有三份 rolldown 并存：vite 用 1.3.4、astro 用 1.3.3、`@astrojs/vite-plugin-astro` 用 1.2.19，各自的版本范围不重叠，npm 没有合并。没做 `npm dedupe`——那会改动 astro 的依赖树，超出这一项的范围。

**产物大小基本不变**：`index` 128.14 → 128.26 kB、`CodeEditor` 606.94 → 606.79 kB、`VisualEditor` 765.61 → 765.43 kB，合计 369 个 JS/CSS 分包。

验证：admin 构建与分包预算、站点构建、`lint`（1 个既有 warning）、`check`、523 项单测、chromium e2e 8 项（7 通过 + 1 次重试后通过）。

### @playwright/test 1.63.0 → 1.65.1（批次 D3）

浏览器 revision：chromium 1243 → 1255、firefox 1543 → 1572、webkit 2359 → 2388。

**一个会影响 CI 的变化**：1.65 的 chromium 从 playwright 自建构建换成 **Chrome for Testing**，下载路径从 `builds/chromium/{rev}/` 变成 `builds/cft/{version}/{platform}/`（本机 arm64 是 `builds/cft/159.0.8154.6/mac-arm64/chrome-mac-arm64.zip`）。CI 走 npmmirror 镜像，这条路径必须存在，否则 `browser-e2e` 直接挂。已逐条 HEAD 验证镜像覆盖：`chrome-linux64.zip`、`chrome-headless-shell-linux64.zip`、`firefox-ubuntu-24.04.zip`、`webkit-ubuntu-24.04.zip`、`ffmpeg-linux.zip` 与本机 arm64 包全部返回 200。

`@playwright/test` 在 `package.json` 里保持精确版本（不用 `^`）——浏览器 revision 跟版本强绑定，用范围约束一旦 `npm update` 就会版本与本地缓存不匹配。

验证：本地装 chromium 1255 后跑 e2e，chromium **7 通过 + 1 次重试后通过（8 项）**，与 1.63 下的结果逐项一致，仍是 `draft-recovery` 那个既有时序 flaky。

### pagefind 1.5.2 → 1.6.0（批次 D2）

1.6.0 把中日泰分词换成 ICU4X，是这批里唯一会改索引内容的风险项。

**行为实测：11 个中文查询在两版下结果完全一致。** 用三篇受控中文语料（并发/数据库/图片处理）建索引，在真实 Chromium 里跑整词（`并发`、`调度器`、`数据库`）、词前缀（`数据`、`缩略`）、词中片段（`发模`、`据库`）、英文（`SQLite`、`webp`）、单字（`图`）、多词（`并发 通道`），命中总数与排序均无差异。索引 hash 从 `zh-cn_2446f1c64baef` 变为 `zh-cn_ef719cc4bab8c`，说明索引确实重写了，但检索行为没变。

**顺带更正一处错误记载**：方案原文说「词中片段不命中」，实测 1.5.2 下 `发模`（并发模型中间两字）和 `据库`（数据库后两字）**都命中**。1.6.0 保持同样的行为。另一个错是原方案的 `tests/search-quality.test.ts` 并不存在，实际覆盖搜索的是 `tests/theme-search.test.ts`（UI 归一化，不涉分词）与 `tests/dream-search.test.ts`（构建后读 `pagefind-entry.json`）。

**体积**：3 篇语料下索引数据 1868 → 2335 字节（`index/*.pf_index` 851 → 1316，+55%），WASM 从 68199 → 55400（-19%），含运行时整目录 575279 → 581788（+1.1%）。真实站点（8 页壳）目录仍是 624K。按 3 篇 +465 字节外推，千篇规模约 +155KB。

**端到端**：`npm run build -w @sedge/site` 正常，产物 `pagefind-entry.json` 为 1.6.0；对构建产物做浏览器实拍，`/search/?q=归档` 与「输入 + 回车」两条路径都返回「找到 1 条结果」，无 console 错误。

### better-sqlite3 13.0.3 → 13.2.0（批次 D1）

内置 SQLite 3.53.4 → 3.54.1。顺带一个改善：13.2.0 改用 `prebuilds/` 分发，`npm install` 不再触发 node-gyp rebuild，本地与 CI 都少一步原生编译。预编译覆盖 darwin-arm64/x64、linux-arm64/x64、linuxmusl-arm64/x64、win32-arm64/x64，CI 的 bookworm 用 linux-x64 或 arm64，都在范围内。

验证：建表/写入/中文回读正常；523 项单测全过（SQLite 相关用例占其中大半）。

### npm 直接依赖升级（批次 C）

直接依赖 23 项、传递依赖 49 项升到当前补丁与兼容次版本。方案原列 27 项，其中 `fast-xml-parser` 已在批次 A 升过，`vite` 保持 8.3.8——8.4.0 改了构建器行为，按批次划分留给 D。

- **服务端**：`hono` 4.13.20 → 4.13.23、`nodemailer` 10.3.0 → 10.6.1、`file-type` 22.0.2 → 22.3.0（上传类型检测，`assets.test.ts` 的 PNG/PDF 用例覆盖）、`otplib` 13.5.0 → 13.6.0、`tar` 7.5.22 → 7.5.24（不跟 8.0.2，major 另论）、`@smithy/node-http-handler` 4.12.1 → 4.14.2。
- **渲染与高亮**：`shiki` 4.4.3 → 4.6.0、`hast-util-to-text` 4.0.2 → 4.0.5、`unist-util-visit` 5.1.0 → 5.2.0。
- **后台**：`vue` 3.5.42 → 3.5.46、`@codemirror/state` 6.7.4 → 6.7.6、`hash-wasm` 4.12.0 → 4.13.0、`@vitejs/plugin-vue` 6.0.8 → 6.0.11、`vue-tsc` 3.3.11 → 3.3.14。
- **工具链**：`eslint` 10.11.0 → 10.16.0、`typescript-eslint` 8.70.1 → 8.74.0、`eslint-plugin-vue` 10.11.1 → 10.12.1、`prettier` 3.9.6 → 3.10.1、`tsx` 4.23.13 → 4.23.15、`globals` 17.12.0 → 17.14.0、`@types/node` 26.4.1 → 26.6.11、`@types/ali-oss` 6.23.3 → 6.23.5、`@types/nodemailer` 8.0.1 → 8.0.2。
- **主题工具**：`parse5-sax-parser` 8.0.0 → 8.0.1（嵌套 `entities` 随之 8.0.0 → 9.0.0）、`semver` 7.8.5 → 7.8.6。

`vue-tsc` 3.3.14 新增 `@volar/language-service` 依赖链，lock 里多出 5 个包（911 个）。

**行为验证**：`shiki` 是这批里唯一会改渲染产物的，用同一段含中文注释、模板字符串与 HTML 转义的 TS 代码在 4.4.3 与 4.6.0 下各渲染一次，输出**逐字节相同**（5991 字节，`diff` 无输出）。`--save-exact` 的副作用（把原有 `^` 范围抹成精确版）已手工还原，`package.json` 只体现版本号变化，不含依赖策略变更。

验证：`npm audit` 0 条；523 项单测（522 通过 + 1 跳过）；`check`、`lint`（1 个既有的 `vue/no-v-html` warning）、`check:format`、`check:repository`、`check:private`、`check:ai`、许可清单（911 个包）、admin 构建与分包预算、站点构建（8 页）；chromium e2e 8 项（7 通过 + 1 次重试后通过，仍是 `draft-recovery` 的既有时序 flaky）。

## 2026-11-23

### Go 依赖升级（批次 B）

直接依赖 18 项升到当前版本，Go 工具链仍是 1.27.4 不动。

- **媒体与存储**：`govips` 2.18.0 → 2.20.0（要求 libvips ≥ 8.10，CI 的 bookworm 8.14 与本机 8.18.7 都满足）、`mattn/go-sqlite3` 1.14.52 → 1.14.53、`aliyun-oss` 1.6.0 → 1.6.1、`cos-go-sdk-v5` 0.7.75 → 0.7.77。
- **更新与签名**：`sigstore` 1.10.6 → 1.11.4。这条把 `go-jose/v4` 4.1.9 带进了依赖树；`fosite` 仍在用 `go-jose/v3`，所以 v3 不会因为这次升级消失，但将来 fosite 迁移到 v4 时可以直接删掉。
- **云与协议**：`aws-sdk-go-v2` 1.46.0 → 1.48.0、`credentials` → 1.21.3、`service/s3` → 1.116.0、`fxamacker/cbor/v2` → 2.10.0、`modelcontextprotocol/go-sdk` 1.7.0 → 1.8.0。
- **加密与工具链**：`x/crypto` 0.59.0、`x/net` 0.63.0、`x/sys` 0.50.0、`x/text` 0.44.0、`x/image` 0.48.0、`x/mod` 0.43.0、`blake3` 1.5.3、`go-webauthn` 0.18.2。
- **间接依赖的连带变化**：`ory/x` 0.0.665 → 0.0.729 让 `gobuffalo/pop/v6` 换成了 `ory/pop/v6` 6.3.1；`go-containerregistry` 0.21.9 → 0.22.1；`grpc-gateway` 2.31；otel 系列整组前移。`go.mod` 从 118 行到 130 行，`go.sum` 804 行。
- `docs/go-dependency-licenses.json` 与 `go-third-party-notices.txt` 重新生成：模块数 101 → 102（多出的就是 `go-jose/v4`）。

**没有升级的**：`chi`、`jsonschema-go`、`uuid`、`fosite`、`go-tuf/v2`、`yaml.v3`——它们已经是各自的最新版本。

验证（本机，已补装 libvips 8.18.7 与 ffmpeg 9.0.2）：

| 项 | 结果 |
| --- | --- |
| `go build ./...` / `go vet ./...` | 通过 |
| `go test -race ./...` | 通过 |
| `npm run test:go:native`（govips 2.20） | 通过 |
| `govulncheck ./...` | **0 条符号可达** |
| `npm run verify:go` | 通过：全量竞态测试 + HTTP 差分 36 例 + 接管演练 3 阶段 |
| `tools/update-release/test_updater.py` | 4 项通过 |

**一个必须说清的边界**：本机 libvips 是 8.18.7，CI 是 8.14。govips 2.20 里 8.15+ 的接口是按 `VIPS_VERSION` 条件编译的，本机通过不代表 8.14 下的裁剪分支也通过。所以这一批最终以 `go-core` 流水线为准，不以本机结果替代。

**CI 抓出两个本机发现不了的问题**（本机全绿不等于 CI 绿，这一批正好证明了这点）：

- **许可清单是平台相关的。** `go-core` 报 102 → 103，多的是 `klauspost/cpuid/v2`——它只在 amd64 上被导入，arm64 Mac 生成时静默漏掉，于是本地 `--check` 通过、CI 必红。`selected_modules()` 改为固定 `GOOS=linux GOARCH=amd64`（CI 的构建平台）并用 `-e` 容忍交叉编译缺 sysroot；`--check` 失败时同时输出差异摘要（模块数、增删的 `path@version`、文件清单变化），不再只有一句「产物已过期」。
- **站点构建测试硬编码 `/tmp`。** `.cnb.yml` 早已写明 `/workspace` 与 `/` 是两个设备、构建产物跨设备 rename 会 EXDEV，要求 TMPDIR 指向 `/workspace/.local/tmp`；而 `dream-search` 与 `dream-site` 恰好写死了 `/tmp`，产物落在另一设备。改用 `tmpdir()`，并把「临时目录必须在仓库外」的断言放宽到允许已被 Git 与 Docker 忽略的 `.local/`——CI 的 TMPDIR 正指向那里。

相关提交：`180ad48`（依赖升级）、`35441f8`（差异摘要）、`7316ea5`（平台对齐）、`c823d3e`（测试签名）、`84a8ba8` 与 `933d692`（TMPDIR 与断言）。最终 `933d692` 的 11 条流水线全绿，`validate` 1m49s、`go-core` 9m07s。

### 查询 CI：`npm run ci:status`

- 新增 `tools/ci/cnb-status.mjs` 与[docs/ci-cnb-status.md](docs/ci-cnb-status.md)。脚本读 `~/.cnb/token`，过期时用 `refresh_token` 自动续期并写回同一份文件，再查 `/{repo}/-/build/logs` 与 `/build/status/{sn}`，按流水线输出状态、耗时与失败阶段；退出码 `0/1/2/3` 分别表示全绿、有失败、未结束、查询出错。
- 之前「有时能读、有时读不到」的根因是 `access_token` 只有一天有效期：`cnb` CLI 会自动刷新，手写 `curl` 不会。网页路径也不是 `/-/build`，且未登录的浏览器看私有仓库只会得到「页面不存在或暂无访问权限」——两件事叠在一起，看起来像是接口不稳定。
- 实测：`3ab7daf` 的 11 条流水线全绿，`go-core` 6m42s（含 `govulncheck` 与原生媒体测试）；`30312f5` 的 go-core 排队期间其余 10 条已成功。

### 安全依赖：Hono 通配中间件、Astro 标签注入、XML 解析 DoS

- **hono 4.13.14 → 4.13.20**（`@hono/node-server` 2.1.5 → 2.1.11）。4.13.15 及之前受 GHSA-h7mg-cq63-vhpq / CVE-2026-126358 影响：RegExpRouter（默认 SmartRouter 会选它）在带编码行终止符（`%0A`、`%0D`、`%E2%80%A8`、`%E2%80%A9`）的路径上跳过通配中间件，`app.use('/api/*')` 上的鉴权与响应头对该请求不生效。用 4.13.14 对照复现：4 个路径中间件全部被跳过；4.13.20 全部生效。新增 `tests/hono-wildcard-middleware.test.ts`，用真实 `createApp` 断言这四种路径仍带 `Cache-Control: no-store` 与 `X-Content-Type-Options: nosniff`，且未认证不返回 200。这条测试在 4.13.14 上会失败，不是永远绿的摆设。
- **astro 7.4.4 → 7.4.13**：修 GHSA-mh32-jxcr-mh9f（动态标签名属性注入 XSS）与 GHSA-r3h5-4585-7x3w（`@astrojs/node` 图片端点可读输出目录的大小写变体兄弟目录）。这两条此前被 hono 的 4 条遮住，升完 hono 后才在 audit 里显出来。
- **fast-xml-parser 5.11.1 → 5.12.1**：修 GHSA-474x-hrwr-fgx4（未闭合 stop-node 标签导致二次方 CPU 消耗）。
- `.cnb.yml` 文件头的审计注释按当前公告重写。原文写「剩 4 条 low 全出自 KaTeX 0.16 那条链」，实际那 4 条来自 hono，KaTeX 早已由 `overrides` 升到 0.19.1——数字巧合对上、内容相反，会让人误判成「修不了」而放过真正的洞。现在记录为当前 0 条，并保留「阈值不动、不红也要逐条核对」的说明。
- `docs/dependency-licenses.json` 按新依赖树重新生成（909 个包）。

验证：`npm audit` 0 条；`npm run check`、`lint`、`test`（523 项，522 通过 + 1 跳过）、`check:ai`、`check:repository`、`check:private`、`check:format`、`check:dependency-licenses`、admin 构建与分包预算、`build -w @sedge/site`；`npx playwright test --project=chromium` 7 通过 + 1 次重试后通过（`draft-recovery` 的保存等待超时，属既有时序 flaky，不是本轮引入）。本机补装 Node 24.22.3、pkg-config 与 libvips 8.18.7 后，`go vet ./...` 与 `govulncheck` 首次在本机跑通：后者报 **0 条符号可达**，`go-jose/v3` 的三条落在「导入但不可达」，与[依赖告警对齐证据](docs/evidence/dependency-audit-2026-10-30.md)的论证一致。`test:go:native` 仍缺 ffmpeg，以 CI 为准。

### 文档对齐，`import-stats` 不再为空路径建库

- 按当前代码核对 19 份文档：修正 `theme-system-design.md` 里从未存在的 `SiteHead` 并补全组件清单、`go-core-migration-design.md` 的 Go 版本、`input-validation.md` 与 parity 方案里读起来像现状的旧表述。
- 补齐缺失说明：SDK 文档新增分享/热度/面包屑与搜索、表情辅助函数；接口契约补四个搜索推送端点；根 README 补搜索推送与读者侧能力；写作文档补 `adminUrl` 登录入口与留言表情。
- 运维边界写清：搜索推送凭据在数据目录上一级 `credentials/search`，不在 `/data` 与完整备份中，换主机恢复后需重新放置。
- `sedge content import-stats` 的 `--apply` 此前会为写错的 `--db` 新建空库，再以「写入 0 条」失败；现在两种模式都要求库已存在，并补测试。缺库时报错而不是留下一个空数据库。

验证：`check:repository`、`check:private`、`check:format`、`go test ./internal/operations`、`go vet`，命令行复验 apply 与缺库两条路径。

### 预留扩展点（B3/B6）

- 评论契约预留第三方登录身份：`PublicComment` 增加可选 `provider` / `subject`（Go 用 `omitempty`，匿名评论载荷与原先逐字节相同）。站点构建的评论字段白名单同步放行，避免将来核心写入后被投影裁掉。
- 客户端无法自行声明身份：`CommentInput` 里带同名字段会被契约丢弃，单测断言公开载荷不出现这两个键。存储列与 OAuth 流程留到实现阶段。
- 联系表单设计草案成文（[docs/contact-form-design.md](docs/contact-form-design.md)）：`form` 内容类型、`form_submissions` 表（含 `form_revision` 以便历史提交可解释）、公开接口的幂等约定、四层反滥用、通知队列与保留期，以及「提交永远不进发布包」的边界。本轮不建表、不加接口。

验证：`go test ./internal/content ./internal/interactions`、`npm test`、`npx tsc --noEmit`、`npm run lint`、`check:repository`、`check:private`、`check:format`。

### 迁移适配（C 组）

- 导入器支持四类内容：清单（`tools/preflight/inventory.mjs`）输出每条记录的 `kind`，Go 的 `sedge import-halo` 与 `tools/import-halo.ts` 同步按 `singlepage → page`、`links → link`、`moments → moment` 映射。未知类型与缺网址的友链逐条失败（`UNKNOWN_CONTENT_KIND` / `MISSING_LINK_URL`），不整批中止，也不降级成文章。友链与瞬间仍需先启用对应扩展，否则如实报 `PLUGIN_DISABLED`。顺带修掉 `tools/import-halo.ts` 未调用 `ensureExtensions` 导致新库上一律失败的问题。
- 历史计数：迁移 v15 新增 `legacy_stats`，Go `content.Snapshot` 与 Node `snapshot()` 都把基线加到计数上。新增 `sedge content import-stats --file`（默认 dry-run，`--apply` 写入，`--clear` 撤销，`--clear --file --apply` 整表替换），严格 JSON：未知字段、负数、重复 id、超限一律拒绝；不存在的 subject 记 `unknown-subject` 并跳过。
- 旧媒体复核：`npm run media:recheck` 只读探测清单里的媒体地址，无 Referer、并发 6、先 Range 后普通 GET，输出 `url → status → 建议动作` 的 markdown 表与 `.local/preflight/media-recheck-<日期>.json` 明细。
- 搜索推送补对账扫描：每 5 分钟找最近 7 天内「全部目标成功、没有推送记录」的发布补入队，每轮 5 条，覆盖「部署提交后进程退出」的漏推窗口。

验证：`go test ./internal/content ./internal/operations ./internal/searchsubmit ./internal/releaseworker ./internal/database`、`npm test`、`npx tsc --noEmit`、`npm run lint`、`check:themes`、`check:repository`、`check:private`。本机仍缺 `pkg-config`/libvips，`imageprocess` 与 `govulncheck` 以 CI 为准。真实 Halo 导出未在本机可用，四类内容用合成清单验证，实际导入仍需按 `docs/migration.md` 先预演。

### Go 1.27.4

- Go 从 1.27.3 升到 1.27.4（修复 `GO-2026-6859`：`net/http` 的 MaxBytesReader 头竞态可致 HTTP/1 服务崩溃）。`go.mod`、`.cnb.yml` 的 `go-core` 镜像、六个 Dockerfile 的 `GO_IMAGE` 同步，镜像按 manifest 摘要锁定（`golang:1.27.4-bookworm@sha256:4fa7c96…`，摘要取自 `docker buildx imagetools inspect`）。`docs/go-dependency-licenses.json` 由 `tools/generate-go-notices.py` 重新生成，除 `goVersion` 外无差异。
- 起因是搜索推送让 `go-core` 首次跑通「下载 Go 模块」，漏洞扫描这一阶段才第一次真正执行；此前流水线在前面阶段就失败，这一关一直是 skipped。也就是说漏洞不是本次引入，而是门禁此前没跑到。

## Unreleased — 2026-11-02

### 修掉面板托管流程里两个由数据库锁造成的死结

- **运行中重跑 `prepare-hosted.sh` 不再失败。** `sedge serve` 全程持 `blog.sqlite.core.lock`（`LOCK_EX`），而脚本第 9 步 `instance inspect` 对同一文件用 `LOCK_NB`；实测持锁时任何子命令都被拒（`another core or CLI owns this database`），导致文档的「改 tag → 重跑 prepare → 改 .env 重启」走不到第二步。现在 `runner-tokens.json` 已存在时跳过 `instanceId` 读取——该 ID 唯一的用途就是这个文件。
- **建号改到启动之前。** `sedge setup` 也要拿同一把锁，文档原来让 `docker exec` 进 core 容器建号，核心一起来就必然失败。改为 `docker compose … run --rm --no-deps -T core setup`：它按服务定义继承环境变量与挂载，而 `setup` 在写库前会走 `config.Load`，手搓 `docker run` 漏掉 `SEDGE_AUTH_ORIGINS` 时报的是配置错误而不是缺参数；`-T` 关掉 TTY 申请，否则在面板一次性任务、`cron` 或脚本里执行时报 `the input device is not a TTY`。
- `prepare` 把 `deploy/go/compose.hosted.yml` 复制到 `$SEDGE_ROOT`（面板粘贴与建号共用），并生成 32 字符随机密码到 `config/initial-password.txt`——`sedge setup` 要求 14–2048 字符，这是链上唯一没有校验的一步。
- 两处新增的「差一点就静默」检查：`templates.json` 的镜像 ID 与新拉取的 tag 不一致时打警告（仍不覆盖，但不再让人以为升级已生效）；`data/blog.sqlite.installation.json` 的 `instanceId` 与 `runner-tokens.json` 的键不一致时直接失败——「先 prepare 再拷旧库」的后果是控制器按 `X-Sedge-Instance` 把每次执行器调用判成 401，只在渲染或构建时暴露。
- `verify-hosted.sh` 补三处：密钥环解析先去掉换行（手写多行 JSON 原来误报「不是 32 字节」）；`SEDGE_CORE_MEMORY` 必须带单位（纯数字会被 compose 当成字节数，与 `resources.yaml` 档位静默不符）；`controller.sock` 的 mtime 与控制器启动时间比较（`compose down` 不删 socket 文件，残留会让「已建立」假通过）。
- `tests/go-production-stack.py` 的 `teardown` 去掉 `down -v`：数据目录改成绑定目录后没有命名卷可删。
- 两个部署脚本加平台守卫：它们只用 GNU coreutils（`stat -c`、`date -d`、`install -o/-g`）并依赖「宿主 `${SEDGE_ROOT}` 上的 `1000:1000` 就是容器里的 `1000:1000`」，在 macOS 的 BSD 工具上会停在 `stat` 或 `install` 上报一句对不上原因的错误。现在 `uname -s` 不是 Linux 时直接说明平台不符。验证机（Mac Mini + Docker Desktop）与部署主机（Linux）不是同一类系统，这一条把两者的差别挡在入口处。
- **修掉一个按文档走必然起不来的配置**：`prepare` 原来把 `disk-slots.json` 写成 `[]`，同时照常注册 `upload` 执行器；而上传执行器在 `resources.yaml` 里声明了 disk pool，控制器启动时会为每个「有模板且用 disk pool」的 kind 找一个容量与 inode 都够的槽位，找不到就以 `executor upload: no verified disk slot fits its byte and inode ceilings` 退出，`core` 因 `service_healthy` 不满足而根本不会启动。现在槽位为空时不注册 `upload` 模板（上传接口不可用，而不是整栈起不来）；发现旧模板里还留着 `upload` 时直接报错并给出两条出路，不让它以崩溃形式暴露。安装器路线不受影响——它会预建 `upload.ext4` 并登记真实槽位。
- 文档：`docs/container-images.md` 的托管流程改为四步并新增「从命名卷迁移」一节（拷贝旧卷 → 删旧 `.env` → 再跑 prepare，顺序反了会拿到一个能启动但执行器全 401 的实例）；`docs/go-container-deployment.md` 的建号段补上「必须在启动前」的前提。

## Unreleased — 2026-10-29

### 依赖告警对齐 Dependabot：14 条已修，3 条记录为不可达

- GitHub 默认分支 17 条告警（5 high / 5 medium / 7 low）拆开看是 **Go 11 + npm 6**，而本机 `npm audit` 只报 4 条 low——因为它只扫根 `package-lock.json`，看不到 Go 模块，也看不到 `tools/preflight`、`tools/media-legacy` 的独立锁文件；同一条 KaTeX 链它还按 4 个节点各报一条，Dependabot 只在链头报一条。
- Go：`grpc` 1.82.1 → **1.85.0**（一次覆盖 GHSA-2v4p/ GHSA-vp52/ GHSA-qc2q 三条；上一轮按 CNB TCA 修到 1.82.1 时，GitHub 库还没有 1.82.2 与 1.83.1 两档要求）、`otel` 全家 1.43.0 → **1.47.0**（连带 `otlp` proto 1.11.0、`grpc-gateway` 2.30.0、`x/net` 0.60.0）、`chi` 5.2.4 → **5.5.0**。
- npm：`katex` 0.16.47 → **0.19.1**，用 npm `overrides` 强制覆盖，并同步根与 `apps/site`、`apps/admin` 三处直接依赖；`tools/media-legacy` 的 `sharp` 0.35.4 → 0.35.5、`zod` 4.5.4 → 4.6.6（`Dockerfile.media-legacy` 的 `org.sedge.processor` 标签随之改为 `sharp-0.35.5-vips-8.18.7-recipe-1`）；`tools/preflight` 的 `qs` 6.16.0 → 6.17.1。三个清单现在都是 **0 vulnerabilities**。
- 上一轮把 KaTeX 判成「不可升」的依据有误：`rehype-katex` 对 `katex` 的约束是**直接依赖**而不是 peer，`overrides` 可以越过它。已在 [2026-10-29 证据](docs/evidence/dependency-audit-2026-10-29.md)顶部留下带日期的更正，不事后改写原文。
- `go-jose/v3` 三条（1 high / 2 medium）**不动代码**：v3 线最新 3.0.5 就是受影响上界，公告没有 patched version，而 fosite 最新版 0.49.0（master 也一样）仍依赖 v3，跨大版本 `replace` 因 import 路径不同不可行。本项目只用 `NewOAuth2HMACStrategy` 的不透明令牌，客户端无 JWKS、`token_endpoint_auth_methods_supported: none`、全仓无 `jose.*` 调用，三条公告要求的前提（JWK 解析、JWT JSON 解析、CBC-HMAC 解密）都不在请求路径上。
- 补掉随后冒出的 13 条 moderate：`minimatch` 10.2.6 → **11.0.3**（同样用 `overrides`）。10-30 那次审计跑完之后 npm 库才收录 GHSA-g3hv-75wg-m249（globparts 放大导致 DoS，`<11.0.1` 全中），eslint 链路上的各个节点把同一条各自复述一遍，实际只有 `eslint@10.11.0` 与 `@typescript-eslint/typescript-estree` 共用的一份 `minimatch@10.2.6`。eslint 最新版 `10.14.0` 仍约束 `minimatch: ^10.2.6`，`npm audit fix` 给的方案是降到 `eslint@4.0.0`，不能照做；11.0.3 与 10.2.6 的模块形态、`engines` 一致，覆盖后 `npm run lint` 0 error、三个清单仍是 0 vulnerabilities、许可清单 880 个包。
- 门禁补强（这才是 17 条长期隐身的原因）：`npm run audit:dependencies` 扩到三个锁文件；新增 `tools/generate-dependency-licenses.mjs` 与 `npm run check:dependency-licenses`（进 `npm run verify`），`docs/dependency-licenses.json` 从手工维护改为生成，838 → 879 个包；`.cnb.yml` 的 `go-core` 增加 `govulncheck@v1.9.0` 阶段（放在 Linux 镜像里跑，本机 Windows 编译不了 Linux 专属包）。

### 密钥环缓存的失效判定改为按内容

- `apps/server/src/security.ts` 的 `keyring()` 原来用 `(mtimeMs, size)` 判断缓存是否过期。同尺寸的密钥文件在同一时间戳刻度内被替换时，这两个值都可能不变，缓存就会把已被撤换的旧密钥继续用于加密与解密。改用文件内容的 SHA-256 作为修订版本，判定不再依赖时间戳精度；每次调用多一次读盘与约 150 字节的哈希，在动态口令路径上可忽略。
- 这个缺陷在 CI 上是概率性的：`tests/security.test.ts` 里 `ring('one')` → `ring('two')` 只差 `active` 的取值（`"one"`/`"two"` 同为 3 字节），文件大小完全相同。本机实测连续两次写入有 106/200 落在同一 `mtimeMs` 刻度内，所以该用例约一半概率失败——`cnb-5a1-1k63orsnk` 的 `validate` 正是红在它上面（496 pass / 1 fail）。
- 用例改为确定性复现：先把 mtime 对齐到整毫秒再让缓存生效，替换后把 mtime 写回同一个值。旧实现在此必然命中旧缓存而失败（报错与 CI 一致：`'one' !== 'two'`），新实现必过；不改测试就只能靠时间戳精度赌运气。
- 其余分支行为不变：文件不可读时沿用上一份有效密钥并上报一次 `security_keyring_unavailable`、换路径立即失效、无缓存时返回 `SECURITY_KEY_UNAVAILABLE`。`tests/security.test.ts` 24 条全过。

### 源码扫描修复：依赖漏洞与两处标识符拼接

- 按 CNB TCA 的 68 条告警分诊：10 条组件漏洞全修——`grpc` 1.75.0→1.82.1（一次消 CVE-2026-33186 与 GHSA-hrxh-6v49-42gf 两条），`otel` 全家 1.37.0/1.33.0→1.43.0 成套升（`otel`/`metric`/`trace`/`sdk`/`otlptrace`/`otlptracehttp`，`otlp` proto→1.10.0），`x/image`→0.43.0，`x/mod`→0.40.0 并从 `// indirect` 移入直接依赖块（`internal/updater` 直接 import `semver`），`chi`→5.2.4，`gorilla/websocket`→1.5.3。
- 这些包**不是残留**：`go mod why` 显示链路是 `internal/security → ory/fosite → ory/x/otelx → otlptracehttp → grpc`，`go mod tidy` 清不掉，只能显式抬版本。
- 连带升 `genproto`、`grpc-gateway` 2.28.0、`oauth2` 0.36.0、`auto/sdk` 1.2.1、`x/tools` 0.49.0；`go mod tidy` 顺带清掉已不在图中的 `backoff/v4`，并按新模块集合重生成 `docs/go-third-party-notices.txt` 与 `docs/go-dependency-licenses.json`（101→100 个模块）。
- 加固两处：`security/accounts.go` 的 `changeAccount` 加了 `role`/`status` 白名单（`field` 会落进 `UPDATE ... SET` 的列名位置，占位符绑不到标识符），非法值返回 400 `INVALID_FIELD`；`notifications/service.go` 的 `finish` 不再收表名/键名形参，改成枚举 + 两条固定 SQL。
- 其余 58 条 `GO-SQLI` 不动：逐行核对后没有一处把请求输入拼进 SQL 文本（`WHERE`/`JOIN`/`IN` 片段是字面量、值只进 `args`；`PRAGMA` 走 `quote()` 且表名来自编译进二进制的 schema model）。它们只能靠带理由忽略收敛，改代码只是把常量换个写法。
- 未验证：本机无 Docker 与 libvips，`go vet ./...`、竞态测试与原生媒体只能在 CNB 上跑；本节结论待 `go-core` 流水线确认。

### Go 1.27.3 与 Windows 数据库路径

- Go 从 1.27.0 升到 1.27.3（当前最新稳定版）：`go.mod` 的 `go` 行、`.cnb.yml` 的 `go-core` 镜像、六个 Dockerfile 的 `GO_IMAGE` 同步，镜像仍按 manifest 摘要锁定（`golang:1.27.3-bookworm@sha256:d9b6a1b…`，摘要取自 Docker Hub tag 接口并用旧的 1.27.0 摘要反验口径一致）。
- 修掉一个让 Windows 上所有数据库用例直接报 `invalid uri authority: C:%5C…` 的缺陷：`url.URL{Scheme:"file", Path:"C:\\…"}` 会输出 `file://C:%5C…`，驱动把盘符当成 URI 的 authority。新增 `database.FileURL`，把路径补成 `file:///C:/…`，`database`、`cmd/sedge`、`internal/operations` 共六处构造统一走它。
- POSIX 侧输出完全不变（`file:///tmp/…` 与旧写法逐字节相同），因此不影响线上部署；`internal/updater/*` 里三处 `"file:"+url.PathEscape(...)` 未改，该包本身不面向 Windows 构建。
- 本机验证：`database`、`security`、`notifications`、`content`、`interactions`、`analytics` 全部通过（此前一条都跑不到）；仍红的只剩两类——Linux 专属包在 Windows 上编译失败（`syscall.Flock`/`unix.*`/libvips），以及 `storage` 目录 `fsync`、`archiveio` 符号链接与 ZIP 大小写冲突这类 Windows 语义差异。

### 面板编排托管：1Panel 直接用 CNB 镜像

- 新增 `deploy/go/compose.hosted.yml`：交给 1Panel 一类面板编排托管的部署版，与 `compose.go.yml` 只允许两处差异——删掉每个服务的 `build:`（面板执行 `up -d`，镜像缺失时会就地构建，产物不可复现），以及把 `SEDGE_CORE_IMAGE`/`SEDGE_RUNNER_IMAGE` 改成缺失即报错（否则漏配时会去找服务器上不存在的 `sedge-core:migration-v2`）。
- 新增 `tests/deploy-compose.test.ts` 守这条约束：剥掉 `build:` 块、只归一化那两个镜像变量后逐行比对，不一致时打出第一处差异。其余默认值（内存、端口、socket GID）故意保持严格可比——一起归一化会让「顺手改了默认值」静默通过，实测把 `384m` 改成 `512m` 会失败。
- [容器镜像](docs/container-images.md)新增「用 1Panel 编排托管」：编排目录与项目名（决定数据卷前缀 `sedgeblog-go_`）、`.env` 必填项、配置目录与上传桥接目录的建目录与属主顺序、首次启动与建号、升级路径（执行器换 ID 要改 `templates.json` 并重启控制器），以及与面板共管同一个 Docker 时的五个注意点：镜像清理只清悬空那档、`sedge-v2-*`/`sedge-warm-*` 是在跑的任务、仓库凭据两套、在线更新不接管手工编排实例、面板备份不含数据卷。
- [Go 容器运行](docs/go-container-deployment.md)「启动与停止」增加二选一指向，避免面板编排与命令行部署同时操作同一套容器；`check:format` 的枚举加入新文件。
- 未验证：本机没有 Docker，`docker compose config` 未实际执行，该文件只由「与在用的上游文件逐行一致 + YAML 可解析」间接支撑；面板侧行为按 1Panel 官方文档描述，未在真机核对。

### 镜像发布：CNB 构建并推送，服务器只拉取

- `.cnb.yml` 新增六条镜像流水线（`image-core`/`image-runner`/`image-executor`/`image-media`/`image-upload`/`image-node`），`main` 推送后构建并推送到 CNB 制品库 `docker.cnb.cool/sorkai/sedgeblog/sedge-*`；`tag_push` 复用同一组锚点，额外推版本号标签。
- 标签：`sha-<8 位>`（每个提交，部署用它）、`latest`（跟最新一次构建前移）、`<tag 名>`（仅 tag 构建）。`latest` 与 `validate` 的结论无关，要按「通过全部检查」部署就钉 sha 标签。
- 新增 `tools/ci/build-image.sh`：`CNB_TOKEN` 经 stdin 登录、按提交算标签、把 `SEDGE_RELEASE_VERSION`/`SEDGE_RELEASE_COMMIT` 作为 build-arg 烧进 `internal/version`，并打出架构与镜像 ID。
- 镜像流水线不进 `pull_request`：PR 是不可信事件，临时令牌只有制品库只读权限。
- 新增 [容器镜像](docs/container-images.md)：六个镜像的地址、标签语义、服务器登录拉取、Node 与 Go 两条路线的接法（含 `templates.json` 必须存镜像 ID 而非标签），以及单架构、无启动冒烟、无构建缓存三条限制。
- `.gitignore` 增加 `.workbuddy/`：上一轮 `git add -A` 会把工作区记忆扫进暂存区，靠显式路径才撤回。
- 新增 `tools/deploy/pull-images.sh`：在服务器上按标签拉齐五个镜像，直接打印 `SEDGE_CORE_IMAGE`/`SEDGE_RUNNER_IMAGE`、三个执行器的 `sha256:` ID、`SEDGE_IMAGE_PROCESSOR_VERSION` 与 `sedge-executor --describe` 的 JSON；只输出值，不改配置。
- 首次远端运行（提交 `0dea1de`，`cnb-448-1k63iqvnr`）：十一条流水线全绿，六个镜像并行构建、约 7 分钟完成，架构均为 `linux/amd64`；另取 registry 令牌从外部核对，六个仓库都返回 `latest` 与 `sha-0dea1de1` 两个标签。`tag_push` 路径、真实服务器拉取与启动冒烟尚未验证，逐条记在[镜像发布证据](docs/evidence/container-images-2026-10-29.md)。

### 依赖审计清零：high 与 critical 归零

- `npm audit --audit-level=high` 从 20 条公告（4 low、6 moderate、9 high、1 critical）降到 4 条 low，**阈值未放宽**，`audit:dependencies` 仍是原来的命令。
- 手工钉四个直接依赖：`astro` 7.3.1→7.4.4（两处 moderate XSS/CSS 注入）、`sharp` 0.35.4→0.35.5（librsvg CVE-2026-96889，high）、`wrangler` 4.140.0→4.155.0（连带 `miniflare`/`undici`/`sharp`）、`happy-dom` 20.14.0→21.0.4。
- `happy-dom` 没有停在审计建议的 20.14.6：那条 SSRF 公告范围是 `<=20.14.6`，停在 20.14.6 等于没修，因此跨大版本升到 21.0.4，以 `npm run test -w @sedge/admin` 118 项全过作为代价证明。
- 其余走 `npm audit fix`：`dompurify` 3.4.14→3.4.17（唯一 critical，上游 `@milkdown/kit`）、`nodemailer` 10.0.0→10.3.0、`vite` 8.2.2→8.3.5、`zod` 4.5.4→4.6.7、`undici` 8.10.2→8.12.3、`devalue` 5.9.2→6.0.3、`source-map-js` 1.2.1→1.2.2、`hono` 4.13.7→4.13.14、`@hono/node-server` 2.1.1→2.1.5、`qs` 6.16.0→6.17.1、`smol-toml` 1.8.0→1.9.1。锁文件共 135 个包版本变化。
- 保留 4 条 low：全部来自 KaTeX 0.16 链。修复版本 KaTeX 0.19.1 与 `rehype-katex@7.0.1` 的 peer `katex: ^0.16.0` 冲突，且上游没有支持 0.19 的新版本；审计建议的「修复」实为把 `rehype-katex` 降到 1.2.0，会破坏现有渲染契约。公告前提是已存在原型污染，`--audit-level=high` 不因此失败。
- `apps/admin/bundle-budget.json` 的 `*updates*` 上限从 `95000/26000` 调到 `100000/28200`：该分块主体是 contracts 生成的 zod 校验器，`zod` 4.6.7 使解包体积涨 6%，分块涨 3.0 KiB raw / 1.5 KiB gzip。note 里记了公告号与原因，`chunkSizeWarningLimit` 与其他预算未动。
- 详见[依赖审计证据](docs/evidence/dependency-audit-2026-10-29.md)。
- 远端结果（提交 `b4ed41b`，`cnb-073-1k63d9dsh`）：五条流水线全绿，`validate` 第一次完整跑完——497 项测试 496 通过 0 失败 1 跳过，站点构建与分包预算通过，审计只剩 4 条 low。`browser-e2e` 通过但有一条 flaky（两页面并发编辑用例重试后过），按 flaky 记录，不当全绿。

### 日常 CI 迁到 CNB

- 新增 `.cnb.yml`：`push`（main）与 `pull_request` 各有五条并行流水线，覆盖 `validate`、`go-core`、`browser-e2e`、`confidentiality-output` 与兼容镜像构建。检查项不变，仍是 `package.json` 的同名 npm 脚本，本地 `npm run verify` 仍是 `validate` 的复现。
- `go-production-stack`（Go 多容器交付链）未迁移，`container-node-compat` 只保留镜像构建：CNB 的 `services: [docker]` 是 rootless 边车，容器发布端口在任务容器里不可达（探针实测 `docker port` 给出 `127.0.0.1:32768`，`curl` 返回 000），两者都依赖「从任务容器打 HTTP 到发布端口」。它们只能在本机跑，恢复路径见证据文档。
- 删除 `.github/workflows/ci.yml`：推送代码不再触发 GitHub Actions。原因是私有仓库额度耗尽，运行 `40828732809` 六个作业全部未启动（注解为账单支付失败/支出上限），门禁等于不存在。
- 两个 `online-update-*` 手动发行工作流保留在 GitHub：只有 `workflow_dispatch` 能触发，且依赖 GitHub 侧签名密钥、TUF 根与 GHCR 制品；`tools/update-release/test_updater.py` 也读取该文件做断言。
- 新增 `tools/ci/install-node.sh`：在 `golang` 镜像里装 Node 24，优先 npmmirror、回落 nodejs.org，并校验 SHA-256。
- `check:format` 覆盖范围加入 `.cnb.yml`；`docs/online-update-research.md` 中指向已删除工作流的链接改指 `.cnb.yml`。
- 能力差异已记录：CNB 无产物归档，`.local/` 下的报告不再随构建保存。首轮把平台差异暴露出来后已修：`TMPDIR` 跨设备、`golang:1.27.0` 精确版本、Playwright 下载源。第二轮四条流水线全绿；`validate` 仍停在 `npm audit`（20 条公告，9 high / 1 critical），依赖升级另开一轮（同日已完成，见上一节），阈值未放宽。详见[本轮证据](docs/evidence/cnb-ci-2026-10-29.md)。

### CI 工作流死链修复与结论更正

- 修正 `.github/workflows/ci.yml`：`browser-e2e` 与 `confidentiality-output` 两个作业的 `actions/checkout` 固定 SHA 第 16 位写错（`6b`→`6c`），该值在 GitHub 上不存在，导致这两个作业自 2026-09-27 起每次都在 `Set up job` 阶段失败。其余 26 个固定版本（`checkout` 8、`setup-node` 7、`upload-artifact` 5、`setup-go` 4、`download-artifact` 2、`anchore/sbom-action` 1）经 GitHub API 逐个校验可解析，未改动。
- 更正 2026-09-27 记录中的错误归因：该失败属仓库侧拼写错误，不是「运行器侧动作解析问题」。同一记录中「六个 `uses:` 的 SHA 逐字节相同」的说法也不成立（实际 4 处正确、2 处错误），当时的互换位置实验只证明失败跟随作业定义，与「作业定义自身写错 SHA」完全一致。
- A 组「Go 多容器交付链」与「真实浏览器关键旅程」仍未关闭：原因已修，但需一次真实运行通过才能关闭。GitHub Actions 配额已于 2026-10-29 前用尽，重跑与回填留待配额恢复；不把「作业未运行」记作「作业失败」。

### Windows 本地验证链的两处可移植性修复

两处缺陷只影响 Windows 本地开发，Linux 生产与 CI 行为不变，但会让本机 `npm run verify` 失真或失败。

- `integrations/ai/tools/check-bundle.py`：摘要键由 `str(path.relative_to(base))` 改为 `as_posix()`。Windows 上原写法产生反斜杠键，与入库的 `digests.json` 全部不匹配，`check:ai` 误报「Skill content changed」。同时把目录遍历的排序键改为 POSIX 形式、摘要写入改为 `write_bytes`，避免本机 `--write-digests` 产生键序与 CRLF 假 diff；修复后重新生成与入库文件逐字节一致。
- `apps/server/src/assets.ts`、`apps/server/src/local-media-routes.ts`：根目录前缀判断由字面 `'/'` 改为 `path.sep`。Windows 下 `resolve`/`realpathSync` 返回反斜杠，合法素材路径被误判为越界（`Asset path escapes root` / `LOCAL_MEDIA_INVALID`）。两处入参仍受原有正则白名单约束，校验强度不变。
- 本机验证（Node 24.22.2）：`check:repository`、`check:private`、`check:history`、`check:ai`、`check`、`lint`、`check:themes`、`check:format`、后台构建、`check:bundles` 通过；`npm test` 497 项中 474 通过、22 失败、1 跳过，失败项逐条核对后均为 Windows 环境限制（无符号链接权限、无 POSIX 权限位、缺 ClamAV、文件锁），不是代码缺陷。

## Unreleased — 2026-09-27

### 全方面排查整改（第二批）

按 2026-09-27 全方面排查报告处理 68 条 P1–P4 问题并关闭作者已知项的遗留，详见 [changelog/2026-09-27-full-audit-remediation.md](changelog/2026-09-27-full-audit-remediation.md)；报告原文副本与逐条整改状态见 [docs/evidence/audit-2026-09-27-report.md](docs/evidence/audit-2026-09-27-report.md)。结果：51 条已修复、5 条部分修复、4 条经核实不成立、8 条本轮不处理。

- 内容列表与留言审核列表不再逐行授权、逐行取正文：Node 与 Go 同步改为单条 JOIN 过滤 + 服务端分页，作者可见性在 SQL 层判定，状态/类型/关键词/分组筛选下推；不传分页参数时仍返回旧的扁平形状，Node/Go 差分基线不变。后台内容列表改为服务端搜索（去抖）与分页，留言审核改为复合键游标 + 加载更多。
- 素材列表、媒体引用扫描、媒体清单、发布通知扫描的过滤下推 SQL 或批量读取，消除全量加载与 N+1。
- Go 核心新增最外层 panic recovery（结构化 500 + request id，堆栈只进日志）、登录等时 dummy scrypt 校验、`database.ID()` 改为传播错误、主进程锁 `O_NOFOLLOW`、非流式执行器调用整体超时、调度器状态加锁、响应编码失败留痕、CORS 允许源 TTL 缓存且 fail-closed、body 复核显式收尾。
- Node 侧：限流按对端地址分桶、会话 Cookie `Secure` 依真实 HTTPS 判定、写请求拒绝 `Sec-Fetch-Site: cross-site`、keyring 与部署目标配置缓存、过期行周期清理、备份摘要流式化、备份下载先授权后查库、优雅关闭超时兜底、worker 有界批处理与可诊断日志。
- 安全与合规：新增 Git 历史一次性凭据扫描（0 命中）并接入验证链；新增主题评论 `set:html` XSS lint；`.env.example` 占位凭据改为注释；后台 AI 设置明示正文外发。
- 工程化：引入 ESLint 10 + typescript-eslint + eslint-plugin-vue 并接入 `verify`（0 error）；`verify` 增加 site 构建与 `check:themes`；CI 增加 `npm audit --audit-level=high`；修正 `go-production-stack` 与 `browser-e2e` 的超时预算；新增配置面 Prettier 门禁与全仓格式审计（后者非阻断）。
- 部署：`Dockerfile.core` 与 `compose.go.yml` 补 HEALTHCHECK（core 依赖 controller `service_healthy`，全栈合成验收 34 项通过）；`Dockerfile` 统一 `USER 1000:1000`；ClamAV 签名库改为构建期固定输入并写入 ≤7 天重建周期与实测 fail-closed 行为。
- 文档：按实际行为补齐评论提交流程、EdgeOne 撤回人工清理、RSS 50 篇限制、外部图片隐私取舍、控制器 Docker socket 信任边界、`Dockerfile.media` 完整构建命令。
- 首次 CI 实跑已完成并回填账本：`go-production-stack` 暴露 `tests/go-production-stack.py` 的 bind 预检在镜像构建前使用尚不存在的核心镜像（干净 runner 必然失败），已改为可回退的探针镜像；`browser-e2e` 与 `confidentiality-output` 的 `Set up job` 失败为运行器侧动作解析问题，仓库侧保持 SHA 锁定。
- 报告判定不成立的 4 条：P2-08（六个作业 checkout SHA 完全一致）、P2-13（运行时只需 5 个 tools 文件）、P2-16（PWA 产物由构建生成且缺文件即阻止发布）、P2-06（空闲 keep-alive 不再阻塞关闭，真实卡死路径是有在途请求）。

## Unreleased — 2026-09-26

### 审计整改

按固定提交 `1bf910aa` 的全方面排查报告完成 14 项整改，详见 [changelog/2026-09-26-audit-remediation.md](changelog/2026-09-26-audit-remediation.md)；报告副本与逐条结论见 [docs/evidence/audit-2026-09-26-report.md](docs/evidence/audit-2026-09-26-report.md)。

- 普通单篇发布新增 `operationId` 与同事务操作回执，重复提交返回原发布，同键不同输入返回 409；新增回执读取接口与后台「待核对的发布操作」区块，Node 与 Go 同步。
- 草稿恢复改为每次页面加载生成独立文档实例，副本只由其生产者删除，重复与过期副本才可清理。
- 下载与普通 API 共用结构化错误解析，二次验证过期时给出可点击的验证入口；备份下载改为流式读取，支持进度与取消，支持时直接落盘。
- 公共评论在线分页改为复合键游标与有界读取，游标失效返回 400 而不再回到第一页；静态快照读模型保持不变。
- 发布状态聚合修正混合终态；发布列表改为只读冻结摘要、按代次游标分页、待处理视图与单请求在途轮询。
- 撤回改用冻结时写入的内容/留言关联索引定位，历史发布经回填与回退保持正确。
- PWA 引入显式预缓存清单与体积预算，可选资源失败不影响基础离线能力。
- 保密门禁默认升级为路径 + 内容扫描，新增评审过的允许清单与构建产物/压缩包哨兵扫描；顺带修复静态构建未过滤待审核留言的一处真实泄漏。
- 新增 Go 多容器生产交付链全栈验收脚本与 CI 作业，Node 兼容 smoke 更名为兼容路径。
- 新增 Playwright 真实浏览器关键旅程（三引擎本地通过）与上线验收账本。
- 后台分包体积预算接入 `npm run verify`。
- Go schema 13 新增发布回执、发布摘要与内容/留言关联索引，并以 `IF NOT EXISTS` 兼容 Node 兼容路径创建的同名表；Node schema 7 同步。

### Verification

- `npm run verify` — 458 tests passed; type check, admin build and chunk budgets passed.
- `npm run verify:go` — Go vet/race, 36 HTTP differential cases and 3-stage takeover rehearsal passed.
- `npm run test:go:native` — passed.
- `npm run build -w @sedge/site` — passed.
- `npm run check:private` — `mode=paths+content`, 972 files scanned, 0 matches.
- `python3 tests/confidentiality-output.py` + artifact scan — 101 published files, 0 sentinel matches.
- `python3 tests/go-production-stack.py --i-understand-this-is-synthetic` — 34 checks passed locally.
- `npx playwright test` — Chromium, WebKit and Firefox, 8 journeys each, all passed locally.

### Known issue

- `apps/admin/tests/visual-editor.test.ts` 的 ProseMirror 映射用例存在偶发失败（同一提交上重复执行时结果不稳定），与本轮改动无关。

## 2026-09-25

### Security

- 收紧恢复码会话的敏感操作边界：Node 与 Go 核心现在会在读取请求体前要求近期 step-up，阻止恢复会话修改站点设置、插件/AI 配置、订阅源、分析/审核设置、主题及主题预览，并阻止直接创建 AI 摘要任务。
- 保留恢复会话的只读查询能力；普通只读列表不额外要求二次验证。
- 增加 Node 与 Go 回归测试，覆盖恢复会话的 `STEP_UP_REQUIRED` 响应和插件只读访问。
- Go `restore-checkpoint` 候选数据库现在轮换 `go_execution_state` epoch，释放旧执行任务并清理关联执行缓存，避免旧 receipt 在恢复后继续生效。
- 更新 IPC 与核心控制 nonce 增加过期清理、容量上限和定期回收；updater Gateway 增加请求头、读写、空闲超时及 header 大小限制。
- 将发布工具 `@sedge/publisher` 的 Wrangler 固定版本升级至 `4.140.0`，同步其 Miniflare/Workerd 依赖，移除 npm audit 报告的高危传递依赖。
- Node/Go 扩展 worker 现在校验 lease 到期时间，并以 owner、状态和 lease 条件保护结果写回，阻止过期 worker 覆盖新 worker 的结果。
- 停用的更新来源现在不能继续用于目录检查或来源探测；显式候选探测仍可用于启用前的验证。
- 普通更新计划拒绝不高于当前版本的降级目标；镜像同步拒绝缺失或回退的签名 metadata role；apply 阶段强制刷新 catalog，不复用短期撤销缓存。
- 修正 updater worker 完成状态与安装锁释放顺序，避免恢复流程观察到短暂的 `installation busy` 竞态。
- Cloudflare 与 EdgeOne 发布目标现在要求明确项目身份；Node/Go 两端都严格核对部署环境、分支、项目 ID 和 EdgeOne `Env`/`UsedInProd`，Cloudflare 分支配置不再动态跟随平台变更。
- 发布产物 inventory、manifest、provider JSON、公开部署资源和清理响应增加有界读取；Cloudflare/EdgeOne 部署核对支持有上限的分页，避免异常响应或历史部署列表造成资源耗尽。
- 停用来源现在同时阻止 scheduler、自更新、下载和 retry-download；待启动恢复未解决时后台不再推进检查，并记录活动来源修订/摘要，配置损坏或摘要不一致时 fail-closed。
- 制品与 OCI 完整性 quarantine 按来源摘要和 metadata/artifact/image 分类持久化，来源切换或重启不会丢失隔离状态。
- 来源 apply 在提交前记录 from/to profile 摘要；进程中断后按活动来源头恢复为成功、失败或 `RECOVERY_REQUIRED`，避免配置已切换但回执显示失败。

### Verification

- `npx tsx --test tests/advanced-security-audit.test.ts` — 13 passed.
- `go test ./internal/httpapi ./internal/security` — passed.
- `go test ./internal/updater` — passed.
- `go test ./internal/httpapi ./cmd/sedge-updater` — passed.
- `npm run verify` — 437 tests passed; admin build passed.
- `npm run verify:go` — Go vet/race, 36 HTTP differential cases and 3-stage takeover rehearsal passed.
- `npm run check:repository`, `npm run check:private`, `npx tsc --noEmit` and `git diff --check` — passed.
- `npm ci` and `npm audit --omit=dev --audit-level=moderate` — 0 vulnerabilities.
- `npx tsx --test tests/extensions-core.test.ts` — 20 passed; `go test ./internal/extensions` — passed.
- `go test -race ./internal/updater -run TestCrashRecoveryEveryDurablePhase -count=5` — passed.
- `npx tsx --test tests/publisher.test.ts tests/publisher-storage.test.ts tests/review-publishing.test.ts` — 26 passed; `go test ./internal/providers ./internal/releaseworker` — passed.
- `go test ./internal/updater ./internal/updatefeed` — source gate, source commit recovery and quarantine persistence tests passed.

本轮尚未发布版本、镜像或生产变更。
