# SEdgeBlog 执行进度

## 逐级安全修复（2026-09-25）

基于 `f2fba56/main` 开始按审查优先级修复，尚未提交或发布。已完成 H-01 至 H-04、M-01 至 M-10：恢复码会话的敏感 Node/Go 路由统一要求近期 step-up；Go 检查点恢复轮换执行 epoch 并释放旧任务；更新 nonce 增加过期清理和容量边界，updater Gateway 增加 HTTP 超时；Wrangler 升级后 npm audit 清零；扩展 worker 增加 lease 到期和条件写回 fencing；停用更新来源不能继续检查或探测；普通更新/镜像/apply 增加 anti-rollback 与撤销刷新保护；修复 updater worker 状态/安装锁释放竞态；发布目标严格绑定 Cloudflare 分支、EdgeOne 项目/环境；发布产物、远端响应和部署分页增加硬边界；停用来源阻断后台任务与 retry-download，待恢复冻结 scheduler，活动来源配置 fail-closed；制品/OCI quarantine 按来源摘要和端点分类持久化；来源 apply 提交窗口可按活动来源头恢复。新增 Node/Go 回归测试，变更记录见 [CHANGELOG.md](CHANGELOG.md)。

本轮 `npm run verify`（437 项）、`npm run verify:go`（Go vet/race、36 项 HTTP 差分、3 阶段接管）、`npm ci`、`npm audit`（0 vulnerabilities）、`check:repository`、`check:private`、TypeScript 检查和 `git diff --check` 均通过。仍未修改生产数据、云资源、发布标签或镜像。

## 最近更新后的文档维护（2026-09-08）

基线 `2548fc2/main`，工作区干净。核对最近 Go 迁移、安装维护、AI 与在线更新提交，以及实际安装器、机器操作目录、后台预览实现和 CI 配置。更新当前入口与遗漏的使用/开发说明，保留旧过程到 `docs/archive/`；原始资料及历史验收数字不改写为本轮结果。

本轮 `check:repository`（957 路径、103 份当前 Markdown）、`check:private`（paths-only，0 违规）、`check:ai`（10 skills、78 操作）与 `git diff --check` 通过。三份归档与原正文逐项比对通过，仅调整移动后的相对链接。本轮文档保存到私有 `main`，提交见 Git 历史；没有发布标签或制品。未修改业务代码、用户数据或运行服务。

## 最近实现与验收索引

| 能力 | 实现提交 | 证据 |
| --- | --- | --- |
| 系统与主题在线更新 | `4147f05` | [集成验收](docs/evidence/online-update-2026-09-08.md)、[宿主](docs/evidence/online-update-host-2026-09-08.md)、[来源](docs/evidence/online-update-feed-2026-09-08.md) |
| 受限 AI 操作与 skills | `91f9deb` | [AI 验收](docs/evidence/ai-operations-2026-09-07.md) |
| 浏览器安装维护 | `4c06a3a` | [安装验收](docs/evidence/browser-installation-2026-09-07.md) |
| Go 迁移与执行器 | `354a7ba`、`131f7ba` | [迁移验收](docs/evidence/go-migration-development-2026-09-07.md)、[资源实测](docs/evidence/go-resource-matrix-2026-09-07.md) |

上表引用已有证据，本轮没有重跑业务测试。在线更新一轮本机基础 430 项无跳过，CI 为 429 通过与 1 项媒体工具环境跳过；两者不混为同一结果。实际外部环境与生产切换条件见[发布准备](docs/release-readiness.md)。

完整过程、当时失败与最终修复记录见[截至本轮前的进度](docs/archive/progress-2026-09-08.md)；继续工作前核对[开发交接](docs/codex-handoff.md)中的环境归属和实时状态。
