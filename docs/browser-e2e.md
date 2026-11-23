# 真实浏览器 E2E 验收

`tests/browser/` 用 Playwright 启动真实浏览器，验证 DOM 组件测试与 API smoke 无法证明的浏览器机制：跨页面草稿隔离、二次验证往返、按需加载的发布状态、离线外壳、中文输入法与懒加载失败。

`npm test` 里的 Vue 组件测试跑在 happy-dom，`tests/installation-console-smoke.py` 走的是真实 CLI 与真实 HTTP；只有本套件的结果来自真实浏览器。CI 用机器可读摘要区分这三层，见[引擎矩阵](#引擎矩阵)。

## 前置条件

```bash
npm ci
npx playwright install --with-deps chromium webkit firefox
```

`@playwright/test` 属于 devDependency。套件用同步 `createRequire` 惰性解析 Playwright，因此未安装时 `npm test` 与 `npm run verify` 不受影响；真正缺依赖或缺浏览器时套件直接失败，不跳过。

## 运行

```bash
# 默认只跑 chromium
npx playwright test
npx playwright test --project=chromium

# 引擎矩阵
SEDGE_E2E_ENGINES=chromium,webkit,firefox npx playwright test
npx playwright test --project=webkit --project=firefox

# 单条旅程
npx playwright test tests/browser/specs/draft-recovery.spec.ts
```

启动的两个进程就是仓库自己的开发命令，没有第二套引导：

| 进程     | 命令                                                                                      | 与开发环境的差别                                                                 |
| -------- | ----------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------- |
| 兼容核心 | `npx tsx apps/server/src/index.ts`（`npm run dev` 同一入口，去掉文件监听）                | `SEDGE_DB`/`SEDGE_DATA_DIR` 指向 `.local/e2e-runtime/`，`SEDGE_DISABLE_WORKER=1` |
| 工作台   | `npm run dev -w @sedge/admin -- --port 5173 --strictPort`（`npm run dev:admin` 同一脚本） | 端口固定，占用时立刻失败而不是悄悄换端口                                         |

首号账号沿用现有 API 回归夹具的做法（`tests/core.test.ts`、`tests/collaboration.test.ts`）：用真实 schema 打开数据库、用真实 `passwordHash` 写入唯一的管理员，再由真实 `initAuthorization` 把唯一管理员提升为 owner。密码是 `tests/browser/harness/paths.ts` 里的合成值，只存在于 `.local/` 下的临时数据库，不来自任何环境变量或真实凭据。环境变量按 `tests/installation-console-smoke.py` 的同一份拒绝清单过滤掉 `SEDGE_`/`OSS_`/`AWS_`/`CLOUDFLARE_`/`EDGEONE_`/`COS_`/`TENCENT_`/`SMTP_`，因此开发者 shell 里的存储配置不会进入套件。

会话只有一次：全局准备阶段通过真实 `/api/auth/login` 建立一个会话并写入 `.local/e2e-artifacts/session.json`，各旅程把该 HttpOnly cookie 注入自己的上下文。原因是服务端按账号与按网络对登录限流（`apps/server/src/security-routes.ts` 的 `limit()`），每个旅程各登录一次会在矩阵跑到一半时被限流拒绝，那是与浏览器无关的限制。登录表单本身仍由 `tests/browser/specs/session.spec.ts` 完整驱动一次。

## 覆盖的关键流程

| 旅程                                  | 文件                                 | 证明的浏览器机制                                                                                                                                                                                   |
| ------------------------------------- | ------------------------------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 两个页面同时编辑同一篇文章（T03/T04） | `specs/draft-recovery.spec.ts`       | 带 opener 打开的同源页面会整体继承 `sessionStorage`，所以从存储里读出的标识可能同时指两个活文档；断言两个页面各写各的恢复副本、一方保存或丢弃都不动另一方的副本、刷新后仍能找到自己写下的副本      |
| 备份下载的二次验证往返（T05）         | `specs/step-up.spec.ts`              | 页面内带会话 cookie 的真实下载请求返回 `error.code === 'STEP_UP_REQUIRED'`；`ErrorMessage.vue` 渲染“验证身份后继续”并带 `returnTo`；在账号安全页完成一次真实密码验证后返回原页面，同一下载随即成功 |
| 发布目标全部终态（T07）               | `specs/release-state.spec.ts`        | 用路由桩驱动真实 `Releases.vue`（`deployments: [succeeded, superseded]`），组件自身的轮询与分组之后页面任何位置都不出现“正在发布”                                                                  |
| PWA 离线外壳（T11）                   | `specs/pwa-offline.spec.ts`          | `settings.enhancements.pwa` 打开时 `apps/site/scripts/pwa.mjs` 生成的 Worker 真的注册并安装；缺少一个可选脚本（真实 404）不中断安装；离线时预缓存外壳仍可打开，未预缓存的页面明确失败              |
| 中文输入法（T15）                     | `specs/ime-composition.spec.ts`      | 在真实编辑面上派发 `compositionstart`/`compositionupdate`/`compositionend`，组合后的文字在编辑器、恢复副本与服务器正文里各只出现一次，组合过程中不落盘半截文字                                     |
| 懒加载失败（T15）                     | `specs/editor-chunk-failure.spec.ts` | 让 `VisualEditor.vue`/`CodeEditor.vue` 的真实模块请求失败，页面给出明确错误、回到源码视图、仍可保存，应用级“页面无法打开”提示保持关闭                                                              |
| 真实登录与会话                        | `specs/session.spec.ts`              | 登录表单、侧栏与 `/api/admin/session` 的 owner 身份                                                                                                                                                |

2026-11-22 的搜索与留言表情、分享海报改用临时构建加 Chromium 实拍验证（临时站点、打开控制台记录错误），尚未并入这里的 Playwright 套件：搜索断言的是「一次查询只返回一条集合详情、类型徽标正确、摘要不含页面元信息」，表情断言的是「展开、插入到光标、插入后收起、Esc 收起并回焦」。分享海报验证的是 1080×1440 尺寸、含封面与无封面两版、中文标点行首禁则。后台「搜索推送」页只有构建与类型检查，没有浏览器实拍，详见[发布准备](release-readiness.md#4-上线前尚需闭合的事项)。

## 明确实现的环境适配

以下三处是对无头环境的显式适配，不是跳过：每处都保留了要证明的行为，并在运行输出或断言里可见。

1. **无头 Chromium 的文件对话框。** 工作台在浏览器提供 File System Access API 时把大文件直接写进磁盘。无头 Chromium 暴露 `showSaveFilePicker` 却没有文件对话框，调用必然以 `AbortError` 结束，请求根本发不出去。`withoutFilePicker()` 在点击前移除该能力并把“引擎是否提供过该能力”打印到运行输出，下载改走同一个 `download()` 的内存回退路径：真实请求、真实错误体、真实的 `ErrorMessage` 渲染都还在。WebKit 与 Firefox 本来就没有这个能力。
2. **离线判定。** 套件先调用 `context.setOffline(true)`，并断言一个不在 Worker 路由表内的请求确实失败（否则离线模拟没生效）。随后关掉合成站点的 HTTP 监听器，用“来源真的不可达”证明离线路径：Playwright 的离线模拟在 WebKit 与 Firefox 上不会传播到 Service Worker 发出的请求，只有停掉监听器对三个引擎都成立。
3. **程序化文本插入。** 换行用真实按键，文字用一次 `insertText`。逐字符插入在 Chromium 上不保证顺序；WebKit 会丢弃一次插入里换行之后的所有字符。这些差异由 `appendToSource()` 统一处理，旅程断言的是最终正文。

## 证据

失败时（`retries: 1`，第一次失败即记录）写入 `.local/e2e-artifacts/<引擎>/<旅程>/`：

- `screenshot.png`（整页截图）
- `network-and-storage.json`：请求方法、脱敏 URL 与状态码；`localStorage`/`sessionStorage` 的键与值的结构（长度、摘要、正文长度与摘要）；cookie 属性。会话、CSRF、绑定与口令类字段一律 `<redacted>`，正文只留长度与摘要，不落原文。失败信息超过 400 字符只保留长度。
- Playwright trace（`trace: 'on-first-retry'`）写在 `.local/e2e-artifacts/test-results/`。

`.local/` 已在 `.gitignore` 与 `.dockerignore` 中，产物不会进入版本库或构建上下文。一次性实例留在 `.local/e2e-runtime/`（SQLite 与数据目录），便于事后核对；它同样被忽略，可以随时删除，套件下次运行会重新生成。

机器可读摘要：`.local/e2e-artifacts/summary.json`（同时复制到 `engine-matrix/summary.json`），并打印到 stdout：

```
=== 真实浏览器 E2E（Playwright）结果 ===
引擎        通过      失败      重试后通过      跳过      总计
chromium    8         0         0               0         8
合计        8         0         0               0         8
```

重试后才通过的旅程记为 `flaky`，不记为通过；配置里要求但没有产生任何结果的引擎记为失败，不会消失。

## 引擎矩阵

配置默认只跑 `chromium`。要跑完整矩阵：

```bash
SEDGE_E2E_ENGINES=chromium,webkit,firefox npx playwright test
```

以下是本分支上实际执行过的结果（macOS 14 / arm64、Playwright 1.63.0、Node 24.16.0、本地套件，不是 CI 运行）：

| 引擎     | 浏览器版本    | 通过 | 失败 | flaky | 跳过 | 备注                                     |
| -------- | ------------- | ---- | ---- | ----- | ---- | ---------------------------------------- |
| Chromium | 153.0.8010.12 | 8    | 0    | 0     | 0    | 连续三次完整矩阵运行均为 24/24，无 flaky |
| WebKit   | 26.6          | 8    | 0    | 0     | 0    | 同上                                     |
| Firefox  | 155.0         | 8    | 0    | 0     | 0    | 同上                                     |

合计 8 条旅程 × 3 引擎 = 24 条，全部一次通过。`summary.json` 里记录每个引擎的实际浏览器版本，来源是全局准备阶段真实启动浏览器后读到的 `browser.version()`。

引擎差异与已知边界：

- 组合输入的来源不同。Chromium 与 WebKit 不会为程序化文本插入产生组合事件，组合序列由旅程自己派发；Firefox 的 `insertText` 自己就产生一串受信任的 `compositionstart`/`compositionupdate`/`compositionend`。旅程断言的是不变量（文字只出现一次、组合过程中不落盘半截内容、保存后服务器正文一致），并在页面内记录实际事件顺序，若真的没有发生组合就直接失败。
- 离线模拟不传播到 Service Worker 请求（WebKit、Firefox），见上文“明确实现的环境适配”第 2 条。
- 三个引擎都接受注入的会话 cookie；会话由真实登录接口产生，页面本身读不到它（HttpOnly）。

未覆盖：真实触屏与移动视口、屏幕阅读器与键盘导航、真实多进程/多标签用户的手工协作、跨源 iframe 与扩展、与生产同款的 HTTPS 与真实 CDN。不做这些是因为它们需要本仓库之外的环境，且当前没有可核验的执行结果。

## 已知应用行为（真实浏览器观察）

- `Editor.vue` 的“丢弃所选副本”在副本属于别的页面时确实拒绝了删除（存储里的副本仍在），但它设置的提示会被同一视图的 `watch([busy, recovery, ...])` → `scheduleAutosave()` → `persistRecovery()` 立刻清空，用户看不到任何反馈。旅程因此断言存储结果而不是提示文字。这是组件层问题，不在本次改动范围内。
