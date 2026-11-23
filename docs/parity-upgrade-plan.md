# 旧站体验补齐方案（A/B 组 + 迁移适配）

状态：已实施（2026-11-22 至 2026-11-23），逐批结果见 §实施进度。基线 `791d82d`。本方案只覆盖用户已定的范围：**A 全做；B 除 B4（付费阅读）、B7（页面缓存）之外都做；C 只做迁移适配、不搬数据；D 不改设计。**

## 0. 先说三个已核实的前提

写方案前把关键假设都落到代码上，避免估时虚高：

1. **上下篇不需要改契约。** `ThemePageModel` 已有 `previous` / `next`（`packages/contracts/src/themes.ts:254`），`apps/site/src/lib/page-model.ts` 已按发布时间排序填好，主题只需要渲染。
2. **列表与详情所需的数据全在发布包里。** `PublicContent.snapshot` 含 `views` / `likes` / `comments[]`，评论数就是 `snapshot.comments.length`；`readingMinutes`、`toc` 也已在模型里。A1/A2 是纯主题与 SDK 改动，不碰核心。
3. **热度公式已从现站反解并验证。** 抓首页 10 张卡片的 `(views, comments, likes, heat)` 做拟合，得到
   `heat = views / 10 + likes * 2 + comments * 3 + 24`，10 组全部精确命中（例：1296/0/11 → 175.6；2495/1/6 → 288.5）。所以 A3 不需要“再定公式”，可以做到数字与现站一致；`+24` 是主题的基础分，是否保留由你拍板。

## 1. 范围与非目标

| 组 | 内容 | 本轮 |
| --- | --- | --- |
| A | A1 列表元信息、A2 详情元信息、A3 热度、A4 面包屑、A5 上下篇、A6 分享渠道、A7 分享海报、A8 访客汇总、A9 建站天数、A10 登录入口 | 全做 |
| B | B1 搜索含瞬间、B2 评论表情、B3 第三方登录、B5 搜索推送、B6 联系表单 | 做 B1/B2/B5；B3/B6 建议不做（见 §7） |
| C | 迁移适配 | 只做通道：计数导入接口、导入器扩展、媒体复核工具；不执行真实导入 |
| D | 发布流程、插件生态、后台分域、停机只读 | 不改 |

非目标：付费/解锁阅读（B4）、页面缓存（B7）、真实内容迁移、域名切换、旧站下线。

## 2. 设计要点

### A1 列表元信息

- 数据源：`post.snapshot.views` / `.likes` / `.comments.length`；热度用 A3 函数。
- 主题选项：`list.metrics`（数组，可选 `views|comments|likes|heat`，默认 `["views","comments","likes","heat"]`），`list.showMetrics` 总开关。
- 渲染：`themes/dream/src/PostList.astro` + `packages/theme-sdk/src/components/PostList.astro`（Paper/Column 也生效）。
- 细节：数字带 `aria-label`（“1296 次阅读”）；窄屏隐藏后两项而不是换行；不显示 0 值以外的空占位。

### A2 详情元信息

- 展示行：`发布 · 更新 · 阅读时间 · 评论数 · 阅读数 · 喜欢`。
- 评论数初值是构建期快照；`interactions.ts` 在提交评论成功后更新该数字，避免“刚发完还是 0”。
- 主题选项：`article.showCommentCount`（默认 true）。

### A3 热度

- 新文件 `packages/theme-sdk/src/heat.ts`：`heat(views, likes, comments)`，保留 1 位小数；常量 `BASE = 24` 集中在一处便于以后调整。
- 显示：`175.6℃`，`>100` 用醒目色（默认 `#e0081c`，可配 `list.heatColor`）。
- 测试：表驱动，直接把本轮 10 个真实样本写成断言（防止以后改常量导致与旧站数字漂移）。

### A4 面包屑

- 新组件 `packages/theme-sdk/src/components/Breadcrumb.astro`，输入 `items[]`，输出可见导航 + `BreadcrumbList` JSON-LD。
- 首页 / 分类 / 文章 / 归档四种层级；分类页从 `page.categories` 取，文章页从 `page.content.categories[0]` 取。
- 无新数据依赖。

### A5 上一篇 / 下一篇

**前提更正（2026-11-22）**：现站其实没有上下篇，`post-navigation` 块是“相关推荐”，主题配置里也没有对应开关；而新站 `themes/dream/src/Content.astro` 已经渲染了 `page.previous/next`。所以 A5 不是补齐项，是新站已有的新增能力。

- 本轮只做两件事：确认方向语义正确（`previous` = 更早发布），并补一条主题测试防止以后回退。
- 若你希望与旧站完全一致（即去掉），在主题里关掉即可，不改代码。

### A6 分享渠道

- 扩展 `ShareCode.astro`：QQ、QQ空间、微博、微信（复用现有二维码）、复制链接；保留二维码。
- 渠道 URL 模板集中在 `share-links.ts`，全部 `encodeURIComponent(canonical)`，`target=_blank rel="noopener noreferrer"`。
- 选项：`article.shareChannels`（默认四项 + 链接）。

### A7 分享海报

- 纯前端 Canvas：`packages/theme-sdk/src/scripts/poster.ts`，生成 1080×1440 PNG 下载。
- 内容：标题、站点名、日期、二维码、封面（封面跨域失败时降级为纯色渐变，不重试、不报错打断）。
- 无服务端、无外部依赖；二维码复用现有实现。
- 失败降级：弹出“复制链接”面板。

### A8 页脚访客汇总

- 数据：`aggregates.stats`（文章/留言/阅读/喜欢），构建期快照。
- 选项：`footer.stats`（数组，默认空）。
- **不引入 busuanzi**：第三方脚本 + 外部请求，与“静态可读、少第三方”的取向冲突。若要真实时数字，需要新增公开统计接口，属 B 组外的新增项，见 §7。

### A9 建站天数

- 内联小脚本按 `startDate` 计算“X 天 X 时 X 分”，每秒刷新；`prefers-reduced-motion` 与禁用 JS 时显示“始于 2016.03.16”。
- 选项：`footer.startDateStyle: 'date' | 'uptime'`。

### A10 登录 / 控制台入口

- 契约新增 `SiteSettings.adminUrl?: string`（http(s)、无查询参数），后台“站点设置”加输入框。
- 导航**右侧**渲染“登录”，仅当 `adminUrl` 非空；`rel="noopener"`，不携带任何凭据。
- `adminUrl` 走普通站点设置，保存后随下一次构建发布生效，不需要单独的环境变量。
- 影响面：`packages/contracts/src/index.ts`、Go 绑定再生、`apps/admin/src/views/Settings.vue`。

### B1 搜索覆盖瞬间 + 中文实测

**spike 结论（2026-11-22，与计划假设不同）**：瞬间条目本来就有独立页面（`/moments/<slug>`），各自带 `data-pagefind-body`，早已被单独索引。真正的问题是 `/moments` 列表页也索引了同样的正文，一次查询会返回两条、其中一条还是整页拼接的摘要。

- 修法：集合列表页的条目一律 `data-pagefind-ignore`，正文交给各自的详情页；订阅（feeds）条目没有详情页，保持随列表页索引。
- 分条锚点确认可行：给标题加 `id` 后 Pagefind 会生成 `sub_results`（`/moments#moment-a`），但既然有详情页就不再需要，避免同一个内容出现两种入口。
- 中文分词实测：整词与词前缀能命中（`许可证`、`许可`），词中片段不命中（`可证`）。这是 Pagefind 的分词粒度，不改变“构建期索引”的定位——核心停机时搜索仍可用。
- 类型标注：内容页与集合页输出 `data-pagefind-meta="type:<kind>"` 的内联形式，前端映射成中文徽标。用内联值而不是元素文字，避免类型词混进正文摘录。
- 测试：`tests/dream-search.test.ts` 真实构建一份带瞬间的站点，断言列表页条目被排除、单条瞬间独立成页、索引页数恰好为 3；`tests/theme-search.test.ts` 覆盖命中归一化与状态文案。中文查询质量用浏览器实拍记录在 `progress.md`，不做成 CI 用例（CI 无浏览器）。

### B2 评论表情

- `Comments.astro` 增加 24 个固定 emoji 的面板，点击插入光标处；Esc 关闭、方向键移动、焦点可见。
- 存储仍是纯文本，渲染走既有转义；不改后端、不改反垃圾。

### B5 搜索推送

按现站 SitePush 的**三条通道全做**：百度、必应（IndexNow）、Google。

- 新增 `apps/core-go/internal/searchsubmit`：
  - **百度**：`POST data.zz.baidu.com/urls?site=&token=`，纯文本换行分隔 URL。
  - **必应**：`POST api.indexnow.org/indexnow`（`host` + `key` + `keyLocation` + `urlList`），IndexNow 同时覆盖 Yandex 等。
  - **Google**：服务账号 JWT 换 access token，`POST indexing.googleapis.com/v1/urlNotifications:publish`；支持可选的 HTTP 代理（现站即走代理 165.22.242.147:18881）。
- **Google 的现实边界要写进文档**：官方口径 Indexing API 只保证招聘类与直播类页面，普通文章提交后可能返回 200 但不进索引，且配额约 200 条/天。默认**关闭**，开启时在后台明确提示“不保证收录”。这是唯一与原站行为的差异点，除此之外三条通道能力对齐。
- 触发：`releaseworker` 在某次发布全部目标成功后入队；payload 为该 release 新增/变更的公开 URL（上限 200 条）。
- 幂等：`(releaseId, engine)` 唯一；失败 3 次指数退避；4xx 不重试；结果写进发布详情。
- 安全：主机白名单写死三个域名（百度、IndexNow、Google）；代理地址只允许 http(s) 主机；token 与服务账号 JSON 从 `credentials/` 读取，不进 settings、不进日志；JWT 只存内存；10s 超时，响应只记状态码与条数。
- 开关：后台「搜索推送」页逐通道启用，未配置凭据时不发请求并显式提示。

**实现时的三处调整（2026-11-23）**：

- 触发点放在 `recordDeploymentResult`：只有该次发布的所有 deployment 都 `succeeded` 才回调入队；`superseded` 不算成功，失败目标会一直挡住推送（与"发布成功才推"一致）。回调是 best-effort，推送故障不会把已成功的发布改成失败。
- Google 每次只提交最新的 5 条。逐条调用意味着一次发布可能产生上百个请求，既拖住共享 worker 租约，也毫无必要——配额本来就只有 200 条/天，而普通文章不保证收录。
- 退避取 1 分钟、5 分钟、15 分钟三档，而不是纯指数：操作者能在发布详情里看到重试节奏，不用翻日志推算。
- 入队是「部署事务提交后」的进程内回调，进程恰好在两者之间退出就会漏推。补一个对账扫描：每 5 分钟找最近 7 天内「全部目标成功、没有任何推送记录」的发布补入队，每轮 5 条、同一条不重复处理。窗口收窄是为了避免刚启用功能就把历史地址一次性推给引擎。

Node 兼容核心不实现推送（方案本就只要求 Go）。回退到 Node 核心期间不会推送，切回后下一次发布会正常入队。

### B3 / B6 预留扩展点（本轮不实现）

- **评论第三方登录**：`PublicComment.author` 增加可选 `provider` / `subject` 字段（本轮只加字段与校验，不加 UI、不做 OAuth）。将来接 OAuth 时，登录态映射到 `(provider, subject)`，历史匿名评论 `provider` 为空，语义不变。
- **联系表单**：数据模型按“独立内容类型 `form` + 提交记录 `form_submission`”预留，写入 `docs/` 设计草案；本轮不建表、不进入发布包。
- 两条都记录在案，避免将来实现时要改既有契约字段。

**预留已落地（2026-11-23）**：

- `PublicComment` 增加可选 `provider` / `subject`。Go 侧用 `omitempty`，匿名评论的载荷与现在逐字节相同；Node 兼容核心与站点构建的字段白名单同步放行，将来核心写入后不会被构建期投影静默裁掉。
- 客户端无法声明身份：在 `CommentInput` 里带 `provider` / `subject` 会被契约丢弃，测试同时断言公开载荷里不出现这两个键。
- 存储列与 OAuth 流程仍不做——那要连带改 `tests/fixtures/migration/node-baseline` 的结构基线，属于实现阶段的事，不该塞进预留。
- 联系表单的草案写在[联系表单设计草案](contact-form-design.md)：`form` 内容类型、`form_submissions` 表、接口幂等、反滥用四层、通知队列与保留期，以及「提交永远不进发布包」的边界。本轮不建表。

### C 迁移适配（不搬数据）

| 适配项 | 做法 | 为什么现在做 |
| --- | --- | --- |
| C2 历史计数 | 新表 `legacy_stats(subject_id, views, likes)`；`Snapshot` = 计数器 + 基线；提供 `sedge content import-stats --file` 命令（默认 dry-run） | 迁移时 11,972 阅读 / 62 赞要一次写入，且要可重跑、可撤销 |
| C1 导入器扩展 | 原实现（Go 与 TS 两版）只处理 `kind: 'post'`；补 `singlepages`（→ 页面）、`links`（→ 友链）、`moments`（→ 瞬间），沿用“先草稿、再选修订”的规则 | 新站开发完成后要能一把导完，而不是再改一轮工具 |
| C4 媒体复核 | 复用 `tools/preflight` 的探测逻辑，输出 `url → status → 建议动作` 的映射表，只读探测 | 9 月的 72 个死链已经部分恢复，必须重测才能定方案 |

**实现时的四处调整（2026-11-23）**：

- 导入器有两份实现：`sedge import-halo`（Go）与 `tools/import-halo.ts`（`npm run import:halo`，文档里一直是这条）。两份都改，把「原始内容类型 → 四类 kind」的判定上移到清单（`tools/preflight/inventory.mjs` 输出 `kind`），两个导入器只做同一张映射表，不在各自代码里重新猜。
- 友链与瞬间受扩展开关控制。导入时如实报 `PLUGIN_DISABLED`，不降级成文章：静默降级会让人以为导入成功，而集合页永远空着。文档写明先启用扩展，重跑同一份清单即可补齐。
- 历史计数存 `legacy_stats` 并在读取时相加，不写假的浏览行——否则重建或恢复备份会把它们再算一遍。撤销路径是 `--clear`，`--clear --file --apply` 等于整表替换。`import-stats` 按严格 JSON 解析：未知字段直接拒绝，避免把 `views` 写成 `view` 后静默清零。
- 媒体复核沿用 9 月那轮的探测方式（无 Referer、并发 6、Range 失败再普通 GET），但只输出「状态 → 建议动作」，不自动替换地址。72 个死链里有一部分已恢复，必须重测，不能拿旧结论当现状。

不做的部分：真实导入、评论历史处理、测试文章清理、域名与流量切换。

## 3. 契约与数据结构变更

| 变更 | 文件 | 兼容性 |
| --- | --- | --- |
| `SiteSettings.adminUrl` | `packages/contracts/src/index.ts`、Go 绑定再生、`Settings.vue` | 可选字段，旧包不受影响 |
| 主题选项新增 8 项 | `themes/dream/settings.schema.json`（paper/column 同步） | 旧配置取默认值 |
| `legacy_stats` 表 | `apps/core-go/internal/database/schema.sql` + 迁移 | 新增表，不改编既有列 |
| Pagefind 索引标记 | 站点模板 `data-pagefind-*` | 仅影响构建产物 |

主题 SDK 的对外接口（组件 props、`ThemePageModel`）**不变**，第三方主题不需要跟着改。

## 4. 分批与顺序

每批独立可验收，做完一批就能在预览里看效果。

| 批次 | 内容 | 估时 | 验收 |
| --- | --- | --- | --- |
| **1** | A1、A2、A4、A5 | 2 天 | 首页卡片四项数字与现站同值；文章页元信息行完整；面包屑层级正确；上下篇方向与现站一致 |
| **2** | A3、A6、A8、A9 | 2 天 | 热度与现站 10 个样本逐一相同；分享四渠道可用；页脚统计与建站天数显示正常 |
| **3** | A7、A10 | 2 天 | 海报能下载且中文不糊；配置 adminUrl 后导航出现“登录” |
| **4** | B1、B2 | 3 天 | 搜索能命中瞬间；20 条中文查询前 3 命中率达标；表情插入与键盘操作正常 |
| **5** | B5 | 3 天 | 三条通道各跑一次：百度/IndexNow 记状态码与条数；Google 用测试服务账号验证 JWT 与代理链路，记录“不保证收录”的提示是否可见；失败不阻塞发布 |
| **6** | C 适配 | 3 天 | `import-stats --dry-run` 输出正确；导入器能识别四类内容；媒体复核表生成 |
| **7** | B3/B6 预留 | 0.5 天 | 公开评论载荷不带 `provider`/`subject`，客户端提交被丢弃；表单设计草案可评审 |

合计约 **15 天**，按批次交付。

### 实施进度

- 批次 1 ✅ 2026-11-22：A1 列表元信息、A2 详情评论数、A3 热度、A4 面包屑；A5 核实为已有能力，仅补测试。
- 批次 2 ✅ 2026-11-22：A6 分享渠道、A8 页脚统计、A9 建站天数。
- 批次 3 ✅ 2026-11-22：A7 分享海报（Canvas 本地绘制，跨域封面自动降级）、A10 登录入口（`SiteSettings.adminUrl` + Go 契约再生 + 后台设置项 + 导航右侧）。海报用 Chromium 实拍验证：1080×1440、含封面与无封面两版、中文标点行首禁则。
- 批次 4 ✅ 2026-11-22：B1 搜索覆盖瞬间（列表页条目排除、详情页独立命中、类型徽标）、B2 评论表情（24 个 Unicode 表情、光标插入、Esc 与点击外部收起）。浏览器实拍：搜「显示器」只返回一条瞬间详情、徽标为「瞬间」；表情插入后自动收起、焦点回到正文。
- 批次 5 ✅ 2026-11-23：B5 搜索推送。新增 `internal/searchsubmit`（三通道、RS256 JWT、代理、白名单、10 秒超时）、迁移 v14（`search_submissions` 与 `search_push_settings`）、发布工作器的"全部目标成功"钩子、后台「搜索推送」页与发布详情里的结果区。凭证从 `credentials/search` 读取，不进设置与日志。
- 批次 7（B3/B6 预留）✅ 2026-11-23：`PublicComment` 预留 `provider`/`subject`（契约、Go、站点白名单、注入测试），联系表单设计草案成文。不建表、不做 OAuth。
- 批次 6 ✅ 2026-11-23：C 适配。`legacy_stats`（迁移 v15）+ Go/Node 两侧 `Snapshot` 相加 + `sedge content import-stats`（默认 dry-run、`--apply`、`--clear`）；导入器支持四类内容（清单输出 `kind`，Go 与 TS 两版同步）；`tools/preflight/media-recheck.mjs` 输出 `url → status → 建议动作`。顺带给搜索推送加了发布对账扫描（见上）。

## 5. 测试与验证

| 层 | 命令/方式 | 覆盖 |
| --- | --- | --- |
| 类型与单测 | `npm run check`、`npm test` | heat 表驱动、面包屑结构、分享 URL 编码、海报降级 |
| 主题 | `npm run theme -- check themes/dream`、`npm run check:themes` | 访客内容不得进 `set:html` |
| 站点构建 | `npm run build -w @sedge/site` | 真实产物里检查元信息、上下篇、JSON-LD |
| 搜索 | `tests/search-quality.test.ts` | Pagefind 中文命中率 |
| Go | `npm run verify:go`（改核心后） | searchsubmit、legacy_stats、导入命令 |
| 浏览器 | `npx playwright test` | 分享、海报、表情、登录入口 |
| 视觉 | 手机宽度 + 亮暗两套，对照现站截图 | A1/A2/A4 的密度与折行 |

提交前仍需 `npm run check:repository`、`npm run check:private`、`git diff --check`。

## 6. 风险

| 风险 | 处置 |
| --- | --- |
| Pagefind 无法分条索引瞬间 | spike 先行；不可行就接受整页命中，不为此引入服务端搜索 |
| 热度公式与旧站有隐藏项 | 已用 10 个样本验证；上线前再抽 3 篇核对 |
| 海报中文/跨域封面 | Canvas 失败降级为链接；封面走同源代理或纯色 |
| 搜索推送被引擎判垃圾 | 只推新增/变更 URL，不重复推全站；4xx 不重试 |
| 计数基线被重复计入 | `legacy_stats` 单独存，`Snapshot` 相加；重建与恢复不重复写 |
| 新增主题选项破坏旧配置 | 全部给默认值，旧配置读取时补默认（已有机制） |

## 7. 已确认的决定（2026-11-22）

1. **A3 热度**：沿用 `views/10 + likes*2 + comments*3 + 24`，与现站逐位一致。
2. **A8 页脚统计**：接受构建期快照，不加公开统计接口。
3. **A10 登录入口**：导航右侧；`adminUrl` 作为站点配置项，后台填写后随构建发布生效。
4. **B3 / B6**：只预留契约字段与数据模型草案，本轮不实现（见 §2 末）。
5. **B5 推送**：按现站三条通道做全（百度 + 必应/IndexNow + Google 含代理）；Google 默认关闭并标注收录不保证。

## 8. 交付物

- 代码：按批次的主题/SDK/核心改动 + 对应测试
- 文档：更新 `docs/theme-development.md`（新选项）、`docs/migration.md`（导入 stats 与四类内容）、`docs/deployment.md`（推送配置）
- 证据：每批的构建产物截图、热度对照表、搜索命中率报告
- `CHANGELOG.md` 记录一批一条，注明验证范围与未验证项
