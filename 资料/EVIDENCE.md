# 证据索引与未验证事项

核对日期：2026-09-05。网页工具有缓存和抓取时间差；本文不将抓取结果当作实时性能测试。

本版源文件以 GitHub 连接器返回的提交 `0241d2158201a02f58e50e6886f5a532d0383bd4` 为核对点。无法确认现站安装版本与此相同。

## 已读取来源

### W01 · 现站首页

来源：`https://www.sorkai.com/`

公开页面解析成功；包含文章入口、分页与搜索内容。不是浏览器截图。

### W02 · 图文教程样本

来源：`https://www.sorkai.com/archives/quartusall`

解析成功；多级标题、图片引用、文章尾部信息。

### W03 · 长代码与数字 URL 样本

来源：`https://www.sorkai.com/archives/250`

解析成功；长代码、图片、文章尾部信息。

### W04 · 项目说明与数字 URL 样本

来源：`https://www.sorkai.com/archives/228`

解析成功；代码、多种链接、文章尾部信息。

### R01 · 上游 MIT LICENSE

来源：`https://github.com/hcjike/halo-theme-dream2.0-plus/blob/0241d2158201a02f58e50e6886f5a532d0383bd4/LICENSE`

GitHub 连接器读取 LICENSE，保留作者和许可声明。

### R02 · 主题元数据与自定义模板

来源：`https://github.com/hcjike/halo-theme-dream2.0-plus/blob/0241d2158201a02f58e50e6886f5a532d0383bd4/theme.yaml`

读取成功；不能据此推断现站安装版本。

### R03 · 首页模板

来源：`https://github.com/hcjike/halo-theme-dream2.0-plus/blob/0241d2158201a02f58e50e6886f5a532d0383bd4/templates/index.html`

读取成功；Thymeleaf、列表、分页、轮播条件。

### R04 · 整体布局模板

来源：`https://github.com/hcjike/halo-theme-dream2.0-plus/blob/0241d2158201a02f58e50e6886f5a532d0383bd4/templates/common/layout.html`

读取成功；Halo Finder、主题配置、侧栏与脚本注入。

### R05 · 脚本加载模板

来源：`https://github.com/hcjike/halo-theme-dream2.0-plus/blob/0241d2158201a02f58e50e6886f5a532d0383bd4/templates/common/scripts.html`

读取成功；有条件脚本加载，不代表现站启用全部分支。

### R06 · 前端依赖清单

来源：`https://github.com/hcjike/halo-theme-dream2.0-plus/blob/0241d2158201a02f58e50e6886f5a532d0383bd4/package.json`

读取成功；构建与 PJAX 等依赖。

### D01 · 主题基础样式文档

来源：`https://www.hcjike.com/docs/halo-theme-dream2.0/theme/setting/basic_style`

官方设置文档；候选视觉能力。

### D02 · 主题文章设置文档

来源：`https://www.hcjike.com/docs/halo-theme-dream2.0/theme/setting/post`

官方设置文档；文章表现配置。

### D03 · 主题插件说明

来源：`https://www.hcjike.com/docs/halo-theme-dream2.0/theme/setting/plugins`

官方插件说明；插件能力不是现站启用清单。

### D04 · 主题版本与文档说明

来源：`https://www.hcjike.com/docs/halo-theme-dream2.0`

官方说明指出配置差异可能来自安装版本。

### D05 · Astro Markdown 文档

来源：`https://docs.astro.build/en/guides/markdown-content/`

当前文档读取成功；正文、标题 ID、处理器按安装版本适配。

### D06 · Pagefind 官方介绍

来源：`https://pagefind.app/`

静态搜索索引及 JS API。

### D07 · Pagefind 多语言说明

来源：`https://pagefind.app/docs/multilingual/`

读取成功；实际中文术语搜索仍需样本验收。

### D08 · Halo 备份与恢复

来源：`https://docs.halo.run/guide/use/backup`

官方文档；检查实际备份与附件范围，不推断所有外部媒体都会打包。

### D09 · MDN URI fragment 文档

来源：`https://developer.mozilla.org/en-US/docs/Web/URI/Reference/Fragment`

读取成功。fragment 由浏览器处理，不随请求发送给服务器；据此设计旧锚点保留策略，上线前仍须测试实际旧链接。

### D10 · OWASP SSRF 防护说明

来源：`https://cheatsheetseries.owasp.org/cheatsheets/Server_Side_Request_Forgery_Prevention_Cheat_Sheet.html`

读取成功。目标校验和重定向限制等用于指导媒体导入安全设计；不是发现现站存在漏洞，也不是已经执行的安全扫描。实际限制与回归用例属于新系统实现要求。

## 抓取失败或无法验证

本次 `/archives/74xBuM4E`、`/categories/default`、`/index/page/2` 等部分目标没有成功读取，不能得出其对真实用户不可访问的结论。主题侧栏文档读取超时，不能据此完成所有侧栏选项审计。

没有读取 Halo 管理后台、私有 API、配置导出、插件清单、数据库、原始媒体清单、服务器监控或云账号。没有执行评论、点赞、登录、发布、DNS 修改和数据迁移。

没有拿到现站桌面/手机/深色截图，也没有成功完成真实浏览器渲染。因此所有精确像素值与完整交互行为仍待对照。搜索得到的其他 Dream 站点截图不能当成用户站点证据，本包不附入这些截图。

## 源码与计划的区别

资料中路由、数据结构、组件命名、MVP 范围、任务切分、降级策略与测试用例是新系统设计；它们不是上游主题提供的保证，也不是已经通过测试的结果。
