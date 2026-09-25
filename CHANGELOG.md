# Changelog

## Unreleased — 2026-09-25

### Security

- 收紧恢复码会话的敏感操作边界：Node 与 Go 核心现在会在读取请求体前要求近期 step-up，阻止恢复会话修改站点设置、插件/AI 配置、订阅源、分析/审核设置、主题及主题预览，并阻止直接创建 AI 摘要任务。
- 保留恢复会话的只读查询能力；普通只读列表不额外要求二次验证。
- 增加 Node 与 Go 回归测试，覆盖恢复会话的 `STEP_UP_REQUIRED` 响应和插件只读访问。
- Go `restore-checkpoint` 候选数据库现在轮换 `go_execution_state` epoch，释放旧执行任务并清理关联执行缓存，避免旧 receipt 在恢复后继续生效。
- 更新 IPC 与核心控制 nonce 增加过期清理、容量上限和定期回收；updater Gateway 增加请求头、读写、空闲超时及 header 大小限制。
- 将发布工具 `@sedge/publisher` 的 Wrangler 固定版本升级至 `4.140.0`，同步其 Miniflare/Workerd 依赖，移除 npm audit 报告的高危传递依赖。
- Node/Go 扩展 worker 现在校验 lease 到期时间，并以 owner、状态和 lease 条件保护结果写回，阻止过期 worker 覆盖新 worker 的结果。
- 停用的更新来源现在不能继续用于目录检查或来源探测；显式候选探测仍可用于启用前的验证。
- 普通更新计划拒绝不高于当前版本的降级目标；镜像同步拒绝缺失或回退的签名 metadata role；apply 阶段强制刷新 catalog，不复用短期撤销缓存。
- 修正 updater worker 完成状态与安装锁释放顺序，避免恢复流程观察到短暂的 `installation busy` 竞态。
- Cloudflare 与 EdgeOne 发布目标现在要求明确项目身份；Node/Go 两端都严格核对部署环境、分支、项目 ID 和 EdgeOne `Env`/`UsedInProd`，Cloudflare 分支配置不再动态跟随平台变更。
- 发布产物 inventory、manifest、provider JSON、公开部署资源和清理响应增加有界读取；Cloudflare/EdgeOne 部署核对支持有上限的分页，避免异常响应或历史部署列表造成资源耗尽。
- 停用来源现在同时阻止 scheduler、自更新、下载和 retry-download；待启动恢复未解决时后台不再推进检查，并记录活动来源修订/摘要，配置损坏或摘要不一致时 fail-closed。
- 制品与 OCI 完整性 quarantine 按来源摘要和 metadata/artifact/image 分类持久化，来源切换或重启不会丢失隔离状态。
- 来源 apply 在提交前记录 from/to profile 摘要；进程中断后按活动来源头恢复为成功、失败或 `RECOVERY_REQUIRED`，避免配置已切换但回执显示失败。

### Verification

- `npx tsx --test tests/advanced-security-audit.test.ts` — 13 passed.
- `go test ./internal/httpapi ./internal/security` — passed.
- `go test ./internal/updater` — passed.
- `go test ./internal/httpapi ./cmd/sedge-updater` — passed.
- `npm run verify` — 437 tests passed; admin build passed.
- `npm run verify:go` — Go vet/race, 36 HTTP differential cases and 3-stage takeover rehearsal passed.
- `npm run check:repository`, `npm run check:private`, `npx tsc --noEmit` and `git diff --check` — passed.
- `npm ci` and `npm audit --omit=dev --audit-level=moderate` — 0 vulnerabilities.
- `npx tsx --test tests/extensions-core.test.ts` — 20 passed; `go test ./internal/extensions` — passed.
- `go test -race ./internal/updater -run TestCrashRecoveryEveryDurablePhase -count=5` — passed.
- `npx tsx --test tests/publisher.test.ts tests/publisher-storage.test.ts tests/review-publishing.test.ts` — 26 passed; `go test ./internal/providers ./internal/releaseworker` — passed.
- `go test ./internal/updater ./internal/updatefeed` — source gate, source commit recovery and quarantine persistence tests passed.

本轮尚未发布版本、镜像或生产变更。
