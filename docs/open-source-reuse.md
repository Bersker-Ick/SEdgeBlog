# 开源组件复用方案

更新：2026-09-06。用户明确允许按需要采用合适的开源方案与代码。选择以当前单站点、Markdown 写作、静态阅读独立和自托管核心为依据。

## 已用于开发准备

| 组件                                                        | 锁定版本／许可 | 实际用途                                                  |
| ----------------------------------------------------------- | -------------- | --------------------------------------------------------- |
| [ali-oss](https://github.com/ali-sdk/ali-oss)               | 6.23.0，MIT    | 官方 OSS SDK；已完成上传、读回、CDN 原图和 WebP、清理测试 |
| [gray-matter](https://github.com/jonschlinkert/gray-matter) | 4.0.3，MIT     | 读取 Markdown frontmatter，导出器异常单独兼容并留痕       |
| [parse5](https://github.com/inikulin/parse5)                | 8.0.1，MIT     | 解析 HTML 正文结构和公开页面元数据；不执行文章脚本        |

版本锁定在 `tools/preflight/package-lock.json`。准备工具的依赖不自动成为全部生产依赖。

## 已集成的组件

| 能力                | 优先方案                                                                                                                              | 接入要求                                                                                 |
| ------------------- | ------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------- |
| Markdown 编辑       | [CodeMirror 6](https://github.com/codemirror/dev/blob/main/README.md) 的模块化编辑器                                                  | Vue 包装编辑区，补文章保存、工具栏、媒体选择与快捷键；中文输入法、长文和手机编辑必须实测 |
| Markdown／HTML 解析 | [unified](https://unifiedjs.com/)＋remark／rehype                                                                                     | Markdown 支持 GFM；旧 HTML 独立解析后汇入共享渲染流程；不把导入正文作为 MDX 执行         |
| HTML 清理           | [rehype-sanitize](https://github.com/rehypejs/rehype-sanitize)                                                                        | 按实际正文扩展有限标签／属性，保留折叠、标记、图注等必要语义；危险节点和未知块有处理结果 |
| 公式                | [remark-math＋rehype-katex](https://github.com/remarkjs/remark-math) 与 [KaTeX](https://katex.org/docs/node)                          | 构建期产生 HTML／MathML，CSS 与字体随静态资源交付；预览用同版规则，禁用信任任意命令      |
| 代码高亮            | [Shiki](https://shiki.style/guide/)                                                                                                   | 构建期高亮 Markdown 和旧 HTML 的代码，原始代码文本独立保留供复制；按需加载语言           |
| 静态搜索            | [Pagefind](https://pagefind.app/docs/)                                                                                                | 对最终发布正文建立索引，界面按新设计实现，验收中文与英文技术词混搜                       |
| OSS 上传            | [ali-oss](https://github.com/ali-sdk/ali-oss)                                                                                         | 后端持有凭据，UUID 对象键、明确新上传前缀、公开域名与后缀映射；浏览器不持有长期 AK       |
| COS 素材存储        | [cos-nodejs-sdk-v5](https://github.com/tencentyun/cos-nodejs-sdk-v5) 3.0.0，ISC                                                       | 使用独立媒体策略凭据、分片回执、防覆盖与归属核对；不复用 EO 临时部署令牌                 |
| S3 素材存储         | [@aws-sdk/client-s3](https://github.com/aws/aws-sdk-js-v3/tree/main/clients/client-s3) 3.1127.0，Apache-2.0                           | AWS SDK v3 分片、条件完成写入与完整摘要核对；兼容服务须通过能力探针                      |
| S3 HTTPS 传输       | [@smithy/node-http-handler](https://github.com/smithy-lang/smithy-typescript/tree/main/packages/node-http-handler) 4.12.1，Apache-2.0 | 注入校验 DNS 的 HTTPS agent，控制连接/请求超时并保留 TLS 校验                            |

上表组件已集成，准确依赖树由根 `package-lock.json` 固定。KaTeX 选用 `0.16.47`，与 `rehype-katex 7` 的渲染依赖一致；管理端和静态站共用同版 CSS/字体，避免使用准备阶段看到的 `0.18.5` 造成不匹配。其余主要组件包括 `@codemirror/view 6.43.11`、`@codemirror/lang-markdown 6.5.2`、`unified 11.0.5`、`rehype-sanitize 6.0.0`、`shiki 4.4.3`。许可记录见根 `THIRD_PARTY_NOTICES.md`，不能凭顶层包许可推定作者文章和图片的许可。

CodeMirror 的 GitHub 开发仓库已标注迁移到作者的新托管地址；GitHub 的 archive 状态本身不代表 npm 组件停更。使用时依据作者入口与实际 npm 模块。ByteMD 也进行了查阅；目前不将其整套预览器定为前置依赖，编辑和发布需要共用项目自己的正文契约。

## 集成时需要验证的接口

正文渲染顺序建议为：解析不可信输入 → 白名单清理 → 可信代码高亮／公式渲染 → 链接、标题 ID 和媒体兼容处理 → HTML、目录与搜索正文。具体插件顺序要以回归样本验证。`rehype-sanitize` 官方文档说明，直接在 KaTeX 后使用默认清理规则会移除公式必需结构；也不能因此放开任意样式和脚本。[清理与公式示例](https://github.com/rehypejs/rehype-sanitize#example-math)

预览与正式构建共享正文处理规则，但静态文章不能在访客打开时请求预览 API。复杂富文本、百分号编码锚点、`details/summary`、`figure/img`、`mark`、长代码和公式分别保留样本。未支持内容必须报告，不能以“使用开源解析器”为由静默丢弃。

项目自行整合的部分是内容身份、修订选择、发布冻结、草稿隔离、评论事务、幂等回执、持久任务、双目标状态、撤回与恢复。可以借助数据库和调度库实现，但这些库不替项目定义业务语义。

每次引入组件记录版本、许可证、复用范围和修改。复制上游源文件时保留原版权声明；使用 npm 包时保留其许可文件与锁文件。原项目的软件许可、作者文章许可和图片素材权限分别处理。

多存储配置、独立凭据挂载和恢复方式见 [存储运维说明](storage-operations.md)。SDK 只提供云协议能力，策略权限、不可变绑定、能力回执、清理范围与最终公开 URL 校验由项目实现。
