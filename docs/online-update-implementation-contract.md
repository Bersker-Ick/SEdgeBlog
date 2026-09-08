# 在线更新实施契约（2026-09-08）

以 online-update-design/spec/sources-ai 为验收规格。唯一请求 schema 为 packages/contracts/src/updates.ts，Go 通过原有导出工具生成；宿主 IPC 统一 internal/updateprotocol，禁止另造 HTTP/AI schema。

## 冻结的协作归属

- 集成者：packages/contracts、所有依赖/锁文件/Go 生成物、核心 httpapi/security/agentapi、数据库迁移/维护门/进程租约、CLI 机器进度、总体验收和交接。
- 来源实现：internal/updatefeed 全部、tools/update-release 全部、发行工作流（仅手动触发）。负责网络、TUF、附件签名、OCI 验证与导入、镜像同步。不可编辑 go.mod/go.sum，所需依赖交集成者锁定。
- 宿主实现：internal/updater 全部、cmd/sedge-updater、tools/install、独立进度网关。负责持久计划/事务、Docker 候选/切换/恢复、宿主管理与接管。不可编辑核心 httpapi、main 或 Go 依赖。
- 前端与 skill：apps/admin 全部、integrations/ai/skills/sedge-update、integrations/ai/tools/check-bundle.py 与 AI manifest（与集成者协调摘要）。负责系统/来源/主题实际流程及技能包。

## 固定接口

宿主 /v1/{action} 接收 updateprotocol.Request，通道 HMAC 覆盖原始字节，过期/nonce/实例/epoch 均验证。response 使用 Response{data,error}。核心使用 Caller.Call(ctx,action,Actor,payload)，Client 构造由宿主方提供 NewClient(socketPath,credentialFile,instanceID,epoch)。错误类型 updateprotocol.Error。返回对象不包多层 data。所有 ID 为 UUID，digest 为 SHA256 小写 hex。

action: status/check/plan/download/apply/operation/cancel/policy/source-list/source-probe/source-plan/source-apply/theme-list/theme-plan/theme-fetch/recovery-plan/recover/diagnose/repair-plan/repair/verify/progress-grant。核心 payload 使用 updates.ts；源实现与宿主通过下列接口协作，签名 release 类型在 updatefeed 内部由来源实现提供，映射符合共享 schemas。必要额外字段向集成者申请。

来源向宿主提供 Service：Check(ctx) (catalog,error), Download(ctx,releaseID,dest) (verified bundle,error), Probe(ctx,profile,budget) (result,error)。实际类型/构造由两方协调一次确定，宿主不可用假文件冒充已验签制品。宿主把 trusted release 转为系统计划，由宿主重算兼容与环境基线。前端使用标准 /api/admin/updates 和 /api/admin/theme-updates 路由（当前注册见下表），核心返回不可用状态时提供宿主启用说明，不模拟成功。

系统 status: managed/enabled/current{version,generation,platform}/policy/sourceProfile/lastCheckedAt/releases/activeOperation/blockers。plan: planId/digest/releaseId/version/baseGeneration/sourceProfileRevision/expiresAt/blockers/changes/backupImpact/maintenance。operation: operationId/kind/releaseId/phase/sequence/createdAt/updatedAt/error?/checks[]/result?/recoveryActions[]。主题 list: {releases:[]}; 来源 list: {profiles:[],activeRevision,probes:[]}。API 不返回路径/凭据/原始 provider 错误。

全流程本地隔离。真实受管 Docker 验收、故障注入与旧授权拒绝均须完成；未发布真实生产制品不得声称生产更新已可用。

## 当前后台路由

以下路由由[Go 更新处理器](../apps/core-go/internal/httpapi/updates.go)注册，请求字段直接使用 `packages/contracts/src/updates.ts`，不从设计示例复制第二套 schema。均需后台会话和相应权限，写请求保留 CSRF；表中二次验证是额外要求。机器调用仍通过能力目录，不调用后台批准接口。

| 方法与路径 | 请求 schema | 二次验证 |
| --- | --- | --- |
| `GET /api/admin/updates/status` | 无请求体 | 按会话与权限检查 |
| `POST /api/admin/updates/check` | `UpdateCheckInputSchema` | 按会话与权限检查 |
| `PUT /api/admin/updates/policy` | `UpdatePolicyInputSchema` | 按会话与权限检查 |
| `POST /api/admin/updates/plans` | `UpdatePlanInputSchema` | 按会话与权限检查 |
| `POST /api/admin/updates/downloads` | `UpdateExecuteInputSchema` | 按会话与权限检查 |
| `POST /api/admin/updates/apply` | `UpdateExecuteInputSchema` | 需要 |
| `GET /api/admin/updates/operations/{id}` | 无请求体 | 按会话与权限检查 |
| `POST /api/admin/updates/operations/{id}/cancel` | `UpdateCancelInputSchema` | 按会话与权限检查 |
| `POST /api/admin/updates/recovery-plans` | `UpdateRecoveryPlanInputSchema` | 按会话与权限检查 |
| `POST /api/admin/updates/recover` | `UpdateRecoverInputSchema` | 需要 |
| `GET /api/admin/updates/sources` | 无请求体 | 按会话与权限检查 |
| `POST /api/admin/updates/sources/probe` | `UpdateSourceProbeInputSchema` | 按会话与权限检查 |
| `POST /api/admin/updates/sources/plans` | `UpdateSourcePlanInputSchema` | 按会话与权限检查 |
| `POST /api/admin/updates/sources/apply` | `UpdateExecuteInputSchema` | 需要 |
| `POST /api/admin/updates/progress-grants` | `UpdateExecuteInputSchema` | 需要 |
| `GET /api/admin/theme-updates` | 无请求体 | 按会话与权限检查 |
| `POST /api/admin/theme-updates/plans` | `ThemeUpdatePlanInputSchema` | 按会话与权限检查 |

## 历史构建运行时

签名 manifest 的 `runtimeBindings[platform].historicalBuild` 为可选能力声明，缺省视为不支持。宿主仅对明确支持的目标准备历史构建绑定，候选核心还需返回 `historicalBuildRuntimes`，证明已按启动配置固定对应构建器。已发布主题使用的 `publishedThemeRuntime` 必须保持可用后才允许提交。

`executors.json` 的 `connections[].legacyBuild` 按主题 runtimeDigest 映射既有四字段执行器 binding，沿用同连接的控制器。`templates.json` 的 build 历史列表保留固定 image/executorDigest，最多 16 项；不允许历史映射占用当前 runtime。普通文章发布继续使用冻结主题的构建器，新主题预览使用当前构建器。
