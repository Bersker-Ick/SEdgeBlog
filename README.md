# SEdgeBlog

静态优先的个人博客。文章与搜索由 Astro 构建，写作、评论、主题和发布由自托管核心管理。已发布正文不依赖核心在线。

## 运行入口

新服务器按[浏览器安装与维护](docs/browser-installation.md)准备运行环境，在 `/setup/` 创建管理员，之后从 `/admin/` 写作。独立 `/maintenance/` 可在静态前台未发布、后台文件缺失或业务进程故障时继续使用。

手工配置 Go 核心与执行控制器见 [Go 容器运行](docs/go-container-deployment.md)，服务器预算选择见 [Go 资源配置](docs/go-resource-configuration.md)。核心处理 API 与持久任务，Node/Astro 仅在构建或服务端正文渲染时按需启动；新图片使用 Go/libvips，普通资源上传使用 Go。

系统与主题版本更新见[系统与主题更新](docs/online-update-guide.md)，包括首次启用宿主更新器、下载来源、安装进度和失败恢复。

已有 Node 实例的数据接管和回退按 [迁移实施与验收](docs/go-core-migration-validation.md) 准备隔离副本，再执行实例切换。

## Node 兼容环境本地运行

需要 Node.js 24.16+（24 LTS）、npm 与本机持久磁盘。以下步骤用于新环境；已有数据沿用原配置，不要重复初始化。

配置样例中的 OSS 桶和媒体域名是占位值，请按自己的存储配置填写；认证密钥环与多因素设置见[账号安全](docs/security-operations.md)。

```sh
npm ci
mkdir -p .local
chmod 700 .local
cp .env.example .env
chmod 600 .env
# 用密码管理器生成至少 14 位密码，保存到 .local/admin-password。
# 文件创建后限制读取权限。
chmod 600 .local/admin-password
SEDGE_ENV_FILE=.env npm run setup -- --username admin --password-file .local/admin-password
npm run build -w @sedge/admin
SEDGE_ENV_FILE=.env npm run dev
```

打开 `http://localhost:3000/admin/` 写作。开发后台可另运行 `npm run dev:admin`。默认空数据库，不生成演示文章或历史评论。

环境文件通过 `SEDGE_ENV_FILE=/path/to/file` 显式加载，或由容器注入环境。生产使用 HTTPS，设置精确允许来源，长期密钥只进入核心进程。首次发布前配置本机的主题构建服务；整站预览还需要独立的预览来源，见[构建服务配置](docs/theme-builder.md)。

## 写作与发布

写作时自动保存草稿，支持浏览器副本恢复、版本对比、批量整理和定时发布。图片可直接粘贴、拖入或多选上传，成功后插入正文；媒体库可搜索、分组、编辑替代文本和查看引用。操作说明见[写作与站点维护](docs/writing-operations.md)和[媒体管理](docs/media-management.md)。

也可以连接外部 AI 协助写作、整理素材和排障：在后台「AI 连接」限定账号、内容及操作范围，使用 HTTP、MCP 或 CLI，并安装所需任务 skills。发布和敏感修改需本人查看具体计划后批准，见 [AI 操作指南](docs/ai-operations-guide.md)。

保存生成新修订；选择修订后发布。其余草稿不进入公共内容包。后台显示各平台的独立部署结果，超时会继续核对，结果未知时禁止重复上传。未配置云目标时仅构建本地产物。

Cloudflare Pages 与 EdgeOne 使用同一份冻结文件。新素材可选择 OSS、腾讯云 COS、S3 或本地随站发布，旧文章媒体 URL 原样保留。本地素材计入部署容量；发布前检查限制并提示风险。配置与恢复见[存储指南](docs/storage-operations.md)。留言板使用独立页面和统一评论流程。

发布全部目标成功后，Go 核心可把本次新增与变更的地址推给百度、必应（IndexNow）与 Google。三条通道独立开关，Google 默认关闭并在启用时提示「不保证收录」；凭据放在 `credentials/search`，不进数据库与日志。只推内容页、单次上限 200 条，配置与边界见[搜索推送](docs/deployment.md#搜索推送)。

## 主题与外观

后台“主题与外观”提供 Paper、Column 和 Dream。Paper 采用舒展的文章排版；Column 采用侧栏导航与单栏阅读；Dream 提供三栏、横幅、轮播与可排序侧栏。主题配置支持分组、列表、内容选择和条件显示。

选择主题并保存配置后，先打开网站预览检查各页面，再发布到网站。预览默认使用已选定的公开修订，保留公开留言快照；更改设置、内容选择或主题配置后需重新预览。每个发布目标分别显示结果，保存配置或预览成功不会直接改变线上外观。

普通内容发布继续使用最近明确发布的主题配置。历史记录中的“恢复主题配置”只恢复外观草稿，仍需预览和发布，文章与留言按当前可见状态处理。外部主题以 `.sedge-theme.zip` 安装；主题代码会参与构建，安装前需要确认信任其来源。

读者侧：站内搜索在构建期生成索引，覆盖文章、独立页面、瞬间、相册与友链并标注类型，核心停机时仍可搜索；文章页的面包屑、阅读/评论/喜欢/热度、四渠道分享与可下载海报由 SDK 组件提供，主题只做排布；评论框带常用表情。Dream 的页脚可按主题选项显示访客汇总与建站天数，Dream 导航右侧在配置 `adminUrl` 后出现登录入口。第三方登录与联系表单只预留了契约字段与设计草案，尚未实现。

主题作者从[主题开发指南](docs/theme-development.md)开始；公开组件和页面模型见[主题 SDK](packages/theme-sdk/README.md)。

## 内容与扩展

在“扩展功能”启用友链、瞬间、相册或订阅动态后，可从对应页面整理内容，再发布到网站。文章支持作者、语言版本关联、置顶、转载来源、摘要和显示设置；站点可配置多级导航、分类层级、连续页面导航、音乐与离线阅读。

AI 摘要先生成草稿，邮件订阅需读者确认后才发送新文章通知。AI 与 SMTP 需要配置自己的服务，密钥只放在后端环境中。启停、任务处理和恢复说明见[扩展功能运维](docs/extensions-operations.md)。扩展随核心代码注册交付，主题 ZIP 仍只包含主题模板与资源。

## 文档

从[文档导航](docs/README.md)查找操作说明；上线按[发布准备](docs/release-readiness.md)执行，协作开发见[贡献指南](CONTRIBUTING.md)。

- [接口与数据约定](docs/api-contract.md)
- [部署与故障处理](docs/deployment.md)
- [Node 兼容容器与备份恢复](docs/operations.md)
- [自动备份与日常维护配置](docs/operations-configuration.md)
- [开源组件](docs/open-source-reuse.md)
- [输入与迁移记录](docs/input-validation.md)
- [迁移与切换操作](docs/migration.md)
- [当前交接与待决事项](docs/codex-handoff.md)
- [实施进度](progress.md)

## 验证

```sh
npm run verify
npm run verify:go
```

Go 检查需要 `apps/core-go/go.mod` 指定的 Go 工具链和 C 编译器；原生媒体检查另需 libvips 与 ffprobe，运行 `npm run test:go:native`。

测试使用隔离数据库与明确的合成 fixture；不向现站提交互动。完整备份与生产接入步骤在部署文档中记录。

源码不含文章导出、账户密钥、数据库、草稿与构建产物。`资料/` 为原始设计来源，当前决定以根 `AGENTS.md` 为准。
