# SEdgeBlog 执行进度

## 2026-09-06 扩大 Go 范围与可选病毒扫描设计

基线 `93dcf31`，用户要求更多服务端职责使用 Go、病毒检测设为可选。更新迁移方案和验收：Go + libvips 图片、Go 原生 Cloudflare 上传纳入 M0/M3；Node 最终保留 Astro 与统一渲染，Sharp/Wrangler 仅过渡或显式历史恢复。列明浏览器前端、SQLite、libvips、ffprobe、可选 ClamAV 与构建工具的非 Go 边界。

扫描设计新安装默认关闭、旧实例保留原要求并可显式关闭；数据库中的版本化策略为权威，模板默认不覆盖恢复数据。关闭时不准备扫描组件，skipped-policy 区分 clean；基础文件校验保留，开启后失败不放行。同步能力/上传/任务/交付/恢复及切换测试，历史补扫命中后的外部副本处置单独记录。只改设计文档，当前业务没有新增开关。

完成只读方案复核；`npm run check:repository`、`npm run check:private` 和 `git diff --check` 通过。没有运行业务测试、Go 性能测试或外部发布。

## 2026-09-06 Go 核心与按需执行器迁移设计

用户要求认真设计 Go 核心与按需 Node 改造，资源配置适配不同服务器，不因 2 核 2 GB 削减功能。基线 `8176e69`，`main`，工作区干净。只读核对现有代码、契约和官方技术资料，并行复核兼容与资源边界；本轮没有实施 Go 业务、变更依赖/Compose、迁移数据库或重启服务。

新增[迁移方案](docs/go-core-migration-design.md)及[实施验收](docs/go-core-migration-validation.md)，同步导航、发现、计划和交接。覆盖 Go/Node 职责、四档资源预算与覆盖、流式任务协议、按需预览/媒体/上传、SQLite/编码/认证兼容、M0–M5 阶段与 T0–T7 对应、实际 HTTP 差分、性能矩阵和保留新写入的回退。

设计复核修正任务唯一键与 fence 的区分、旧快照恢复后的 executionEpoch、嵌套事务/savepoint、minWarm 与 idle TTL 的关系、任务磁盘强制配额。2 GiB 构建与 ClamAV 内存预算仍是待实测条件，没有把参数表当作性能结果。

本轮 `npm run check:repository`、`npm run check:private` 与 `git diff --check` 通过；私有检查为路径模式，未读取私有资料或秘密。按文档变更矩阵未重跑业务测试或构建，未执行 Go 压测与目标服务器验收。

## 2026-09-06 发布前仓库整理

用户要求整理整个博客项目、合理清理和 Git 忽略、补齐文档与协作规范。基线 `2ebd119`，`main` 跟踪私有 `Sorkai/SEdgeBlog`，工作区干净。沿用既有契约并行核对文档及仓库检查，集成负责忽略、清理、发布入口和最终验收。

历史发现、计划和进度移入 `docs/archive/`，保留内容并修正相对文件链接；根文件改为当前状态。清除两个 `.DS_Store`，保留 `.local/`、依赖、阅读预览及恢复镜像。Git/Docker 忽略、协作指南、发布清单及配置文档已更新。

本轮 `npm run verify` 最终通过，397 项回归无失败无跳过、类型检查和后台构建通过。核心与 builder 镜像构建通过；核心 smoke 完成认证、只读非 root、重启和完整恢复，builder 实际摘要与源码及原保留环境一致。原始设计 8 份摘要和 3 份历史归档完整性核对通过，本机已知 4 个凭据精确比对无命中。新增 4 项仓库回归已包含在全量检查内。

详细证据见[仓库整理验证](docs/evidence/repository-preparation-2026-09-06.md)。此前 393 项回归和 GitHub Validate `34050804893` 属于上一轮结果，详见[全项目审查](docs/evidence/full-review-2026-09-06.md)。更早执行记录见[历史进度](docs/archive/progress-2026-09-06.md)。

实现提交 `aa8f27d` 已推送私有 `origin/main`，405 个已提交路径均通过私有/产物路径检查。[Validate 34051889295](https://github.com/Sorkai/SEdgeBlog/actions/runs/34051889295) 的 validate 与 container 均成功：Linux CI 396 项通过、1 项 OGA/Opus 的实际 ffprobe/ClamAV 环境测试跳过，该项本机已通过。此后只补充验收与交接记录，不改验证过的实现；生产及外部配置事项继续按发布准备文档执行。
