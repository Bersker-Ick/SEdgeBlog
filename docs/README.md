# 文档导航

第一次使用从[项目说明](../README.md)开始；准备上线按[发布准备](release-readiness.md)执行。

## 站长与写作者

| 要做的事                             | 文档                                                                                                |
| ------------------------------------ | --------------------------------------------------------------------------------------------------- |
| 写文章、恢复草稿、定时发布           | [写作与维护](writing-operations.md)、[编辑格式支持](editor-support-matrix.md)                       |
| 管理图片与附件                       | [媒体管理](media-management.md)、[素材处理](asset-operations.md)、[存储位置](storage-operations.md) |
| 设置登录方式、恢复账号、协同投稿     | [进阶操作](advanced-operations.md)、[账号安全](security-operations.md)                              |
| 更换主题、沿用 Dream 配置            | [Dream 迁移](dream-migration.md)                                                                    |
| 更新系统、安装主题新版、调整下载来源 | [系统与主题更新](online-update-guide.md)                                                            |
| 授权外部 AI 写作、发布与维护         | [AI 操作指南](ai-operations-guide.md)、[客户端连接](../integrations/ai/README.md)                   |
| 使用友链、相册、订阅和 AI            | [扩展功能](extensions-operations.md)                                                                |

## 部署与运维

| 要做的事                           | 文档                                                                           |
| ---------------------------------- | ------------------------------------------------------------------------------ |
| 准备服务器、检查上线条件           | [发布准备](release-readiness.md)、[上线验收账本](release-acceptance-ledger.md) |
| 浏览器首次建号、故障维护、调整资源 | [浏览器安装与维护](browser-installation.md)                                    |
| 手工 Go 部署、维护 Node 兼容实例   | [Go 容器运行](go-container-deployment.md)、[Node 兼容运维](operations.md)      |
| 在服务器拉取镜像、按版本部署       | [容器镜像](container-images.md)                                                |
| 配置隔离构建、预览、保存镜像       | [主题构建服务](theme-builder.md)                                               |
| 配置发布目标、处理未知部署与撤回   | [静态发布与恢复](deployment.md)、[容量与媒体交付](multi-storage-publishing.md) |
| 发布后推送搜索引擎、配置推送凭据   | [静态发布与恢复 · 搜索推送](deployment.md#搜索推送)                            |
| 配置定时任务与独立私有备份         | [日常运维配置](operations-configuration.md)                                    |
| 查看 CI 流水线状态、排查失败阶段   | [查询 CNB 的 CI 状态](ci-cnb-status.md)                                        |
| 导入旧文章、核对媒体、安排切换     | [迁移步骤](migration.md)、[输入记录](input-validation.md)                      |

## 开发与协作

- [系统与主题在线更新设计](online-update-design.md)、[实施规格与验收](online-update-spec.md)、[更新源与 AI 协作](online-update-sources-ai.md)、[选型依据](online-update-research.md)：设计与技术约定；当前操作入口见[系统与主题更新](online-update-guide.md)，发行工具见[制品与镜像工具说明](../tools/update-release/README.md)，来源与双架构更新器验证见[技术证据](evidence/online-update-feed-2026-09-08.md)。
- [全方面排查报告（2026-09-27）原文副本与逐条整改状态](evidence/audit-2026-09-27-report.md)、[整改记录](../changelog/2026-09-27-full-audit-remediation.md)：本轮修复依据、已修复/部分修复/不成立/不处理的判定。
- [在线更新集成验收](evidence/online-update-2026-09-08.md)：实际系统回滚/升级、主题配置预览、来源和 AI 流程。
- [宿主更新器验证](evidence/online-update-host-2026-09-08.md)：缓存、恢复状态机和故障测试的证据分层。
- [AI 操作接口与 skills 设计](ai-operations-design.md)、[调研依据](ai-operations-research.md)：原始设计与调研；当前操作方式见 [AI 操作指南](ai-operations-guide.md)，接口约定见[实施契约](ai-operations-implementation-contract.md)。
- [联系表单设计草案](contact-form-design.md)：`form` 内容类型与 `form_submissions` 的数据模型、接口、反滥用和保留期；未实现，本轮只预留契约字段。
- [上线验收账本](release-acceptance-ledger.md)：每条上线门槛绑定候选版本、环境与可打开的证据；历史记录只当线索。
- [真实浏览器关键旅程](browser-e2e.md)：多页面草稿隔离、二次验证返回、发布状态、PWA 离线、中文输入法与懒加载失败的引擎验收与边界。
- [贡献与协作指南](../CONTRIBUTING.md)：目录归属、开发命令、验证矩阵与交付方式。
- [依赖审计清零（2026-10-29）](evidence/dependency-audit-2026-10-29.md)：20 条公告降到 4 条 low 的逐条清单、`happy-dom` 跨大版本与分包预算调整的依据、KaTeX 保留项的取舍。
- [依赖告警对齐 Dependabot（2026-10-30）](evidence/dependency-audit-2026-10-30.md)：GitHub 17 条告警（Go 11 / npm 6）与 `npm audit` 口径差异的拆解、`katex` 用 `overrides` 升到 0.19.1 的验证、`go-jose/v3` 无修复版且不可达的论证与重启条件、依赖门禁的三处补强。
- 持续集成：日常 CI 在 CNB（[`.cnb.yml`](../.cnb.yml)），`main` 推送触发十一条并行流水线——五条检查（Node `verify`、Go 检查、真实浏览器旅程、产物保密扫描、兼容镜像构建）加六条镜像发布（`core`/`runner`/`executor`/`media`/`upload`/`node`）；本地 `npm run verify` 就是 `validate` 流水线的复现。镜像地址、标签语义与服务器拉取步骤见[容器镜像](container-images.md)。代码推送到 GitHub 不触发 Actions，两个 `online-update-*` 手动发行工作流仍在 GitHub。「Go 多容器交付链」与容器启动冒烟因平台 docker 能力限制只能在本机跑，依据见[本轮证据](evidence/cnb-ci-2026-10-29.md)。
- 静态分析：`npm run lint` 使用根目录 `eslint.config.js`（flat config），规则集是 `typescript-eslint` 与 `eslint-plugin-vue` 的 recommended，不启用 type-aware 规则，类型错误仍由 `npm run check` 负责；已并入 `npm run verify`。`.astro` 不经过 ESLint，主题模板由 `npm run check:themes`（访客留言不得进入 `set:html`）与 `npm run theme -- check themes/<name>` 覆盖，同样在 `verify` 内。门禁是 0 error，warning 不阻断；关闭规则需在配置里写明与哪条仓库约定冲突，详见[贡献与协作指南](../CONTRIBUTING.md#静态分析)。
- 代码格式：CI 的 `validate` 流水线执行 `npm run check:format`，目前只覆盖部署编排与 CI 配置文件（`compose*.y*ml`、`.cnb.yml`、`.github/workflows/*.yml`），并已并入 `npm run verify` 以便本地同批执行。`npm run format:audit` 是全仓库的 Prettier 检查，当前仍有约 126 个文件未格式化，因此不作为阻断门禁；扩大范围需要一次专门的格式化提交，涉及 `apps/`、`packages/`、`tests/`、`tools/`，须由集成者统一安排。`npm run audit:dependencies` 是锁定依赖树的审计，同样在 `validate` 作业中执行：根 `npm audit --audit-level=high` 之外还按锁文件检查 `tools/preflight` 与 `tools/media-legacy`（2026-10-30 补强，此前只覆盖根清单，Go 模块与两个独立锁文件都看不到）。Go 模块的漏洞由 `go-core` 的 `govulncheck` 阶段按符号可达性检查。当前三个 npm 清单都是 0 vulnerabilities；`go-jose/v3` 三条因上游无修复版且不在请求路径上而保留，论证与重启条件见[依赖告警对齐证据](evidence/dependency-audit-2026-10-30.md)。`npm run check:dependency-licenses` 校验 `docs/dependency-licenses.json` 与根锁文件一致。
- [Go 容器运行](go-container-deployment.md)、[Go 资源配置](go-resource-configuration.md)：构建、首次建号、配置生成、预算检查、运行与软重载。
- [安装维护流程](installation-console-design.md)：浏览器流程、父子进程、身份验证和配置恢复协议。
- [Go 核心迁移方案](go-core-migration-design.md)、[迁移实施与验收](go-core-migration-validation.md)：架构、Node 兼容、资源和恢复验收要求；本地证据与实例接管分开记录。
- [Go 上传执行器](go-runner-uploads.md)：上传出口、任务凭据、Unix 桥接与有界工作盘。
- [Windows 本机构建器设计](windows-builder-design.md)、[实施契约](windows-builder-implementation-contract.md)：把发布构建移出低配服务器；设备配对、租约与产物复验、digest 兼容判断与「不声明逐字节相同」的诚实性边界、设备侧与管理侧接口。
- [项目代理约定](../AGENTS.md)：授权、协作边界及不可破坏的规则。
- [变更记录](../CHANGELOG.md)：当前未发布修复、验证结果与后续整改。
- [界面设计规则](../DESIGN.md)、[主题开发](theme-development.md)、[主题 SDK](../packages/theme-sdk/README.md)：界面约定与模板导出契约；指标、面包屑、分享与海报、搜索、表情等组件与辅助函数见 SDK 说明。
- [在线更新实施契约](online-update-implementation-contract.md)、[AI 操作实施契约](ai-operations-implementation-contract.md)：当前接口、授权与运行时约束。
- [Windows 本机构建器设计](windows-builder-design.md)、[实施契约](windows-builder-implementation-contract.md)：发布构建移出低配服务器；设备配对、租约与产物复验、digest 兼容判断与「不声明逐字节相同」的诚实性边界、设备侧与管理侧接口。
- [共享契约](api-contract.md)、[主题](theme-implementation-contract.md)、[写作与维护](writing-operations-contract.md)、[进阶能力](advanced-implementation-contract.md)、[多存储](multi-storage-implementation-contract.md)、[Dream 升级](dream-upgrade-contract.md)。
- [旧站体验补齐方案](parity-upgrade-plan.md)：替换现站前的差距清单与分批验收；A/B/C 三组均已落地，B3/B6 只做契约预留与设计草案。
- [工具链与依赖升级方案](toolchain-upgrade-plan.md)：Go 版本核对结论（已是最新）、npm 与 Go 依赖的分级升级清单、每批的验证口径；批次 A（安全补丁）已完成。
- [开源复用](open-source-reuse.md)、[第三方声明](../THIRD_PARTY_NOTICES.md)与[锁定依赖许可清单](dependency-licenses.json)。

## 交接与历史

[当前交接](codex-handoff.md)、[当前计划](../task_plan.md)、[当前发现](../findings.md)及[执行进度](../progress.md)用于继续工作。[验收证据](evidence/)保留各轮实际执行结果；[历史归档](archive/)保留当时的计划、假设和过程；[原始设计资料](../资料/README.md)按来源原样留存。设计提案和历史测试数字不代表当前运行或生产状态。
