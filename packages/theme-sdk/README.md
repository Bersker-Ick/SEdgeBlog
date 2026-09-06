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

- `Prose`：展示宿主已消毒、已处理公式和代码高亮的 `html`，不要把未经处理的输入直接传入。
- `Interactions`：传入 `page.interactions`，组合喜欢/阅读数与留言列表/表单。
- `LikeButton`：传入 `subject={page.interactions}`，可独立展示并更新喜欢、阅读数，支持可靠重试。
- `Comments`：同样传入 `subject`，可独立展示公开留言、分页和留言表单，不附带喜欢按钮。同页可组合 `LikeButton` 与 `Comments`；同一内容的每种组件放置一次。两者共享访客身份和每次页面浏览的记录请求，留言与喜欢仍使用各自的持久操作。
- `Search`：完整搜索表单与结果容器；同页放置一次。使用宿主生成的 Pagefind 索引。
- `Pagination`：传入 `page.pagination`，输出页码、前后页链接。
- `PostList`：传入公开 `posts` 列表。
- `ColorModeToggle`：亮暗切换按钮；亮暗偏好与所选主题包分开保存。
- `Enhancements`：宿主统一挂载一次，提供代码复制、图片查看、搜索和亮暗模式逻辑；主题无需重复挂载。
- `displayDate`、`taxonomyPath`：统一日期格式和分类标签路径生成。

共享组件样式由宿主加载 `@sedge/theme-sdk/styles.css`。主题的导航、内容编排、目录、页眉页脚等布局样式属于主题包。需要主题资源时使用 `${page.assetBase}文件名`，文件置于主题包 `public/` 中；不要假设某个固定主题目录名。

`page.preview` 为真时，宿主把互动 subject 标为只读。SDK 保留公开留言和计数快照，跳过整个互动初始化，不创建访客、不记录浏览、不拉取 API，也不提交留言或喜欢。主题必须原样传递 `page.interactions`，不能自行实现写请求来绕过只读边界。

正式页面先持久化访客令牌。留言提交前保存完整 operation 和原始字段，未知结果先查询回执，仅在明确不存在时发送同一 operation；喜欢使用原 operation 和 sequence 重试，避免把已成功的操作反转。浏览器存储不可用时禁止无法恢复的提交；已确认收到的留言不会再次发送。

验证命令：`npm run check -w @sedge/theme-sdk`；组件协议测试为 `tests/theme-sdk.test.ts`，站点集成测试为 `tests/theme-site.test.ts` 和 `tests/render-site.test.ts`。独立主题的创建、打包及构建配置见[主题开发指南](../../docs/theme-development.md)与[主题构建服务](../../docs/theme-builder.md)。
