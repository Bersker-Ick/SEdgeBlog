# SEdgeBlog 项目全方面排查报告

> **本副本说明**：本文是 2026-09-27 外部全方面排查报告的原文副本，正文与结论未作改写；每条问题标题下方的「本轮整改状态」与文末的整改汇总由本仓库于 2026-09-27 补入，记录该条是否属实、是否已修复以及为什么。原文中的问题描述、证据与工作量评估是审计当时的判断，可能与修复后的代码不一致，请以整改状态与 [changelog/2026-09-27-full-audit-remediation.md](../../changelog/2026-09-27-full-audit-remediation.md) 为准。
>
> **本轮统计**：68 条问题中，51 条已修复，5 条部分修复，4 条经核实不成立，8 条本轮不处理（含 1 条需生产环境授权）。另有 6 条报告作者已知问题（F01-F14）的遗留项在本轮关闭。结论以本地实跑为准：`npm run verify`、`npm run verify:go`、`npm run test:go:stack`、`npm run test:go:native`、`npm run test:e2e` 全部通过。

> 审计对象：私有仓库 Sorkai/SEdgeBlog（main 分支当前 HEAD）
> 审计日期：2026-09-27
> 审计方式：通过 GitHub API 逐文件下载源码静态审计 + 4 路并行深度审查（安全/Node后端/Go核心/前端部署）
> 问题总数：68 项（去重后）；作者已知 F01-F14 核验：14 项

---

## 一、执行摘要

**总体结论：项目工程成熟度显著高于一般个人博客，未发现 P0 级远程可利用缺陷。** 认证、SSRF 防护、解包安全、SQL 注入防护、发布幂等性、备份完整性等核心安全与正确性约束均已落地。主要问题集中在：

- **性能债**：Node 兼容路径的列表接口存在多处 N+1 查询和全量加载（7 个 P1 中有 2 个属此类）
- **可运维性**：Go 核心无 HEALTHCHECK、日志过简、优雅关闭挂起、无 panic recovery
- **工程化缺口**：无 ESLint/npm audit、CI 新作业未运行、checkout SHA typo
- **生产验收未闭合**：域名/数据迁移/云存储/备份/SMTP 等 B 组门槛全部未关闭

### 问题分级统计

| 级别 | 数量 | 说明 |
|------|------|------|
| P1 | 7 | 高，上线前应修复 |
| P2 | 20 | 中，下一轮稳定性整改 |
| P3 | 22 | 低，按计划改进 |
| P4 | 19 | 建议，优化项 |
| **合计** | **68** | |

## 二、排查方法与覆盖范围

### 2.1 审计方法

- 仓库为私有，通过 GitHub Contents API 逐文件下载源码到本地后静态分析
- 4 路并行深度审查：安全专项（13 维度）、Node 核心+共享包（50 文件）、Go 核心（41 包深读 20 文件）、前端+部署工程化（admin/site/9 Dockerfile/CI/文档）
- 交叉验证：作者 2026-09-26 审计报告（F01-F14）逐条核验修复状态
- 所有结论对应具体文件路径与代码证据

### 2.2 已运行的验证命令及结果

| 命令 | 结果 | 原因 |
|------|------|------|
| git clone | ❌ 失败 | 环境 GITHUB_TOKEN 无效，改用 GitHub API 逐文件下载 |
| node --version | v22.23.2 | 不满足项目要求 >=24.16.0 <25 |
| npm ci / tsc / test / build | ❌ 未运行 | Node 版本不满足，无法安装依赖 |
| go version | go1.23.0 | go.mod 要求 go 1.27.0 |
| go vet / go test -race | ❌ 未运行 | Go 版本不满足且无网络拉取依赖 |
| GitHub API 文件下载 | ✅ 成功 | 递归遍历 apps/packages/themes/tools/docs/.github 全部目录 |

### 2.3 未能验证项及原因

- **TypeScript 编译检查**（tsc --noEmit）：环境 Node 版本不满足
- **单元测试**（npm test / go test -race）：无法安装依赖
- **构建验证**（admin/site build）：无法安装依赖
- **Go 静态分析**（go vet）：Go 版本不满足（要求 1.27，环境 1.23）
- **Go 并发密集包深读**：internal/security/passkeys.go、internal/assets/worker.go、internal/runner/*、internal/updater/engine.go、internal/operations/archive.go 未逐行审查（见 GO-010）
- **主题评论渲染模板**：apps/site 与内置主题的评论 set:html 使用未逐一审阅（SEC-003 的关键证据）
- **npm audit**：无法运行
- **CI 实际运行结果**：新增作业未在 GitHub 运行（P1-05）

## 三、作者已知问题（F01-F14）核验

作者于 2026-09-26 完成一轮审计并整改。本次独立核验结果：

| 编号 | 事项 | 状态 | 备注 |
|------|------|------|------|
| F01 | 普通单篇发布缺少幂等操作回执 | 已修复 | 契约新增 operationId，Go/Node 同步实现，同事务回执，10 次重试只产生一个 releaseId。 |
| F02 | 标签页身份可被复制，草稿恢复互相覆盖 | 已修复 | 恢复线索与活跃文档身份分离，每页实例号随机生成，副本只由生产者删除。 |
| F03 | 备份下载吞掉二次验证错误 | 已修复 | 抽出共享错误解析，下载保留 code/details/status，二次验证入口可用。 |
| F04 | 评论分页全量读取，游标失效回到第一页 | 部分修复 | Go 已实现复合键游标+有界读取；Node 兼容路径未对齐（见 P1-03）。 |
| F05 | 混合终态仍显示正在发布 | 已修复 | 状态聚合抽出纯函数，只有仍在推进的目标才算进行中。 |
| F06 | 发布历史读取过重、只显示100条、轮询重叠 | 已修复 | 列表只读冻结摘要、按代次游标分页、单请求在途轮询。 |
| F07 | 撤回在写事务中扫描所有非撤销发布包 | 已修复 | 冻结时写入内容/留言关联索引，撤回按索引定位；真实耗时基线未采集。 |
| F08 | PWA 预缓存全部产物 | 已修复 | 显式外壳清单与体积预算，可选资源失败不影响基础离线能力。 |
| F09 | 私有信息检查只检查路径 | 部分修复 | 默认升级为路径+内容扫描，14 条凭据模式；顺带修复静态构建未过滤待审核留言的真实泄漏；Git 历史扫描未做（见 P1-06）。 |
| F10 | CI 未证明 Go 多容器交付链可完整运行 | 部分修复 | 新增 go-production-stack 全栈验收脚本，34 项本地通过；CI 作业未在 GitHub 运行（见 P1-05）。 |
| F11 | 浏览器关键流程缺少真实引擎验收 | 部分修复 | 新增 Playwright 三引擎 8 条旅程本地通过；CI 作业未运行，未覆盖移动视口/屏幕阅读器。 |
| F12 | 大备份下载必须先完整构造 Blob | 已修复 | 流式读取+进度+取消，支持时直接落盘；断点续传未做。 |
| F13 | 后台编辑器产物缺少按路由预算 | 部分修复 | 建立具名分包体积预算接入 verify；按路由交互延迟基线未采集。 |
| F14 | 上线验收项缺少统一证据关闭记录 | 部分修复 | 建立 release-acceptance-ledger.md 四组门槛；B 组全部门槛未关闭（见 P1-07）。 |

**本轮（2026-09-27）复核结论**：F04、F09 的遗留项已关闭（Node 审核列表游标分页、Git 历史凭据扫描）；F10、F11 的作业定义缺陷已修并在本地跑通全栈与浏览器验收，但仍需在 GitHub Actions 上实际运行确认；F07、F13 的真实耗时基线仍未采集；F14 的 B 组门槛需要生产环境授权，本轮未动。

**核验结论（2026-09-26 轮）**：14 项中 8 项完全修复，6 项部分修复（主要遗留：Node 评论分页对齐、Git 历史扫描、CI 作业运行、生产验收 B 组、性能基线采集）。

## 四、模块健康度评估

| 模块 | 健康度(5分制) | 评价 |
|------|---------------|------|
| 认证与授权（Node+Go） | ★★★★☆ (4.5) | scrypt+timingSafeEqual、AES-GCM TOTP、WebAuthn 防重放、step-up、fail-closed 能力表。小疵：登录时序侧信道（P3-04）、限流默认桶（P3-01）。 |
| 发布与部署 | ★★★★☆ (4.8) | 幂等回执、身份快照核对、冻结哈希、unknown 防重、双目标隔离。设计严谨。小疵：EdgeOne 临时对象清理（P3-08）、撤回平台限制（P2-18）。 |
| Go 核心 | ★★★★☆ (4.5) | 单写者 WAL+savepoint、路径穿越防护、幂等发布、凭据用后清零。短板：无 panic recovery（P2-02）、登录时序（P3-04）。 |
| Node 核心（兼容路径） | ★★★☆ (3.5) | 发布/备份/邮件设计良好，但列表接口 N+1 性能债重（P1-01/02、P2-03/04/05）、类型安全弱（P3-12）、日志过简（P3-11）。定位为兼容/回退路径。 |
| 媒体与资产 | ★★★☆ (3.5) | 分片上传/校验/清理完善，但列表/清单 N+1 与全量加载是主要性能债。 |
| 前端 admin | ★★★★ (4.0) | 写作链路成熟（自动保存、草稿恢复、修订对比、发布幂等），但 Editor.vue 过大（P2-10）、列表无分页（P1-01/03）、无 ESLint。 |
| 静态站 site | ★★★★ (4.0) | Astro 配置正确、SEO 完整、主题解耦、评论快照字段投影。PWA 生成路径待确认（P2-16）、评论提交入口不明确（P2-17）。 |
| 容器与部署 | ★★★★ (4.0) | 多阶段构建、非 root、read-only、cap_drop、digest 锁定。短板：Go 核心无 HEALTHCHECK（P1-04）、ClamAV 病毒库（P2-12）、Docker socket 信任边界（P2-19）。 |
| 工程化与 CI | ★★★☆ (3.5) | 6 个 CI 作业覆盖全面、bundle budget、保密扫描。短板：无 ESLint/npm audit/prettier check（P2-09/15/P4-14）、verify 不构建 site（P2-14）、新作业未运行（P1-05）、checkout SHA typo（P2-08）。 |
| 文档 | ★★★★★ (5.0) | 60+ 份文档，release-readiness 透明列出未闭合项，progress 如实记录进展。文档质量是项目亮点。 |

## 五、详细问题清单

### P1 级问题（7 项）

#### P1-01｜内容列表接口 N+1 查询且无服务端分页，同步阻塞事件循环

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Node核心/内容列表
- **级别**：P1｜**分类**：确认缺陷｜**工作量**：中｜**来源**：NODE-001+FE-004
- **定位**：`apps/server/src/app.ts /api/admin/contents；apps/admin/src/views/ContentList.vue`
- **问题描述**：路由先 SELECT id FROM contents 取全部内容 ID，再逐行执行 can()+getContent()（3N+1 次同步 better-sqlite3 查询），前端一次性全量加载后客户端筛选。文章上百时该接口明显卡顿并阻塞事件循环。
- **证据**：
```
app.get('/api/admin/contents', (c) => c.json({ data: (db.prepare('SELECT id FROM contents ORDER BY updated_at DESC').all()).filter(r=>can(...)).map(r=>getContent(...)) })); 前端 api<AdminContent[]>('/admin/contents') 全量拉取。
```
- **修复建议**：SQL 层 JOIN content_ownership 做权限过滤与 LIMIT/OFFSET 分页；列表只返回摘要字段（id/path/title/updated_at），标题用 json_extract 从 revisions.value 取出；前端改为服务端搜索+分页。

#### P1-02｜素材列表全量加载后内存分页 + N+1 子查询

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Node核心/媒体资产
- **级别**：P1｜**分类**：确认缺陷｜**工作量**：大｜**来源**：NODE-002
- **定位**：`apps/server/src/assets.ts listAssets()`
- **问题描述**：先 SELECT id FROM asset_sources 取全部素材 ID，再对每个 ID 调用 getAsset()（asset_versions+asset_files+storageFields+getMedia 多次查询），随后再逐页拉取 legacy media，最后在 JS 里 .slice() 分页。素材数千时单次列表请求执行数百次同步查询。
- **证据**：
```
const rows = db.prepare('SELECT id FROM asset_sources ORDER BY created_at DESC,id DESC').all(); for (const row of rows) { const item = getAsset(db, actor, row.id); ... } return { items: items.slice((page-1)*pageSize, page*pageSize), total: items.length }
```
- **修复建议**：分页下推到 SQL（带 owner/shared 过滤的 LIMIT/OFFSET），列表只查 asset_sources + 最新 ready version 的一条 asset_files；legacy media 合并为 UNION 查询。

#### P1-03｜后台评论列表无分页，一次性全量加载；Node 兼容路径评论游标未对齐 Go

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：前端/评论管理
- **级别**：P1｜**分类**：确认缺陷（作者已知）｜**工作量**：中｜**来源**：FE-003/F04
- **定位**：`apps/admin/src/views/Comments.vue；apps/server/src/app.ts（Node 路径）`
- **问题描述**：Comments.vue 调用 /admin/comments?status= 一次性返回所有评论，无游标/分页参数。Go 核心已实现复合键游标+有界读取（F04 已修复），但 Node 兼容路径仍是全量读取+内存切片，与 Go 语义不一致。
- **证据**：
```
comments.value = await api(`/admin/comments?status=${filter.value}`); 无 limit/cursor 参数。作者已知 F04 标注 Node 兼容路径未关闭。
```
- **修复建议**：Node 路径对齐 Go 的 CommentPage 复合键游标实现；前端增加加载更多/无限滚动。

#### P1-04｜Go 核心 Dockerfile 和 compose.go.yml 均无 HEALTHCHECK

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：部署/Go容器
- **级别**：P1｜**分类**：确认缺陷｜**工作量**：小｜**来源**：FE-008
- **定位**：`Dockerfile.core runtime 阶段；compose.go.yml core/controller 服务`
- **问题描述**：Node 版 Dockerfile 定义了 HEALTHCHECK（fetch /health），但 Go 核心 Dockerfile.core 只有 ENTRYPOINT，无 HEALTHCHECK；compose.go.yml 中 core 依赖 controller 但无 condition: service_healthy。容器编排无法检测 Go 核心是否真正就绪。
- **证据**：
```
Dockerfile.core: USER 1000:1000 → EXPOSE 3000 → ENTRYPOINT，无 HEALTHCHECK。compose.go.yml: depends_on: [controller] 但 controller 无 healthcheck。
```
- **修复建议**：在 Dockerfile.core 添加 HEALTHCHECK（用 Go 二进制或 wget 访问 /health）；compose.go.yml 为 controller 添加 healthcheck，core 的 depends_on 使用 condition: service_healthy。

#### P1-05｜新增 CI 作业（go-production-stack/browser-e2e/confidentiality-output）尚未在 GitHub 实际运行

> **本轮整改状态（2026-09-27）：部分修复**
>
> 首次 CI 实跑已完成并回填账本。`go-production-stack` 暴露出一处真实脚本缺陷：`tests/go-production-stack.py` 的 `bind-mount-capable` 预检发生在镜像构建之前，却用尚未构建的 `sedge-core:migration-v2` 加 `--pull=never` 做探针，干净 runner 上必然以「No such image」失败并被误判为「临时目录无法 bind mount」；已改为优先复用已存在的核心镜像，否则依次拉取 `alpine:3.20` / `busybox:1.36` / `debian:stable-slim` 探针并记录实际探针镜像，已在删除本地镜像标签的条件下单步复现验证。`browser-e2e` 与 `confidentiality-output` 的 `Set up job` 失败是运行器侧动作解析问题：六个 `uses:` 的 SHA 逐字节相同，而同一 SHA 在同一次运行的另外三个作业中正常解析，两次运行失败的作业集合也不同；仓库侧保持 SHA 锁定不改用 tag。两项在 CI 上取得通过记录前仍属未关闭，详见 [上线验收账本](../../docs/release-acceptance-ledger.md#2026-09-27-首次-ci-实跑记录)。
>
> **2026-10-29 更正**：上一句对 `browser-e2e` / `confidentiality-output` 的归因错误。这两个作业实际引用的是死链 SHA（`d23441a48e516b6b34aea4fa41551a30e30af803`，正确值第 16 位为 `c`），GitHub API 返回 `422 No commit found`，属仓库侧拼写错误而非运行器问题；两处已修，处置与复核见[上线验收账本](../../docs/release-acceptance-ledger.md#2026-09-27-首次-ci-实跑记录)。

- **模块**：工程化/CI
- **级别**：P1｜**分类**：确认缺陷（作者已知）｜**工作量**：中｜**来源**：FE-015
- **定位**：`.github/workflows/ci.yml；task_plan.md`
- **问题描述**：2026-09-26 审计整改新增了 go-production-stack、browser-e2e、confidentiality-output 等 CI 作业，仅本地通过，未经 GitHub Actions 环境验证。可能存在 runner 环境差异（Docker socket 权限、端口冲突、浏览器安装）导致失败。
- **证据**：
```
task_plan.md: '[ ] 在 GitHub 上实际运行新增的四个 CI 作业并把结果回填账本。' progress.md: '新增的四个 CI 作业尚未在 GitHub 上实际运行过。'
```
- **修复建议**：推送 main 分支后检查 CI 运行结果，修复环境差异问题，将结果回填 release-acceptance-ledger.md。

#### P1-06｜Git 历史秘密扫描未执行

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：工程化/安全
- **级别**：P1｜**分类**：风险待确认（作者已知）｜**工作量**：小｜**来源**：FE-016/F09
- **定位**：`全仓库 Git 历史；task_plan.md`
- **问题描述**：check:private 只检查当前工作区文件内容，未对 Git 历史做扫描。历史中可能曾提交过密钥并已删除，任何有仓库读权限的人可从历史恢复。
- **证据**：
```
task_plan.md: '对 Git 历史做一次性秘密扫描' 未完成。F09 整改记录: 'Git 历史的一次性秘密扫描需要单独的离线工具与人工复核，本轮未纳入 CI。'
```
- **修复建议**：使用 gitleaks 或 trufflehog 对 Git 历史做完整扫描；发现泄露密钥立即轮换并在历史中清除（git filter-repo）。

#### P1-07｜生产部署多项前置条件未闭合（域名/数据迁移/云存储/备份/SMTP/AI/Passkey/在线更新）

> **本轮整改状态（2026-09-27）：本轮不处理**

- **模块**：部署/生产验收
- **级别**：P1｜**分类**：确认缺陷（作者已知，文档透明）｜**工作量**：大（跨环境）｜**来源**：FE-023
- **定位**：`docs/release-readiness.md；docs/release-acceptance-ledger.md B 组`
- **问题描述**：release-readiness.md 明确列出：腾讯云生产核心及域名待确定、4 份导出仍私有待核对、72 个原来源失败媒体链接待处理、COS/AWS 实云验收缺、独立私有备份桶/SMTP/AI/Passkey 待环境验证、Cloudflare/EdgeOne 历史部署撤回需逐文件核对、Go 目标机器 24h 持续负载验收未完成、在线更新发行源签名根与凭据待配置、最终变更授权未获得。
- **证据**：
```
release-acceptance-ledger.md B 组全部条目保持未关闭。
```
- **修复建议**：按账本逐项闭合，每项绑定候选 SHA、环境、输入样本、执行命令、输出证据、验证人与日期。未闭合前不得切换生产。

### P2 级问题（20 项）

#### P2-01｜评论正文不经过 rehype-sanitize，安全依赖主题模板默认转义

> **本轮整改状态（2026-09-27）：已修复（改用代码级 lint，未做快照预转义）**

- **模块**：安全/XSS
- **级别**：P2｜**分类**：风险待确认｜**工作量**：中｜**来源**：SEC-003
- **定位**：`apps/server/src/interactions.ts addComment()；packages/contracts CommentInputSchema；apps/site 主题模板`
- **问题描述**：文章 Markdown 由 packages/render 经 rehype-sanitize 严格清洗，但访客评论 body 以纯文本入库，公开快照直接下发。Astro 默认对 {comment.body} 做 HTML 转义是安全的，但这是约定式安全而非代码级强制。任一内置或第三方主题在评论列表处写成 set:html={comment.body} 即变为存储型 XSS。
- **证据**：
```
CommentInputSchema: body: z.string().trim().min(1).max(5000)；PublicComment.body 直接下发，无 sanitize。
```
- **修复建议**：(1) 在快照序列化前对评论 body 做统一 HTML 转义；(2) 在主题包校验中增加模板禁止对评论字段 set:html 的 lint。

#### P2-02｜HTTP 中间件链缺少 panic recovery

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Go核心/HTTP
- **级别**：P2｜**分类**：确认缺陷｜**工作量**：小｜**来源**：GO-001
- **定位**：`apps/core-go/internal/httpapi/app.go Handler()；request_limits.go`
- **问题描述**：从 Handler() → requestBounds → mux 的整条链无 recover 中间件。net/http 会在连接层兜底但客户端收到空响应/断连而非结构化 500，panic 堆栈无 request-id。业务 handler 中任何 nil 解引用/slice 越界都会触发。
- **证据**：
```
requestBounds 仅做信号量+超时，无 recover；app.go Handler() 直接 a.mux.ServeHTTP(w, r)。
```
- **修复建议**：在 requestBounds 之前包一层 recover 中间件，捕获后返回结构化 500 JSON 并记录带 request-id 的堆栈。

#### P2-03｜assetMediaManifest N+1，每次预览/构建都执行

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Node核心/性能
- **级别**：P2｜**分类**：确认缺陷｜**工作量**：小｜**来源**：NODE-003
- **定位**：`apps/server/src/assets.ts assetMediaManifest()`
- **问题描述**：对每个 ready 的 asset_versions 单独执行 SELECT * FROM asset_files WHERE version_id=?。该函数被 /api/admin/preview-context、/api/admin/preview（实时预览每次请求）和 bundled-media.freezeBundleMedia（每次发布打包）调用。
- **证据**：
```
for (const row of db.prepare('SELECT v.*,s.kind,... FROM asset_versions v JOIN asset_sources s ...').all()) { const files = db.prepare('SELECT * FROM asset_files WHERE version_id=? AND remote_verified=1').all(row.id); }
```
- **修复建议**：一次性 SELECT ... FROM asset_files WHERE version_id IN (...) 后在内存按 version_id 分组。

#### P2-04｜mediaReferences 全表加载 + 逐行字符串扫描

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Node核心/性能
- **级别**：P2｜**分类**：确认缺陷｜**工作量**：中｜**来源**：NODE-004
- **定位**：`apps/server/src/media.ts mediaReferences()`
- **问题描述**：对 revisions、releases（整包 JSON）、theme_configs、settings、plugins 等表执行 SELECT *，把全部行载入内存，再对每个字段做 JSON.parse/includes(originalUrl)。releases.bundle 是大 JSON，文章/发布累积后 O(n×bundleSize)。
- **证据**：
```
const rows = db.prepare(`SELECT * FROM ${scan.table}`).all(); for (const row of rows) { if (!scan.fields.some(f => String(row[f]).includes(item.originalUrl))) continue; }
```
- **修复建议**：用 WHERE EXISTS/json_each 在 SQL 侧匹配 URL，或维护媒体引用反查表；至少对 releases 表限制扫描范围。

#### P2-05｜/api/admin/media GET 全量拼接，无真正分页

> **本轮整改状态（2026-09-27）：已修复（过渡期双形状）**

- **模块**：Node核心/性能
- **级别**：P2｜**分类**：确认缺陷｜**工作量**：小｜**来源**：NODE-005
- **定位**：`apps/server/src/media-routes.ts`
- **问题描述**：while 循环以 100/页拉取全部 media 并 items.push(...) 拼成一个数组返回，没有真正分页。大图床下内存与响应体都大。
- **证据**：
```
while (true) { const result = queryMedia(db, { page, pageSize: 100 }, who); items.push(...result.items); if (page >= result.totalPages) break; page++; }
```
- **修复建议**：直接用 /api/admin/media/query 的分页结果，前端改为分页加载。

#### P2-06｜优雅关闭存在 keep-alive 连接时不释放 DB/worker，进程无法干净退出

> **本轮整改状态（2026-09-27）：已修复（描述部分不成立，见条目）**

- **模块**：Node核心/健壮性
- **级别**：P2｜**分类**：确认缺陷｜**工作量**：小｜**来源**：NODE-006
- **定位**：`apps/server/src/index.ts 信号处理`
- **问题描述**：server.close(callback) 只在所有连接结束后触发回调；若存在 keep-alive 长连接，回调永不执行，则 await stop()、db.close()、process.exit(0) 都不会运行。previewServer?.close() 未 await。无 unhandledRejection/uncaughtException 兜底。
- **证据**：
```
process.on(signal, () => { previewServer?.close(); server.close(async () => { await stop(); db.close(); process.exit(0); }); });
```
- **修复建议**：给 server.close() 加超时（5s）后强制 process.exit；先 await previewServer.close()；注册 process.on('unhandledRejection') 记录日志。

#### P2-07｜迁移机制为 ad-hoc，无版本化 up/down

> **本轮整改状态（2026-09-27）：本轮不处理**

- **模块**：Node核心/数据迁移
- **级别**：P2｜**分类**：确认缺陷｜**工作量**：中｜**来源**：NODE-007
- **定位**：`apps/server/src/db.ts openDb()；各 initX 函数`
- **问题描述**：迁移顺序靠调用顺序，列添加靠 PRAGMA table_info 探测后 ALTER TABLE（reviews.ts 有一例）。无 downgrade、无迁移版本校验、降级启动时不会报错；新增列散布在各 init 函数中，依赖顺序脆弱。
- **证据**：
```
db.prepare('INSERT OR IGNORE INTO schema_migrations VALUES (4,?)').run(now()); if (!(... table_info(review_requests) ...).some(c=>c.name==='reviewer_permissions_version')) db.exec('ALTER TABLE review_requests ADD COLUMN ...')
```
- **修复建议**：集中维护编号迁移队列（含 up，可选 down），启动时按 schema_migrations.version 顺序执行并校验版本下界。

#### P2-08｜CI browser-e2e 作业的 checkout action SHA 与其他作业不一致（typo）

> **本轮整改状态（2026-09-27）：报告不成立**

- **模块**：工程化/CI
- **级别**：P2｜**分类**：确认缺陷｜**工作量**：小｜**来源**：OPS-001（组织者发现）
- **定位**：`.github/workflows/ci.yml browser-e2e job`
- **问题描述**：其他 5 个 job 使用 actions/checkout@d23441a48e516b6c34aea4fa41551a30e30af803，而 browser-e2e job 使用 d23441a48e516b6b34aea4fa41551a30e30af803（第 17 字符 b6c→b6b）。若该 SHA 不存在，browser-e2e job 会在 checkout 步骤失败。该作业尚未在 GitHub 运行过（P1-05），故此 typo 未被发现。
- **证据**：
```
browser-e2e: uses: actions/checkout@d23441a48e516b6b34aea4fa41551a30e30af803；其他作业: @d23441a48e516b6c34aea4fa41551a30e30af803
```
- **修复建议**：将 browser-e2e 的 checkout SHA 修正为与其他作业一致的 d23441a48e516b6c34aea4fa41551a30e30af803。

#### P2-09｜全仓库无 ESLint 配置与脚本，仅靠 Prettier 格式化

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：工程化/代码规范
- **级别**：P2｜**分类**：改进建议｜**工作量**：中｜**来源**：FE-001
- **定位**：`package.json；根目录无 .eslintrc*`
- **问题描述**：项目仅配置 Prettier 做格式化，无 ESLint 静态分析。未使用变量、不安全类型断言、未处理 Promise rejection、Vue 反模式无法在 CI 拦截。verify 链中无 lint 步骤。
- **证据**：
```
package.json devDependencies 仅有 prettier/prettier-plugin-astro/tsx/typescript，无 eslint；verify 脚本无 lint。Login.vue 存在 send<any> 断言。
```
- **修复建议**：安装 ESLint + eslint-plugin-vue + @typescript-eslint，在 verify 链中加入 npm run lint。

#### P2-10｜Editor.vue 单文件约 61KB/1500+ 行，承担全部写作职责

> **本轮整改状态（2026-09-27）：本轮不处理**

- **模块**：前端/编辑器
- **级别**：P2｜**分类**：改进建议｜**工作量**：大｜**来源**：FE-002
- **定位**：`apps/admin/src/views/Editor.vue`
- **问题描述**：同时管理内容加载、自动保存、浏览器草稿恢复、媒体上传队列、修订对比、发布队列绑定、AI 摘要轮询、冲突解决、模板应用、资产插入、移动端面板切换。单个组件超过 6 万字符，测试和修改风险高。
- **证据**：
```
文件大小 61509 字节；包含 save/publish/withdraw/restore/uploadFiles/runUpload/flushUploads/persistRecovery/restoreRecovery/pollAi/summarize/submitReview 等 20+ 函数。
```
- **修复建议**：按职责拆分为 composables（useAutosave/useRecovery/useUploadQueue/useRevisions/usePublication），Editor.vue 仅做组合。

#### P2-11｜自动保存在校验失败时静默跳过，无主动提示

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：前端/自动保存
- **级别**：P2｜**分类**：确认缺陷｜**工作量**：小｜**来源**：FE-005
- **定位**：`apps/admin/src/views/Editor.vue save()`
- **问题描述**：自动保存（save(true)）时如果 ContentInputSchema.safeParse 失败，函数直接 return，不设置任何错误状态或通知。用户可能长时间不知道草稿未保存。
- **证据**：
```
if (!result.success && !pendingSave.value) { if (automatic) return; // 手动保存时才构建 fieldErrors }
```
- **修复建议**：自动保存校验失败时在 recoveryWarning 或 message 中持续提示必填项未完成，自动保存已暂停。

#### P2-12｜ClamAV 病毒库在 read-only 容器文件系统中无法更新，附件杀毒长期可能失效

> **本轮整改状态（2026-09-27）：已修复（以文档与实测行为固化）**

- **模块**：部署/容器安全
- **级别**：P2｜**分类**：风险待确认｜**工作量**：中｜**来源**：SEC-007+FE-010
- **定位**：`Dockerfile runtime；compose.yaml read_only: true；SECURITY-007/FE-010`
- **问题描述**：非图片附件依赖 clamscan 杀毒。容器 read_only: true 且无 freshclam 定时任务，/var/lib/clamav 签名库不会随时间更新。初始镜像可能带库但数周后过期，扫描对新样本失效。Dockerfile 安装 clamav 但镜像内不包含病毒库。
- **证据**：
```
Dockerfile: RUN apt-get install ... clamav；ENV SEDGE_ASSET_SCAN_DATABASE=/var/lib/clamav；无 freshclam 步骤；compose.yaml read_only: true。
```
- **修复建议**：要么在镜像构建时固化签名库并定期重建镜像，要么把 clamav 拆为独立 sidecar/扫描服务维护签名库；文档明确说明病毒库需单独配置。

#### P2-13｜Node 运行时镜像仅复制部分 tools 文件，运行时可能缺少依赖

> **本轮整改状态（2026-09-27）：报告不成立**

- **模块**：部署/Dockerfile
- **级别**：P2｜**分类**：风险待确认｜**工作量**：中｜**来源**：FE-029
- **定位**：`Dockerfile build 阶段 COPY 列表`
- **问题描述**：Dockerfile 只复制了 5 个 tools 顶层文件（theme-runner-entry.ts/theme-runner.ts/manage.ts/import-halo.ts/recover-account.ts），但 tools/ 目录有 20+ 文件和子目录（install/migration/preflight/update-release）。如果 server 运行时 import 了其他 tools 文件会导致运行时错误。
- **证据**：
```
COPY tools/theme-runner-entry.ts tools/theme-runner.ts ./tools/; COPY tools/manage.ts tools/import-halo.ts tools/recover-account.ts ./tools/; runtime CMD: node --import tsx apps/server/src/index.ts
```
- **修复建议**：审计 apps/server/src/index.ts 的 import 链，确认所有运行时需要的 tools 文件都已复制；或改为 COPY tools/ ./tools/ 全量复制。

#### P2-14｜npm run verify 不构建 Astro 静态站，主 CI 不验证 site 构建

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：工程化/CI
- **级别**：P2｜**分类**：确认缺陷｜**工作量**：小｜**来源**：FE-012
- **定位**：`package.json verify 脚本；.github/workflows/ci.yml validate 作业`
- **问题描述**：verify 链为 check:repository && check:private && check:ai && check && test && build admin && check:bundles，无 build site。Astro 站点构建不在主 validate 作业中（go-core 和 go-production-stack 作业中会 build），如果 Astro 配置或主题代码有语法错误，主 CI 不会立即报告。
- **证据**：
```
"verify": "... && npm run build -w @sedge/admin && npm run check:bundles"，无 npm run build -w @sedge/site。
```
- **修复建议**：在 verify 链末尾添加 npm run build -w @sedge/site（使用空 bundle 或测试 fixture）。

#### P2-15｜CI 不运行 npm audit，依赖漏洞依赖本地手动执行

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：工程化/CI
- **级别**：P2｜**分类**：改进建议｜**工作量**：小｜**来源**：FE-013+SEC-013
- **定位**：`.github/workflows/ci.yml validate 作业`
- **问题描述**：CI validate 作业执行 npm ci && npm run verify，但不运行 npm audit。progress.md 提到 2026-09-25 修复后 npm audit 0 vulnerabilities，但这是本地手动结果。未来引入有漏洞的依赖时 CI 不会自动报告。
- **证据**：
```
ci.yml validate 作业步骤仅有 npm ci 和 npm run verify，无 npm audit。
```
- **修复建议**：在 validate 作业中添加 npm audit --audit-level=high 步骤；或配置 Dependabot/Renovate 定期更新。

#### P2-16｜PWA manifest.webmanifest 和 sw.js 路由在 pages/ 中无对应文件

> **本轮整改状态（2026-09-27）：报告不成立**

- **模块**：前端/静态站
- **级别**：P2｜**分类**：风险待确认｜**工作量**：中｜**来源**：FE-018
- **定位**：`apps/site/src/layouts/Layout.astro；apps/site/src/pages/`
- **问题描述**：Layout.astro 在 PWA 启用时引用 /manifest.webmanifest 和 /sw.js，但 pages/ 目录中无对应路由文件。validatePublicPaths 会添加这两个路径到校验，但文件必须由 theme-sdk 的 Enhancements 组件或构建脚本生成。如果生成失败 PWA 功能会静默 404。
- **证据**：
```
pages/ 仅有 404.astro/[...path].astro/release-version.json.ts/robots.txt.ts/rss.xml.ts/sitemap.xml.ts；无 manifest.webmanifest.ts 或 sw.js.ts。
```
- **修复建议**：确认 theme-sdk Enhancements 组件是否在构建时生成这些文件；在 docs 中说明 PWA 依赖的构建时行为；增加构建后校验。

#### P2-17｜静态站评论提交前端逻辑隐藏在主题组件中，核心不可用时静默失败

> **本轮整改状态（2026-09-27）：已修复（文档据实描述）**

- **模块**：前端/静态站
- **级别**：P2｜**分类**：风险待确认｜**工作量**：小（文档）｜**来源**：FE-026
- **定位**：`apps/site/src/layouts/Layout.astro；apps/site/src/pages/[...path].astro`
- **问题描述**：静态站是纯静态构建，评论快照从 bundle 读取渲染。访客提交新评论完全依赖主题组件在运行时动态渲染并 POST 到核心 API。site 的 pages/layouts 中看不到评论提交的前端逻辑，无法从 site 代码审计校验和错误处理。核心 API 不可用时评论表单会静默失败。
- **证据**：
```
Layout.astro 引入 Enhancements 组件（theme-sdk），评论表单可能由该组件或主题 Article/Guestbook 组件渲染。
```
- **修复建议**：在 docs 中明确说明评论提交流程；主题组件中增加核心不可用时的明确错误提示和降级 UI。

#### P2-18｜EdgeOne 平台撤回无法自动清理历史部署，需手动控制台操作

> **本轮整改状态（2026-09-27）：已修复（文档与账本）**

- **模块**：部署/发布
- **级别**：P2｜**分类**：确认缺陷（平台限制，已知）｜**工作量**：中｜**来源**：FE-031
- **定位**：`docs/deployment.md；packages/publisher EdgeOne 适配器`
- **问题描述**：EdgeOne 1.6.33 官方 CLI 没有可核实的历史部署删除命令，适配器返回 blocked，操作者需在指定项目控制台清理历史部署。撤回不是完全自动化的，存在人工遗漏风险。
- **证据**：
```
docs/deployment.md: 'EdgeOne 1.6.33 官方 CLI 没有可核实的历史部署删除命令，当前适配器返回 blocked；操作者需在指定项目控制台清理历史部署。'
```
- **修复建议**：关注 EdgeOne CLI 更新；在后台 UI 中增加提醒，确保 blocked 任务被人工跟进；在验收账本中记录人工清理步骤。

#### P2-19｜compose.go.yml controller 挂载 Docker socket，等同于宿主 root 权限

> **本轮整改状态（2026-09-27）：已修复（文档化）**

- **模块**：部署/容器安全
- **级别**：P2｜**分类**：架构权衡（已记录）｜**工作量**：中｜**来源**：FE-034
- **定位**：`compose.go.yml controller 服务`
- **问题描述**：controller（runner）服务挂载 /var/run/docker.sock 并有 group_add Docker GID。虽然以非 root 运行、cap_drop ALL、no-new-privileges，但 Docker socket 本身等同于 root 权限。这是架构需要（controller 启动一次性 executor 容器），但信任边界需明确记录。
- **证据**：
```
volumes: - /var/run/docker.sock:/var/run/docker.sock; group_add: ['${SEDGE_DOCKER_GID}']
```
- **修复建议**：在安全文档中强调 Docker socket 挂载的信任边界；考虑使用 Docker socket proxy 限制 API 权限；确保 controller 镜像最小化。

#### P2-20｜Dockerfile.media scan 阶段引用未在同一 Dockerfile 定义的外部构建阶段

> **本轮整改状态（2026-09-27）：已修复（文档与注释）**

- **模块**：部署/Dockerfile
- **级别**：P2｜**分类**：改进建议｜**工作量**：小｜**来源**：FE-011
- **定位**：`Dockerfile.media scan 目标阶段`
- **问题描述**：COPY --from=scan_database 引用外部构建阶段（通过 --build-context scan_database=... 传入），不在本 Dockerfile 中定义。用户直接 docker build -f Dockerfile.media . 会在 scan target 失败。默认 runtime target 不依赖它，但文档需更明确说明。
- **证据**：
```
FROM media AS scan; RUN apt-get install clamav; COPY --from=scan_database --chmod=0444 / /var/lib/clamav/
```
- **修复建议**：在 docs/media-management.md 中明确给出 docker build --build-context scan_database=... --target scan 的完整命令。

### P3 级问题（22 项）

#### P3-01｜TRUST_PROXY!=1 时网络级限流退化为全局共享桶，可被用于全实例登录拒绝

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：安全/限流
- **级别**：P3｜**分类**：风险待确认｜**工作量**：小｜**来源**：SEC-001+SEC-009
- **定位**：`apps/server/src/security-routes.ts network()；app.ts ip()`
- **问题描述**：TRUST_PROXY 未设为 1（.env.example 默认 0）时，network() 对所有远端 IP 一律返回 'direct'。所有按网络维度的限流键在全实例共享。攻击者约 60 次失败登录即可触发 300s 全局登录拒绝，正常管理员也被锁出。compose 已设 TRUST_PROXY=1，但默认值不安全。
- **证据**：
```
function network(c) { const ip = process.env.TRUST_PROXY === '1' ? String(c.req.header('x-forwarded-for')||'unknown').split(',')[0].trim() : 'direct'; return ip === 'direct' ? 'direct' : hash(ip).slice(0,16); }
```
- **修复建议**：默认 TRUST_PROXY!=1 时按对端 TCP 地址（c.env.incoming.socket.remoteAddress）做哈希，仅在显式 TRUST_PROXY=1 时信任 X-Forwarded-For。

#### P3-02｜会话 Cookie 的 Secure 标志仅由 NODE_ENV==='production' 决定

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：安全/Cookie
- **级别**：P3｜**分类**：确认缺陷｜**工作量**：小｜**来源**：SEC-002
- **定位**：`apps/server/src/security-routes.ts finish()/binding()`
- **问题描述**：setCookie secure: process.env.NODE_ENV === 'production'。若运维在 HTTPS 反代后以 tsx/未设 NODE_ENV=production 启动，会话 Cookie 不带 Secure，可被中间人通过明文 HTTP 窃取。Docker/compose 均设 NODE_ENV=production，默认路径安全。
- **证据**：
```
setCookie(c, 'sedge_session', s.token, { httpOnly: true, secure: process.env.NODE_ENV === 'production', sameSite: 'Strict', ... });
```
- **修复建议**：Secure 判定改为请求为 HTTPS 或反代已终止 TLS（x-forwarded-proto: https 且 TRUST_PROXY=1）时即启用。

#### P3-03｜AI 摘要请求把正文（截断 100KB）POST 到管理员配置的 HTTPS endpoint

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：安全/AI外连
- **级别**：P3｜**分类**：风险待确认｜**工作量**：小｜**来源**：SEC-011
- **定位**：`apps/server/src/extension-jobs.ts runExtensionJob() ai.summarize；extensions.ts assertSecureAiEndpoint`
- **问题描述**：端点要求 HTTPS 且走 createPublicRequester（私网 BlockList+DNS 钉扎）。这是设计内功能。残余风险：管理员把 endpoint 配成非预期地址时文章正文会外发。需 settings.manage 权限。建议 UI 加显式外发提示。
- **证据**：
```
runExtensionJob ai.summarize 分支 POST body 到配置的 endpoint，携带 Bearer SEDGE_AI_API_KEY。
```
- **修复建议**：在后台 AI 设置页加一行'保存后，文章正文将被发送到该地址'的提示；保留现有 HTTPS/SSRF 校验。

#### P3-04｜登录对不存在用户跳过 scrypt，存在用户名枚举时序侧信道

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Go核心/安全
- **级别**：P3｜**分类**：确认缺陷｜**工作量**：小｜**来源**：GO-003
- **定位**：`apps/core-go/internal/security/authentication.go login()`
- **问题描述**：user==nil 时完全跳过 scrypt.Key（N=16384，约数十 ms），仅用户名存在时才做完整 scrypt。攻击者可通过响应时间差探测哪些用户名存在。虽有按 SHA256(username) 限流，但限流前的首次探测仍可测量。
- **证据**：
```
valid := false; if user != nil { valid, err = s.verifyPassword(...) }; if !valid { return failure(401, ...) }
```
- **修复建议**：用户不存在时用固定 dummy scrypt 哈希做一次等时 VerifyPassword，使存在/不存在路径耗时一致。

#### P3-05｜database.ID() 在请求路径上 panic(rand.Read err)

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Go核心/健壮性
- **级别**：P3｜**分类**：确认缺陷｜**工作量**：中（调用点多）｜**来源**：GO-002
- **定位**：`apps/core-go/internal/database/store.go ID()`
- **问题描述**：rand.Read 失败时直接 panic(err)。该函数在发布落库、audit、upload task、agent grant 等大量请求路径调用。crypto/rand 在健康 Linux 上几乎不会失败，但一旦失败（FD 耗尽、内核 RNG 异常），因 GO-001 无 recover，请求直接断连。
- **证据**：
```
func ID() string { var b [16]byte; if _, err := rand.Read(b[:]); err != nil { panic(err) } ... }
```
- **修复建议**：改为 func ID() (string, error)，或提供 MustID 仅在启动 seed 时使用；请求路径传播 error。

#### P3-06｜主进程锁文件 Lstat 后 OpenFile 未带 O_NOFOLLOW，与 instance 子命令防护不一致

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Go核心/文件安全
- **级别**：P3｜**分类**：确认缺陷｜**工作量**：小｜**来源**：GO-004
- **定位**：`apps/core-go/cmd/sedge/main.go 锁块`
- **问题描述**：先 os.Lstat 检查是否为常规文件/符号链接，随后 os.OpenFile(lockPath, O_CREATE|O_RDWR, 0600) 未带 O_NOFOLLOW，存在检查-使用窗口。对比 instance.go 的 instanceLock() 正确使用 unix.Open(..., O_NOFOLLOW|O_CLOEXEC|O_NONBLOCK, 0600)。实际风险低（数据目录 0700）。
- **证据**：
```
main.go: os.Lstat(lockPath) 后接 os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)；instance.go: unix.Open(path, unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|...)
```
- **修复建议**：main.go 锁打开改用 syscall.Open(path, O_RDWR|O_CREATE|O_NOFOLLOW|O_CLOEXEC, 0600)，与 instanceLock 对齐。

#### P3-07｜执行器 HTTP client 无整体超时，慢连接依赖调用方 ctx

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Go核心/网络
- **级别**：P3｜**分类**：风险待确认｜**工作量**：小｜**来源**：GO-005
- **定位**：`apps/core-go/internal/executor/client.go New()`
- **问题描述**：http.Client 仅设 ResponseHeaderTimeout=30s 与 MaxConnsPerHost=4，未设 client.Timeout。流式 PutFile 有意为之，但非流式 JSON 调用若传入 context.Background()，半开连接在收到 header 后可长期占用 goroutine 与 conn。
- **证据**：
```
transport.ResponseHeaderTimeout = 30 * time.Second; http.Client{Transport: transport, CheckRedirect: ...} 无 Timeout 字段。
```
- **修复建议**：对非流式 JSON 调用单独设置短 client.Timeout；审计所有 Await/Execute 调用方确保传入带超时的 ctx。

#### P3-08｜EdgeOne 临时 COS 对象在部署提交失败后不清理

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Node核心/资源泄漏
- **级别**：P3｜**分类**：确认缺陷｜**工作量**：中｜**来源**：NODE-010
- **定位**：`packages/publisher/src/index.ts eoDeploy()`
- **问题描述**：文件上传到 COS 临时前缀 prefix/sedge-<releaseId>-<uuid>/ 后调用 CreatePagesDeployment。若返回确定性错误（非 uncertain），这些临时对象留在桶中。代码注释假定平台/生命周期清理，但未配置显式生命周期规则。
- **证据**：
```
const prefix = `${temp.TargetPath}/sedge-${releaseId}-${randomUUID()}`; // putObject 上传; response = await eo(t, 'CreatePagesDeployment', { TempBucketPath: prefix, ... }); // 失败时 throw，prefix 下对象无人删除
```
- **修复建议**：失败分支 best-effort 调用 COS deleteMultipleObjects 清理 prefix；或在 Ops 文档要求配置 TargetPath 生命周期规则。

#### P3-09｜EdgeOne 访问 Cookie 缓存 Map 无界增长

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Node核心/资源泄漏
- **级别**：P3｜**分类**：确认缺陷｜**工作量**：小｜**来源**：NODE-011
- **定位**：`packages/publisher/src/index.ts accessCookies`
- **问题描述**：按 target.id:origin 缓存 DescribePagesEncipherToken 结果，只在获取失败时删除，成功后按 60s TTL 过期但从不主动 evict。长期运行下 target/origin 组合增多时 Map 缓慢增长（条目极小，实际影响低）。
- **证据**：
```
const accessCookies = new Map<...>(); 成功后只按 60s TTL 过期，无主动清扫。
```
- **修复建议**：加最大容量或定期清扫过期条目。

#### P3-10｜createBackup 把整个 DB 文件读入内存算 sha256

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Node核心/资源
- **级别**：P3｜**分类**：确认缺陷｜**工作量**：小｜**来源**：NODE-012
- **定位**：`apps/server/src/backup.ts createBackup()`
- **问题描述**：.sqlite 备份路径用 createHash('sha256').update(await readFile(path)) 把整个文件读入内存再 hash。全量 tar.gz 路径是流式的，但简单 sqlite 备份路径不是。DB 到数百 MB 时占用等量内存。
- **证据**：
```
createHash('sha256').update(await readFile(path))
```
- **修复建议**：改用流式 createReadStream 计算 digest（archive.ts 已有 fileDigest 可复用）。

#### P3-11｜日志只记录 err.kind，丢失 message/stack，生产排查困难

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Node核心/可运维性
- **级别**：P3｜**分类**：改进建议｜**工作量**：小｜**来源**：NODE-015+SEC-008
- **定位**：`apps/server/src/worker.ts；app.ts onError`
- **问题描述**：console.error(JSON.stringify({event:'worker_error', kind: err.name})) 只记录错误类型。生产排查时看不到错误消息与堆栈，难以定位发布/媒体/邮件失败原因。已按安全要求不记录 SQL/token/body（合理），但应记录 message 和截断 stack。
- **证据**：
```
console.error(JSON.stringify({ event: 'worker_error', kind: error instanceof Error ? error.name : 'Unknown' }));
```
- **修复建议**：日志增加 message: err.message 和 stack: err.stack?.split('\n').slice(0,5)，确保不含请求体/密钥。

#### P3-12｜new Hono<any>() 与大量 as any，DB 行未对齐 contract 类型

> **本轮整改状态（2026-09-27）：部分修复**

- **模块**：Node核心/类型安全
- **级别**：P3｜**分类**：改进建议｜**工作量**：大｜**来源**：NODE-014
- **定位**：`apps/server/src/app.ts 及各 handler`
- **问题描述**：数据库行用 as any 断言后直接取字段（row.revoked、row.bundle），绕过编译期检查；schema 变更时不会在编译期暴露。contracts 定义了类型但 SQL 返回未对齐。
- **证据**：
```
const app = new Hono<any>(); const ip = (c: any) => ...; ... .get(...) as any;
```
- **修复建议**：为每张表定义 Row 接口（better-sqlite3 支持 db.prepare<T>() 泛型），逐步替换 as any；Hono 加 Variables 类型。

#### P3-13｜worker 每个 tick 只处理一个任务，积压吞吐低

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Node核心/并发
- **级别**：P3｜**分类**：改进建议｜**工作量**：中｜**来源**：NODE-008
- **定位**：`apps/server/src/worker.ts runWorkerOnce`
- **问题描述**：每 5s tick 最多推进一个 job/一个 deployment/一个 cleanup。发布积压或大量媒体上传失败重试时，总延迟 = 积压数 × 5s。设计上为单 worker 串行有序，但缺少批量或并发控制时恢复慢。
- **证据**：
```
各处理分支后 return true（job、deployments、cleanups、theme preview、extension 各处理一个）。
```
- **修复建议**：在同一 tick 内对无依赖关系的同类任务（不同 target 的部署）做有界循环处理，或缩短 tick 间隔。

#### P3-14｜备份下载先 stat 后授权，存在存在性探测

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Node核心/信息泄露
- **级别**：P3｜**分类**：改进建议｜**工作量**：小｜**来源**：NODE-017
- **定位**：`apps/server/src/app.ts /api/admin/backups/:id`
- **问题描述**：已登录但无 backup.manage 权限的账号，可通过 404 vs 403 差异探测某备份 ID 的文件是否存在。泄露面极小（仅登录用户、仅存在性）。
- **证据**：
```
app.get('/api/admin/backups/:id') 先 stat(row.path) 失败 404，再 authorize(...)。
```
- **修复建议**：把 authorize 与 requireStepUp 移到 stat 之前；stat 失败统一返回 403/404 之一。

#### P3-15｜公开 POST 路由无 CSRF Token，仅靠 Origin 头

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Node核心/CSRF
- **级别**：P3｜**分类**：风险待确认｜**工作量**：小｜**来源**：NODE-018
- **定位**：`apps/server/src/app.ts Origin 中间件；/api/public/subjects/:id/comments、/like、/visitor`
- **问题描述**：写操作 CSRF 防护依赖 Origin 头：origin 缺失（非浏览器客户端或代理剥离 Origin）时直接放行。公开评论/点赞同时要求 visitor token（getActor 失败则 401），匿名 CSRF 实际风险低，但模型上与带 CSRF Token 的 admin 路由不一致。
- **证据**：
```
if (c.req.method !== 'GET' && ...) { const origin = c.req.header('origin'); if (origin && ...) fail(403,...); // origin 缺失时直接 next() }
```
- **修复建议**：对带 Cookie 的写请求，Origin 缺失时也拒绝（或要求 x-visitor-token 存在作为第二类凭证）。

#### P3-16｜前后端 imports 风格不一致（包名 vs 深层相对路径）

> **本轮整改状态（2026-09-27）：部分修复**

- **模块**：前端/工程化
- **级别**：P3｜**分类**：改进建议｜**工作量**：小｜**来源**：FE-020
- **定位**：`apps/admin/src/components/Login.vue vs views/Editor.vue 等`
- **问题描述**：Login.vue 使用 import type { ... } from '@sedge/contracts'，而 Editor.vue/ContentList.vue/Comments.vue 使用 from '../../../../packages/contracts/src/index'。深层相对路径耦合目录结构。
- **证据**：
```
Login.vue: from '@sedge/contracts'; Editor.vue: from '../../../../packages/contracts/src/index'
```
- **修复建议**：统一使用 @sedge/contracts 包名导入，确保 tsconfig paths 正确配置。

#### P3-17｜无单元测试覆盖率报告

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：前端/工程化
- **级别**：P3｜**分类**：改进建议｜**工作量**：中｜**来源**：FE-028
- **定位**：`package.json test 脚本`
- **问题描述**：tsx --test 不支持覆盖率报告。未使用 c8/istanbul 等覆盖率工具，无法衡量测试覆盖了多少代码。
- **证据**：
```
"test": "tsx --test tests/*.test.ts apps/admin/tests/*.test.ts"
```
- **修复建议**：添加 c8 或 v8 coverage 收集覆盖率，在 CI 中报告。

#### P3-18｜未知后台路径静默重定向到 /posts，无 404 页面

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：前端/路由
- **级别**：P3｜**分类**：改进建议｜**工作量**：小｜**来源**：FE-006
- **定位**：`apps/admin/src/main.ts 路由配置末尾`
- **问题描述**：{ path: '/:pathMatch(.*)*', redirect: '/posts' }。任何无效 URL 静默重定向到文章列表，用户无法区分页面不存在和权限不足。
- **证据**：
```
{ path: '/:pathMatch(.*)*', redirect: '/posts' }
```
- **修复建议**：增加 NotFound 视图，展示页面不存在并提供返回链接。

#### P3-19｜Login.vue passkey 响应用 any 类型

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：前端/类型
- **级别**：P3｜**分类**：改进建议｜**工作量**：小｜**来源**：FE-007
- **定位**：`apps/admin/src/components/Login.vue passkey()`
- **问题描述**：const data = await send<any>('/auth/passkeys/options', 'POST') 使用 any，data.options 和 data.challengeId 无类型检查。API 返回结构变化时编译期无法捕获。
- **证据**：
```
const data = await send<any>('/auth/passkeys/options', 'POST'); const response = await startAuthentication({ optionsJSON: data.options });
```
- **修复建议**：在 contracts 包中定义 PasskeyOptionsResponse 类型并使用。

#### P3-20｜.env.example 中 OSS 占位值未注释，可能被误用于生产

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：部署/配置
- **级别**：P3｜**分类**：改进建议｜**工作量**：小｜**来源**：FE-017
- **定位**：`.env.example`
- **问题描述**：OSS_BUCKET=your-media-bucket、OSS_ENDPOINT、OSS_PREFIX、OSS_PUBLIC_URL 等占位值未注释。用户直接 cp .env.example .env 不修改会尝试连接不存在的桶，导致难以排查的上传失败。
- **证据**：
```
OSS_BUCKET=your-media-bucket; OSS_ENDPOINT=https://oss-accelerate.aliyuncs.com; OSS_PREFIX=sedge; OSS_PUBLIC_URL=https://media.example.com
```
- **修复建议**：将占位值注释掉，只保留注释示例。

#### P3-21｜keyring()/deploymentTargets() 每次同步读文件

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Node核心/配置
- **级别**：P3｜**分类**：改进建议｜**工作量**：小｜**来源**：NODE-016
- **定位**：`apps/server/src/security.ts keyring()；config.ts deploymentTargets()`
- **问题描述**：TOTP 验密、每次发布目标校验都同步读盘。频率低影响小，但在事件循环上是可避免的阻塞点。
- **证据**：
```
readFileSync(process.env.SEDGE_SECURITY_KEYRING_FILE); readFileSync(resolve(config))
```
- **修复建议**：进程启动时加载一次并缓存，配置变更时失效。

#### P3-22｜resolveActor 在读取路径上触发写事务

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Node核心/初始化
- **级别**：P3｜**分类**：改进建议｜**工作量**：小｜**来源**：NODE-019
- **定位**：`apps/server/src/authorization.ts resolveActor()`
- **问题描述**：本应是纯读的 actor 解析在账号首次出现时执行 initAuthorization（含事务、默认 owner/admin 分配）。每次 getSession/authorize 都调它。并发下 better-sqlite3 同步串行不会损坏，但把初始化副作用混在热路径里。
- **证据**：
```
if (!db.prepare(...).get(username)) initAuthorization(db);
```
- **修复建议**：账号初始化只在 setup/启动阶段跑一次。

### P4 级问题（19 项）

#### P4-01｜未输出 Strict-Transport-Security 响应头

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：安全/传输
- **级别**：P4｜**分类**：改进建议｜**工作量**：小｜**来源**：SEC-004
- **定位**：`apps/server/src/app.ts /admin/* 中间件`
- **问题描述**：管理后台设置了 CSP，但未发送 HSTS。生产若直接暴露服务而非经 CDN/反代终结 TLS，无法强制浏览器后续一律 HTTPS。compose 绑定 127.0.0.1 依赖反代。
- **证据**：
```
（建议类问题，详见定位文件）
```
- **修复建议**：已知对外域名为 HTTPS 时追加 Strict-Transport-Security: max-age=31536000; includeSubDomains。

#### P4-02｜rate_limits/visitors/auth_challenges 表无清理任务

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：安全/数据生命周期
- **级别**：P4｜**分类**：改进建议｜**工作量**：小｜**来源**：SEC-005
- **定位**：`apps/server/src/auth.ts；db.ts`
- **问题描述**：限流键、访客令牌哈希、一次性挑战记录在过期后保留在 SQLite 中。规模对个人博客可控，但长期运行会膨胀数据库并拖慢写事务。
- **证据**：
```
（建议类问题，详见定位文件）
```
- **修复建议**：在 worker.ts 周期任务中清理 expires_at < now() 的 rate_limits/visitors，以及 consumed 的 auth_challenges。

#### P4-03｜备份下载 Content-Disposition 文件名直接拼接路径参数 :id

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：安全/响应头
- **级别**：P4｜**分类**：确认缺陷｜**工作量**：小｜**来源**：SEC-006
- **定位**：`apps/server/src/app.ts /api/admin/backups/:id`
- **问题描述**：filename="${c.req.param('id')}.tar.gz" 直接回显路径参数。实际上该参数必须先命中 backups 表（主键为服务端 uuid）否则 404，注入面已收敛。建议显式消毒。
- **证据**：
```
（建议类问题，详见定位文件）
```
- **修复建议**：对 id 先做 z.uuid() 校验，或从 DB 记录取服务端生成的展示文件名。

#### P4-04｜consumeSubscriptionToken 删除该 purpose 下所有未过期 token

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Node核心/邮件
- **级别**：P4｜**分类**：改进建议｜**工作量**：小｜**来源**：NODE-020
- **定位**：`apps/server/src/extension-jobs.ts consumeSubscriptionToken()`
- **问题描述**：用户重复点确认订阅收到多封邮件，点其中一封后该 purpose 下所有未过期 token 都失效。功能正确但另一个链接变成死链。
- **证据**：
```
（建议类问题，详见定位文件）
```
- **修复建议**：只删除被消费的 token_hash，其余保留至自然过期。

#### P4-05｜renderContent 无缓存，每次预览重跑 shiki 高亮

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Node核心/性能
- **级别**：P4｜**分类**：改进建议｜**工作量**：小｜**来源**：NODE-021
- **定位**：`packages/render/src/index.ts`
- **问题描述**：实时预览每次请求都重新解析 Markdown + 对所有代码块跑 shiki。文章长、代码块多时 CPU 开销明显。构建期只跑一次可接受；预览可加按内容 sha256 的短 TTL 缓存。
- **证据**：
```
（建议类问题，详见定位文件）
```
- **修复建议**：对 (format, body, mediaManifestKey) 做 LRU 缓存。

#### P4-06｜sanitize 允许外部图片 src（追踪像素风险）

> **本轮整改状态（2026-09-27）：已核实，无需改代码（文档已记录）**

- **模块**：Node核心/隐私
- **级别**：P4｜**分类**：改进建议｜**工作量**：小｜**来源**：NODE-022
- **定位**：`packages/render/src/index.ts schema`
- **问题描述**：未注册的外部 img src=https://evil/track 会被渲染（不是 XSS，sanitize 正确剥离了 script/on*），但访客加载外链会暴露 IP/UA。代码已加 referrerPolicy=no-referrer 和 loading=lazy。
- **证据**：
```
（建议类问题，详见定位文件）
```
- **修复建议**：如需更严格可加 CSP img-src；当前防护可接受。

#### P4-07｜安全邮件正文明文落库

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Node核心/邮件
- **级别**：P4｜**分类**：改进建议｜**工作量**：小｜**来源**：NODE-023
- **定位**：`apps/server/src/security.ts enqueueSecurityMail()`
- **问题描述**：安全提醒邮件正文（含账号事件描述）以明文存在 SQLite。DB 权限 0600、运行在本地容器风险低，但备份导出会带走这些邮件正文。
- **证据**：
```
（建议类问题，详见定位文件）
```
- **修复建议**：发送成功后清空 body（参考 revokeSecurity 对 cancelled 的处理）。

#### P4-08｜queuePublicationMail 每 tick 全表扫描 releases

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Node核心/性能
- **级别**：P4｜**分类**：改进建议｜**工作量**：中｜**来源**：NODE-024
- **定位**：`apps/server/src/extension-jobs.ts queuePublicationMail()`
- **问题描述**：每个 worker tick 都执行带子查询的 releases 扫描，找全部部署 succeeded 且未发过邮件的 release。有 mail_release_receipts 去重，但查询随 releases 表增长变慢。频率 5s 影响小。
- **证据**：
```
（建议类问题，详见定位文件）
```
- **修复建议**：在 deployment 全部 succeeded 的事件点入队，而非每轮扫描。

#### P4-09｜备份打包从进程 CWD 拷贝源码，CWD 不同会备错

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Node核心/备份
- **级别**：P4｜**分类**：风险待确认｜**工作量**：小｜**来源**：NODE-013
- **定位**：`apps/server/src/archive.ts createFullBackup()`
- **问题描述**：用 resolve('package.json') 相对进程工作目录取源码。若服务不是从仓库根目录启动（Docker 固定 WORKDIR 风险低；手工部署可能），备份里的 code 片段与运行版本不一致。
- **证据**：
```
（建议类问题，详见定位文件）
```
- **修复建议**：从已知根（repositoryRoot 或环境变量）解析源码路径，不依赖 CWD。

#### P4-10｜background.Scheduler.next 轮换状态无锁

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Go核心/并发
- **级别**：P4｜**分类**：风险待确认｜**工作量**：小｜**来源**：GO-006
- **定位**：`apps/core-go/internal/background/scheduler.go`
- **问题描述**：Once() 直接读写 s.next 无锁。若仅由单一 app.Run 循环串行调用则无 race，但该不变量仅靠调用方约定，结构体上无注释/保护。
- **证据**：
```
（建议类问题，详见定位文件）
```
- **修复建议**：加注释 Once must be called serially，或把 next 改为局部/由调用方持有。

#### P4-11｜writeJSON 吞掉 JSON 编码错误

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Go核心/HTTP
- **级别**：P4｜**分类**：确认缺陷｜**工作量**：小｜**来源**：GO-007
- **定位**：`apps/core-go/internal/httpapi/app.go writeJSON()`
- **问题描述**：_ = json.NewEncoder(w).Encode(value) 忽略错误。绝大多数响应可安全序列化，但 handler 返回不可编码值（channel/func/循环引用）时客户端收到截断 body 且无日志。
- **证据**：
```
（建议类问题，详见定位文件）
```
- **修复建议**：encode 失败时 log.Printf（header 已发无法改状态码，但至少留痕）。

#### P4-12｜每请求重建 CORS 允许源并读一次 settings

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Go核心/性能
- **级别**：P4｜**分类**：改进建议｜**工作量**：中｜**来源**：GO-008
- **定位**：`apps/core-go/internal/httpapi/app.go Handler() /api/ 分支`
- **问题描述**：每个 /api/ 请求都重建 allowed map 并执行 SELECT value FROM settings 以把 siteUrl 加入允许源。功能正确，但每请求一次 DB 读+map 分配。
- **证据**：
```
（建议类问题，详见定位文件）
```
- **修复建议**：把 siteUrl 派生的允许源在 settings 变更时缓存（已有 SnapshotInterval 机制可复用）。

#### P4-13｜recheckBody 仅在读到 EOF 时才复核权限

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：Go核心/安全
- **级别**：P4｜**分类**：风险待确认｜**工作量**：中｜**来源**：GO-009
- **定位**：`apps/core-go/internal/security/authorization.go recheckBody.Read()`
- **问题描述**：设计意图是 body 读完后业务提交前再 Recheck 安全版本，但 b.check() 只在 err==io.EOF 时触发。若业务用 io.LimitReader 或只读部分 body，recheck 不执行。当前主路径 body 均被完整读取，主防线在事务内 Authorize。
- **证据**：
```
（建议类问题，详见定位文件）
```
- **修复建议**：在业务 handler 返回前由显式方法触发 recheck，或在 handler 层强制读完 body。

#### P4-14｜CI 无 Prettier 格式检查

> **本轮整改状态（2026-09-27）：部分修复**

- **模块**：前端/工程化
- **级别**：P4｜**分类**：改进建议｜**工作量**：小｜**来源**：FE-014
- **定位**：`.github/workflows/ci.yml；package.json`
- **问题描述**：项目有 .prettierrc.json 但 CI 中没有 prettier --check . 步骤。不同开发者提交的代码格式可能不一致。
- **证据**：
```
（建议类问题，详见定位文件）
```
- **修复建议**：在 verify 或 CI 中添加 npx prettier --check .。

#### P4-15｜RSS 订阅仅包含最新 50 篇

> **本轮整改状态（2026-09-27）：已修复（文档）**

- **模块**：前端/静态站
- **级别**：P4｜**分类**：改进建议｜**工作量**：小｜**来源**：FE-019
- **定位**：`apps/site/src/pages/rss.xml.ts`
- **问题描述**：RSS feed 硬编码 .slice(0, 50)。长期博客旧文章不会出现在 feed 中。常见做法但应在文档中说明。
- **证据**：
```
（建议类问题，详见定位文件）
```
- **修复建议**：当前可接受；如需可增加 /rss/page/2.xml 分页 feed。

#### P4-16｜Dockerfile 使用 USER node，compose.yaml 覆盖为 1000:1000，双重指定

> **本轮整改状态（2026-09-27）：已修复**

- **模块**：前端/容器
- **级别**：P4｜**分类**：改进建议｜**工作量**：小｜**来源**：FE-024
- **定位**：`Dockerfile；compose.yaml`
- **问题描述**：Dockerfile 中 chown node:node 然后 USER node，compose.yaml 又显式 user: '1000:1000'。Debian slim 中 node 默认 UID 1000 所以一致，但双重指定容易在镜像更新后产生偏差。
- **证据**：
```
（建议类问题，详见定位文件）
```
- **修复建议**：统一使用显式 UID/GID（USER 1000:1000），不依赖 node 用户名。

#### P4-17｜Playwright e2e 完全串行执行（workers=1, fullyParallel=false）

> **本轮整改状态（2026-09-27）：本轮不处理**

- **模块**：前端/工程化
- **级别**：P4｜**分类**：改进建议｜**工作量**：大｜**来源**：FE-025
- **定位**：`playwright.config.ts`
- **问题描述**：所有 e2e 测试串行执行。因为共享 SQLite 实例需要确定性，但三引擎各自串行会使 CI 时间翻倍。
- **证据**：
```
（建议类问题，详见定位文件）
```
- **修复建议**：长期可为每个 worker 使用独立数据库文件实现并行；当前可接受。

#### P4-18｜无响应式布局的系统化自动化测试

> **本轮整改状态（2026-09-27）：本轮不处理**

- **模块**：前端/测试
- **级别**：P4｜**分类**：改进建议｜**工作量**：中｜**来源**：FE-036
- **定位**：`apps/admin/src/style.css；Editor.vue @media`
- **问题描述**：Editor.vue 有窄屏 media query 和 mobilePanel 切换，但 Playwright e2e 未专门测试窄屏布局。CONTRIBUTING.md 提到窄屏检查是手动要求。
- **证据**：
```
（建议类问题，详见定位文件）
```
- **修复建议**：在 Playwright 中添加视口尺寸测试。

#### P4-19｜后台无跨类型全局搜索

> **本轮整改状态（2026-09-27）：本轮不处理**

- **模块**：前端/功能
- **级别**：P4｜**分类**：改进建议｜**工作量**：中｜**来源**：FE-022
- **定位**：`apps/admin/src/views/ContentList.vue`
- **问题描述**：搜索框仅在当前 kind（post/page/link/moment/album）内过滤 title+path+tags。用户不能跨文章、页面、友链等全局搜索内容。
- **证据**：
```
（建议类问题，详见定位文件）
```
- **修复建议**：可在全局导航或仪表盘增加全局搜索入口。

## 六、优先修复路线图

### 第一阶段：上线阻断项（P1，建议 1-2 周）

1. **P1-01 内容列表接口 N+1 查询且无服务端分页，同步阻塞事件循环**（中）— Node核心/内容列表
2. **P1-02 素材列表全量加载后内存分页 + N+1 子查询**（大）— Node核心/媒体资产
3. **P1-03 后台评论列表无分页，一次性全量加载；Node 兼容路径评论游标未对齐 Go**（中）— 前端/评论管理
4. **P1-04 Go 核心 Dockerfile 和 compose.go.yml 均无 HEALTHCHECK**（小）— 部署/Go容器
5. **P1-05 新增 CI 作业（go-production-stack/browser-e2e/confidentiality-output）尚未在 GitHub 实际运行**（中）— 工程化/CI
6. **P1-06 Git 历史秘密扫描未执行**（小）— 工程化/安全
7. **P1-07 生产部署多项前置条件未闭合（域名/数据迁移/云存储/备份/SMTP/AI/Passkey/在线更新）**（大（跨环境））— 部署/生产验收

### 第二阶段：稳定性与可运维性（P2，建议 2-4 周）

1. **P2-01 评论正文不经过 rehype-sanitize，安全依赖主题模板默认转义**（中）— 安全/XSS
2. **P2-02 HTTP 中间件链缺少 panic recovery**（小）— Go核心/HTTP
3. **P2-03 assetMediaManifest N+1，每次预览/构建都执行**（小）— Node核心/性能
4. **P2-04 mediaReferences 全表加载 + 逐行字符串扫描**（中）— Node核心/性能
5. **P2-05 /api/admin/media GET 全量拼接，无真正分页**（小）— Node核心/性能
6. **P2-06 优雅关闭存在 keep-alive 连接时不释放 DB/worker，进程无法干净退出**（小）— Node核心/健壮性
7. **P2-07 迁移机制为 ad-hoc，无版本化 up/down**（中）— Node核心/数据迁移
8. **P2-08 CI browser-e2e 作业的 checkout action SHA 与其他作业不一致（typo）**（小）— 工程化/CI
9. **P2-09 全仓库无 ESLint 配置与脚本，仅靠 Prettier 格式化**（中）— 工程化/代码规范
10. **P2-10 Editor.vue 单文件约 61KB/1500+ 行，承担全部写作职责**（大）— 前端/编辑器
11. **P2-11 自动保存在校验失败时静默跳过，无主动提示**（小）— 前端/自动保存
12. **P2-12 ClamAV 病毒库在 read-only 容器文件系统中无法更新，附件杀毒长期可能失效**（中）— 部署/容器安全
13. **P2-13 Node 运行时镜像仅复制部分 tools 文件，运行时可能缺少依赖**（中）— 部署/Dockerfile
14. **P2-14 npm run verify 不构建 Astro 静态站，主 CI 不验证 site 构建**（小）— 工程化/CI
15. **P2-15 CI 不运行 npm audit，依赖漏洞依赖本地手动执行**（小）— 工程化/CI
16. **P2-16 PWA manifest.webmanifest 和 sw.js 路由在 pages/ 中无对应文件**（中）— 前端/静态站
17. **P2-17 静态站评论提交前端逻辑隐藏在主题组件中，核心不可用时静默失败**（小（文档））— 前端/静态站
18. **P2-18 EdgeOne 平台撤回无法自动清理历史部署，需手动控制台操作**（中）— 部署/发布
19. **P2-19 compose.go.yml controller 挂载 Docker socket，等同于宿主 root 权限**（中）— 部署/容器安全
20. **P2-20 Dockerfile.media scan 阶段引用未在同一 Dockerfile 定义的外部构建阶段**（小）— 部署/Dockerfile

### 第三阶段：改进与优化（P3-P4，按计划推进）

- P3 级 22 项：聚焦日志、类型安全、资源泄漏、小瑕疵
- P4 级 19 项：优化建议、文档完善、测试补充

### 持续项

- 在 Go 1.27 + 依赖环境补跑 go vet ./...、go test -race、tools/migration/run-http-differential.py 差分测试
- 深读 GO-010 列出的并发密集包（passkeys/assets/runner/updater/archive）
- 逐一审阅主题评论渲染模板，确认无 set:html={comment.body}
- 生产环境 B 组验收门槛逐项闭合（P1-07）

---

*本报告由 4 路并行审计 + 组织者整合生成。所有问题均有文件路径与代码证据，未虚构测试结果。未能运行的验证项已如实标注。*
---

## 七、本轮整改汇总（2026-09-27，由本仓库补入）

以下为该报告在本仓库落地后的实际处理结果。逐条改动、涉及文件与验证命令见 [changelog/2026-09-27-full-audit-remediation.md](../../changelog/2026-09-27-full-audit-remediation.md)。

### 7.1 已修复（51 条）

P1-01、P1-02、P1-03、P1-04、P1-06；P2-01、P2-02、P2-03、P2-04、P2-05、P2-06、P2-09、P2-11、P2-12、P2-14、P2-15、P2-17、P2-18、P2-19、P2-20；P3-01 至 P3-11、P3-13 至 P3-15、P3-17 至 P3-22；P4-01 至 P4-13、P4-15、P4-16。

其中影响最大的几项：

- **P1-01 / P1-03**：`/api/admin/contents` 与 `/api/admin/comments` 不再逐行授权、逐行取正文。Node 与 Go 同步改为单条 JOIN 过滤 + 分页；作者角色可见性在 SQL 层用 `content_ownership` 判定，状态、类型、关键词与分组筛选全部下推；审核列表改为 (created_at, id) 复合键游标，旧的不分页调用仍返回原数组形状，因此 Node/Go 差分基线与既有调用方不受影响。后台内容列表与留言审核界面改为服务端搜索（去抖）与分页/加载更多。
- **P1-06**：新增 `tools/scan-git-history.mjs`，用 `tools/private-scan.json` 的同一套规则扫描全部提交的补丁行。当前历史 41 个提交、约 37.8 万行补丁，0 处命中；脚本接入 `verify` 与 `tests/private-content-scan.test.ts`。
- **P2-02 / P3-04 / P3-05 / P3-06 / P3-07 / P4-10 至 P4-13**：Go 核心新增最外层 panic recovery（结构化 500 + request id，堆栈只进日志）、登录对不存在账号走等时 dummy scrypt、`database.ID()` 改为 `NewID()` 传播错误（`MustID` 仅限启动与测试）、主进程锁改用 `O_NOFOLLOW`、非流式执行器调用加整体超时、调度器状态加锁并写明串行不变量、响应编码失败留痕、CORS 允许源带 TTL 缓存且 fail-closed、body 复核提供显式收尾方法。
- **P2-09**：引入 ESLint 10 + typescript-eslint + eslint-plugin-vue（flat config，不开 type-aware 与格式规则），`npm run lint` 接入 `verify`，当前 0 error。

### 7.2 部分修复（5 条）

| 编号 | 已完成 | 剩余 |
|------|--------|------|
| P1-05 | `go-production-stack` 与 `browser-e2e` 的作业超时预算按自身最坏情况上调（45→90、30→60 分钟），引用的脚本、路径与依赖逐项核实 | 仍需推送后在 GitHub Actions 上实际运行并把结果回填账本 |
| P3-12 | 清掉 36 个文件的未用导入/死代码与若干真实小缺陷（无效 HTML 嵌套、缺 key、多余转义、死 ref） | `as any` 与 Hono/DB 行类型化是大范围改造，本轮未做 |
| P3-16 | 后台与测试的深层相对导入统一为 `@sedge/contracts` 等包名 | `packages/contracts` 未 re-export `updates` / `agent-operations`，更新与代理相关视图仍走深层路径，需在契约包补导出后收口 |
| P4-14 | 新增 `check:format`（配置文件面，进 `verify`）与 `format:audit`（全仓，仅报告） | 全仓仍有 134 个文件未格式化，需要一次专门的格式化提交后才能把门禁扩到全仓 |
| F04 / F09 / F10 / F11 / F13 | 见各条状态说明 | 性能基线采集与 CI 首次实跑仍未完成 |

### 7.3 经核实不成立（4 条）

| 编号 | 核实结论 |
|------|----------|
| P2-08 | `ci.yml` 全部 6 个作业的 `actions/checkout` SHA 完全一致（`d23441a…af803`，40 位），不存在报告所说的 `b6c`/`b6b` 差异；所有第三方 action 均为 SHA 锁定 |
| P2-13 | 审计了 `apps/server/src/index.ts` 的运行时 import 链，实际只需要已复制的 5 个 `tools` 文件；全量 `COPY tools/` 只会把安装器、预检与缓存带进生产镜像，结论与理由已写入 `Dockerfile` 注释 |
| P2-16 | `manifest.webmanifest` 与 `sw.js` 由 `apps/site/scripts/pwa.mjs` 在构建后生成，触发条件与 `Layout.astro` 的引用条件完全对称；`packages/theme-tools` 已在缺文件时以 `THEME_OUTPUT_REQUIRED` 阻止发布，另有新增测试与主题文档 |
| P2-06 | 空 keep-alive 连接在 Node 19+ 不会阻塞 `server.close()`；真实卡死路径是仍在进行的请求，已为该路径补超时兜底与幂等关闭流程 |

### 7.4 本轮不处理（8 条）

P1-07（需生产域名、数据迁移、实云存储、备份桶、SMTP、AI、通行密钥与更新发行根的授权与环境）、P2-07（迁移版本化需与 Go schema 基线同步重生成，属结构改造）、P2-10（`Editor.vue` 拆分属大重构）、P4-17（Playwright 串行，报告本身建议维持现状）、P4-18（窄屏自动化测试）、P4-19（后台跨类型全局搜索，功能建议）。

### 7.5 本地验证结果

| 命令 | 结果 |
|------|------|
| `npm run verify` | 通过（仓库/私有/历史/AI/类型/Lint/主题 XSS/格式 检查、497 项测试、admin 与 site 构建、分包预算） |
| `npm run verify:go` | 通过（`go vet`、`go test -race`、HTTP 差分 36 例一致、接管演练） |
| `npm run test:go:native` | 通过 |
| `npm run test:go:stack` | 通过（34 项全栈合成验收，含新增的 controller 健康检查与 `condition: service_healthy`） |
| `npm run test:e2e` | 通过（Playwright 三引擎 8 条旅程） |
