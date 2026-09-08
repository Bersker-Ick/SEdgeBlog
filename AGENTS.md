# SEdgeBlog 项目工作约定

## 阅读顺序与当前阶段

先阅读 `findings.md`、`task_plan.md`、`progress.md` 和 `docs/codex-handoff.md`，再按当前任务查阅 `docs/README.md`、`CONTRIBUTING.md` 及原始设计。新实例可通过 `tools/install/install.py` 准备 Linux 宿主，再从独立 `/setup/` 和 `/maintenance/` 完成建号与维护，操作见 `docs/browser-installation.md`。Go 核心、执行控制器和按需执行器已进入本地实现与集成验收，入口为 `docs/go-core-migration-design.md`、`docs/go-container-deployment.md` 和 `docs/go-resource-configuration.md`；Node 核心保留为兼容、差分与旧实例恢复路径。主题、进阶能力和多存储均已实现并完成最近一轮本地审查；发布前条件统一见 `docs/release-readiness.md`，证据见 `docs/evidence/full-review-2026-09-06.md`。历史过程已归档至 `docs/archive/`，其中的未来时态不代表当前缺失。用户已授权自主开发、安装修复和将代码保存到 GitHub；原始资料第 6 节的契约冻结后并行协作要求适用。

AI 操作能力入口为 `docs/ai-operations-guide.md` 与 `integrations/ai/README.md`，实施证据见 `docs/evidence/ai-operations-2026-09-07.md`。共享能力保持在 `packages/contracts`，变更后同步生成 Go 绑定及检查技能引用。实际 Codex 与协议测试已通过，Claude Code 客户端实测待补；本轮没有安装全局 skills 或开放生产接入。

在线系统/主题更新和更新源实现入口为 `docs/online-update-guide.md`，唯一契约见 `docs/online-update-implementation-contract.md`，实际集成证据见 `docs/evidence/online-update-2026-09-08.md`。宿主更新器独立于核心，TUF 根与高水位不随来源切换重置；AI 更新复用本人批准及限额，当前分发包包含十个 skills、78 项共享操作。发行工作流均为手动触发，代码推送不授权发布标签、GHCR 包、正式更新目录或仓库公开。

`资料/` 的 v0.3 原包保留为来源证据。本文件记录用户后续明确决定，冲突时以用户最新指示及下列覆盖项为准，不能恢复旧版已取消的要求。

## 已确定的方向

- 做新的博客系统，允许重新设计外观。Dream 是参考与可复用代码来源，不要求逐像素复刻；旧主题版本与配置不是开工前置条件。
- 上游选择最新稳定发布并在复用时锁定提交。本轮已核对 Dream `1.22.7`；持续构建不要跟随浮动上游。
- Astro 纯静态前台、Vue 后台、Go 核心与 Go 执行控制器、SQLite；Node/Astro 保留按需构建及共享正文渲染，Go/libvips 处理新图片，普通资源上传走 Go。旧 Node/Hono 核心用于兼容和迁移回退。Docker 资源由统一配置生成，2/4/8/16 GiB 档位按验收矩阵测量，不把容器限制等同整机实测；默认不需要 KV 或业务边缘函数。
- 首发 Markdown 编辑＋实时预览，包含留言板与构建期公式。友链、瞬间、AI 总结最初未列为首发必需，后续已获授权并实现，按需启用；迁移时仍记录已有数据的去向。
- 可复用合适的开源方案与代码；优先成熟编辑器、解析器、公式、高亮、搜索与厂商 SDK。维护一份正文渲染契约供预览和静态构建使用，复用选择见 `docs/open-source-reuse.md`。
- 用户已追加授权多存储开发：保留原 OSS，支持腾讯云 COS、标准 S3 与本地随站发布。新上传使用选定并冻结的存储策略；默认位置变更不修改既有版本。旧文章中的媒体 URL 保持原样，不自动批量迁移或换域名。
- 评论不能从当前导出取得，用户允许编写合成测试样例。`tests/fixtures/comments/` 仅供测试，不能作为历史评论或生产默认种子；未取得旧评论不阻碍新评论能力开发。

## 输入、密钥与测试

- `资料/补充/` 包含原始文章导出和带 AK 的 RTF，是私有输入目录。它及 `.local/` 已加入 Git 和 Docker 忽略规则，不要强制加入版本库或构建上下文。
- 用户已授权使用该 OSS 配置中的密钥测试。只在后端进程内读取，不打印密钥、认证头、带签名 URL 或原始 SDK 异常，不将密钥作为命令行参数传递。应用阶段通过服务端环境／秘密挂载配置，RTF 解析仅为 macOS 本地准备工具。
- OSS 连通测试只创建唯一对象并校验归属后清理，不覆盖现有对象，不修改 Bucket ACL、防盗链、CDN、生命周期或跨域规则。可重跑命令见 `tools/preflight/README.md`。
- 文章导出中的 HTML 缺元数据；部分 Markdown 日期与公开发布时间不同。使用本地清单和公开证据建立映射，不把导出日期机械当发布时间；未确认公开的内容先保留为私有待核对。
- `.local/preflight/import-inventory.json` 及公开元数据缓存只作迁移准备。里面没有已完成生产导入的含义。保留原始输入摘要与错误回执。

## 发布与验证

- 用户允许新建 Cloudflare Pages、EdgeOne 项目；实际接入时明确项目身份和测试环境。生产域名切换、生产内容导入和旧站下线仍需相应明确授权。
- 不向现站主动提交测试评论或点赞。测试数据库、合成评论与真实迁移数据隔离。
- 保留修订冻结、数据库提交后确认、同操作幂等、持久任务、每目标部署顺序和未知结果核对等 v0.3 约束。
- 关闭核心后，已发布正文、公式、普通导航和必要 OSS 图片仍应可读。该测试不要求 OSS 同时离线，也不等于已实现媒体多云容灾。
- 任务编号使用 `资料/TASKS.md` 的 T0–T7。统一契约放 `packages/contracts`，不另造一套相似 schema。
- 当前仓库 main，origin 为私有 GitHub Sorkai/SEdgeBlog。提交前保护私有输入和用户新增资料。

## 仓库维护与协作

- 目录归属、命令和验证矩阵以 `CONTRIBUTING.md` 为准。文档入口维护在 `docs/README.md`，当前计划与进度保持简短；历史原文与证据保留来源和日期。
- 编辑前核对本目录 Git、运行服务和未提交变更；并行工作先冻结契约和文件归属，由集成者协调共享 schema、锁文件与迁移。不能因分工复制第二套接口。
- 界面变更先读 `DESIGN.md`；文档面向对应操作者，测试结果放证据或交接，不把实现阶段写进读者界面。
- 源码、锁文件、主题许可与测试 fixture 入库；本机配置、数据库、备份、镜像、主题 ZIP 和缓存不入库。`.gitignore` 不保护已跟踪文件，提交前执行 `npm run check:repository`、`npm run check:private` 与 `git diff --check`。
- `npm run verify` 保留 Node/前端共享基础检查；Go 改动另跑 `npm run verify:go`，原生媒体变更跑 `npm run test:go:native`。Go module、生成基线、contracts、迁移和共享配置由集成者协调，不并行创建另一套 schema。Docker 上下文变更另跑核心镜像与 smoke；主题构建运行时改变时重建、检查并保留固定 builder。按变更选择浏览器和完整恢复验证，不把一层证据代替另一层。
- 不批量删除 `.local/`、数据卷或旧 builder 镜像；先核对归属、活动进程及备份/发布引用。根目录和 `资料/` 中的系统杂项可清理，原始设计内容不重写。
- 当前阶段继续保持本地验收边界；提交推送私有 GitHub 不代表授权发布标签、开源许可、生产部署或切换。完成后更新交接，区分本轮结果与历史记录。
