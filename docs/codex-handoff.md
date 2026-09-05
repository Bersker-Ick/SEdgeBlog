# SEdgeBlog 开发交接

更新：2026-09-05。代码位于私有仓库 `Sorkai/SEdgeBlog`，当前分支 `main`。实现提交 `ad4bb88` 已推送，GitHub Validate 运行 `33979686552` 成功；后续交接文字提交不改变实现，以远端 `main` 为准。现站域名、DNS 和旧 Halo 服务未切换。

## 当前可使用的部分

静态前台包含文章、独立页面、归档、分类标签、搜索、RSS、亮暗、目录、代码复制、图片查看和分享。Markdown 与旧 HTML 共用渲染器，公式和代码高亮在构建时完成。后台提供登录、草稿修订、预览、图片上传插入、评论审核回复、发布记录、外观配置和完整备份下载。

SQLite 使用 WAL 与 FULL。发布冻结选定修订；草稿和私有评论信息不进入公开文件。持久 worker 分别处理两个目标，未知结果先核对；回滚建立新代次，撤回禁止恢复包含撤回内容的历史包。双平台实际发布验证见 [云端验收记录](evidence/cloud-worker-2026-09-05.md)。

本机已读取 34 份导出并保留原件，30 份公开文章加新留言页用于本地阅读预览，另 4 份继续私有。导入后的数据库没有合成评论，界面测试产生的临时草稿已清理。全量媒体与差量说明见 [迁移操作](migration.md)。

## 本机入口与私有文件

- 前台预览：`http://localhost:4327/`，内容是本机公开文章预览，没有上传到生产域名。
- 后台：`http://localhost:3000/admin/`。用户名 `admin`，密码只保存在 `.local/admin-password`；访问说明在 `.local/admin-access.md`。
- 本机服务配置：`.local/dev.env` 包含 OSS 配置和本机允许来源，目标文件 `.local/local-only-targets.json` 为空数组。核心 worker 可构建本地发布，不会向云端上传这些真实文章。启动命令：`SEDGE_ENV_FILE=.local/dev.env npm run dev`。
- 数据库和冻结产物：`.local/data/`。`.local/preview-bundle.json` 是本地预览输入。
- 云测试项目配置：`.local/targets.json`，密钥：`.local/cloud.env`。不要把这份目标配置直接连到真实文章数据库后启动自动发布。
- OSS 原始配置和文章导出：`资料/补充/`，不进入 Git、镜像、静态站点。
- 隔离互动、媒体和恢复测试数据在 `.local/fixture-api/`，合成双云流程在 `.local/cloud-worker-proof/`，都不是生产迁移结果。

本机预览端口是当前开发进程。重新打开项目后可以按 [README](../README.md) 启动核心，静态预览需要先构建：

```sh
SEDGE_BUNDLE_PATH="$PWD/.local/preview-bundle.json" npm run build -w @sedge/site
npm run preview -w @sedge/site -- --port 4327
```

本地预览包是固定快照；后台新保存内容需重新选择发布并构建，已有预览目录不会仅因保存草稿而变化。

## 部署前仍需所有者决定

1. 腾讯云服务器的实际 SSH 入口、部署目录及可用管理/API 域名。Docker 在本机已演练，尚未在该服务器部署。
2. 正式前台域名、双平台流量安排、HTTPS、允许来源和生产切换时间。新建项目仅用于测试，旧站继续运行。
3. 原站停止写入后的最终导出，以及 4 份私有内容的去向。旧评论没有可用导出，本轮不伪造历史评论。
4. 72 个原来源失败的媒体链接如何恢复；不经确认批量换域名或向旧图床上传。
5. EdgeOne 可长期公开访问的域名和历史副本清理方式。其临时域需要访问凭据并可能注入平台提示脚本，不能作为正式公开入口。
6. 每日备份和异地保存位置、保留周期、磁盘告警。当前完整备份支持手动创建和恢复，同盘备份不覆盖磁盘故障。
7. 测试结束后按原计划轮换已提供的云密钥，并为正式部署配置最小所需权限；私有文件中的旧值不会自动轮换。

Cloudflare 的历史部署即使在删除 API 中已不存在，旧 CDN 地址也可能继续可读；系统保持清理待核对。EdgeOne 历史删除暂需控制台处理。两者都不能据当前首页已替换推断全部历史内容已撤回。

## 验证与维护

```sh
npm ci
npm run check
npm test
npm run build -w @sedge/admin
docker build -t sedgeblog:local .
node tools/docker-smoke.mjs
```

GitHub Actions 运行类型检查、隔离测试、静态构建回归和管理端构建，不持有云发布密钥。Docker 操作、HTTPS 配置与归档恢复详见 [运行维护](operations.md)。依赖许可和固定版本见 [第三方来源](../THIRD_PARTY_NOTICES.md)。

任何继续开发先核对 Git 分支与未提交改动，保护私有输入。不要重置数据库、覆盖原稿、强推、切换 DNS、删除原站、修改 OSS Bucket 策略，或将合成 fixture 当成历史数据导入。
