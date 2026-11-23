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

正文使用 SDK 的 `Prose`；文章、分页与分类链接使用 `page` 提供的数据。元信息行、面包屑、分享区与分享海报也不是主题必须自己实现的部分：`Metrics`、`Breadcrumb`、`ShareBar` 已经覆盖阅读/评论/喜欢/热度、结构化面包屑、四渠道分享与 1080×1440 海报，主题只负责排布和样式覆盖。热度公式与旧站一致，别在主题里另算一份。

无需复制后台或数据库代码。页面字段、默认组件、CSS token、搜索与表情辅助函数和独立互动组件用法见 [SDK 开发说明](../packages/theme-sdk/README.md)。

图片、字体等静态资源放在 `public/`，通过 `page.assetBase` 访问。发布路径为 `/_themes/<packageDigest>/`。浏览器 JavaScript 和 CSS 放在 `src/` 中由 Astro 编译。主题包不提供自定义 Astro/Vite 配置、服务端插件或安装钩子。

### 访客留言只按纯文本输出

留言、点赞等访客提交的字段在公开快照和接口里都是**未经 HTML 转义的纯文本**。正文不同：文章 Markdown 已经过 `packages/render` 的 `rehype-sanitize` 清洗，可以交给 `Prose` 的 `set:html`；留言没有任何等价处理。

因此留言一律使用 Astro 的默认转义输出：

```astro
<p class="comment-body">{comment.body}</p>
```

不要写 `set:html={comment.body}`。`name`、`website`、`parentId`、回复对象名称以及任何从留言派生出来的片段同样如此。确实需要富文本时（例如自建留言渲染器），先用受控的 sanitizer 得到结果，再用 `set:html` 输出该结果，并在代码里说明清洗规则。

起步项目提供 `npm run check:xss` 做静态扫描，等价于 `node .sedge-toolchain/tools/check-theme-xss.mjs src`。它扫描 `.astro` 模板，凡是 `set:html` 的表达式涉及 `comment`、`visitor`、`reply`、`guestbook`、`message` 等访客标识（也包括从这些标识派生出的局部变量），都会以 `文件:行:列` 报错并返回非零退出码。SEdgeBlog 仓库内用 `node tools/check-theme-xss.mjs` 扫描内置主题与 SDK。该检查对任何主题目录生效，不区分内置或第三方。

### 离线访问依赖构建期生成

`manifest.webmanifest` 与 `sw.js` 不在主题源码里，也不需要主题生成。宿主在 `apps/site` 构建结束后扫描产物目录并写出这两个文件，同时写出 `pwa-precache.json`；`release-version.json` 同样由宿主产出。触发条件是站点设置 `enhancements.pwa` 为真，且不是预览构建。`Layout.astro` 只在同样的条件下输出 `<link rel="manifest">`，因此主题既不需要引用这两个路径，也不应在 `public/` 放同名文件。

主题侧只需要保证产物里不出现同名文件（`validateArtifactFiles` 会把 `sw.js` 等判为平台保留项）。若主题关闭或绕过了宿主的构建流程，`/manifest.webmanifest` 与 `/sw.js` 会 404，浏览器控制台出现注册失败；此时先确认站点是否启用了 PWA，而不是在主题里补这两个文件。预缓存有体积上限，文章页、媒体和搜索索引按需缓存，超限会让构建失败而不是静默降级。

### 支持内容集合

在 `theme.json` 的 `capabilities` 中声明已实现的集合能力：

```json
"capabilities": [
  "collection:links",
  "collection:moments",
  "collection:photos",
  "collection:feeds"
]
```

它们分别对应友链、瞬间、相册和订阅动态。集合仍由 `Page` 模板接收，不增加入口导出；根据 `page.collection` 分支渲染即可。可以复用 SDK 的 `Collection page={page}`，也可以按页面模型编写布局。使用宿主提供的分页和路径，不能假定集合始终位于默认路径。

仅声明能力不会生成集合界面。启用集合功能后，即使还没有内容，发布也会检查所选主题是否声明对应的 `collection:*`；缺少时需选择支持该集合的主题，保存配置、生成预览并发布。`capabilities` 最多 50 项；每项最多 80 字符，以小写字母开头，仅包含小写字母、数字、冒号或连字符。它是主题支持能力的声明，不会安装或启用插件。

## 配置与本地内容

`settings.schema.json` 是禁止额外字段的受限对象 schema。每个字段，包括数组的 `items`，都需要 `type`、`title` 和有效的 `default`。支持 `string`、`number`、`boolean`，以及递归的 `object`、`array`；后台按声明生成分组、嵌套表单和可添加、移除、上下排序的列表。

| 配置方式                | 用途                                               |
| ----------------------- | -------------------------------------------------- |
| `x-ui: text / textarea` | 单行或多行文本，类型为 `string`                    |
| `x-ui: color`           | 六位十六进制颜色，例如 `#236957`                   |
| `x-ui: media`           | 媒体地址输入及媒体库选择，类型为 `string`          |
| `x-ui: content`         | 内容选择器，保存内容 ID，类型为 `string`           |
| `enum`、`x-ui: select`  | 相同标量类型的非空选项列表；`select` 必须有 `enum` |
| `x-ui: range`           | 数值滑块及输入框，类型为 `number`                  |
| `x-group`               | 顶层字段的表单分组标题                             |
| `description`           | 字段填写说明                                       |

布尔字段默认显示开关；普通数值字段可用 `minimum`、`maximum` 限定范围。以下示例将横幅开关、引用内容和有序栏目放在同一对象中：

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
    "banner": {
      "type": "object",
      "title": "首页横幅",
      "default": {},
      "additionalProperties": false,
      "properties": {
        "enabled": {
          "type": "boolean",
          "title": "显示横幅",
          "default": true
        },
        "featured": {
          "type": "string",
          "title": "推荐内容",
          "default": "",
          "x-ui": "content",
          "x-visibleWhen": { "field": "enabled", "equals": true }
        },
        "sections": {
          "type": "array",
          "title": "横幅栏目",
          "default": [],
          "minItems": 0,
          "maxItems": 6,
          "items": {
            "type": "object",
            "title": "栏目",
            "default": {},
            "additionalProperties": false,
            "properties": {
              "title": {
                "type": "string",
                "title": "栏目名称",
                "default": "新栏目",
                "maxLength": 60
              },
              "content": {
                "type": "string",
                "title": "栏目内容",
                "default": "",
                "x-ui": "content"
              }
            }
          }
        }
      }
    }
  }
}
```

对象必须声明 `additionalProperties: false` 和 `properties`；缺省子字段按各自默认值补齐。数组必须声明完整的 `items` 定义，新增项目使用该定义的默认值。`required` 只能列出当前对象内已声明的字段；需要非空文本时用 `minLength`，不能只依赖 `required`。

`x-visibleWhen` 只接受 `{ "field": "同级字段名", "equals": 标量值 }`。引用必须是另一个同级 `string`、`number` 或 `boolean` 字段，且比较值类型一致；不支持跨层路径、表达式或自引用。隐藏只影响表单显示，已有值会保留并继续校验。主题模板也应根据开关决定是否展示相应内容。

内容选择器可按标题或路径搜索，保存 UUID 而非路径，也可以留空。选择草稿不会将它自动发布。构建时 `page.contentReferences` 只提供配置所引用、且进入本次公开内容快照的内容，最多 100 项；嵌套对象和数组中的引用同样有效。模板按 ID 查找并处理缺失情况，使用查到的公开内容路径生成链接，避免为未发布或撤回内容生成入口。

当前配置限制如下：

| 项目            | 限制                                                                                                |
| --------------- | --------------------------------------------------------------------------------------------------- |
| 字段定义总数    | 累计最多 200，包含嵌套字段和每个数组的 `items` 定义                                                 |
| schema 递归深度 | 最大 5；根对象从 0 起算，每次进入对象或数组 `items` 加 1，数组中的对象还会再进入其 `properties`     |
| 字段名          | 1–60 个字符，以英文字母开头，后续仅字母、数字或下划线；禁止 `constructor`、`prototype`、`__proto__` |
| 数组长度        | `minItems`、`maxItems` 为 0–100 的整数，默认允许 0–100 项                                           |
| 文本            | 最多 2000 字符，可用 `minLength`、`maxLength` 收紧                                                  |
| 数值            | 有限数值，默认范围为 −10⁹ 至 10⁹，可用上下限收紧                                                    |
| 枚举            | 1–30 个相同类型的标量值，每项都必须满足字段约束                                                     |
| 字段标题与说明  | `title` 非空且最多 100 字符；`description`、`x-group` 最多 300 字符                                 |
| 配置体积        | 输入与补齐默认值后的 JSON 均不得超过 128 KiB；发布快照另有最多 20000 个值节点的校验                 |

`pattern` 最多 120 字符，仅支持首尾锚定、字面前后缀、至多单个字符类和有界重复，例如 `^#[0-9a-fA-F]{6}$`；不接受任意正则表达式。优先使用控件、枚举、长度和数值范围。非空媒体配置仅允许不含账号密码的 HTTP(S) 地址，或不以 `//` 开头且不含反斜杠、换行的站内绝对路径。

### 升级时沿用配置

修改配置结构时更新清单的 `settingsSchemaVersion`，并为新分发包提升主题 `version`。后台在同一主题 ID 存在已安装的较旧版本时提供“沿用旧版配置”：选择来源后载入当前草稿，再检查、保存、生成预览并发布。

迁移按新 schema 递归保留仍合法的值，为新增字段补默认值，移除已删除字段；不再符合类型或范围的值恢复为新默认值。长度仍合法的数组逐项迁移，长度超限的数组整体恢复默认值。后台列出恢复默认值和移除的字段供检查。字段改名不会自动识别为同一字段，需要手动调整新草稿。

迁移不会覆盖旧版本已保存的配置，也不执行主题提供的迁移脚本。工具包导出的 `migrateThemeOptions(schema, previous)` 返回 `{ options, resetFields, removedFields }`，可用于自己的配置准备工具；保存和发布仍是独立步骤。

### 使用本地内容

在主题根目录添加 `theme-options.json` 即可试用配置。开发工具默认提供覆盖首页分页、文章、独立页、分类标签、归档、搜索与留言的本地样例。要用自己的内容调试，将显式导出的内容包放到 `theme-content.json`。开发预览使用只读互动和公开快照，不向配置中的原站 API 提交评论或点赞。

枚举可用 `x-enumLabels` 提供与 `enum` 逐项对应的显示名称（每项不超过 100 字符）；例如内部值 `recent` 对应“最近文章”。后台显示名称，保存时仍使用原值。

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
