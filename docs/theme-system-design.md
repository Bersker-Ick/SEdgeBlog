# SEdgeBlog 主题系统设计

本文保留主题系统的原始设计依据。首版现已实现；实际命令和接口以 [主题开发](theme-development.md)、[构建器部署](theme-builder.md) 和 [实施契约](theme-implementation-contract.md) 为准。验证结果见 [主题验收记录](evidence/theme-system-2026-09-05.md)。

## 1. 设计结论

采用 **原生 Astro 主题包 + 稳定主题 SDK + 构建期切换**。

站长通过后台安装、选择、配置、预览和发布主题；开发者在独立主题项目中编写 Astro 模板、CSS 与浏览器交互，无需修改或派生整套博客系统。发布后仍是可独立访问的静态网站，切换主题不增加线上渲染服务。

首版应支持完整页面结构替换，包括横向或侧栏导航、首页排版、文章布局、归档和页脚；同时支持只调配色、字体、内容宽度的轻量使用方式。后台管理界面自身不纳入本轮换肤范围。

当前外观提取为内置 `sedge.paper` 主题，另做一个结构明显不同的主题验证接口，例如侧栏导航、窄栏阅读的 `sedge.column`。两个主题都必须使用同一套公开 SDK，避免内置主题依赖私有能力。

```mermaid
flowchart LR
  C[核心：内容、路由、正文渲染、互动协议] --> M[稳定页面模型]
  T[主题包：模板、样式、资源] --> B[隔离静态构建]
  M --> B
  S[冻结的主题配置] --> B
  B --> A[完整静态产物]
  A --> CF[Cloudflare Pages]
  A --> EO[EdgeOne]
```

## 2. 核心与主题的边界

| 系统核心负责 | 主题负责 |
| --- | --- |
| 内容存储、修订、可见性与发布选择 | 首页、文章、独立页、列表、归档等页面结构 |
| 永久链接、分页、分类标签路径、重定向 | 导航、侧栏、页脚与组件排版 |
| Markdown/HTML 清洗、公式、高亮 | 正文排版、颜色、字体、间距和响应式布局 |
| 评论、点赞、阅读量协议与离线快照 | 互动区的摆放及受支持的外观定制 |
| 搜索索引、RSS、站点地图、SEO 元数据 | 搜索结果展示与主题静态资源 |
| 构建、双目标发布、撤回、备份和恢复 | 配置项、默认值、截图与开发说明 |

主题不能修改内容数据库、永久链接算法或发布状态，也不能把清洗后的正文换成另一套未经约束的 Markdown 渲染结果。已有内容在更换主题后保持路径、内容 ID 和互动归属不变。

站点名称、作者、域名、导航、页脚文案、每页数量保留为通用设置。主题只保存外观配置；每页数量会改变路由集合，因此不交给主题私自决定。当前 `settings.accent` 首次迁移为 Paper 的强调色配置。

首版不提供任意服务器插件、主题自建数据库表、运行时自注册路由或多级主题继承。轻量派生使用起步模板和 SDK 组件组合；不需要维护主题之间的隐式继承链。主题专属文章字段和自定义页面类型留到后续版本。

## 3. 主题包格式

开发目录示例：

```text
my-theme/
├── theme.json
├── settings.schema.json
├── src/
│   ├── theme.ts
│   ├── layouts/Layout.astro
│   ├── pages/Home.astro
│   ├── pages/Article.astro
│   ├── pages/Page.astro
│   ├── pages/Listing.astro
│   ├── pages/Archive.astro
│   ├── pages/Taxonomy.astro
│   ├── pages/Search.astro
│   ├── pages/Guestbook.astro
│   ├── pages/NotFound.astro
│   ├── components/
│   └── styles/theme.css
├── public/
├── screenshot.png
├── LICENSE
└── README.md
```

`theme.json` 示例：

```json
{
  "schemaVersion": 1,
  "id": "example.my-theme",
  "name": "我的主题",
  "version": "1.0.0",
  "themeApi": "^1.0.0",
  "runtimeProfile": "astro-static-v1",
  "entry": "./src/theme.ts",
  "settings": "./settings.schema.json",
  "settingsSchemaVersion": 1,
  "screenshot": "./screenshot.png",
  "license": "MIT"
}
```

分发格式为 `.sedge-theme.zip`，包含自足的模板、资源、清单及许可证，不包含 `node_modules`、密钥、安装脚本或宿主配置。打包工具生成文件清单；服务端重新校验并计算 SHA-256，按包摘要不可变保存。同一主题 ID 和版本不能被另一份不同摘要的包覆盖，修正需要发布新版本。

`themeApi` 表达 SDK 兼容范围，`runtimeProfile` 表达宿主允许的构建能力。每次发布还须锁定实际 SDK、Astro、正文渲染器和依赖锁文件对应的构建环境摘要；仅有 semver 范围不足以保证重建。

首版使用宿主预置的 Astro 和 SDK。主题不能通过上传包触发服务器 `npm install`、Vite 配置、Astro integration 或安装钩子。其他浏览器依赖在开发者打包阶段准备；需要额外构建依赖或框架集成时，必须由维护者加入新的受支持构建环境。首版不承诺任意 npm 主题直接安装可用。

## 4. 主题 SDK 与模板接口

新增 `@sedge/theme-sdk`，对外提供三类能力：

- **只读页面模型与类型**：站点信息、已选内容、路由链接、分页、分类标签、正文 HTML 和公开互动快照。主题不导入服务器模块或读取数据库。
- **Astro 组件**：`Prose`、`PostList`、`Interactions`、`LikeButton`、`Comments`、`Search`、`Pagination`、`ColorModeToggle`、`Navigation`、`Collection`、`Aggregates`、`ContentExtras`、`Subscription`、`MusicPlayer`、`SafeLink`、`CategoryTree`、`ShareBar`、`ShareCode`、`Metrics`、`Breadcrumb`、`Enhancements`，提供插槽、CSS 变量和文档化的样式入口。`<head>`、meta 与 JSON-LD 由宿主生成，因此没有 `SiteHead`：主题只输出可见结构，不在模板里拼这些标签。
- **浏览器控制器**：搜索、颜色模式和可靠互动的状态及操作接口。默认互动组件复用控制器；首版先稳定默认组件的插槽和样式接口，自定义互动视图的完整公共控制器 API 后续单独版本化。

主题入口静态导出 `Layout` 与九个页面模板：`Home`、`Article`、`Page`、`Listing`、`Archive`、`Taxonomy`、`Search`、`Guestbook`、`NotFound`。所有槽位必须可解析；起步模板可明确引用 SDK 提供的默认模板，作者只替换需要的部分。缺失模板在检查阶段报告，不到发布时静默替换页面。

核心统一生成 `PageModel`，用 `kind` 区分页面类型，例如文章页携带 `content`、`bodyHtml`、目录和前后文章链接，列表页携带 `items` 与分页链接。`PageModel` 是主题专用的稳定投影，不能直接把不断演变的内部数据库对象暴露出去。HTML 必须来自共享渲染器，链接必须来自核心路由计算。

文章模板的拟议使用方式：

```astro
---
import { Prose, Comments, LikeButton } from '@sedge/theme-sdk/components';
import type { ArticlePageModel } from '@sedge/theme-sdk';
interface Props { page: ArticlePageModel }
const { page } = Astro.props;
---
<article class="article">
  <header><h1>{page.content.title}</h1></header>
  <Prose html={page.bodyHtml} />
  <LikeButton subject={page.interactions} />
  {page.content.commentEnabled && <Comments subject={page.interactions} />}
</article>
```

宿主负责 `<html>`、`<head>`、统一 SEO 和必要资源，在 `<body>` 中组合主题 `Layout` 与页面模板。主题 `Layout` 自由排列导航、侧栏、主体插槽及页脚。需要额外 head 内容时使用受支持的扩展槽，不重新生成 canonical、RSS 或搜索索引标记。最终产物检查重复元信息、缺失正文索引标记和关键功能入口。

`Prose` 提供与 KaTeX、高亮及 HTML 清洗规则一致的基础样式，主题可调整视觉 token。互动组件内部选择器归 SDK 所有，主题通过插槽与变量定制，不要求主题复制当前 `data-*` DOM 结构。系统中现有浅色/深色“theme”概念改称 `colorMode`，与主题包身份区分。

实现上由宿主在构建开始时生成选中主题的静态导入模块，并通过 Astro integration 配置别名。这个接入方案基于 Astro 的构建配置接口；动态组件标签不能直接使用 `client:*` 水合指令，后续若引入框架组件，需要在明确支持的集成环境中静态导入。[Astro integration 接口](https://docs.astro.build/en/reference/integrations-reference/)、[动态组件限制](https://docs.astro.build/en/reference/astro-syntax/#dynamic-tags)。

## 5. 配置、开发与打包体验

配置采用经过限制的 JSON Schema，后台读取 schema 自动生成表单。支持颜色、短文本、开关、枚举、数值范围、分组和媒体选择；使用 `x-ui` 提示选择器样式。不执行主题提供的表单 JavaScript，不接受任意 HTML 或未声明字段。

服务端负责默认值、长度、范围和 URL 校验。例如 `accent` 为颜色，`readingWidth` 为有上下限的数值，`showToc` 为开关。主题配置只容纳允许输出到静态站的公开值，上传或分析服务的密钥继续由服务器配置管理。

每个已安装包可保留自己的配置草稿与修订。切走再切回时恢复该包上次保存的配置。升级版本时新建配置草稿；同名、同类型且校验通过的字段可复制，其余字段采用新默认值并展示差异，不能执行包内迁移脚本或修改旧配置记录。

拟议命令：

```sh
npm create sedge-theme@latest my-theme
cd my-theme
npm run dev
npm run check
npm run pack
```

起步项目自带所有模板、SDK 示例、移动端基础样式和明确标记的开发样例。也可读取用户显式导出的本地内容包调试；样例与真实站点数据均不得进入分发包。`dev` 使用与生产一致的页面模型和渲染器，支持模板热更新、配置调整和页面类型切换。

`check` 检查清单、接口兼容、模板完整性、配置 schema、资源路径和静态产物；`pack` 生成可上传归档。配套文档提供模板字段表、组件插槽、CSS token、完整示例和升级说明。SDK 的 API minor 只做向后兼容扩展，破坏性变更提升 major，并在安装和构建前校验支持范围。

## 6. 后台操作流程

新增“外观 → 主题”，包含已安装主题、截图、名称、版本、配置入口和升级提示。主要流程为：

1. **安装主题**：上传归档，校验包格式、兼容性与来源信任后进入可选列表。
2. **选择并配置**：保存外观草稿；页面明确提示尚未发布到网站。
3. **预览网站**：冻结本次内容与配置，异步构建可导航的整站预览，检查首页、文章、归档、搜索和移动布局。
4. **发布到网站**：确认预览对应的版本，生成发布任务；后台分别显示两个目标的发布状态。
5. **恢复此主题配置**：从历史记录选择包版本与配置，以当前允许发布的内容重新构建。

一次发布采用一个主题。保存配置、选择主题和构建成功都不等于线上生效；Cloudflare 与 EdgeOne 成功切换后分别更新各自的当前主题。部分发布成功时显示具体目标差异，沿用现有的顺序屏障及未知结果核对机制。

“正文预览”继续用于编辑器快速检查排版；“网站预览”使用实际主题、实际路由及同一条构建管线，不能另外维护一套近似 CSS。整站预览输入包含明确选择的内容修订；外观单独发布默认沿用当前发布内容，不自动带上所有文章草稿。

预览需鉴权，不能把私有稿放到公开测试域名并只加 `noindex`。允许主题 JavaScript 的预览部署在独立来源，通过只读、短期的预览会话访问，不能取得后台 cookie 或写权限。每份预览通过独立来源或绑定预览版本的会话从站点根路径服务，确保 `/archives`、搜索索引和主题资源不因路径前缀失效；`noindex` 仅作补充。

预览中的评论提交、点赞等写操作禁用，提供快照或只读展示；完整互动验证在隔离测试站执行。预览与发布清单须锁定同一输入指纹；预览后若修改内容选择或外观，旧预览标记过期，发布必须使用原预览的冻结输入或重新预览，不能混用新草稿与旧预览。

## 7. 发布快照、升级与回退

新版 `ContentBundle` 升为 `schemaVersion: 2`，增加主题引用：

```ts
interface ThemeSnapshot {
  id: string;
  version: string;
  packageDigest: string;
  themeApiVersion: string;
  settingsSchemaVersion: number;
  configRevision: number;
  options: Record<string, unknown>; // 仅允许通过 schema 校验的公开配置
  runtimeDigest: string; // 锁定实际构建环境
}
```

发布事务同时冻结内容修订、通用设置、主题包摘要和配置修订。持久任务执行时只读取这些冻结引用，不能重新读取“当前选中主题”。包摘要和构建环境引用同时进入内部 manifest；校验完成后，同一份静态产物发往两个目标。

主题配置保存使用版本号作乐观锁，防止两个后台窗口互相覆盖。构建失败、包损坏或兼容性不符时，保留现有线上产物并报告可恢复原因，不自动换回其他主题发布。

回退区分两种操作：

- **恢复主题配置**：取历史包与配置，配合当前允许发布的内容和当前公开评论快照重新构建，不复活旧文章或已隐藏评论。
- **回滚内容发布**：保留当前主题，沿用系统现有内容回滚与可见性规则。

直接复用历史整站产物须额外通过撤回和内容可见性检查；不能把“主题回退”实现成无条件重新部署历史目录。旧主题资源按发布引用保留，便于浏览器中已打开的旧页面继续读取依赖。

主题资源统一放在 `/_themes/<packageDigest>/`，编译资源继续使用 Astro 的内容摘要路径。迁移时先检查现有内容是否占用新增保留路径，有冲突则明确处理，不能静默改变文章地址。

## 8. 安装信任与构建隔离

Astro 主题会在构建时执行代码，清单合法、摘要一致不代表代码可信。首版支持维护者信任的主题包；来源信任需要安装流程明确记录，不把格式检查当作代码安全认证。公开市场和自动安装远程仓库不属于首版。

上传后先隔离保存，再做不执行入口代码的归档检查：路径穿越、绝对路径、符号链接、大小写冲突、重复文件、文件总数、展开大小、压缩比和资源类型。后台截图只展示受校验的栅格图片；主题配置不直接拼入 HTML。

实际构建从核心进程分离到专用 runner：

- 非 root、只读构建环境，仅读取本次主题包、构建依赖和选中的内容快照；预览中包含私有稿时同样按私有任务隔离。
- 仅临时目录和产物目录可写，不挂载数据库、后台会话、OSS/云厂商凭据、其他任务目录或 Docker socket。
- 默认禁止出网，提前准备依赖；设置时间、CPU、内存、进程数和磁盘限额。
- 产物先检查路径、大小、必要文件及路由清单，再由具备云凭据的发布进程接收和上传。

核心通过受限任务协议提交构建，不获得任意宿主命令执行权。主题浏览器脚本仍会在公开站点执行，因此来源信任不能仅靠构建隔离替代；预览应单独隔离后台身份。本地 `dev` 是开发者主动运行可信代码的环境，不宣称它提供上述隔离。

删除主题前检查当前目标、待执行任务、预览和保留发布的引用；“卸载”先停止供新发布选择，不立即删除仍被引用的包。完整备份包含保留发布所需的主题包、配置、schema、构建环境锁定信息及恢复方式。独立构建环境须可从保留的镜像归档或受控镜像仓库取得；仅记录一个以后可能失效的镜像标签不算可恢复。

## 9. 当前代码的改造位置

| 当前位置 | 拟议改造 |
| --- | --- |
| [统一契约](../packages/contracts/src/index.ts) | 增加主题清单、配置、发布快照与 bundle v2；契约仍统一放在此包 |
| [路由与内容读取](../apps/site/src/lib/content.ts) | 保留路径计算，将输出适配为稳定 `PageModel` |
| [页面入口](../apps/site/src/pages/[...path].astro) 与 [404](../apps/site/src/pages/404.astro) | 改成薄分发层，按页面模型调用选中主题 |
| [基础布局](../apps/site/src/layouts/Layout.astro) | 提取宿主文档框架和 Paper 布局，分离公共行为与主题样式 |
| [互动脚本](../packages/theme-sdk/src/scripts/interactions.ts) | 已移入 SDK 默认组件内部，解除主题对原有选择器的依赖 |
| [构建器](../packages/publisher/src/build.ts) | 按冻结摘要装配主题与静态导入模块，接入隔离 runner |
| [发布与回滚](../apps/server/src/content.ts) | 冻结主题快照，区分内容回滚与主题恢复 |
| [编辑器预览](../apps/admin/src/components/Preview.vue) | 保留正文预览，新增独立的整站主题预览流程 |
| [视觉规范](../DESIGN.md) | 将 Paper 专属视觉移入主题规范，根规范保留通用可用性与产品约束 |

新增目录建议为 `packages/theme-sdk/`、`packages/theme-tools/`、`themes/paper/`、`themes/column/`；服务器增加主题仓库、配置修订和预览任务模块。主题仓库中的源码包存入受控数据目录，不允许主题直接修改宿主 `apps/site`。

旧版本迁移保持原有 release JSON、摘要和产物不变。为 v1 发布建立独立的 legacy 主题/构建环境映射；能复用且未撤回的产物按旧流程处理，重建则使用明确保留的旧环境。缺少旧环境时报告无法精确重建，不用当前主题伪装成历史还原。新发布统一写 v2。

## 10. 实施顺序与完成标准

1. **抽离接口和内置主题**：冻结页面模型、模板和 SDK v1；提取 Paper，实现 Column，保持现有路由、正文与互动行为。
2. **开发工具与安全构建基础**：提供起步项目、热更新、检查和打包工具，建立不可变主题仓库、兼容检查及隔离 runner。
3. **站长使用流程**：实现主题安装、配置草稿、鉴权整站预览、冻结发布、每目标状态与主题恢复。
4. **迁移与恢复验收**：完成旧包兼容、引用清理、主题升级、备份恢复及完整开发说明。

首版完成应以实际行为判断：

- 新开发者可以从起步项目做出自定义主题并安装到另一套 SEdgeBlog，不编辑核心源码。
- 站长仅通过后台完成换主题、修改配置、预览和发布；切换后文章路径、ID、评论及永久链接不变。
- 两套结构不同的主题覆盖所有页面类型、手机/桌面阅读、键盘使用、公式、代码、搜索和互动故障恢复。
- 核心关闭后，两套主题已发布的正文、导航和必要资源仍可读取；禁 JS 可读正文，搜索及互动按其依赖提供明确状态。
- 预览后修改配置、双窗口保存、主题构建失败、双目标部分失败和未知结果都不会发布错误组合或误报整体成功。
- 主题恢复不复活撤回内容；含主题的备份在干净环境恢复后可重建；损坏或缺失的包产生明确失败。
- 归档恶意路径及构建越界测试不能访问核心凭据；私有预览无法被匿名访问，不能调用后台或公开互动写接口。

首版的价值是让站长真正可换、开发者真正可独立开发，并保留当前系统的发布可靠性。主题市场、自动更新、跨框架主题和服务器插件可在 SDK 稳定后另行设计。
