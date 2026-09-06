# SEdgeBlog

静态优先的个人博客。文章与搜索由 Astro 构建，写作、评论、主题和发布由自托管核心管理。已发布正文不依赖核心在线。

## 本地运行

需要 Node.js 24.16+（24 LTS）、npm 与本机持久磁盘。

```sh
npm ci
cp .env.example .env
# 用密码管理器生成至少 14 位密码，保存为不入库的文件。
SEDGE_ENV_FILE=.env npm run setup -- --username admin --password-file .local/admin-password
npm run build -w @sedge/admin
SEDGE_ENV_FILE=.env npm run dev
```

打开 `http://localhost:3000/admin/` 写作。开发后台可另运行 `npm run dev:admin`。默认空数据库，不生成演示文章或历史评论。

环境文件通过 `SEDGE_ENV_FILE=/path/to/file` 显式加载，或由容器注入环境。生产使用 HTTPS，设置精确允许来源，长期密钥只进入核心进程。首次发布前配置本机的主题构建服务；整站预览还需要独立的预览来源，见[构建服务配置](docs/theme-builder.md)。

## 写作与发布

保存生成新修订；选择修订后发布。其余草稿不进入公共内容包。后台显示各平台的独立部署结果，超时会继续核对，结果未知时禁止重复上传。未配置云目标时仅构建本地产物。

Cloudflare Pages 与 EdgeOne 使用同一份冻结文件。新图片通过后端上传指定 OSS，旧文章媒体 URL 原样保留。留言板使用独立页面和统一评论流程。

## 主题与外观

后台“主题”提供 Paper 和 Column。Paper 采用舒展的文章排版；Column 采用侧栏导航与单栏阅读。两者均支持强调色、正文宽度、文章目录与亮暗模式。

选择主题并保存配置后，先打开网站预览检查各页面，再发布到网站。预览默认使用已选定的公开修订，保留公开留言快照；更改设置、内容选择或主题配置后需重新预览。每个发布目标分别显示结果，保存配置或预览成功不会直接改变线上外观。

普通内容发布继续使用最近明确发布的主题配置。历史记录中的“恢复主题配置”只恢复外观草稿，仍需预览和发布，文章与留言按当前可见状态处理。外部主题以 `.sedge-theme.zip` 安装；主题代码会参与构建，安装前需要确认信任其来源。

主题作者从[主题开发指南](docs/theme-development.md)开始；公开组件和页面模型见[主题 SDK](packages/theme-sdk/README.md)。

## 文档

- [接口与数据约定](docs/api-contract.md)
- [部署与故障处理](docs/deployment.md)
- [Docker 运行与备份恢复](docs/operations.md)
- [开源组件](docs/open-source-reuse.md)
- [输入与迁移记录](docs/input-validation.md)
- [迁移与切换操作](docs/migration.md)
- [当前交接与待决事项](docs/codex-handoff.md)
- [实施进度](progress.md)

## 验证

```sh
npm run check
npm test
npm run build -w @sedge/admin
```

测试使用隔离数据库与明确的合成 fixture；不向现站提交互动。完整备份与生产接入步骤在部署文档中记录。

源码不含文章导出、账户密钥、数据库、草稿与构建产物。`资料/` 为原始设计来源，当前决定以根 `AGENTS.md` 为准。
