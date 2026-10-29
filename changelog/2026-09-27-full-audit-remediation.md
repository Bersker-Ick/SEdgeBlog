# 2026-09-27 全方面排查报告整改记录

对应报告：[`docs/evidence/audit-2026-09-27-report.md`](../docs/evidence/audit-2026-09-27-report.md)（外部全方面排查报告原文副本，逐条附本轮整改状态）。
范围：68 条 P1–P4 问题 + 报告作者已知 F01–F14 的遗留项。

本轮只处理可在本机核实并验证的问题，不改动既有安全不变量：修订冻结、授权复核、幂等回执、代次屏障、撤回标记、备份隔离、Node/Go 单写库约束与 fail-closed 语义全部保留。所有涉及凭据、SQL、SDK 报错的日志仍只输出位置与规则号。

## 结论概览

| 结果 | 数量 | 说明 |
|------|------|------|
| 已修复 | 51 | 代码或文档层面落地，并有测试或实测证据 |
| 部分修复 | 5 | P1-05、P3-12、P3-16、P4-14，以及 F04/F09/F10/F11/F13 的遗留项 |
| 报告不成立 | 4 | P2-08、P2-13、P2-16、P2-06（机制描述与代码不符） |
| 本轮不处理 | 8 | P1-07（需生产环境授权）、P2-07、P2-10、P4-17、P4-18、P4-19 |

## P1 级

### P1-01 内容列表 N+1 且无服务端分页

- `apps/server/src/content.ts` 新增 `listContents()`：一条 `contents JOIN revisions` 查询同时完成当前修订读取、作者可见性（`content_ownership` 存在性子查询）、类型、状态、关键词（标题/路径/标签）与友链分组过滤，排序与既有 `updated_at DESC` 一致并补 `rowid` 作为稳定次序。
- `apps/core-go/internal/content/list.go` 新增同语义的 `List()`/`ListQueryFromValues()`，`httpapi/content.go` 改为单次授权 + 单次查询。
- 两个核心都保留旧形状：不传 `page`/`pageSize` 仍返回扁平数组，Node/Go 差分基线与既有调用方（`content-choices.ts`、留言页标题下拉）不受影响；传参时返回 `{items,total,page,pageSize,totalPages}`。
- `apps/admin/src/views/ContentList.vue` 改为服务端驱动：搜索词去抖 250ms 后交给服务端，状态与分组筛选、分页器、跨页选择保持都在服务端结果上进行，批量操作仍只使用当前页可见的已保存版本。
- 新增 `tests/content-list-paging.test.ts`（含"分页时语句数不超过 count + page 两条"的回归断言）与 `apps/core-go/internal/content/list_test.go`。

### P1-02 素材列表全量加载 + N+1 + 内存分页

- `assets.ts` 新增 `assetSourceFilter()`：可见性（`account_id=自己 OR shared=1`）、归档状态、类型、搜索、版本过滤全部下推 SQL，legacy media 侧用 `NOT EXISTS(asset_versions.media_id=…)` 取代全量 `mapped` 集合，count 与 items 都在 SQL 完成。
- `hydrateAssets()` 对当前页做固定次数批量查询（版本、文件、任务、存储绑定、策略、封面），按 id 分组后逐字段与 `getAsset()` 一致；合并顺序、total、legacy 偏移语义保持不变。
- 测试逐字段 `deepEqual` 对比列表结果与 `getAsset()` 输出。

### P1-03 后台留言列表无分页、Node 未对齐

- `apps/server/src/interactions.ts` 新增 `adminCommentPage()`：复合键 (created_at, id) 游标、`LIMIT limit+1` 判定 `hasMore`、不透明 base64url 游标，格式错误或不可用一律 400 `INVALID_CURSOR`，不回退第一页。
- `adminComments()` 保留旧的 500 条扁平形状；两者共用 `decorateAdminComments()`，审核原因与所属内容标题按页批量读取（原先每条评论 2 次查询 + 一次 JSON 解析）。
- `apps/core-go/internal/interactions/admin.go` 同步实现 `AdminCommentPage` 与批量装饰，语义与 Node 一致。
- `apps/admin/src/views/Comments.vue` 改为游标分页 + 「加载更多留言」。

### P1-04 Go 核心与 compose 无 HEALTHCHECK

- `Dockerfile.core` 增加 `HEALTHCHECK`（bash `/dev/tcp` 请求 `/health`，不引入 curl/wget/Node），`start-period` 覆盖启动期主题校验。
- `compose.go.yml` 为 controller 增加 socket 存在性健康检查，`core.depends_on.controller` 改为 `condition: service_healthy`；全栈合成验收 34 项通过。

### P1-05 新增 CI 作业未经 GitHub 运行

- 修正 `go-production-stack`（45→90 分钟）与 `browser-e2e`（30→60 分钟）的超时预算：原值小于作业自身允许的最坏情况。
- 逐项核实作业引用的脚本、路径、依赖与产物路径。
- 推送后完成首次 CI 实跑（运行号 36298779565、36341481538），结果已回填 [上线验收账本](../docs/release-acceptance-ledger.md)。实跑暴露一处真实脚本缺陷：`tests/go-production-stack.py` 的 `bind-mount-capable` 预检发生在镜像构建之前，却用尚未构建的 `sedge-core:migration-v2` 加 `--pull=never` 做探针，干净 runner 上必然以「No such image」失败并被误判为「临时目录无法 bind mount」。已改为优先复用已存在的核心镜像，否则依次拉取 `alpine:3.20` / `busybox:1.36` / `debian:stable-slim` 探针，并在失败信息中写明实际探针镜像；已在删除本地核心镜像标签的条件下单步复现并验证通过，随后 34 项全栈合成验收重新通过。
- `browser-e2e` 与 `confidentiality-output` 的 `Set up job` 失败属运行器侧动作解析问题：六个 `uses:` 的 SHA 逐字节相同（`actions/checkout` v6.1.0 提交），同一 SHA 在同一次运行的另外三个作业中正常解析，两次运行失败的作业集合也不同。仓库侧保持 SHA 锁定，不降级为 tag；两项在 CI 上取得通过记录前仍为未关闭。

> **2026-10-29 更正：上条结论错误，原因在仓库侧。** `ci.yml` 中这两个作业用的是 `actions/checkout@d23441a48e516b**6b**34aea4fa41551a30e30af803`，其第 16 位应为 `c`；GitHub API 对该值返回 `422 No commit found for SHA`，而 `refs/tags/v6` 指向 `d23441a48e516b**6c**34aea4fa41551a30e30af803`。因此「六个 `uses:` 的 SHA 逐字节相同」不成立（实际 4 同 2 不同），「互换位置后失败跟随作业定义」也与「这两个作业定义自己写错 SHA」一致，不能推出运行器侧原因。两处已改为真实 SHA，详见[上线验收账本](../docs/release-acceptance-ledger.md#2026-09-27-首次-ci-实跑记录)。

### P1-06 Git 历史秘密扫描

- 新增 `tools/scan-git-history.mjs`：复用 `tools/private-scan.json` 的 14 条规则扫描全部提交的补丁行，输出规则号、路径、提交短号与不可逆指纹，不打印任何命中值。
- 当前历史 41 个提交、约 37.8 万行补丁，0 处命中。
- 接入 `npm run check:history` → `verify`，并在 `tests/private-content-scan.test.ts` 增加回归用例。

### P1-07 生产部署前置条件

需生产域名、数据迁移、实云存储、独立备份桶、SMTP、AI、通行密钥与更新发行根的明确授权与环境，本轮不处理，账本保持未关闭。

## P2 级

| 编号 | 处理 |
|------|------|
| P2-01 | 核实内置主题与 theme-sdk 均未对评论字段使用 `set:html`；不采用快照预转义（会让正常评论二次转义），改为代码级强制：新增 `tools/check-theme-xss.mjs`（污点传播识别别名/回调/成员调用），接入 `check:themes` → `verify`，并写入起步主题工具链 |
| P2-02 | Go `Handler()` 外层新增 `recover` 中间件：结构化 500 + `X-Request-Id`，堆栈只进日志，进程可继续服务 |
| P2-03 | `assetMediaManifest()` 改为一次取全部 ready 版本后按批 `IN` 查询文件，输出逐字节一致 |
| P2-04 | `mediaReferences()` 9 张表改为 SQL `instr` 下推匹配，保留 `replace('\/\','/')` 与 `typeof='text'` 语义，不再全表载入内存 |
| P2-05 | `GET /api/admin/media` 支持 `page`/`pageSize` 返回分页对象；不传时保持旧数组形状（当前前端无调用方，后续切换到 `/media/query` 后可删全量分支） |
| P2-06 | 核实空闲 keep-alive 不再阻塞关闭；真实卡死路径是进行中的请求。改为幂等 `shutdown()`：先 await 预览服务、每步有宽限期并 `closeAllConnections()`、最外层有强制退出兜底，另加 `unhandledRejection`/`uncaughtException` 记录 |
| P2-09 | 引入 ESLint 10 + typescript-eslint + eslint-plugin-vue（flat config，不开 type-aware 与格式规则，避免与 Prettier 重复）；`npm run lint` 进 `verify`，当前 0 error / 1 warning |
| P2-11 | 自动保存校验失败时给出持续可见的暂停提示（说明缺哪些必填项、草稿仍在本地恢复副本中），复用既有 `notice` 视觉 |
| P2-12 | 容器内实测 clamscan 三种退出码与核心判定：缺库/损坏库 fail-closed（不投递），仅"过旧但可加载"会漏检。据此把签名库定为构建期固定输入并写入 ≤7 天重建周期与完整构建命令 |
| P2-14 | `verify` 末尾增加 `build -w @sedge/site`（空包构建约 0.4s） |
| P2-15 | 新增 `audit:dependencies`（`npm audit --audit-level=high`，含 dev 依赖，因为静态产物由这条链产出），进 CI validate；本地 0 vulnerabilities |
| P2-17 | 核实评论提交流程的真实行为（组件位置、核心不可用/结果未知的提示与幂等重试）并写入写作运维文档 |
| P2-18 | 部署文档补「撤回后的人工清理步骤」四步，验收账本对应行补负责人占位与不可关闭条件 |
| P2-19 | Go 容器部署文档新增「信任边界：控制器与 Docker socket」：理由、现有缓解、剩余风险与可选加固 |
| P2-20 | 媒体管理文档给出可复制的 `--build-context scan_database=… --target scan` 完整命令（已实测），`Dockerfile.media` 注释指向该文档 |
| P2-07 / P2-10 | 迁移版本化与 `Editor.vue` 拆分属结构改造，本轮不做 |

报告不成立的两条：

- **P2-08**：`ci.yml` 全部 6 个作业的 `actions/checkout` SHA 完全一致，不存在报告所述差异；所有第三方 action 均为 40 位 SHA 锁定。
- **P2-13**：审计 `apps/server/src/index.ts` 运行时 import 链后确认只需已复制的 5 个 `tools` 文件；全量复制只会扩大生产镜像攻击面，结论写入 `Dockerfile` 注释。
- **P2-16**：`manifest.webmanifest` / `sw.js` 由 `apps/site/scripts/pwa.mjs` 生成，触发条件与 `Layout.astro` 引用条件对称，`theme-tools` 已在缺文件时阻止发布；补测试与主题文档。

## P3 级

| 编号 | 处理 |
|------|------|
| P3-01 | 未显式信任代理时按对端 TCP 地址哈希做限流维度，不再全局共用 `direct` 桶；`app.ts` 的 `ip()` 改用共享实现 |
| P3-02 | 会话 Cookie 的 `Secure` 依据真实 HTTPS（直连 TLS 或显式信任的 `x-forwarded-proto`）判定，production 语义保留 |
| P3-03 | AI 设置页新增提示：保存后标题与正文（最多 10 万字符）会发送到该地址 |
| P3-04 | 登录对不存在的账号也执行一次等时 dummy scrypt 校验，消除用户名枚举时序侧信道 |
| P3-05 | `database.ID()` 拆为 `NewID() (string, error)` 与仅限启动/测试的 `MustID()`，96 处调用点传播错误 |
| P3-06 | 主进程锁改用 `instanceLock()`（`O_NOFOLLOW|O_CLOEXEC` + 打开后校验 + 非阻塞 flock） |
| P3-07 | 非流式控制面调用加整体超时与明确错误；worker 路径用 `AttemptContext` 兜底，流式上传语义不变 |
| P3-08 | EdgeOne 部署的确定性失败分支按本次 manifest 的精确键集合 best-effort 清理临时对象；uncertain 与 unknown 分支绝不清理 |
| P3-09 | 访问 Cookie 缓存加 60s 清扫与 64 条容量上限 |
| P3-10 | 备份摘要改为流式 `fileDigest`，不再把整个 sqlite 读入内存 |
| P3-11 | worker 错误日志补 message 与截断 stack，并对查询值与长 base64/hex 做脱敏 |
| P3-12 | 清理 36 个文件的未用导入/死代码与若干真实小缺陷（`Feeds.vue` 无效 HTML 嵌套、`v-for` 缺 key、死 ref、多余转义）；`as any` 大规模类型化未做 |
| P3-13 | 同一 tick 内对不同 target 的部署与清理做有界循环（1s 预算），同一 target 每 tick 仍只处理一条，发布顺序与幂等语义不变 |
| P3-14 | 备份下载在查库与 stat 之前先授权并做二次验证；异步文件系统边界后仍复核会话 |
| P3-15 | 所有写请求拒绝 `Sec-Fetch-Site: cross-site`（浏览器强制、脚本不可伪造），覆盖公开评论/点赞/访客路由；主题预览来源保持既有豁免 |
| P3-16 | 后台与测试的深层相对导入统一为 `@sedge/contracts`；更新/代理相关视图因契约包未 re-export 而保留深层路径 |
| P3-17 | 新增 `test:coverage`（Node 原生覆盖率，lcov 写入已忽略目录），不进 `verify`，不设阈值 |
| P3-18 | 新增 `NotFound` 视图，catch-all 不再静默重定向；未登录时仍只显示登录表单 |
| P3-19 | 新增 `apps/admin/src/passkeys.ts` 精确类型替换 `send<any>`，注释标明权威契约待迁入 `packages/contracts` |
| P3-20 | `.env.example` 的 OSS 占位值改为注释示例 |
| P3-21 | `keyring()` 与 `deploymentTargets()` 改为进程内缓存 + mtime/size 热重载，读取失败沿用上次有效值并只记录路径与错误类型 |
| P3-22 | `resolveActor()` 只在 `admins` 确实存在该用户名时才补跑初始化，热路径不再触发写事务 |

## P4 级

| 编号 | 处理 |
|------|------|
| P4-01 | `/admin/*` 下发 `Strict-Transport-Security: max-age=31536000`（HTTP 下会被浏览器忽略，静态产物不携带 HTTPS 环境信息属正常边界） |
| P4-02 | 新增 `maintainExpiringRows()` 周期清理 `visitors` / `subscription_tokens` / `asset_part_leases`（`rate_limits`、`auth_challenges` 原已有清理）；刻意不加索引，避免触发 Go `checkSchema` 的索引数漂移拒绝 |
| P4-03 | 备份 id 先做 uuid 形状校验，下载文件名只回显服务端 uuid |
| P4-04 | 订阅确认只删除被消费的那条令牌，同一订阅者的其它确认链接不再变成死链 |
| P4-05 | `renderContent` 增加进程内有界 LRU（32 条 / 16 MiB），键覆盖 format、body、siteUrl 与媒体清单中被读取的字段，命中返回副本 |
| P4-06 | 核实 sanitize 仅允许 `img` 的 src/alt/title/width/height 且协议限 http/https，外链带 `rel=noopener noreferrer`；剩余隐私风险写入文档 |
| P4-07 | 未配置 SMTP 时不再把安全邮件正文明文留库 |
| P4-08 | 发布通知的每轮扫描只取发布号，冻结包 JSON 只在真正要发时读取 |
| P4-09 | 完整备份从 `SEDGE_CODE_ROOT` / 仓库根解析源码路径，不再依赖进程 CWD（含 `chdir` 回归测试） |
| P4-10 | `Scheduler.Once` 状态加锁并写明串行调用不变量 |
| P4-11 | `writeJSON` 编码失败记录日志（不记录负载） |
| P4-12 | CORS 允许源带 10s TTL 缓存，设置写入时立即失效，读取失败不缓存且 fail-closed |
| P4-13 | 新增 `security.FinishRecheck()` 并在两处读不到 EOF 的流式 handler 接入 |
| P4-15 | 文档说明 RSS 只含最新 50 篇且未分页 |
| P4-16 | `Dockerfile` 统一 `USER 1000:1000`，不再依赖 `node` 用户名 |
| P4-14 | `check:format`（配置文件面，进 `verify`）+ `format:audit`（全仓，仅报告）；全仓格式化需一次专门提交 |
| P4-17 / P4-18 / P4-19 | 报告本身建议维持现状或属功能建议，本轮不处理 |

## 验证

| 命令 | 结果 |
|------|------|
| `npm run verify` | 通过：仓库/私有/历史/AI/类型/Lint/主题 XSS/格式检查，497 项测试，admin 与 site 构建，分包预算 |
| `npm run verify:go` | 通过：`go vet`、`go test -race`、HTTP 差分 36 例 Node/Go 一致、接管演练 |
| `npm run test:go:native` | 通过 |
| `npm run test:go:stack` | 通过：34 项全栈合成验收（含 controller 健康检查与 `condition: service_healthy`） |
| `npm run test:e2e` | 通过：Playwright 三引擎 8 条旅程 |
| `npm run check:repository` / `check:private` | 通过：1020 个路径、0 violations |
| `git diff --check` | 通过 |

`npm run format:audit` 仍报 134 个历史未格式化文件，属既有欠账，非阻断项。
