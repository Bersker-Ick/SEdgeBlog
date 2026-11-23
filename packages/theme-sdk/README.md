# 主题 SDK 1.0

主题模板从 `@sedge/theme-sdk` 导入组件和公开类型；组件也可从 `@sedge/theme-sdk/components` 导入。模板只接收 `ThemePageModel`，不读取应用数据库、宿主内容模块或运行时环境变量。主题可自行决定布局、模板和样式；文档 head、路由集合、正文渲染与搜索索引由宿主负责。

```astro
---
import { Prose, Interactions } from '@sedge/theme-sdk';
import type { ThemePageModel } from '@sedge/theme-sdk';
const { page } = Astro.props as { page: ThemePageModel };
---

<article data-pagefind-body>
  <h1 data-pagefind-meta="title">{page.title}</h1>
  <Prose html={page.bodyHtml} />
  {page.interactions && <Interactions subject={page.interactions} />}
</article>
```

- `Prose`：展示宿主已消毒、已处理公式和代码高亮的 `html`，不要把未经处理的输入直接传入。这是 SDK 中唯一允许 `set:html` 的正文入口；`page.bodyHtml` 之外的任何值都不属于这一类。
- `Interactions`：传入 `page.interactions`，组合喜欢/阅读数与留言列表/表单。
- `LikeButton`：传入 `subject={page.interactions}`，可独立展示并更新喜欢、阅读数，支持可靠重试。
- `Comments`：同样传入 `subject`，可独立展示公开留言、分页和留言表单，不附带喜欢按钮。同页可组合 `LikeButton` 与 `Comments`；同一内容的每种组件放置一次。两者共享访客身份和每次页面浏览的记录请求，留言与喜欢仍使用各自的持久操作。访客字段一律用默认转义输出（`{comment.body}`），组件与主题模板都不得 `set:html` 留言字段。
- `Search`：完整搜索表单与结果容器；同页放置一次。使用宿主生成的 Pagefind 索引。
- `Pagination`：传入 `page.pagination`，输出页码、前后页链接。
- `PostList`：传入公开 `posts` 列表。
- `ColorModeToggle`：亮暗切换按钮；同页可多处放置并同步状态，亮暗偏好与所选主题包分开保存。
- `Enhancements`：宿主统一挂载一次，提供代码复制、图片查看、搜索和亮暗模式逻辑；主题无需重复挂载。
- `Metrics`：传入 `content`（`PublicContent`），按 `items` 顺序展示阅读、评论、喜欢与热度；不传 `items` 时四项全显示。`heat` 的公式与旧站一致（`views/10 + likes*2 + comments*3 + HEAT_BASE`），超过 100 时可用 `heatColor` 换强调色。
- `Breadcrumb`：传入 `items: [{label, href?}]`。给 `siteUrl` 且层级多于一层时同时输出 `BreadcrumbList` JSON-LD，不给则只渲染可见导航。
- `ShareBar`：四渠道（QQ、QQ 空间、微博、微信二维码）加复制链接，可选「生成海报」。`channels` 经 `normalizeShareChannels` 归一化，`poster={false}` 关闭海报；海报在浏览器端用 Canvas 绘制（1080×1440），封面跨域取不到时降级为纯色，中文标点不落在行首。
- `ShareCode`：只输出二维码，给需要自定义分享样式的主题用；`ShareBar` 已包含二维码，二者同页不要重复放置。
- `displayDate`、`taxonomyPath`：统一日期格式和分类标签路径生成。
- `SHARE_CHANNELS`、`SHARE_LABELS`、`shareHref(channel, {url, title})`：自己搭分享按钮时用它们拼地址，不要在各主题里重写一套编码规则。
- `renderPoster`、`posterBlob`、`posterFilename`、`wrapText`、`shortUrl`、`POSTER_WIDTH`/`POSTER_HEIGHT`：海报的绘制、下载与排版细节；`ShareBar` 已内置，需要自定义入口或尺寸时直接调用。
- `toSearchResult`、`searchStatus`、`contentTypeLabel`、`htmlToText`：把 Pagefind 命中归一成 `{href, title, typeLabel, excerpt}`，生成结果状态文案，并把高亮 HTML 转成纯文本。自建搜索界面时用这四个，避免各处重复处理锚点、跨域与转义。
- `COMMENT_EMOJIS`、`insertAtCursor`：评论表情面板的数据与插入逻辑——插入到光标处，有选区时替换选区，超出字段长度上限时整段放弃而不是截断。

共享组件样式由宿主加载 `@sedge/theme-sdk/styles.css`。主题的导航、内容编排、目录、页眉页脚等布局样式属于主题包。需要主题资源时使用 `${page.assetBase}文件名`，文件置于主题包 `public/` 中；不要假设某个固定主题目录名。

`page.preview` 为真时，宿主把互动 subject 标为只读。SDK 保留公开留言和计数快照，跳过整个互动初始化，不创建访客、不记录浏览、不拉取 API，也不提交留言或喜欢。主题必须原样传递 `page.interactions`，不能自行实现写请求来绕过只读边界。

正式页面先持久化访客令牌。留言提交前保存完整 operation 和原始字段，未知结果先查询回执，仅在明确不存在时发送同一 operation；喜欢使用原 operation 和 sequence 重试，避免把已成功的操作反转。浏览器存储不可用时禁止无法恢复的提交；已确认收到的留言不会再次发送。

验证命令：`npm run check -w @sedge/theme-sdk`；组件协议测试为 `tests/theme-sdk.test.ts`，站点集成测试为 `tests/theme-site.test.ts` 和 `tests/render-site.test.ts`；模板 XSS 扫描为 `node tools/check-theme-xss.mjs`，回归为 `tests/theme-xss-lint.test.ts`。独立主题的创建、打包及构建配置见[主题开发指南](../../docs/theme-development.md)与[主题构建服务](../../docs/theme-builder.md)。

## 分享、热度与面包屑

文章页的元信息行与分享区都用 SDK 组件拼装，主题只负责排布：

```astro
---
import {
  Breadcrumb,
  Metrics,
  ShareBar,
  displayDate,
} from '@sedge/theme-sdk';
import type { ThemePageModel } from '@sedge/theme-sdk';

const { page } = Astro.props as { page: ThemePageModel };
const content = page.content!;
const crumbs = [
  { label: '首页', href: '/' },
  { label: content.title },
];
---
<Breadcrumb items={crumbs} siteUrl={page.site.siteUrl} />
<Metrics content={content} />
<ShareBar
  url={page.canonical}
  title={content.title}
  site={page.site.title}
  cover={content.cover}
  date={displayDate(content.publishedAt)}
/>
```

不传 `items` 时 `Metrics` 按阅读、评论、喜欢、热度全显；不传 `channels` 时 `ShareBar` 给全部渠道。真实主题从配置里读这两项，并额外从 SDK 导入 `normalizeMetrics` 与 `normalizeShareChannels`：`normalizeMetrics(options.list.metrics)`、`normalizeShareChannels(options.article.shareChannels)`。两个函数都会过滤未知值并保持顺序，不要直接信任配置里的字符串。

三条约束：

- **同一内容只放一次分享。** `ShareBar` 已包含微信二维码与复制链接，再叠一个 `ShareCode` 会出现两个二维码；需要自定义样式时才用 `ShareCode` 单独出二维码。
- **热度不是独立计数器。** 它由阅读、喜欢、评论按固定公式算出（`views/10 + likes*2 + comments*3 + HEAT_BASE`），`views` 只是快照里的一个数。主题不要另存一份，否则与快照对不上。`HEAT_BASE` 是公式里的 24。
- **面包屑的 JSON-LD 只在给了 `siteUrl` 时输出。** 预览或本地构建没有正式域名时不要传，避免把 `localhost` 写进结构化数据。

列表页展示指标用 `PostList` 的 `metrics` 选项（数组，顺序即展示顺序），并受 `list.showMetrics` 总开关控制；不要在主题里自己遍历计数。

## 页面生命周期与扩展集合

主题的自定义浏览器增强使用 `registerPageMount((signal) => cleanup)`。回调在首次加载和每次局部导航后执行；把窗口级监听绑定到 `signal`，返回函数中清理定时器或观察器。宿主替换页面前发出 `sedge:unmount`，完成后发出 `sedge:mount`。SDK 的搜索、图片查看、目录、复制与互动已使用该周期。不要手动重复初始化 SDK 互动组件；同一浏览会话的相同公开资源只记录一次浏览。

目录链接可放在 `.desktop-toc`、`.mobile-toc` 或 `[data-toc]` 内，并指向 `.prose` 中具有 ID 的标题。SDK 随阅读位置同步 `data-active` 与 `aria-current="location"`，主题负责目录布局、强调样式和固定页眉需要的锚点偏移。正文与 `.sdk-photo-grid` 的图片支持键盘打开、左右切换和关闭后返回原图焦点，查看器控件样式由 SDK 提供。

横幅容器使用 `[data-carousel]`，每张横幅标记 `[data-slide]`。静态模板必须保留全部横幅可见且链接可达，不要预先给非首项添加 `hidden`。控件使用 `[data-slide-previous]`、`[data-slide-next]`、`[data-slide-count]`，可包在 `[data-carousel-controls]` 中，并在静态模板添加 `hidden`。SDK 挂载后初始化首张、按数量显隐控件，并设置 `data-carousel-ready`；空轮播不生成计数。视觉布局属于主题，卸载时 SDK 恢复静态显隐状态。

局部导航只接受同源公开 HTML、相同冻结发布及已经加载的可执行脚本；新脚本、不同发布、失败响应会触发整页导航。新样式加载完成后才替换正文。导航状态和旧锚点可前进、后退；音乐播放器位于替换区域之外，只在用户按播放后继续播放。持续播放依赖站点启用局部导航；整页导航、刷新、切换发布与关闭页面会停止播放。

`Collection` 根据 `page.collection` 展示友链、瞬间、相册或订阅动态；`ContentExtras` 展示作者、摘要、转载、照片与按内容设置启用的分享/支持入口。`Aggregates` 的 recent/random/popular/comments/stats/categories 栏目只读取冻结的公开数据。`page.contentReferences` 只含主题选项中引用的公开 UUID（最多100项），可用于横幅文章选择；缺失或撤回的引用不应生成假内容。

## 离线阅读

PWA 由宿主在公开构建时生成，主题不注册自己的 Service Worker。缓存按发布编号隔离，只允许产物清单中的同源公开文件；API、后台、预览、带查询参数的请求不缓存。导航优先访问网络，404不会回退到旧内容；检测到新发布会删除旧缓存。联网后可以刷新以取得新版本，预览不注册或写入持久缓存。

`/manifest.webmanifest`、`/sw.js` 与 `/pwa-precache.json` 由 `apps/site` 在 Astro 构建和 Pagefind 索引之后扫描产物目录写出，触发条件是 `settings.enhancements.pwa` 为真且不是预览构建；`release-version.json` 同理。`Layout.astro` 的 `<link rel="manifest">` 使用相同条件，主题既不引用也不生成这些路径，`public/` 中不得放置同名文件。`sw.js` 是平台保留产物名，主题构建产出它会以 `THEME_OUTPUT_RESERVED` 失败；`pwa` 启用时缺少 `manifest.webmanifest`、`sw.js` 或 `release-version.json` 会以 `THEME_OUTPUT_REQUIRED` 阻止发布，因此不会出现构建成功后线上静默 404 的情况。预缓存外壳有单文件 512 KiB、总量 2 MiB 的默认上限（可用 `SEDGE_PWA_PRECACHE_MAX_FILE_BYTES`、`SEDGE_PWA_PRECACHE_MAX_TOTAL_BYTES` 覆盖），超限直接构建失败。完整规则见 [主题开发指南](../../docs/theme-development.md)。

已断网的浏览器副本无法远程抹除。撤回后，在线导航查询发布版本并删除旧缓存；仍离线的设备可保留旧副本，直到恢复网络并重新导航或刷新。这是离线缓存的边界，不能把服务器撤回描述为已经删除所有读者设备上的内容。

## 语言与邮件订阅

内容语言支持独立 `lang`、`hreflang`、作者和语言版本切换；站点阅读界面保持中文。这不是整套英文界面的本地化，主题作者可依据 `page.site.locale` 自行提供界面文案。

`Navigation` 支持三级菜单；`CategoryTree` 展示父子分类，父分类列表包含后代分类的文章。`ShareBar` 与 `ShareCode` 都在构建期生成二维码，不请求第三方二维码服务。

`Subscription page={page}` 适合放在页脚，只在冻结快照包含 `subscription` 能力时展示。服务端仅为已启用且已配置的邮件功能发布此能力。读者提交后仍须通过邮件确认，确认后才接收通知。表单提交前在当前标签页会话存储中保存完整操作，未知结果保留原邮箱和操作编号供重试；预览不读取该记录也不发请求。该记录不进入静态产物。确认和退订使用核心提供的一次性链接页面。

扩展集合、分类父子聚合、PWA 与预览隔离验证见 `tests/extensions-site.test.ts`；挂载去重与订阅未知结果测试见 `tests/theme-sdk.test.ts`。
