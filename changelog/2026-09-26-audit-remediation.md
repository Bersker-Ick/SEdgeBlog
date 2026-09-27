# 2026-09-26 全方面排查整改记录

对应交付包：`SEdgeBlog_Audit_Package_1bf910aa.zip`（固定提交 `1bf910aa6ad12d58c1477fb1523523a43235a756`）。
报告副本与逐条结论见 [`docs/evidence/audit-2026-09-26-report.md`](../docs/evidence/audit-2026-09-26-report.md)。

本轮只处理报告中确认存在的问题，不改动既有安全不变量：修订冻结、授权复核、代次屏障、撤回标记、备份隔离与 Node/Go 单写库约束全部保留。

## 已修复

### F01（P1）普通单篇发布缺少可恢复的幂等操作回执

- 契约 `PublicationSelectionInputSchema` 新增必填 `operationId`（UUID）。
- Go 核心新增 `QueueAuthorizedPublication`：发布、任务与操作回执在同一事务提交；同键同摘要返回原发布并标记 `resolved`，同键不同输入返回 409 `OPERATION_CONFLICT`；`Prepare`（执行器解析）仍在写事务之外，重复操作不会再次付出解析代价。
- 新增 `GET /api/admin/publish-operations/{id}`，读取会重新鉴权；账号之间互相隔离，权限被撤销后无法再读。
- Node 兼容路径同步实现 `queueAuthorizedPublication` / `publicationOperation`，与 Go 共享契约用例。
- 后台新增 `publication-queue.ts` / `publication-operations.ts` / `publication-bindings.ts`：操作号在发请求前落盘；响应丢失时只重新读取原回执，绝不换新操作号重发；发布记录页新增「待核对的发布操作」区块。
- 数据回滚保证：回执写入失败时发布事务一并回滚，不会留下无法解析的操作。

### F02（P1）标签页身份可被复制，草稿恢复副本互相覆盖

- 区分跨刷新恢复线索与活跃文档身份：`recoveryTab` 只作为查找遗留副本的线索，副本所有权改用每次页面加载新生成的 `documentInstance()`。
- 副本记录携带 `producerId`；页面只能删除自己生产者写入的副本，丢弃其他页面的副本会明确提示而不是静默删除。
- 新增 `prunableCopies`：只清理与本页内容完全一致的重复副本和超过 30 天保留期的副本，其他页面的未保存内容一律保留。
- 服务端乐观锁与本地恢复提示逻辑不变；`recoveryWarning`（存储失败）与 `recoveryNotice`（需要作者决定）拆开，后者不会被后续写入清空。

### F03（P2）备份下载吞掉二次验证错误

- `api.ts` 抽出共享的 `failure()`，普通 API 与下载共用同一套错误体解析，`code` / `details` / `status` 不再丢失。
- `ErrorMessage.vue` 的 `STEP_UP_REQUIRED` 分支现在能对下载失败生效，显示「验证身份后继续」并带回原页面。
- 保留「旧请求 401 不注销新会话」的保护；403 权限不足、404 文件不存在、500 服务异常分别给出各自错误码。

### F04（P2）评论分页先全量读取，游标失效回到第一页

- 静态快照继续读取全部已通过留言（`PublicComments`），在线列表改为独立的 `CommentPage` 读模型：复合键游标 + `LIMIT pageSize+1`，SQL 使用行值比较。
- 游标为不透明令牌，携带主体标识；跨主体、格式错误、超长或已不再是本主体已通过留言的游标一律返回 400 `COMMENT_CURSOR_INVALID`，不再回退到第一页。
- 父评论可见性改为每行一次主键探测，未公开的父评论既不显示也不泄露其存在。
- 主题 SDK 在收到 `COMMENT_CURSOR_INVALID` 时清空游标并从头加载，避免「更多留言」按钮永久失效。
- 未新增索引：已验证 `comments_subject(subject_id,status,created_at,id)` 足以覆盖新查询（`EXPLAIN QUERY PLAN` 为 covering index），避免放宽 Go 侧的 schema 漂移检查。

### F05（P2）发布终态混合时仍显示「正在发布」

- 抽出 `apps/admin/src/release-status.ts`：只有存在 `queued` / `uploading` / `verifying` 的目标才算进行中；`succeeded` 与 `superseded` 混合返回「已结束，部分目标已被后续发布替代」；`unknown` / `blocked` / `failed` 的操作提示优先级不变。
- 两目标所有状态组合均有回归断言：无活动状态时不会显示「正在发布」。

### F06（P2）发布历史读取过重、只显示 100 条、轮询可能重叠

- 发布列表不再装载正文包：冻结时写入 `release_summaries`，列表只读摘要；deployments 与 cleanup 批量读取，消除 N+1。
- 列表改为按代次游标分页（默认 25，上限 100），新增 `GET /api/admin/releases/{id}` 详情与 `attention=1` 待处理视图，超过 100 条的历史仍能定位未终结事项。
- 前端轮询改为「上一次完成后再调度下一次」，并用递增请求序号丢弃迟到响应；页面隐藏、卸载时中止在途读取。
- 每一行拆到 `components/ReleaseRow.vue`，历史分页复用同一渲染与操作。

### F07（P2）撤回在写事务中扫描所有非撤销发布包

- 冻结发布时原子写入 `release_content_refs` / `release_comment_refs`；撤回通过索引定位受影响发布，成本随受影响发布数而非全部历史包字节数增长。
- 迁移 13 对历史发布做一次受控回填；`Invalidate` 仍保留对未建立索引的历史包的解码回退，因此半迁移数据库不会让已撤回内容继续公开。
- Node 兼容路径同步写入索引并使用同一套定位逻辑。
- 撤回屏障不变：全局撤回标记先写，清理任务幂等，排队中的部署仍被阻止。

### F08（P2）PWA 安装预缓存全部产物

- `pwa.mjs` 引入显式预缓存清单（15 条有序规则）与体积预算：单文件 512 KiB、总计 2 MiB、运行期缓存 120 项 / 24 MiB，均可通过环境变量覆盖。
- 只有必要外壳（入口、样式、关键脚本、图标、webmanifest）进入安装预缓存；文章页、媒体、订阅、搜索索引按需缓存并受上限约束。
- 安装改为逐项抓取：关键项失败才判定安装失败，可选项失败只记录并跳过，一个 404 的可选图片不再拖垮基础离线能力。
- 构建时输出 `pwa-precache.json`（清单、体积、预算与排除原因），超预算直接构建失败并列出超限文件。真实站点预缓存从 1,763,539 B / 105 个文件降到 85,112 B / 14 个文件。

### F09（P1）CI 私有信息检查只检查路径

- `tools/check-private.ts` 默认模式升级为「路径 + 内容」：扫描 14 条通用凭据模式（AWS、阿里云、腾讯云、GitHub、GitLab、Slack、Cloudflare、模型服务、Google、npm、私钥块、JWT、赋值式凭据、写死认证头）。
- 允许清单移到 `tools/private-scan.json`，每条必须写明理由、复核人与日期；按测试实例断言「整目录豁免必须带取值模式」，防止变成通配放行。
- 新增 `--scan-output <dir> --sentinel-file <file>`：对构建产物逐字节扫描，并递归展开 zip / tar / tar.gz 条目，覆盖 HTML、搜索索引、RSS、sitemap 与 sourcemap。
- 新增 `tests/confidentiality-output.py`：用合成私有哨兵（待审核留言正文、留言邮箱、私有媒体原件名）真实构建一次站点，随后删除私有输入，只保留哨兵文件供门禁比对。
- 门禁只输出位置、规则编号与 12 位不可逆指纹，绝不打印取值。
- 顺带发现并修复一处真实泄漏：静态构建此前会原样渲染快照里的留言，CI 现已在渲染边界投影公开字段并丢弃非 `approved` 留言（`apps/site/src/lib/content.ts` 的 `publicComments`）。

### F10（P1）CI 未证明 Go 多容器生产交付链能完整运行

- 新增 `tests/go-production-stack.py`：构建 `Dockerfile.core` / `runner` / `media` / `executor` 真实镜像，用 `compose.go.yml` 拉起完整栈，34 项检查覆盖镜像摘要、合成私有配置、资源修订、启动期主题校验、核心无 Docker socket、控制器独占 socket、非 root 只读、核心端口仅回环、渲染任务核对、静态站点构建结果、重启后不重复外发、陈旧租约无法提交等。
- 脚本强制 `--i-understand-this-is-synthetic`，`finally` 中始终拆栈并断言没有残留容器、卷、网络与公开测试内容。
- CI 新增 `go-production-stack` 作业（45 分钟上限，动态解析宿主 Docker socket GID，报告 `if: always()` 上传，最后一步断言无残留）。

### F11（P2）浏览器关键流程缺少真实引擎验收

- 新增 Playwright 真实浏览器套件（`tests/browser/`、`playwright.config.ts`、`docs/browser-e2e.md`），覆盖多页面草稿隔离（真实 `target=_blank` opener，sessionStorage 继承）、二次验证返回、混合终态发布状态、Service Worker 安装与离线外壳、中文输入法合成、懒加载 chunk 失败。
- 本地 Chromium / WebKit / Firefox 三引擎各 8 条全部通过（24/24），报告写入 `.local/e2e-artifacts/`；CI 新增 `browser-e2e` 作业，失败时保留 trace、截图、网络与存储快照。
- 明确记录未覆盖项与三种已实现的引擎适配（不静默跳过）。

### F12（P2）大备份下载必须先完整构造 Blob

- `download()` 改为流式读取：逐块报告进度、支持 `AbortController` 中止、失败时中止文件写入。
- 浏览器提供 `showSaveFilePicker` 时直接落盘，不在内存中缓冲整包；不支持时回退到一次性 Blob。
- 备份页新增实时进度、已传输体积与「取消下载」按钮，并区分「已取消」「下载中断」与真正的失败。

### F13（P3）后台编辑器产物缺少按路由性能预算

- 新增 `apps/admin/bundle-budget.json`（9 个具名分包 + 默认上限 + 首屏合计）与 `tools/check-bundle-budget.mjs`，从 Vite manifest 计算 raw/gzip 并在超限时以非零码退出，接入 `npm run verify` 末尾。
- 按当前实测值设定预算（CodeEditor 207.64 kB gzip、VisualEditor 233.02 kB gzip、preview-worker 837.56 kB raw、首屏 52.7 kB gzip），并为每项写明用途；未通过调高 `chunkSizeWarningLimit` 掩盖问题。

### F14（P2）上线验收项缺少统一的证据关闭记录

- 新增 `docs/release-acceptance-ledger.md`：A 组（仓库可自动复现）、B 组（必须在目标环境完成）、C 组（本轮变更的代码路径）、D 组（本轮未关闭、不得据此上线）四组门槛，每条要求候选 SHA、环境、输入样本、命令、证据、验证人与日期。
- 状态语义明确区分 `未关闭` / `进行中` / `已关闭` / `已接受风险` / `不适用`，并要求换候选版本后重新执行 A 组。
- `docs/README.md` 增加导航入口。

## 契约与数据结构变更

| 变更                                                                                               | 影响面                                                                                                                                                                     |
| -------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `PublicationSelectionInputSchema` 新增必填 `operationId`                                           | 三个调用点（编辑器、投稿发布、设置发布）已同步；Node 与 Go 同步校验                                                                                                        |
| `GET /api/admin/releases` 返回 `{items,nextCursor,hasMore}`，新增 `limit` / `before` / `attention` | 仅 `Releases.vue` 消费，已同步                                                                                                                                             |
| 新增 `GET /api/admin/releases/{id}`、`GET /api/admin/publish-operations/{id}`                      | Go 与 Node 双端提供                                                                                                                                                        |
| 公共评论游标改为复合键令牌                                                                         | 主题 SDK 同步；旧的裸留言 ID 仍作为兼容游标解析                                                                                                                            |
| Go `LatestGoSchema` 12 → 13                                                                        | 新增 `release_operations`、`release_summaries`、`release_content_refs`、`release_comment_refs` 与两个索引；使用 `IF NOT EXISTS`，Node 兼容路径创建的同名表可被 Go 直接打开 |
| Node `schema_migrations` 6 → 7                                                                     | 同一批表在 Node 侧创建并对历史发布回填                                                                                                                                     |

## 验证结果

| 命令                                                                    | 结果                                                           |
| ----------------------------------------------------------------------- | -------------------------------------------------------------- |
| `npm run verify`                                                        | 通过；458 项测试 0 失败，类型检查、后台构建与分包预算全部通过  |
| `npm run verify:go`                                                     | 通过；`go vet`、race 测试、36 项 HTTP 差分、3 阶段接管演练通过 |
| `npm run test:go:native`                                                | 通过                                                           |
| `npm run build -w @sedge/site`                                          | 通过                                                           |
| `npx tsx --test tests/{extensions-site,theme-site,dream-site}.test.ts`  | 9 项通过                                                       |
| `npm run check:private`                                                 | `mode=paths+content`，972 个文件内容扫描，0 命中               |
| `python3 tests/confidentiality-output.py` + 产物扫描                    | 101 个产物文件、0 命中                                         |
| `node tools/check-bundle-budget.mjs`                                    | 通过                                                           |
| `python3 tests/go-production-stack.py --i-understand-this-is-synthetic` | 34 项检查全部通过（本地）                                      |
| `npx playwright test`                                                   | Chromium / WebKit / Firefox 各 8 条通过（本地）                |

已知问题：`apps/admin/tests/visual-editor.test.ts` 的 ProseMirror 映射用例存在偶发失败（同一提交上重复执行时有时通过、有时不通过），与本轮改动无关，未在本轮处理。

## 未关闭与后续

- B 组全部门槛需要真实域名、对象存储、SMTP、实体设备、备份介质与旧站数据，本轮没有环境也没有授权。
- Go 栈验收未覆盖上传执行器路径、HTTPS 终止层、媒体扫描库与 2/4/8/16 GiB 资源矩阵；已记录在 `.local/go-production-stack.json` 的 `boundaries`。
- 真实浏览器套件未覆盖触摸与移动视口、屏幕阅读器、跨来源 iframe；CI 作业本身尚未在 GitHub 上运行过。
- Node 兼容路径的评论分页仍是全量读取加内存切片，与 Go 的游标语义不同；`tests/fixtures/migration/node-baseline/**` 相对当前代码已过期，本轮未重新生成（会产生大量与本次整改无关的差异）。
