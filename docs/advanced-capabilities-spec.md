# 五项进阶能力实施规格

本文件对应[设计总览](advanced-capabilities-design.md)，保留实施前的设计规格。后续已完成开发，实际共享接口见[实施契约](advanced-implementation-contract.md)，已验证范围见[验收记录](evidence/advanced-capabilities-2026-09-06.md)。下列数值是初始工程预算，须通过目标机测量后调整；数据库迁移版本在实际实施时顺序分配。

## 1. 与现有代码的连接

| 当前入口                                                          | 已有能力                                          | 扩展要求                                                         |
| ----------------------------------------------------------------- | ------------------------------------------------- | ---------------------------------------------------------------- |
| `apps/server/src/auth.ts`、`accounts.ts`、`app.ts`                | scrypt、24 小时会话、稳定 accountId、密码二次验证 | 分步认证、会话强度与账号权限；不要在密码验证后无条件创建完整会话 |
| `apps/server/src/writing.ts`、`content.ts`                        | 操作回执、baseRevision、选定修订和发布队列        | 回执返回前重新授权，绑定内容归属和审核授权                       |
| `apps/server/src/media.ts`、`media-routes.ts`                     | 唯一对象、上传回执、图片引用和归档                | 增加素材/变体/附件模型，保持旧数组及单图片响应兼容               |
| `apps/admin/src/views/Editor.vue`、`CodeEditor.vue`               | 自动保存、跨标签页恢复、插图锚点                  | 抽出编辑器适配层，两种编辑视图共享一个保存控制器                 |
| `packages/render/src/index.ts`                                    | Markdown/HTML 白名单渲染、公式/代码               | 新媒体节点必须转换到同一渲染链，不引入 MDX 执行                  |
| `packages/theme-sdk/src/scripts/navigation.ts`、`enhancements.ts` | 连续导航、Pagefind 搜索                           | 统一页面展示事件和搜索完成事件，独立挂接统计                     |
| `apps/server/src/operations.ts`、`worker.ts`、`archive.ts`        | 持久任务、所有权租约、完整归档恢复                | 任务重新授权、新文件清单、恢复后新凭据/统计/审核处理             |

所有新 API 沿用 `{data}` / `{error}`、同源后台会话与 CSRF。字段继续由 `packages/contracts` 导出；新字段以可选兼容为先，不直接提高旧公开包的最低格式要求。角色、凭据、原始统计和审稿意见只存在于核心数据库，不能进入 `PublishedBundle`。

## 2. 账号、安全与认证

### 2.1 数据建议

保留现有 `admins` 和 `account_ids` 作为兼容入口，先为全部历史账号补齐稳定 ID。新增表使用 `account_id` 外键；不要继续让名为 username 的列同时承载用户名和 UUID。

| 表                       | 关键字段与约束                                                                                                                                        |
| ------------------------ | ----------------------------------------------------------------------------------------------------------------------------------------------------- |
| `account_profiles`       | account_id、role、status、security_version、permissions_version、verified_email、created_at；唯一 account_id                                          |
| `auth_challenges`        | id、purpose、account_id、challenge_digest/expected_challenge、browser_binding_hash、expires_at、attempts、consumed_at、security_version；单次事务消费 |
| `account_totp`           | account_id、encrypted_secret、key_id、last_accepted_step、enabled_at；每账号一个有效配置                                                              |
| `account_passkeys`       | credential_id UNIQUE、account_id、public_key BLOB、counter、transports、device_type、backed_up、name、created_at、last_used_at                        |
| `account_recovery_codes` | account_id、code_hash UNIQUE、used_at；只保存高熵恢复码摘要                                                                                           |
| `session_security`       | token_hash、auth_method、auth_time、step_up_time、security_version、permissions_version、device_label；对应现有 sessions                              |
| `security_events`        | account_id、event、occurred_at、coarse_network、browser_family、result、acknowledged_at；不保存密码/OTP/challenge 响应                                |

TOTP 新登记保存为短期 pending，首次验证成功后才启用；更换时旧配置继续有效直到新配置确认，随后原子替换并撤销旧会话。

TOTP 使用库实现，建议 6 位、30 秒周期、最多前后一个周期偏差；校验成功与 `last_accepted_step` 更新同事务，禁止同一时间步重放。连续失败同时按账号、挑战、受信代理解析后的来源限流；失败计数不能被业务回滚清除。

TOTP secret 必须可用于验证，不能只做散列：使用 AEAD 加密及独立挂载的密钥环，AAD 绑定 accountId 与用途，记录 key_id 支持轮换。密钥不放数据库、公开包、普通导出或同一数据归档；运维另外安全保存。缺少密钥时提示使用通行密钥或离线恢复，不能静默关闭两步验证。恢复码至少 128 位随机熵，每批 10 个，明文只在生成时展示。

### 2.2 登录状态机

```mermaid
flowchart TD
  P[提交用户名和密码] --> V{密码正确且账号有效}
  V -->|否| X[统一错误与限流]
  V -->|未启用两步验证| S[建立完整会话]
  V -->|已启用| C[短期预认证挑战]
  C --> T[动态口令或一次性恢复码]
  T --> R{事务核对账号版本并消费挑战}
  R -->|成功| S
  K[通行密钥断言] --> W{校验 origin RP ID challenge 用户验证}
  W -->|成功并再次核对账号版本| S
```

挑战生成和验证均绑定 purpose，挑战内容只保留完成验证所需字段，验证后原子消费；不能只删除内存中的挑战。

预认证挑战有效期建议 5 分钟，使用独立 HttpOnly Cookie 绑定当前浏览器、用途与账号；该 Cookie 不能通过 `/api/admin/*` 鉴权。选项/验证请求校验精确 Origin，登录和预认证流程同样防跨站提交；不能仅依赖完整会话的 CSRF 中间件。

Passkey 采用 SimpleWebAuthn，登记与登录均要求 user verification。显式设置合法 RP ID 和精确 Origin 列表，禁止动态信任请求 Host、通配 Origin 或主题预览子域。记录备份状态与计数器，按库对同步凭据的语义验证，不自写“计数器必须每次大于零”的规则。无账号名的登录可使用可发现凭据；返回统一错误避免凭据/账号枚举。

敏感操作采用最近 5 分钟的 step-up：启停 TOTP、登记/移除 Passkey、重发恢复码、修改邮箱/密码、角色变更、备份下载。已启用 MFA 时须验证现有强因素；首次登记可在确认当前密码后完成。恢复码不能单独取代密码；通过恢复码进入会话后提示轮换恢复手段。

不默认设“30 天跳过 MFA”。登录提醒先支持新凭据、密码/MFA 变更、未知设备成功登录和短时失败激增；来源变化只是风险信号，不做精确地理定位或简单跨国封禁。安全邮箱需一次性验证；未配置 SMTP 时站内事件仍可用，不能显示“邮件已通知”。发送复用持久任务的明确失败/未知结果语义，按事件 ID 去重；不让失败登录洪水触发邮件轰炸。

### 2.3 提议接口

- `POST /api/auth/login`：兼容未启用 MFA 的完整会话；启用时返回 `{next:'totp',challengeId,expiresAt}`，不返回管理 CSRF。
- `POST /api/auth/mfa/verify`：challengeId + code；成功创建完整会话。
- `POST /api/auth/passkeys/options`、`POST /api/auth/passkeys/verify`：一次性登录仪式。
- `POST /api/admin/security/step-up`；`GET /api/admin/security`。
- `POST /api/admin/security/totp/setup`、`.../confirm`、`DELETE .../totp`。
- `POST /api/admin/security/passkeys/options`、`.../verify`；`PATCH/DELETE .../passkeys/:id`。
- `POST /api/admin/security/recovery-codes/rotate`；`POST .../email/request`、`.../email/confirm`；`GET .../events`。

现有 `reset-password` 只重置密码，不能自动清除 MFA。另设计离线 `recover-account`：本地所有者访问、明确选择账号和恢复因素，旋转 security_version，撤销全部会话/挑战、生成审计记录。新所有者转让同样需要现有强因素，不存在只凭管理账号的隐式提权。

恢复备份时撤销会话、挑战和未发安全邮件，保留加密 TOTP 配置与 Passkey 公钥，但先进入本地受保护的恢复检查状态。恢复会让过去用过的恢复码重新出现，也可能恢复旧的撤销凭据和计数器：因此旧恢复码全部作废；Passkey/TOTP 在所有者离线确认后才能恢复启用，必要时重新登记。不能因旧备份缺少新表而把已开启 MFA 的站点直接降级成密码登录。数据库格式和安全模式检查通过后才接受公网登录。

## 3. 多人权限与投稿

### 3.1 权限层

实现 `authorize(actor, action, resource)` 作为默认拒绝的策略入口，使用明确 capability 加资源归属，首版不引入外部策略服务。所有管理 GET、写操作、导出、历史、操作回执及任务命令均映射到 capability；新增路由无登记必须拒绝。

角色定义遵循总览矩阵。登录账号、内容所有者与公开署名是三个不同概念。`content_ownership(content_id,account_id)` 初期只允许一个主所有者，移交由管理员执行并留痕；账号删除前必须移交内容和素材，审计保留不可复用的账号墓碑，不能级联删除文章；`revision_audit(content_id,revision,actor_id)` 标记实际修改人；`media_ownership(media_id,account_id,shared)` 控制后台查阅/编辑。共享标志不改变 OSS 对象的公开属性。

必须覆盖现有绕行入口：

- 旧 POST/PUT contents、writing/save 和 batch 共用授权；先对所有项目校验，再事务写入。
- 保存幂等回执返回前重新核对账号、资源可见性与权限，不能用旧 operationId 在降权后读取别人的正文。
- 发布、定时发布、重试、回滚、撤回、主题预览发布、互动自动快照刷新均纳入明确策略。编辑不得借“全站预览”读取他无权查看的私有设置或安装材料；作者仅获得单内容预览，不发可查看整站草稿的 ticket。
- 媒体搜索、详情、引用、失败上传记录按权限过滤；作者不能从引用标题和历史修订得知他人私有稿。公开地址可访问不等于后台可列举管理。
- 全站备份/导出、账号敏感信息仅所有者；不能将“管理员可编辑文章”扩展成可下载全库密码散列。
- 统计接口必须在服务端限制作者资源范围，不能仅在 UI 筛选。

角色变化递增 permissions_version；停用、改密/MFA 变化递增 security_version。当前请求和持久任务读取数据库现值，不长期相信 session 内的角色快照；降权撤销会话并使既有草稿保存停止，但前端保留用户本地副本用于下载。

### 3.2 投稿模型与行为

`review_requests(id,content_id,revision,content_digest,submitted_by,state,assigned_to,reviewed_by,reviewed_at,decision_note,version)`；同一内容至多一个 active 请求。`review_comments` 关联 requestId，可定位段落，但不混入正文或公开评论。

状态为 `submitted → changes_requested | approved | cancelled | superseded`。发布不改变审核结论，只在 `release_review_links` 记录本次发布用了哪个批准修订。

作者提交必须精确指定当前保存修订；编辑批准核对 digest，签批人和提交人不能相同。作者继续保存新草稿不改已提交修订；重新提交会使旧请求 superseded。批准后新草稿不自动继承批准。所有者/管理员直接发布或覆盖审核必须有独立 capability，覆盖记录理由。

`publication_grants` 保存批准来源、contentId/revision/digest、批准人、发起人、目标和版本信息。定时执行时检查内容未撤回、批准未撤销、任务发起人仍有权、账号有效、目标仍配置；失败进入“需重新确认发布”，不能使用 worker 的全局权限无条件继续。授权检查与入队事务一致；外部上传前再检查撤销。外部请求已在途时不能保证追回写入，记录真实目标状态并交由有权人员处理，不伪报“取消成功且线上不存在”。

后台自动生成的评论快照使用固定服务身份，只能刷新已经批准/选定的内容，不得选择未批准修订。回滚须重新核对当前撤回与授权规则，不能因为历史曾批准就绕过当前禁用状态。

新增接口：`POST /admin/contents/:id/reviews`；`GET /admin/reviews`；`GET /admin/reviews/:id`；`POST /admin/reviews/:id/decision`、`.../comments`、`.../cancel`；`PATCH /admin/contents/:id/owner`；`PATCH /admin/accounts/:id/role`、`.../status`。所有状态修改使用 operationId 和 baseVersion。

迁移：当前仅一个旧管理账号时迁为所有者；存在多个旧管理账号时，管理员全部保留原基本权限，但在离线迁移命令明确指定所有者前保持维护状态，不接受公网管理请求，避免“旧权限尚未映射”期间暴露敏感接口。已有内容统一归指定所有者，公开作者署名原样保留；不得按文章署名猜账号。至少保留一个有效所有者，转让和停用均事务检查。恢复后的旧待审稿可查看，旧批准和待发布授权标记需重确认，不自动发布。

## 4. 图片与附件管线

### 4.1 数据与兼容

保留现有 `media` 表与旧 URL。新增 `asset_sources` 保存原始文件摘要/本机路径/上传人/类型；`asset_versions` 保存 sourceId、不可变处理配方、工具版本、输出摘要；`asset_files` 保存每个尺寸/格式的 OSS key、URL、尺寸与归属；`asset_jobs` 保存任务、租约、进度和错误；`asset_uploads` 保存暂存、分片和完成回执。

图片处理配方采用结构化 schema：旋转先于裁剪，裁剪坐标以自动校正方向后的像素为准；记录整数像素、输出宽度、格式、质量、sRGB 和元数据策略。规范化配方 + 原始摘要 + processorVersion 构成产物身份，同操作不能因为依赖升级得到不同内容。

已有 media 迁为 legacy 素材，不强迫下载改写。新素材经完整校验后，在同一数据库事务登记可用版本；新增列表接口 `/admin/assets` 服务统一分类，旧 `/admin/media` 仍返回已就绪图片的兼容视图。

新原始字节先写核心受保护暂存，再登记来源；不得先上传公开桶后才剥除元数据。对于 PNG/JPEG 等图片，公开 originalUrl 指向处理后的全尺寸版本，私有原始字节只经有权限 API 下载；旧 originalUrl 的含义不改。离线原始文件需要本地配额与完整备份，不能宣称公开 OSS 也保存了这份私有原件。

### 4.2 处理预算与格式

建议初始值：图片仍最多 15 MiB，解码最多 40 MP、单边不超过 16,384px；Sharp 并发一个，单任务超时 30 秒，子进程内存限额 512 MiB，像素/帧和输出总字节都需约束。超限在上传/处理记录说明原因，不关闭限制重试。Sharp 只接受受控本机输入，不解析任意远端 URL，不启用 unlimited。

默认生成不放大的 480/960/1600px WebP 和全尺寸常规图片；保留透明度。AVIF 作为可选格式，不能把编码耗时当作已验证；实施前做目标平台基准。动图检测全部帧的资源预算，首版保持动图原格式及明确的静态预览，不悄悄只取首帧替换正文动图。动图编辑暂不启用，UI 明确动作范围。

音频首版允许 MP3/M4A/OGG，视频允许经过容器/编码探测且浏览器可播放的 MP4/WebM，PDF 作为附件。建议单音频 50 MiB、视频 200 MiB、PDF 30 MiB；编码不受支持时提供下载或要求重新导出，不显示可播放成功。视频封面允许单独上传图片，音视频转码、HLS、PDF 服务端预览转换不作为本次完成条件。

附件用流式接收和有界分片；不要扩大现有 `formData()` 全量内存路径到 200 MiB。首选在核心本机暂存完整文件，验证完成后用服务端 SDK multipart 写入当前指定 OSS；若以后采用浏览器直传，单独设计短期权限，不能把 AK 给前端。

建议 5 MiB 分片，每账号最多 2 个未完成上传，24 小时失效；全站暂存配额建议 2 GiB、磁盘保护优先。客户端可续传要同时有服务端 receipt 和原 File；浏览器未持久化大文件时明确要求重选并核对摘要，不承诺关闭浏览器后无需原文件恢复。

### 4.3 安全、状态与发布

执行文件签名、扩展名和 MIME 三方校验；拒绝 HTML/SVG/脚本/可执行文件，PDF 允许下载不直接嵌入管理域。附件在无管理 Cookie 的独立媒体来源交付，固定 Content-Type、nosniff、PDF 的下载响应与浏览器行为应通过实际 OSS/CDN 验证。公开发布前经过受限扫描接口；音频/视频/PDF 扫描不可用时留在待检查状态，不以“只做了 MIME 检查”标记安全。检查实现优先通过有版本号的受限本机扫描子进程接入；定义 `scan(file) → clean|rejected|unavailable` 接口，只有 clean 可继续上传。目标服务器缺少扫描组件时附件功能保持未启用；不隐式增加常驻微服务。本轮设计不安装杀毒或转码服务。

状态：`receiving → validating → processing/scanning → uploading → ready`，另有 failed、unknown、cancelled。取消只取消未开始动作；已上传对象按原记录只读核对，不覆盖、不重新生成随机 ID 偷换结果。所有产物在 ready 前不得插入正文。

新增接口：`POST /admin/assets/uploads` 创建操作；`PUT .../:id/parts/:part` 校验分片；`GET .../:id` 查询缺片；`POST .../:id/complete`；`DELETE .../:id` 取消；`POST /admin/assets/:id/versions` 提交配方；`GET /admin/assets/jobs/:id`；`POST .../:id/retry`、`.../reconcile`。单图片便捷上传可以保留现有接口，但进入同一管线。

新发布包可选 `mediaManifest` 只含公开版本及变体 URL、尺寸、格式和摘要，不含本机原始路径。渲染器匹配本系统登记的稳定 URL 后生成 srcset/sizes；外部 URL 和旧 !webp 地址不猜测改写。静态生成时冻结变体清单，不在恢复历史包时查询“最新图片版本”。图片编辑只生成新版本，替换正文需明确保存新修订。

备份清单扩展至私有原始文件和全部登记变体；即使源文件可重新编码，也保存当前实际输出字节，确保不同 Sharp/libvips 版本不会破坏旧快照一致性。恢复后取消旧处理/分片任务，保留可用文件和引用；缺少文件按归档不完整处理。清理默认仅归档，任何永久删除仍需解决数据库外引用，不新增自动远端删除。

## 5. 编辑器与模板

### 5.1 统一编辑状态

抽出 `EditorAdapter`：`getDocument()`、`applyDocument()`、`focus()`、`captureInsertion()`、`insertUploadedAsset()`、`cancelInsertion()`、`onChange()`、`destroy()`。CodeMirror 使用 ChangeSet；Milkdown 使用 ProseMirror transaction mapping，不共用假定相同的字符偏移。

上层 `WritingSession` 唯一负责内容、baseRevision、operationId、自动保存计时、恢复与冲突；编辑器切换不能新建写作会话或丢弃 pendingSave。上传任务保存稳定 insertionId、batchId、order 和文档版本；切换视图前将待插入位置转换为经过校验的文档书签。映射失败时显示“上传完成，选择插入位置”，不盲目追加到文末。

### 5.2 正文真值与支持范围

仍保存 `format: markdown|html` + `body`。ProseMirror JSON 只是运行时编辑状态，不成为独立持久真值。未编辑切换必须沿用原字节；编辑时采用源区间和结构映射，只重写改变的支持块，未支持块保留原文。若实际原型证明无法可靠局部序列化，则不得开放该文档的可视化保存；继续源码编辑，明确这是特定结构的能力限制。

支持矩阵：段落、标题、强调/删除线、链接、普通/任务列表、引用、代码语言、GFM 表格、行内/块公式、图片与附件。折叠 HTML、合并单元格、嵌套 HTML、未知扩展语法需原文块策略；禁止将 HTML 原稿自动解析为富文本后覆盖原件。危险 HTML 的保留只针对源码存档，预览/公开输出仍走现有清理器。

模式切换在本地执行预检：规范化 AST 比较、代码/数学原始片段、链接目标、HTML 原文块和媒体引用均一致；首次主动转换显示差异和可取消入口。语法层差异不等于可忽略，脚注、空白控制和列表嵌套须明确比较。

模板：`writing_templates(id,name,description,kind,format,body,default_metadata,revision,owner_id,shared)`。内置模板以代码随版本提供，自定义模板可私有/共享；创建内容时复制模板快照，不保持对原模板的动态引用。默认不带目标、发布状态、所有者或账号信息；实例化创建新路径和 revision。素材引用沿用权限检查。接口 `GET/POST /admin/writing/templates`、`PATCH/DELETE .../:id`，实例化复用写作创建接口并提交 templateId/templateRevision。

两种编辑器延迟加载；首屏只载入所选模式。输入法组合期间不提交不完整字符，上传进度变化不能重建编辑器；键盘、触控和屏幕阅读器可操作块移动。公式预览使用当前 KaTeX，源码与可视化保存后经同一服务端预览渲染，不直接信任客户端 HTML。

## 6. 统计采集与查询

### 6.1 原生最小方案

复用核心 SQLite，暂不引入新的数据库、消息队列或统计常驻服务。增加版本化统计设置，默认 off；公开冻结配置只包含开关、采集 URL、站点 ID 和采集选项，无秘密令牌。关闭后服务端立即拒收，旧静态包即使仍发送也不落库。

事件结构：`schemaVersion,eventId,eventType,pagePath,contentId?,releaseId?,occurredAt,sessionId?,visitorToken?,referrerHost?,campaign?,properties`，服务端额外记录 receivedAt。单请求建议 8 KiB、最多 10 个事件；eventId 去重，允许有限时钟偏差，以接收时间统计超出范围的事件。properties 为按 eventType 区分的严格白名单对象，拒绝任意自定义键、正文、完整 URL 和高基数字符串；客户端传入的 contentId 与路径由服务端公开路由清单交叉核对。路径只允许已部署公开内容或已知公共路由；不以“提供了合法 releaseId”证明请求可信。

`analytics_events` 保存短期事件；`analytics_daily` 按 UTC 日期/内容/事件/来源聚合；`analytics_daily_visitors` 只在启用访客估算时保存日级匿名键；`analytics_aggregation_cursor` 记录原始行处理进度；`analytics_conversion_receipts` 记录服务端业务确认去重。聚合更新和 cursor 推进在同一事务，迟到事件按确定规则回补。原始记录建议 30 天、汇总 730 天，清理采用小批次。

采集成功只在插入事务提交后返回受理；采集使用指向同一 SQLite 文件的短事务连接，设置非等待的 busy_timeout，不能继承当前主连接 5 秒等锁设置。低优先级忙时直接返回忙或丢弃响应，由客户端不反复重试，不能长时间占用数据库等锁。客户端超时不影响导航，最多短时内存重试，离线不积压本机持久队列；重试复用 eventId。与内容写操作独立限流、限制高基数维度，单日全站采集预算可配置。Origin 白名单、公开路径校验和限流用于减轻滥用，不是可靠的访客身份认证。

### 6.2 口径与隐私

- pageview：首次页面展示、成功连续导航、有效前进/后退各一条。不要由链接点击、prefetch、mountPage 多次初始化或 hashchange 计数。引入 SDK 统一 `sedge:pageview` 生命周期，带一次导航 ID；整页和连续导航均由一个 tracker 订阅。预览标志和非允许生产域名一律禁用。
- session：标签页 sessionStorage 中随机 ID，30 分钟不活跃重置；无法使用存储时只记 pageview。它是会话，不是独立访客。
- visitor：可选 24 小时有效的第一方随机浏览器 ID，服务端以日级密钥散列，仅给出“每日估算访客”。不使用 IP+UA 指纹，不复用点赞访客/管理员会话 Cookie。跨日去重不成立，周月页面不把每日 UV 相加标为周期独立访客；可显示每日平均。禁用后不显示估算访客。
- referrer：只保留规范化主机名；没有 referrer 归为“直接或未知”，不声称确定是直接输入地址。移除完整 URL、查询和 hash；campaign 只收允许键与有限长度值。
- search：默认仅查询次数、耗时档位、结果数量。词语记录另行启用，最长 80 字符并过滤疑似邮箱/电话/令牌，但过滤不能保证无敏感文本；低频词合并为其他，支持删除原始搜索记录。
- conversion：展示/提交是浏览器事件，订阅确认由核心已验证状态产生。提交携带可选归因 token，只有公开允许字段；数据库同事务保存业务确认 receipt，聚合严格去重。区分“当期确认数/当期受理数”和按申请批次计算的 7 天确认率，前者不称为转化率。
- 尊重采集关闭及配置的浏览器隐私偏好；不读取表单正文、邮箱、完整 IP、完整 UA、草稿标题或认证信息。部署层访问日志也需独立配置保留范围，不能只清理应用表就声称全链路没有 IP。

匿名短期 ID 和 sessionId 在入库前均转换为用途隔离的日级散列，原始标识不写日志；跨域采集采用 credentials omit，不携带点赞身份或管理 Cookie。

### 6.3 界面、接口与备份

新增 `/admin/analytics`：日期范围、上一等长周期对比、趋势线、热门文章表、来源表、搜索和转化。数据未启用时只有设置入口；没有事件时显示空状态；迟到/清理和实际可用日期在就近说明。图表提供表格切换，颜色不作为唯一信息；折线空数据不补造零值，真正计数为零与未采集分开。

接口：`POST /api/analytics/events`（公开、不带认证 Cookie）；`GET /api/admin/analytics/overview`、`.../contents`、`.../sources`、`.../search`、`.../conversions`；`GET/PUT .../settings`。日期区间、维度白名单、pageSize 和最长查询范围服务端校验。作者只查自己资源，聚合行也按可见范围重新计算。

首版存 UTC 日汇总，界面明确按 UTC，避免对已经按 UTC 聚合的日数据再贴上其他时区标签。将来要按站点时区做日界，必须从保留的原始/小时数据重聚合并记录口径版本。

默认完整备份保留统计设置与汇总，原始事件和匿名访客键可在备份快照副本中清理后再校验归档，不能从在线主库为备份而删除。恢复启动新的采集 epoch，事件序列和聚合游标包含采集 epoch，恢复时重置新 epoch 的游标而保留历史汇总，避免清理原始记录后新行 ID 落在旧游标之前。旧客户端积压事件不补写；缺失的原始日期如实标注。统计表或采集故障不阻塞静态阅读与内容保存，但数据库整体故障仍按核心故障处理。

## 7. 验收与推进条件

| 项目       | 必须验证的结果                                                                                                                                                                |
| ---------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 登录安全   | 密码阶段拿不到 admin session；OTP/challenge/recovery 并发重放只有一次成功；改密途中验证失效；Passkey 错 Origin/RP/UV 拒绝；绑定/移除/恢复均可走通；恢复旧备份不能复活旧恢复码 |
| 权限基础   | 每角色逐 API 正反例，包含 GET 历史、导出、回执、媒体引用、preview ticket、后台自动任务；作者不能偷换 owner；最后所有者保护；降权与在途任务边界有证据                          |
| 媒体       | 高压缩比图/损坏图片/动图超限被限制；裁剪方向正确；取消、崩溃、断网分片续传不重复；病毒/类型错误留在拒绝状态；旧 URL 保留；新原始字节不进入公开桶                              |
| 编辑       | 中文输入法、长代码、复杂表格、公式、原 HTML、脚注/扩展语法样本往返；不编辑不改字节；有损转换被阻止；切换模式、撤销占位、乱序上传与恢复均不丢稿                                |
| 统计       | 初始/连续导航/前后退恰当计数，预取/锚点/预览不计；事件重试去重；聚合崩溃不翻倍；无隐私字段泄露；周月不伪造 UV；订阅确认与提交批次口径一致                                     |
| 多人流程   | 作者提审到编辑退回/批准/定时发布全链路；新修订不能沿用旧批准；账号停用后计划进入需确认；已在途外部写入如实核对；恢复后不自动发布旧审批                                        |
| 发布与恢复 | 新旧 bundle 均可构建；渲染 runtime 升级被快照记录；关核心后正文与所需 OSS 图片/附件可读；新表、新文件和凭据恢复策略均覆盖                                                     |

实施前原型只用隔离目录与合成/已获许可样本：编辑器往返为第一高风险验证，随后测 Sharp 在 Linux/amd64 与 arm64 的内存/输出差异，以及统计和自动保存并发压力。建议目标为单人编辑体验不明显退化、统计压测期间保存 p95 相对基线增幅低于 20%；绝对吞吐和资源预算须实测，不在设计中承诺未经测量的 QPS。

依赖选型在 [研究记录](advanced-capabilities-research.md)；具体版本、锁文件、迁移 SQL、截图和性能回执属于未来实施产物。本轮不安装依赖，不注册 Passkey、不生成 TOTP secret、不接入真实访问采集，也不修改站点访问规则。
