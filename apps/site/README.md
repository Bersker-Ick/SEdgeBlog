# 静态阅读站点

站点只读取冻结的 `ContentBundle`，构建后无需核心在线即可阅读正文、目录、公式和公开留言快照。新互动通过设置中的 `apiUrl` 请求核心。

```sh
SEDGE_BUNDLE_PATH=/absolute/path/bundle.json npm run build -w @sedge/site
npm run preview -w @sedge/site
npm run check -w @sedge/site
```

`SEDGE_OUTPUT_DIR` 可指定绝对输出目录，默认 `apps/site/dist`。不设置内容包时生成空站点；不会加载测试样例或迁移资料。指定文件不存在或内容无效时构建失败。发布器必须始终提供冻结内容包。

构建先运行 Astro，再由 Pagefind 索引同一输出目录。`npm run dev -w @sedge/site` 用于页面开发；验证搜索时使用构建后的预览。KaTeX 样式及字体随产物本地交付，版本与共享渲染器保持一致。

旧 `/page/2` 与 `/index/page/2` 均生成静态入口。文章正文的旧锚点保存为数据属性，前台脚本识别后定位，不把任意原始 ID 放回全局 DOM。禁用 JavaScript 时，外部旧锚点不能自动定位；当前页面目录和正文中已改写的内部锚点仍可使用。

留言发送前保存访客身份、操作 ID 和完整请求。结果未知时锁住原字段，刷新及重试仍使用同一次操作；已确认收到的留言保留最近一次审核回执。没有本地存储能力时不发送无法恢复身份的评论。API 暂不可用时保留静态快照与本地草稿，并提供重新连接入口。

图片保留原 URL，通过 `no-referrer` 请求以兼容所配置图床的来源规则。原资源已失效的 URL 不会被替换为假图片。所有评论正文均以文本插入，邮箱及访客令牌不会加入静态包。
