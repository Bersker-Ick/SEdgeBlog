# SEdgeBlog

静态优先的个人博客。文章与搜索由 Astro 构建，写作、评论和发布由自托管核心管理。已发布正文不依赖核心在线。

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

环境文件通过 `SEDGE_ENV_FILE=/path/to/file` 显式加载，或由容器注入环境。生产使用 HTTPS，设置精确允许来源，长期密钥只进入核心进程。

## 写作与发布

保存生成新修订；选择修订后发布。其余草稿不进入公共内容包。后台显示各平台的独立部署结果，超时会继续核对，结果未知时禁止重复上传。未配置云目标时仅构建本地产物。

Cloudflare Pages 与 EdgeOne 使用同一份冻结文件。新图片通过后端上传指定 OSS，旧文章媒体 URL 原样保留。留言板使用独立页面和统一评论流程。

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
