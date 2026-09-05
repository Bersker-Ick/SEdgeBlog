# 共享正文渲染

```ts
const { html, toc, text, warnings } = await renderContent('markdown', body);
```

`format` 为 `markdown` 或 `html`；返回相同的 HTML、目录、纯文本与兼容性提示，供管理预览和静态构建共用。

Markdown 使用 GFM 和数学语法，旧 HTML 保留受支持的结构。先净化不可信 HTML，再由受信任的 KaTeX 和 Shiki 生成排版与高亮；禁止 KaTeX 的可信 HTML 命令。事件、脚本和内联样式不能通过正文注入。表格、折叠内容、图片、音视频、上下标、下划线与标记保留。移除元素、替换内联样式和未知代码语言写入 `warnings`，调用方应在迁移报告或预览详情中保留提示。

标题生成唯一的 `content-` ID。旧 ID 仅保存在 `data-legacy-id`，避免 DOM 属性覆盖；正文内锚点在构建时改写，外部旧锚点由前台增强脚本定位。`dos` 代码语言兼容为 Shiki 的 `bat`。

前台应使用与 `rehype-katex` 解析依赖一致的 KaTeX CSS 和字体，当前锁定 `0.16.47`。这些资产由前台打包，渲染器不请求远程公式服务。
