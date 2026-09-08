# AI 操作能力实施契约

2026-09-07，用户已授权开始开发。基线 `db45e83`，工作区干净。本契约将[设计](ai-operations-design.md)转入 A–D 实施；后台内置对话与新会员体系仍为独立扩展。生产部署与切换不在本轮范围。

## 文件归属

- 集成者：`packages/contracts`、Go 数据库迁移、所有依赖/锁文件、`internal/agentapi`、`internal/httpapi/agent*.go`、App/main 注册、发布候选/领域任务授权关联、诊断/修复、恢复/Node 兼容、最终验证与交接。
- 认证任务：`internal/security` 的机器身份、PAT、OAuth、相关测试；不直接编辑 database migration。向集成者提交 SQL，统一纳入 Go 迁移。
- 连接任务：`internal/mcpadapter`、`internal/aiclient`、`integrations/ai`、相关 tests；不修改 main.go、依赖/锁文件或 contracts。
- 后台任务：`apps/admin/src/views/AgentAccess.vue`、专用组件及测试；允许修改 main.ts/App.vue 增加 `/ai` 导航。不修改旧业务页面、全局样式或共享 contracts。

共享 schema、锁文件和数据库由集成者统一协调。各任务不提交推送，不访问既有真实内容数据，不云端发布。仅创建自己的隔离测试数据。

## 统一操作入口

机器 API 以 `/api/agent/v1` 为前缀。`GET /context` 返回 `{data:{instanceId,apiVersion:"1",account:{id,username,role},grant,...}}`；`GET /capabilities` 返回 `{data:{operations:[...]}}`。具体操作由 `POST /operations/{name}` 调用，body 是该操作的严格输入对象，写入含 `operationId`。保留 GET `/operations/{id}` 查询回执。业务友好路径在集成时映射到同一命令，不复制 handler。

操作描述包含 `name`（如 `content.save`）、`toolName`（如 `sedge_save_draft`）、`title`、`description`、`inputSchema`、`schemaName`、`capability`、`readOnly`、`approval`（none/required/step_up）。输入 schema/目录由唯一的 `packages/contracts/src/agent-operations.ts` 生成。调用成功统一 `{data:...}`，失败延续 `{error:{code,message,details?}}`。后台只显示账号可授予的操作。

MCP adapter 自身不鉴权，宿主包裹认证并在 context 放 Principal，每次 List/Call 再校验。adapter 接口：`Tool{Name,Title,Description string; InputSchema map[string]any; ReadOnly,Destructive,Idempotent bool}`；`Backend` 方法 `Tools(context.Context)([]Tool,error)`、`Call(context.Context,string,json.RawMessage)(any,error)`；`NewHTTP(Backend) http.Handler` 与可测试的 STDIO 运行入口。tool Name 使用 toolName，HTTP path 使用 operation name。

CLI 包提供 `Run(context.Context, []string, io.Reader, io.Writer, io.Writer) error`；args 首项为 `ai` 或 `mcp`，集成者在 main.go 委托。profile 通过明确配置文件指定 URL、instanceId 和 credentialFile。不得把本机文件路径发送给远端当服务器路径；禁止重定向带凭据和输出 token。STDIO 桥接只调用 HTTP，不打开 DB。

在线更新的宿主协议、停机进度和主题运行时约束另见[在线更新实施契约](online-update-implementation-contract.md)，仍复用本操作目录及同一批准流程。

## 身份契约

Security 提供 `AuthenticateAgent(*http.Request)(*Principal,error)`、`WithPrincipal(context.Context,*Principal) context.Context`、`AuthorizeAgentOperation(context.Context,*Principal,string) error`、`AgentGrantFor(context.Context,*Principal)(any,error)`。Principal 扩展 `AgentGrantID`、`AgentOperation`、`AgentApprovalID` 字符串，所有 Recheck 路径保留并重新验证。机器身份不替代浏览器会话，旧 Require 不接受 Bearer。

操作目录由 `SetAgentOperations([]AgentOperationPermission)` 注入，结构为 `Name,Capability string; ReadOnly bool`。grant 限制 exact operation IDs，业务能力/归属继续由 Authorize 检查。scope 包含 own/all/selected 的内容约束、contentIds/targetIds/storagePolicyIds、maxUploadBytes/maxBatchItems。agent 未指定操作时不能直接执行领域业务。机器 RequireStepUp 默认拒绝；集成者可通过 `SetAgentApprovalCheck(func(context.Context,*Principal)error)` 注入验证具体已批准计划的回调。

`GET /api/admin/agent-grants` 返回当前账号的 grant 数组。POST 同一路径 body 为 `{updateScope?,name,operations,contentScope,contentIds,targetIds,storagePolicyIds,maxUploadBytes,maxBatchItems,expiresAt}`；需要浏览器 CSRF 和近期二次验证，返回 `{data:{grant,token}}`，token 只交付这一次。DELETE `/{id}` 撤销自己的 grant。Grant 输出字段 `updateScope?,id,name,operations,contentScope,contentIds,targetIds,storagePolicyIds,maxUploadBytes,maxBatchItems,expiresAt,createdAt,revokedAt`；revokedAt 可 null，秘密不列出。

可选 `updateScope` 的结构由 `AgentUpdateScopeSchema` 定义，限制来源、版本类别、渠道、预算和修复动作；更新操作仅在宿主 Caller 配置可用且授权范围允许时提供。旧授权不会自动扩权。

OAuth 使用经核对的成熟 Go OAuth 组件，授权码+PKCE、短 access token、刷新轮换、资源/issuer/client绑定。先支持明确预注册 public client，元数据宣告必须与实际实现一致；没有实现的注册方式不广告。账号登录、近期验证、本人明确同意后签发范围受限 grant。认证任务先通知集成者准确 SQL 和 consent HTTP 类型，再补 UI；不另造共享 schema。

## 管理端计划与批准

`GET /api/admin/agent-catalog` 返回 `{data:{operations:[...],instanceId,availableTargets:[],availableStoragePolicies:[]}}`。GET `/api/admin/agent-plans` 与 `/agent-operations` 返回各自数组；只列当前账号记录。计划字段 `{id,operation,title,state,digest,createdAt,expiresAt,summary,changes,requiresStepUp,result?}`，changes 为安全显示的 `{label,before,after}[]`，不允许 HTML。

POST `/api/admin/agent-plans/{id}/approve` body `{digest}`；POST `/reject` body `{digest}`。本人会话+CSRF，requiresStepUp 时保留原规则。浏览器页面只批准，不在本人不知情时自动执行；AI 再以原计划/操作号执行。AI Bearer 不可调用此批准端点。计划 digest/修订/目标变化后旧批准无效。

## 验证与交付

先冻结上述接口再并行。各模块提供真实功能及失败/撤权/恢复测试；集成者按 CONTRIBUTING 执行完整 verify、Go/native、容器、浏览器与实际 MCP/CLI 验收。技能需要独立行为验证，生成 schema 或工具列表成功不算用户任务完成。契约变更由集成者更新本文并通知调用方。
