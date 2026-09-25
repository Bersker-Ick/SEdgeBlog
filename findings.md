# SEdgeBlog 当前决策与发现

## 在线更新实施集成发现（2026-09-08）

共享操作目录增至 78 项，但仅在受管更新 Caller 配置存在且 grant 有明确 updateScope 时注册更新操作。宿主与核心分别验证 owner 的安全/权限版本，机器操作沿用本人批准和原操作回执。主题安装校验在线 archive SHA256 与 packageDigest，并冻结来源配置修订；配置迁移写入新主题草稿，不修改已发布快照。

Docker Desktop 的 `.Id` 可能是 OCI index，经典 Docker 则为 config ID；发行与导入必须保留 index/platform manifest/config 的完整映射，不能混用。go-tuf 初始化每次传 bootstrap root 会覆盖已经轮换的本地可信根，现使用持久 root 并通过真实轮换后再次刷新回归。只读 Node 描述容器仍需有界 `/tmp` 供 tsx 使用。

真实隔离运行发现并修复：静态 updater 必须保留 CGO SQLite；Docker 重启后的遗留 Unix socket 仅在独占锁和无活跃监听确认后清理；本地存储或 Docker 导入失败不应误报来源不可达。Mac 宿主 APFS 剩余空间与 DinD 内部可用空间不同，构建和下载需同时核对宿主容量。机器授权使用 ops_settings 的实例 ID，宿主登记使用安装 ID；CLI 进度授权分别绑定并校验，不能将两者要求相等。

## 文档核对发现（2026-09-08）

- 在线更新与 AI 设计的开头仍称接口未实现，和操作指南及代码冲突；设计细节保留来源阶段，当前调用指向实施契约与能力目录。
- Node 运维文档被通用入口当作默认部署指南，发布清单仍无条件要求病毒库；应区分新 Go 安装、手工 Go 部署和 Node 兼容路径，扫描按实例策略准备。
- 安装指南缺少受管更新接管后的活动 Compose/配置路径说明；后台说明遗漏 AI 与更新入口，正文预览仍描述为始终请求服务端。
- 协作验证矩阵缺少 AI 分发包、来源工具和宿主更新器；接口导航缺少安装、AI 与更新契约。
- 根计划、发现和进度混入过期进行中状态；已整体保留在[历史归档](docs/archive/findings-2026-09-08.md)，当前记录只保留继续工作所需信息。

## 逐级安全修复发现（2026-09-25）

- M-06 要求 Cloudflare 目标显式保存合法 `branch`，并核对项目、部署环境、部署分支和项目 ID；EdgeOne 目标必须保存项目 ID，部署响应必须严格匹配 `Env` 与布尔/数值 `UsedInProd`。
- Cloudflare/EdgeOne 的 Node 与 Go 适配器都存在发布身份核对缺口；本轮已在两端统一拒绝缺失或错误身份，Node/Go 定向回归及全量测试通过。
- 下一阶段 M-07 聚焦发布产物遍历、远端响应体和 Cloudflare/EdgeOne 分页的有界处理；不得把 provider 返回的 URL 或部署字段直接视为可信身份。
- M-08 已将停用来源门禁扩展到 scheduler、自更新、下载和 retry-download，并在待恢复状态冻结后台检查；活动来源配置以 revision+digest 持久校验，损坏或不一致时 fail-closed。
- M-09 已将制品/OCI 完整性 quarantine 按 profile digest 与端点类别持久化；来源切换保留隔离记录，但不同来源修订不会共享 quarantine。
- M-10 为 source apply 增加 `committing_source` 持久阶段；恢复比较活动 profile 的 revision/digest，只有明确等于 from 或 to 才自动收束，否则保持 `RECOVERY_REQUIRED`。

Astro 静态前台、Vue 后台、Go 核心及执行控制器、SQLite；Node 核心保留兼容与恢复。唯一共享模型在 `packages/contracts`，机器凭据不替代后台会话或本人批准。系统更新宿主独立于业务核心，来源切换不重置信任身份与 TUF 高水位。

素材存储支持 OSS、COS、S3 和本地随站发布；旧 URL 不自动迁移。新安装扫描默认关闭，已有实例保留数据库策略。原始资料和 `.local/` 不进入 Git 或生产产物，合成样例不作历史数据。

各轮本地与 CI 结果见[开发交接](docs/codex-handoff.md)及[进度](progress.md)，未闭合的目标环境验收见[发布准备](docs/release-readiness.md)。本轮文档核对不重启服务或执行生产操作。
