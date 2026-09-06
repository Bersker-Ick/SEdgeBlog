# 开发主题

主题是独立的 Astro 模板项目。你可以替换页面结构、导航、样式和浏览器交互；正文渲染、永久链接、SEO、搜索索引和互动协议由宿主与 SDK 提供。

## 创建项目

已有 SEdgeBlog 源码和依赖时，在仓库根目录运行：

```sh
npm run create-theme -- ../my-theme
cd ../my-theme
npm install
npm run dev
```

开发站默认位于 `http://127.0.0.1:4321`。另选端口可运行 `npm run dev -- --port 4385`。模板与样式由 Astro 自动更新；保存 `theme-options.json`、`theme-content.json` 或 `theme.json` 后，开发站自动重载。

也可以分发自足的本地起步包，让开发者不必保留博客仓库：

```sh
# 维护者在 SEdgeBlog 仓库生成起步包
npm run theme:bootstrap -- .local/exports/sedge-theme-starter.tgz

# 开发者在自己的工作目录解压并运行
tar -xzf sedge-theme-starter.tgz
cd my-theme
npm install
npm run dev
```

起步包包含 `.sedge-toolchain/` 中的宿主、SDK 和工具源码，以及明确版本的开发依赖清单。第一次 `npm install` 生成该独立项目的锁文件，之后使用 `npm ci` 恢复依赖。需要 Node.js 24.16 或更高的 24.x 版本。

本地 `dev`、`check` 和 `pack` 会执行你编写的主题代码，适用于你信任的源码。上传到后台的主题由专用隔离 runner 构建，见[构建服务部署](theme-builder.md)。

## 修改页面

起步项目从 Paper 复制模板。先修改 `theme.json` 中的主题 ID、名称、作者和版本，再编辑 `src/`。同一主题 ID 和版本不能被另一份不同内容的包覆盖，修改已分发版本后应提升版本号。

`src/theme.ts` 必须静态导出以下十个名称：

| 导出                                | 用途                                           |
| ----------------------------------- | ---------------------------------------------- |
| `Layout`                            | 导航、侧栏、主体插槽与页脚；不再创建 html/head |
| `Home`                              | 首页及后续分页                                 |
| `Article` / `Page`                  | 文章与独立页面                                 |
| `Listing`                           | 分类或标签下的内容列表                         |
| `Archive` / `Taxonomy`              | 归档和分类、标签目录                           |
| `Search` / `Guestbook` / `NotFound` | 搜索、留言和未找到页面                         |

每个模板接收 `{ page: ThemePageModel }`；Layout 通过默认插槽放置页面模板。模板可共用组件，入口仍需显式导出全部名称。示例：

```ts
export { default as Layout } from './Layout.astro';
export { default as Article, default as Page } from './Content.astro';
// 其余页面按起步项目的完整导出保留或替换。
```

正文使用 SDK 的 `Prose`；文章、分页与分类链接使用 `page` 提供的数据。无需复制后台或数据库代码。页面字段、默认组件、CSS token 和独立互动组件用法见 [SDK 开发说明](../packages/theme-sdk/README.md)。

图片、字体等静态资源放在 `public/`，通过 `page.assetBase` 访问。发布路径为 `/_themes/<packageDigest>/`。浏览器 JavaScript 和 CSS 放在 `src/` 中由 Astro 编译。主题包不提供自定义 Astro/Vite 配置、服务端插件或安装钩子。

## 配置与本地内容

`settings.schema.json` 是禁止额外字段的受限对象 schema。每个字段需要类型、标题和默认值；支持短文本、颜色、媒体 URL、开关、枚举和有上下限的数值。

```json
{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "accent": {
      "type": "string",
      "title": "强调色",
      "default": "#236957",
      "x-ui": "color"
    },
    "readingWidth": {
      "type": "number",
      "title": "正文宽度",
      "default": 760,
      "minimum": 600,
      "maximum": 880,
      "x-ui": "range"
    }
  }
}
```

配置最多 40 个字段，文本最多 2000 字符。`pattern` 仅支持首尾锚定、字面前后缀、至多单个字符类和有界重复，例如 `^#[0-9a-fA-F]{6}$`；不接受任意正则表达式。优先使用 `x-ui: color/media`、枚举、长度和数值范围。媒体配置仅允许 HTTP(S) 或站内绝对路径。

在主题根目录添加 `theme-options.json` 即可试用配置。开发工具默认提供覆盖首页分页、文章、独立页、分类标签、归档、搜索与留言的本地样例。要用自己的内容调试，将显式导出的内容包放到 `theme-content.json`。开发预览使用只读互动和公开快照，不向配置中的原站 API 提交评论或点赞。

## 检查与打包

```sh
npm run check
npm run pack
```

`check` 先检查包结构，再按同一页面模型、正文渲染器和宿主生成完整静态站，验证路由、SEO 与正文搜索标记。失败时修正命令给出的错误；构建诊断保存在 `.sedge/check.log`。

`pack` 会先完成上述检查，然后生成 `.sedge/<id>-<version>.sedge-theme.zip`。后台安装时上传此 ZIP，并确认你信任其来源。`.sedge-toolchain/`、`node_modules/`、开发样例、配置草稿、构建目录和开发用 `package.json` 不进入分发包。

包必须包含清单、入口、配置 schema 和非空许可证文件。可选截图为不超过 4 MiB、宽高不超过 4096 的 PNG、JPEG 或 WebP。归档限制为 24 MiB、展开 64 MiB、2000 项、单文件 8 MiB；源码与资源请使用简单、区分大小写的相对路径。

打包工具生成 `theme-files.json`。`packageDigest` 是**按路径排序的文件路径、长度与 SHA-256 清单的 SHA-256**，清单不包含自身。它不依赖 ZIP 的压缩方式或时间戳。服务器保留上传原件与摘要目录，重新验证二者的规范清单；不同摘要不能覆盖已有包。

开发环境和生产 builder 分别记录运行环境摘要。独立项目的依赖锁文件、Node.js 版本或平台改变后，开发环境摘要可能不同；安装主题时，生产发布会重新冻结它实际使用的 builder 环境。不要把本地开发产物当作已经通过服务器隔离构建的发布结果。
