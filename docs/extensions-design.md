# 内容扩展与业务插件设计

2026-09-05，用户在 Dream 能力差距分析后授权设计与开发。基线 `1d194df`，Dream 参考版本 1.22.7（0241d215）。本轮覆盖配置、内容、聚合数据、页面扩展、友链、瞬间、图库、RSS 动态、AI 摘要、邮件订阅通知、音乐与页面导航、PWA。前台仍静态独立阅读，生产切换单独授权。

## 使用任务

读者阅读文章、浏览相册与动态、访问友链或订阅新文章；站主在后台写作、整理资源、处理任务失败并发布。后台按业务对象分页面：文章、瞬间、友链、相册、订阅源、扩展功能。空列表有新增入口，不填演示数据。技术配置仅在设置与详情中显示。沿用 DESIGN.md 的系统字体、工作台与响应式规则。

## 冻结接口

唯一公共类型在 packages/contracts/src/extensions.ts、index.ts、themes.ts。兼容已有 bundle v1/v2，v2 增加可选 extensions.schemaVersion=1。旧主题继续接收原有字段，新主题读取可选扩展。发布产物冻结插件清单版本、配置修订与公开数据；历史恢复不得重新查询即时插件数据。

内容 kind 为 post/page/link/moment/album。所有可互动资源使用 contents 的 UUID 与修订存储，保留现有强外键和幂等互动；kind 决定业务语义。features 保存置顶、作者、语言、翻译键、页面模板、转载来源、显示覆盖、摘要、友链 URL/分组/logo 与相册图片。旧修订缺 features 时读取默认语义。站点 navigation 支持子菜单（服务端限制深度3和总数100），authors、categoryDefinitions、locale、enhancements 为可选字段。

插件先采用随核心交付的明确注册表，不执行任意上传服务端代码。注册表包含 links/moments/photos/feeds/ai/mail/music；提供安装（首次启用）、停用、重新启用、版本迁移、能力发现、后台路由、持久任务及公开快照接口。第三方作者扩展注册模块需随核心构建并接受代码审查；文档必须明确这不是 Halo 二进制或任意 ZIP 插件兼容层。插件停用保留数据，新的发布移除其公开页面和内容；已有线上产物直到重新发布才变化。停用需使相关私有预览过期、阻止旧预览发布，且停用后拒绝新的相关业务写入和任务执行。

API 统一 {data: ...} 与既有鉴权/CSRF/错误格式：

- GET /api/admin/plugins → PluginState[]；PUT /api/admin/plugins/:id，body {baseRevision, enabled, settings} → PluginState。
- 内容继续 /api/admin/contents 及修订/发布/撤回接口，kind 可筛选；新增业务内容仍默认草稿，发布选定修订。
- GET /api/admin/feeds → FeedSource[]；POST /api/admin/feeds {title,url,enabled}；PUT /api/admin/feeds/:id {baseRevision,title,url,enabled}；DELETE /api/admin/feeds/:id；POST /api/admin/feeds/:id/refresh → {jobId}。删除源删除后续快照条目，并使预览失效。
- GET /api/admin/extension-jobs → ExtensionJob[]；POST /api/admin/extension-jobs/:id/retry → {jobId}。未知外部写结果不自动重复发送。
- POST /api/admin/contents/:id/summarize {revision} → {jobId}；摘要结果只生成新草稿修订，不自动发布，不覆盖其间编辑。
- GET /api/admin/subscribers → 已脱敏订阅状态；公开 POST /api/public/subscriptions {email,operationId,honeypot} → 通用已接收说明；确认和退订通过随机一次性令牌，不暴露是否已有邮箱。邮件密钥仅环境注入，公开包绝无订阅邮箱、令牌与配置密钥。

密钥与联网配置：AI 使用 SEDGE_AI_API_KEY（后台设置 endpoint/model）；邮件使用 SMTP 环境变量 SEDGE_SMTP_HOST/PORT/USER/PASSWORD/SECURE，From 来自后台；发送必须经过已确认订阅。开发验证用明确测试收件端与合成地址，不联系真实订阅者。音乐为可配置音频 URL 曲目列表，不依赖伪造第三方歌单结果。没有服务凭据时保存配置但显示未配置并拒绝排队，不假成功。RSS 解析复用成熟 XML parser；所有自动抓取使用限制大小/时间/重定向的公共 HTTP(S) 请求，拒绝私网、回环、链路本地及 DNS 重绑定。测试专用本地抓取器只能显式依赖注入，生产不可用环境开关绕过。

任务使用数据库队列、租约、尝试上限与幂等键；RSS 去重及下次抓取落库。AI 冻结文章修订、保存结果；SMTP 发送结果未知记录 unknown 等待核对，不能自动重试。新文章通知从已完成的公开发布触发，不从草稿或预览触发。插件数据库表纳入一致备份与恢复，恢复撤销会话和一次性公开令牌，禁止自动重发旧邮件。

## 页面与主题

集合默认路由 /links、/moments、/photos、/friends，仅启用相应插件时生成。同路径 page 且 features.template 匹配可作为集合容器（标题/介绍/互动），其它冲突拒绝发布；支持集合分页，聚合数据只能来自冻结公开集合。新增类型不得混入主页文章列表、文章归档与文章 RSS。独立详情、集合、分页进入 sitemap 与搜索，外部 feed 原文只生成链接不复制全文。主题 SDK 提供集合与聚合部件，Paper/Column 也能展示扩展；新增 Dream 参考主题提供三栏、横幅、轮播、可排序侧栏、社交链接、主题亮暗与分享/二维码。

主题配置递归支持 object/array，最大深度5、总字段200、数组最多100、完整配置128KiB，禁原型键，条件显示只比较同级已声明标量字段。沿用严格 schema/默认值/范围检查；内容选择器存稳定 UUID，主题自行声明文章引用。配置迁移只做可验证字段继承并在后台预览确认，不执行上传脚本。

前端增强统一 page mount/unmount，搜索/互动不重复绑定；局部导航仅同源公开 HTML，退化为正常整页导航，前进后退及锚点正确，预览不启用持久缓存。持续音乐用户主动播放后跨导航保留。PWA 由宿主生成 manifest/SW，缓存只含公开页面且按 release 版本隔离，禁止缓存 API/admin/private preview，更新清旧缓存，撤回策略必须有技术说明并实测。静态断网副本无法远程抹除，恢复联网需刷新版本。正文增强包含折叠与安全外链页，不以动画控制正文可见。

## 分工与验收

契约由 root 统一管理；核心任务负责 apps/server（含 DB/发布/任务/备份），后台任务负责 apps/admin，站点任务负责 apps/site/packages/theme-sdk/themes。root 负责递归配置校验、共享契约、正文处理、依赖协调、外部接口与综合验收。不得同时改他人范围或生产数据。

验收包括兼容77项旧测试、新内容修订隔离、插件停用与旧预览、私有字段泄漏检查、RSS SSRF与去重/重启、AI修订冲突、邮件未知结果、主题嵌套配置边界、真实浏览器后台新增至私有预览/静态构建/搜索/互动/恢复、手机导航与PWA/音乐生命周期。Docker使用新的锁定构建运行时，旧发布运行时保留。外部服务账户缺失时记录实际验证边界，不将本地协议测试当厂商实测。
