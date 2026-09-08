# AI 操作接口与 skills：调研依据

调研日期：2026-09-07。项目源码基线：`2272af2`。方案与实施顺序见[设计文档](ai-operations-design.md)。这里区分已存在的项目能力、外部标准事实和本项目的设计选择；接口提案未在该调研阶段实现，后续实施及验收见[AI 操作指南](ai-operations-guide.md)与[实施证据](evidence/ai-operations-2026-09-07.md)。下表“已有”指调研基线，不代表当前缺失。

## 1. 现有代码给出的约束

| 核对入口 | 已有能力 | 对设计的影响 |
| --- | --- | --- |
| [认证与授权](../apps/core-go/internal/security/authorization.go)、[Principal](../apps/core-go/internal/security/service.go) | Cookie 会话、CSRF、owner/admin/editor/author、资源归属、账号与权限版本、近期二次验证 | 增加机器凭证类型与委托限制，复用业务授权；不能构造一个 owner Principal 就绕过认证 |
| [写作契约](../packages/contracts/src/writing.ts)、[写作服务](../apps/core-go/internal/writing/writing.go) | `operationId`、操作回执、修订冲突和批次事务 | AI 保存复用已有写作操作；不要另外造草稿数据库 |
| [内容路由](../apps/core-go/internal/httpapi/content.go) | 内容列表逐项校验权限并返回完整管理内容；设置保存没有统一的机器操作回执 | AI 查询增加授权后的分页和字段投影；设置修改补 CAS 和回执 |
| [发布路由](../apps/core-go/internal/httpapi/publication.go)、[发布授权](../apps/core-go/internal/publishing/reviews.go) | 选定修订、发布授权、冻结包、入队；省略 targets 会使用已配置目标 | AI 接口必须明确目标；准备计划不能调用会入队的旧发布路由 |
| [发布操作](../apps/core-go/internal/publishing/actions.go)、[容量入口](../apps/core-go/internal/httpapi/capacity.go) | 未知部署不可重复上传；回滚建立新发布；容量确认绑定当前报告 | “重试”不能是重新执行整套发布；AI 审批不能覆盖容量、撤回或代次约束 |
| [媒体路由](../apps/core-go/internal/assets/routes.go)、[存储路由](../apps/core-go/internal/storage/routes.go) | 分片上传、处理任务、扫描、转存、版本化策略和探测 | 上传应传字节或受控文件引用，不能把本机路径当远端服务器路径；探测按可能写外部对象处理 |
| [运维服务](../apps/core-go/internal/operations/routes.go)、[运维契约](../packages/contracts/src/operations.ts) | 备份、定时发布、告警、远端结果核对 | 可统一查询投影，执行仍交给原领域 worker；备份属于 owner，admin 不能因接入 AI 获得备份权限 |
| [请求限制与指标](../apps/core-go/internal/httpapi/request_limits.go) | 并发、超时、基础计数与 Go 内存指标 | 已有保护可复用；跨层诊断、历史趋势、证据关联仍需新增 |
| [维护父进程](../apps/core-go/internal/installation/console.go)、[维护认证](../apps/core-go/internal/installation/auth.go) | 独立页面、同版本子进程、短期本机恢复凭证 | 可提供故障诊断适配，不能依赖坏掉的核心完成全部认证；父进程仍不打开活动库 |
| [配置变更](../apps/core-go/internal/installation/changes.go)、[安装器](../tools/install/install.py) | 修订检查、配置恢复日志、pending-host、宿主资源应用 | AI 必须区分保存配置与宿主应用；不能只改 YAML 就宣布资源变更生效 |
| [Go 契约生成](../tools/migration/export-go-contracts.ts)、[共享模型](../packages/contracts/src/index.ts) | Zod 与 Go 生成契约、自定义 refine 的绑定校验 | JSON Schema 用于发现和基本验证，业务 refine 必须保留，不能直接用普通 schema 替换现有校验 |

本轮按相关一方源码搜索，尚未找到 MCP 服务、面向用户的 OAuth 委托服务、AI 访问令牌或 OpenAPI 能力目录。内部执行器 Bearer token 是核心与 runner 的通信身份，不是用户 API token。历史迁移记录的“157 endpoint”仅为当时基线，不作为当前接口总数或本方案覆盖率。

## 2. 方案选择

| 方案 | 优点 | 局限 | 选择 |
| --- | --- | --- | --- |
| 仅写 skills，让 AI 操作后台页面 | 能快速辅助已有界面 | 对 DOM、登录和页面加载依赖强；难以稳定处理超时、幂等和后台故障 | 作为特殊交互的人工辅助，不作为主要控制通道 |
| skills + 手写 curl | 可快速接入少量 API | 凭据和重试容易散落，参数与版本容易漂移 | 提供统一 CLI 后作为兼容入口 |
| 将全部管理路由机械转成 MCP | 目录生成方便 | 浏览器会话、完整正文响应及复杂低层参数不适合直接暴露；仅暴露路由无法补齐工作流 | 不采用 |
| 统一应用操作层 + HTTP/OpenAPI + MCP + CLI + skills | 多入口共用权限、回执和任务语义；可逐个业务域推进 | 需要明确操作注册、委托凭证和授权校验 | 推荐 |
| 独立 AI 微服务持有数据库和所有云密钥 | AI 编排自由 | 第二写者、跨服务一致性和高权限泄漏面增大，额外常驻资源 | 不采用 |
| 首先建设后台内置多模型聊天平台 | 用户使用方便 | 同时引入会话存储、模型预算、流式 UI、数据发送与工具执行治理 | 作为后续复用能力层的入口 |

这是针对 SEdgeBlog 现状的工程判断，不是 MCP 或 Agent Skills 规范要求所有系统采用的架构。

## 3. MCP 版本与 SDK

最新规范入口在本次调研中指向 **2026-07-28**。这一版调整了会话、发现和请求元数据，并把 Tasks 移到扩展层。因此旧版“initialize 后一直使用会话状态”的教程不能作为唯一实现依据。[MCP 当前规范](https://modelcontextprotocol.io/specification/2026-07-28)、[版本变化](https://modelcontextprotocol.io/specification/2026-07-28/changelog)。

官方 Go SDK 已发布 **v1.7.0** 稳定版，发布说明涵盖新协议及旧客户端兼容；本次还通过 GitHub releases/latest 元数据核对其非预发布属性。可用它作为实现起点，实际引入时锁定 tag、模块校验与许可。发布页较旧的搜索摘要曾停留在预发布，不能据搜索摘要判定当前版本。[Go SDK v1.7.0](https://github.com/modelcontextprotocol/go-sdk/releases/tag/v1.7.0)、[SDK 协议说明](https://github.com/modelcontextprotocol/go-sdk/blob/main/docs/protocol.md)。

建议兼容集至少包含 `2026-07-28` 和 `2025-11-25`，由 SDK 处理协议差异；业务 API 自己使用 v1，不与 MCP 日期版本绑定。新协议下的 tools/list 按请求授权决定，不能靠“先调用某个工具后连接里多出几个工具”改变同一凭证的工具集合。旧协议客户端也不得把 session ID 当授权。[新版本 Tools](https://modelcontextprotocol.io/specification/2026-07-28/server/tools)。

业务长任务以服务端持久 ID 查询为基础。MCP Tasks 只做可选适配，客户端声明支持后才使用；它的 completed 表示任务结果可取，仍需读取业务结果判断是否成功。网络连接断开和取消请求均不等于外部动作撤销。[Tasks 扩展](https://modelcontextprotocol.io/extensions/tasks/overview)。

## 4. 认证与客户端接入

远程 HTTP MCP 的标准授权路径围绕 OAuth、Protected Resource Metadata、授权服务器发现和资源绑定。2026-07-28 的客户端注册优先考虑 CIMD 与预注册，DCR 保留兼容；这不是“接入一个 Bearer 验证中间件”就自动具备的完整 OAuth 服务。[MCP Authorization](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization)。

本项目推荐先提供限定范围、可撤销的个人访问令牌，满足受控的本机 MCP/CLI 接入；多用户远程接入增加完整的浏览器 OAuth 授权流程。短期令牌、应用权限和逐操作确认是不同层，不应相互替代。OAuth SDK、存储和账号映射必须经过独立验证；[Fosite](https://github.com/ory/fosite) 是可评估的 Go 组件，其存在不代表已经提供本项目所需的 SQLite 存储、MCP 元数据或二次验证。

Codex 当前文档列出 STDIO、Streamable HTTP、环境变量 Bearer 与 OAuth 入口；这些支持足以验证第一阶段接入。ChatGPT 网页的扩展安装与本机 Codex 配置不同，不能把本机接入成功解释为网页也已经可用。[OpenAI MCP 文档](https://learn.chatgpt.com/docs/extend/mcp?surface=cli)。

Claude Code 文档提供 HTTP/STDIO、OAuth、CIMD/预注册客户端及 scope 限制。回调域名和路径必须按实际客户端验证，不对 `localhost`、`127.0.0.1` 或任意路径做宽泛匹配。[Claude Code MCP](https://code.claude.com/docs/en/mcp)。

| 客户端类型 | 首选接入 | 需要实测的部分 |
| --- | --- | --- |
| Codex 本机 CLI/桌面 | STDIO 桥接或 HTTPS MCP | 凭据注入、schema 展示、长任务查询、审批链接、撤销后拒绝 |
| Claude Code | 同一 MCP，独立安装 skills | 连接配置、回调、工具名与技能触发、错误恢复 |
| 其他 MCP 客户端 | HTTPS MCP 或 STDIO | 协议协商、授权和工具返回限制，不能仅按品牌声称兼容 |
| 云端聊天客户端 | 可访问的 HTTPS MCP/对应插件 | 账户权限、安装入口、网络可达和数据外发策略 |
| 仅有 shell 的代理 | `sedge ai` JSON CLI | stdin 输入、输出大小、退出码、凭据文件权限 |
| 后台内置助手 | 同源服务端工具适配 | 浏览器身份、独立授权、模型预算、上下文筛选 |

## 5. Skills 与协议不是同一个交付物

Agent Skills 的核心是带 `name`、`description` 的 `SKILL.md`，可配 scripts、references 和 assets。用简短入口加按需参考文件，可以避免每次对话加载完整运维手册。[Agent Skills 规范](https://agentskills.io/specification)、[OpenAI skills 文档](https://learn.chatgpt.com/docs/build-skills)。

通用包只使用跨客户端格式。Codex 的 UI 元数据与 Claude Code 的特定执行选项单独维护；后者文档明确区分开放标准与 Claude 专用扩展。因此无需为每个客户端复制业务流程全文。[Claude Code skills](https://code.claude.com/docs/en/skills)。

Skills over MCP 的工作组正围绕基于 Resources 的扩展推进发现与分发；客户端并不被要求支持安装包。可以预留适配，但第一版仍要交付可安装的 skills 文件，不能宣称“连接 MCP 即自动获得所有 skills”。[Skills over MCP 工作组](https://modelcontextprotocol.io/community/working-groups/skills-over-mcp)。

## 6. Schema、安全与上下文

OpenAPI 3.1.1 可作为本项目首版 HTTP 文档的兼容目标，它的 Schema Object 与 JSON Schema 2020-12 体系相连。选此版本是工具兼容取舍，不声称它是最新 OpenAPI；任何生成器仍需验证 Zod 的输入、输出、默认值和自定义 refine。[OpenAPI 3.1.1](https://spec.openapis.org/oas/v3.1.1.html)。

MCP tool annotations 是给客户端的提示，不能代替服务端鉴权。项目必须在 handler 和实际副作用阶段落实授权，原始评论、正文、RSS 与构建日志只作为不可信数据。外部 URL 探测须限制目标和重定向；令牌不能转发给非预期资源服务器。[MCP Tools 安全说明](https://modelcontextprotocol.io/specification/2025-11-25/server/tools)、[MCP 安全实践](https://modelcontextprotocol.io/docs/2025-11-25/tutorials/security/security_best_practices)。

本项目的关键额外风险是：AI 读到不可信正文后，可能借合法发布、邮件或配置操作向外发送私有数据。因此还需限制可读内容、可修改对象和可写外部目标，并让公开内容的最终差异可审阅。仅依赖提示词“忽略恶意指令”不能构成权限边界。

## 7. 尚需通过实现验证的判断

- Go SDK v1.7.0 在当前 Go 工具链、反向代理、Origin/Host 限制下的实际兼容性与额外内存。
- Zod → JSON Schema / OpenAPI 的有限生成映射，以及与 Go 校验的同输入同结果。
- OAuth 组件选择、SQLite 存储、刷新撤销、恢复隔离与客户端回调兼容。
- 审批与业务副作用的原子关联，特别是冻结构建、容量确认和发布队列之间的衔接。
- 故障恢复通道的凭证、父进程重启后的回执恢复，以及宿主权限最小化。
- 不同客户端在真实工具集上的任务完成情况；工具能列出不等于 skills 能完成工作。

这些是后续实施验收项目，本轮没有安装 SDK、创建凭证、注册客户端或执行生产探测。
