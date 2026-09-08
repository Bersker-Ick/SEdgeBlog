# 在线更新实施规格与验收

本规格保留从 `9ce1349` 基线制定的共享模型、宿主协议、更新事务和验收要求，相关实现已在 `4147f05` 集成。下文接口表为设计规格，实际调用以[实施契约](online-update-implementation-contract.md)、共享 schema 和处理器为准；操作命令见[更新指南](online-update-guide.md)，已执行与待执行矩阵见[集成证据](evidence/online-update-2026-09-08.md)。

基于设计提交 `6886ad6` 的追加要求详见[更新源与 AI 协作规格](online-update-sources-ai.md)。首版增加 source/profile/probe 模型、来源管理接口和机器更新操作；下面的原始来源约束已调整为逻辑发行身份＋可选传输端点，原 owner 本人批准仍保留。

## 1. 模型归属和身份

新增模型统一放入 `packages/contracts/src/updates.ts`，主题请求复用 `themes.ts` 与 `theme-requests.ts`，安装身份复用 `installation.ts`，通过既有导出工具生成 Go 校验绑定。禁止 Go updater、Vue 页面或发布脚本各维护一套不同清单。TUF 元数据由官方库负责，不复制到 Zod 自行解释签名。

标识规则：`operationId/planId` 为 UUID；`releaseId` 为签名发行目录内稳定 ID；GitHub repo/release/asset ID 按十进制字符串存储，避免 JavaScript 数字截断。业务摘要是 64 位小写十六进制，OCI 引用用 `sha256:` 前缀；字段名明确区分 `archiveSha256`、`packageDigest`、`runtimeDigest`、`manifestDigest`、`configDigest`。时间为 UTC RFC3339，展示才转换时区。

TUF 和制品签名直接验证原始字节。计划由服务端一次序列化、保存为不可变 UTF-8 字节并计算 SHA-256，客户端只回传 planId/digest，不重算或重序列化；跨语言共享测试钉住字段语义，不把对象键顺序当成额外协议。

### ReleaseDescriptor

| 字段 | 必需约束及用途 |
| --- | --- |
| `schemaVersion`, `kind`, `releaseId`, `version`, `channel` | schema=1；kind=system/theme/updater；正式三段 SemVer，system/updater 可用 rc；渠道来自签名目录 |
| `repositoryId`, `repository`, `commit`, `tag` | 数值仓库 ID、名称、确切源码 commit 与命名空间匹配；目录不信任可变 latest |
| `publishedAt`, `status`, `replaces` | status=available/revoked；撤销通过新目录，不修改旧附件；replaces 只作描述不授权降级 |
| `manifest` | 原始 Release asset ID、长度、SHA-256、签名附件定位；支持直连 locator 和自定义源 hash locator，不含任意执行 URL |
| `compatibility` | 明确的当前发行/schema 升级边、最低 updater/installer、宿主平台/能力要求、维护级别 |
| `changes`, `risk`, `support` | 有界纯文本或受净化 Markdown 说明、迁移风险、版本支持期限与替代版本；不能嵌入活动 HTML/脚本 |

描述文件是 TUF target；其中固定的大附件不能因 GitHub 返回另一个文件名而替换。签名附件若由同一描述关联，必须有独立长度/摘要，且验证用的公钥来自顶层 targets 签名策略。禁止清单包含自己的最终摘要造成循环引用：ReleaseDescriptor 绑定 manifest 和其签名，manifest 绑定各制品及对应签名；自身信息由外层绑定。

### SystemReleaseManifest

| 字段 | 约束 |
| --- | --- |
| `schemaVersion`, `releaseId`, `version`, `source` | 与 descriptor 一致，source 固定 commit 和源码仓库身份 |
| `platforms[]` | 明确 linux/amd64、linux/arm64；每个平台必须提供五类镜像，禁混架构 |
| `images.<kind>` | 原源逻辑 GHCR repository、indexDigest、platformManifestDigest、configDigest、签名引用、压缩/展开预算；kind 限 core/runner/executor/media/upload；物理下载由已登记 OCI 映射选择，签名身份不变 |
| `runtimeBindings` | 实际镜像探测得到的每 kind executorDigest、themeRuntimeDigest、处理版本、runner 协议范围；资源修订由安装目标配置生成 |
| `database` | `from[]` 包含受测来源发行和 schema 指纹；`to` 包含基础 schema 与 Go migration 版本；`migrationIds[]`、校验摘要、兼容回退发行列表 |
| `configuration` | 安装配置 schema 范围、目标 schema、声明式变更 ID 和影响；未知 key 不丢弃，冲突不应用 |
| `requirements` | updater/installer 最低版本、Docker API/Compose 最低已验版本与必要能力、磁盘/inode、主题 API/runtime、备份工具要求 |
| `rollback` | `beforeCommit=previous-generation`；`afterCommit=compatible-current-data/manual-recovery`；后者必须列明精确受测兼容发行 |
| `updateClass` | patch/minor/major；`autoEligible` 必须结合本地策略、无迁移、无权限/信任变化重新计算，不能单独授权 |

`runtimeDigest` 涵盖构建环境，不由版本号推导。保留旧执行器需要在 runtime registry 中按每 kind/digest 查找；设计基线的历史绑定主要覆盖 media；现已补充 [historicalBuild/legacyBuild 约束](online-update-implementation-contract.md)，旧 render/upload 等任务仍需按升级预检确认可排空或兼容。只有旧镜像文件还在磁盘，不代表旧协议仍能调用它。

### ThemeReleaseManifest

含 `themeId/version/archive`（附件 ID、长度、archiveSha256、签名）、现有 ThemeManifest 原文摘要、`packageDigest`、系统发行范围、themeApi、runtimeProfile、settingsSchemaVersion 和能力要求。不得在严格的旧 `ThemeManifestSchema` 中直接塞 `updateUrl`；在线来源信息在独立记录中维护。

主题 ZIP 可重复压缩成不同字节，在线同一版本只允许目录中固定 ZIP；ZIP 摘要通过后仍必须核对内容 packageDigest。在线安装不使用 GitHub 自动生成的源码 zipball，它不是既有主题分发格式。

### UpdatePlan 与策略

计划包含：`planId`、原始字节 `digest`、`instanceId`、`installationEpoch`、`baseGeneration`、目标 release/manifest、schema/配置/资源/主题目录指纹、`sourceProfileRevision`/候选集合/网络策略修订、actor 权限世代、安装步骤、维护影响、空间预算、回退模式和 `expiresAt`；机器计划另绑定 grant 与 agent operation。计划默认有效 24 小时；进维护前任何影响结果的基线变化都要重新生成。数据库内容可在下载时继续写入，因此计划不固定文章修订；排空后捕获最终检查点，迁移前再次核对数据量/空间及领域不变量。

策略含 `revision`、`enabled`、`channel`、`checkIntervalHours=24`、`autoDownload=false`、下载限速和缓存预算。首版固定 `installMode=manual`；第二期 `patch-window` 另含维护窗口、IANA timezone、窗口最大时长、policy owner/security version 和暂停开关。来源采用版本化 sourceProfile，分别管理元数据/附件/OCI 的候选和回源许可，不接受 shell hook。owner 可在后台测试并批准传输地址变更，AI 可提出同范围计划并在本人批准后执行；信任根、发行身份和内网/CA 规则仍通过独立宿主流程管理。

## 2. HTTP 与宿主协议

普通接口沿用 `{error:{code,message}}` 错误形态，用户消息不含 provider 原始异常。新接口位于 Go 核心，Node 返回能力不支持，不构造更新成功。下表后台修改接口要求 Cookie、CSRF、owner；安装/恢复额外 step-up。机器入口沿用 `/api/agent/v1`、精确操作 grant 和既有 plans.execute，不能以 Bearer 调用后台批准路由；其操作目录见[AI 更新规格](online-update-sources-ai.md)。主题查看/安装沿用 `settings.manage` 与既有来源信任规则，发布仍遵循 `content.publish` 与本人批准。

| 方法与路径（设计规格） | 请求要点 | 响应/行为 |
| --- | --- | --- |
| `GET /api/admin/updates/status` | 无 | 当前版本、enabled/managed、策略、最后检查时间、候选、正在执行记录；缓存过期要显式标出 |
| `POST /api/admin/updates/check` | operationId | `202`，合并同源并发检查，后台刷新目录；限流返回可重试时间 |
| `PUT /api/admin/updates/policy` | operationId、baseRevision、policy | `200` 返回新策略修订；冲突 `409` |
| `POST /api/admin/updates/plans` | operationId、releaseId、baseGeneration | `201` 返回不可变 planId、digest、影响和 blockers；不得传 image/URL/path |
| `POST /api/admin/updates/downloads` | operationId、planId、digest | `202`，仅下载与校验；同幂等键同计划返回同记录 |
| `POST /api/admin/updates/apply` | operationId、planId、digest | step-up 后 `202` 返回运行记录及一次性进度票据；下载未就绪则拒绝 |
| `GET /api/admin/updates/operations/{id}` | 权限检查 | 阶段、时间、检查项、恢复动作；详细日志另有 owner 可见分页 |
| `POST /api/admin/updates/operations/{id}/cancel` | operationId、baseRevision | 仅下载/准备/安全排空前允许；`migrating` 起不能取消，返回 `409` 与可用恢复动作 |
| `POST /api/admin/updates/recovery-plans` | operationId、failedOperationId、mode | 核心认证可用时生成精确恢复计划；含可能损失时间窗，执行必须独立批准 |
| `POST /api/admin/updates/recover` | operationId、recoveryPlanId、digest | step-up，独立授权后执行受限恢复；核心不可用走宿主 CLI |
| `GET /api/admin/theme-updates` | 分页/已安装主题筛选 | 按 theme ID 返回可安装版本、来源、兼容性；不跨主题目录逐个请求 GitHub |
| `POST /api/admin/theme-updates/plans` | operationId、themeId、releaseId、sourcePackageDigest、sourceConfigRevision | `201`，固定目标包、来源配置和 runtime，返回可复用字段及冲突预期 |
| `POST /api/admin/theme-updates/install` | operationId、planId、digest | `202`，持久下载和安装记录；成功返回 packageDigest，未发布 |

主题配置迁移、预览、发布继续调用现有主题接口，不再增设“更新即发布”。历史来源配置与实际输入不一致时拒绝安装后的自动迁移，可保留已安装包并重新生成配置计划。

独立网关只提供 `POST /api/update-progress/exchange`（单次票据换 cookie）、`GET /api/update-progress/operation`、`GET /api/update-progress/events?after=<sequence>` 和 `POST /api/update-progress/logout`。交换票据 60 秒过期，仅一次消费；会话 1 小时，绑定实例/操作/管理来源，返回 Cache-Control:no-store。events 是有界增量轮询或 SSE，断线按序号补读，不含任意历史操作和日志秘密。网关重启后会话由 updater 私有记录恢复；撤销/到期后拒绝，不依赖长驻浏览器标签页。

AI 追加范围另增加固定的 `/api/update-progress/agent/operations/{id}` 只读路由，使用单操作 derived capability，不接受普通 PAT/OAuth 或浏览器 cookie 混用；签发、期限、撤销及不回传模型的规则见[停机期间 AI 进度](online-update-sources-ai.md)。网关仍无更新、探测或修复写入口。

宿主控制协议使用 Unix socket 上的 HTTP/JSON `/v1/`，固定方法 `status/check/plan/download/apply/cancel/recovery-plan/recover`。请求同时携带通道认证和 `instanceId/installationEpoch/requestId`。updater 独立计算基线/计划校验，不信任核心传入的摘要映射和磁盘结论。IPC 外层 `AuthorizationGrant` 含 `action/planDigest/actor/securityVersion/issuedAt/expiresAt/nonce`，HMAC-SHA256 覆盖持久存储的原始授权字节；nonce 持久消费，默认 5 分钟有效。通道凭据轮换使尚未执行授权失效。

主题获取另有 `theme-list/theme-fetch/theme-download-status` 方法，只接受签名目录中的 theme releaseId，使用绑定 `settings.manage` 身份和原业务 operationId 的短期授权；不能调用 system/updater 的 plan/apply。获取成功通过受控 socket 流式传输已校验文件，不给核心任意宿主路径访问。核心二次核对 archiveSha256 和 packageDigest；临时 ZIP 继续受既有大小/解压限制。宿主信任状态单实例串行管理，网关只读 socket 不开放任何获取/检查触发方法。

进入维护前由 updater 对受管核心执行 authenticated revalidate，返回原授权对应的 owner/security version 和基线；不可用或不匹配则 `AUTH_STALE`。停机后的续接只允许已有授权目标；恢复凭据不得改写计划或把失败操作重定向至另一个版本。

拟新增宿主 CLI：`sedge-updater inspect`、`enable`、`check`、`plan`、`download`、`apply`、`status`、`recovery-plan`、`recover`、`issue-recovery-token`、`sources`、`trust inspect`、`self-update`。`enable/apply/recover/trust` 涉及的实例由本地受管注册表选择；CLI 不能接收网页传来的任意安装根目录。凭据读取文件或 stdin，不作命令行值。sources 与后台来源计划共用校验/修订规则。远端在线 API 不暴露 `enable`、`trust` 和 supervisor 替换；AI 的独立进度能力仅允许原操作只读，不取得这些 CLI 权限。

### 幂等和错误

operationId 按实例、操作类型、actor 与规范化请求指纹绑定。相同 ID/相同内容返回原回执，异内容 `IDEMPOTENCY_CONFLICT`；换 actor 不能读原回执。写入回执后再执行外部步骤，幂等消费与计划接受同一宿主日志事务落盘。查询超时返回最后已知阶段，不自动产生新 operationId。

| 错误码 | 用户影响和恢复 |
| --- | --- |
| `UPDATE_NOT_MANAGED` | 需要在服务器启用受管更新，不修改未知实例 |
| `SOURCE_UNAVAILABLE` / `SOURCE_RATE_LIMITED` | 当前无法检查/下载，保留旧服务和上次检查时间 |
| `TRUST_INVALID` / `METADATA_EXPIRED` / `CLOCK_UNTRUSTED` | 停止新安装，检查来源或宿主时间，不提供“忽略签名”按钮 |
| `RELEASE_REVOKED` / `VERSION_COLLISION` | 拒绝该制品，重新选择可用发行 |
| `UPDATE_INCOMPATIBLE` | 列出需要的前置版本/主题/宿主能力 |
| `PLAN_STALE` / `AUTH_STALE` | 重新计划或验证身份，不能自动沿用旧批准 |
| `SPACE_INSUFFICIENT` / `UPDATE_BUSY` | 给出所缺空间或冲突操作；不会自动清理活动资源 |
| `DRAIN_BLOCKED` / `EXTERNAL_RESULT_UNKNOWN` | 核对原任务，暂不切换版本 |
| `CHECKPOINT_INVALID` / `CANDIDATE_FAILED` | 未提交时恢复旧环境，保留失败记录 |
| `RECOVERY_REQUIRED` | 已提交或现场不确定，保留新数据，使用明确恢复计划 |

## 3. 持久状态和状态机

宿主每实例维护以下受管结构（以安装根为相对位置）：

```text
updates/
  active.json                    # 整套当前 deployment generation 的指针
  install.lock                   # 与管理工具共享；具体 flock 对象保持单一
  writer.lock                    # 跨所有数据库世代的单写者锁
  maintenance.json               # 持久维护门及 committed 标记
  trust/                         # 已见 TUF 元数据版本、根与签名策略
  credentials/                   # 仅 updater 的下载和通道凭据
  plans/<planId>/plan.json        # 原始字节固定，owner 可读投影另算
  operations/<operationId>/       # 状态快照、顺序日志、检查与回执
  generations/<generationId>/     # 受管 Compose/配置及镜像、数据库引用
  checkpoints/<checkpointId>/    # 一致性清单与私有密钥归档引用
  staging/<operationId>/          # 下载和候选临时文件
data/db-generations/<generationId>/
  blog.sqlite                    # 连同 WAL/SHM 挂载整个目录
```

此结构为新增约定。`install.lock` 与当前安装器对根目录的 flock 必须在接管时统一为同一个实际锁对象，不能一边锁目录一边锁文件。安装锁由 updater 持有，候选助手只拿执行令牌，不再次竞争同一锁；writer.lock 覆盖所有核心与离线数据库 CLI，锁顺序固定为安装锁 → 写者租约交接 → 数据库锁。核心一生持有 writer.lock，更新器等旧核心释放后交给候选，不能边持有它边等待候选获得同一独占锁。

目录 root 私有，暴露给核心的 socket/维护门采用专门目录与最小读/连接权限；宿主状态不能被核心覆盖。世代 ID 来自 updater 随机生成；拒绝用户路径、符号链接、特殊文件及跨文件系统原子替换假设。状态使用临时文件、fsync、rename、目录 fsync；日志含单调序号、前一记录摘要和当前校验值，快照保存最后完整序号。文件损坏检测用于恢复判断，不宣称能抵抗已取得 root 的攻击者。

操作记录包含阶段、步骤、尝试次数、actor 授权指纹、计划摘要、前后世代、检查点、容器/配置/库身份、写入开放标记、事件游标和净化错误。日志先写意图再执行动作，再登记观察到的结果；重启必须先核对现场。业务库仅存可审计投影及主题在线操作，不作为系统升级权威状态。

拟新增业务表：`update_audit_links`（宿主操作与审计关联）、`theme_update_operations`（幂等安装状态）、`theme_package_origins`（包与签名来源）。宿主策略不在业务旧库恢复时回退；TUF 高水位、撤销信息、operation tombstone、已提交标记不随普通业务备份还原。新增迁移必须由统一生成/迁移流程维护。

```mermaid
stateDiagram-v2
  [*] --> planned
  planned --> downloading
  downloading --> prepared
  prepared --> awaiting_approval
  awaiting_approval --> draining
  draining --> checkpointing
  checkpointing --> migrating
  migrating --> validating
  validating --> switching
  switching --> committed
  committed --> succeeded
  draining --> blocked
  checkpointing --> rolling_back
  migrating --> rolling_back
  validating --> rolling_back
  switching --> rolling_back
  rolling_back --> rolled_back
  rolling_back --> recovery_required
  committed --> recovery_required
  planned --> cancelled
  downloading --> cancelled
  awaiting_approval --> cancelled
```

图中省略的下载/校验失败进入 `failed`，不触碰活动世代；prepared 可直接通过 apply 进入 awaiting_approval/授权验证。`blocked/failed/rolled_back/cancelled/succeeded/recovery_required` 为一次尝试结果；恢复或重新申请安装创建关联的新 operationId，不篡改历史结论。断线续接仍使用原 operationId。阶段事件持续记录，不能仅通过最终 HTTP 状态判成功。

| 崩溃位置 | 重启决策 |
| --- | --- |
| 下载、准备、等待授权 | 核对 staging 摘要后续下载；不自动消费过期安装授权 |
| 已记维护意图，旧核心尚未完全停止 | 维护门保持，核对单写者和执行器；到期未获终止确认则恢复旧业务模式并记录 blocked |
| 检查点完成、候选迁移中 | 确认旧库未改且无提交标记；验证已完成 migration ledger，事务内迁移回滚；不明确时丢弃本操作候选并从检查点重建 |
| active 指针已改但容器未齐套 | 门保持关闭，检查实际镜像和库世代，继续切换或恢复旧套，不把 pointer 等同成功 |
| committed 已落盘、开放写入确认未收到 | 保守视为新数据可能已产生；重启新套并完成开放，不自动恢复旧库 |
| 业务已开放，更新器状态尾部损坏 | 有 committed 高水位则保留新库；无法证明时 recovery_required |
| 日志、检查点、旧镜像不可校验 | recovery_required，不自动初始化数据库或下载浮动 latest 顶替 |

## 4. 数据、任务与恢复不变量

1. 任一时刻最多一套正常业务核心持有固定实例写者锁。候选验证使用隔离库和封闭任务调度；禁止两套应用同时连接同一用户库，或两个世代并行接收业务写入。
2. 所有 HTTP、机器操作、定时器和 worker 共享维护门。门先落盘再通知核心；写入开放先持久 committed 再通知核心。服务启动先读门，Docker restart policy 不得绕过。
3. 排空后捕获任务回执和最高代次。未知外部结果不重试、不换代投递；未交付旧任务保留原 executorDigest/资源修订，在新系统中仍能匹配执行或成为升级前明确阻塞项。
4. 候选 migration 只在指定目录执行，记录 ID、源码校验摘要、前后 schema 指纹、阶段和完成时间；每次数据库迁移必须事务化，断点重入不重复改数据。不允许下载任意脚本或绕过 schema 检查。
5. 校验不仅比较表数量：账号/内容及修订/已选修订/素材版本/主题配置/任务幂等回执/发布目标高水位/授权撤销状态等不变量要逐项断言；schema 未知、版本过高和迁移文件摘要变化都拒绝。
6. 候选生产库不开 worker、不调用 AI/SMTP/云厂商、不写共享媒体与主题。模拟网络测试不能替代提交前实际镜像渲染/媒体检查；这些检查用合成隔离库完成。
7. 原媒体、主题和发布产物不可变。候选验证需要新文件时放独立 namespace；成功后按 manifest 原子登记，失败只清理本操作创建且无引用对象。
8. 提交前恢复旧库必须同时证明 `committed=false`、无业务开放、旧库和共享输入摘要未改、旧套可启动、无未确认外部动作。证明缺一项就进入 recovery_required。
9. 提交后程序回退只能指向明确支持当前库/任务格式的发行，并重新计划和备份。数据恢复需保留当前现场、展示损失窗口、owner 单独批准；恢复重置会话和 AI 委托按现有规范执行，旧更新批准全部失效。
10. 检查点/安装备份不能恢复旧凭据有效性或降低信任元数据版本。恢复到新机器需重新验证仓库身份和信任根、取得新鲜元数据、注册新安装 epoch；离线保底恢复只使用已验证保留套，不能据过期目录下载新包。

### 空间、限时和取消

预检分别测量安装根、数据盘、Docker 数据盘与工作盘，不假设同一文件系统。所需空间包括尚未缓存的镜像压缩和展开预算、完整检查点、候选库与 WAL 峰值、候选配置/构建文件，再加 `max(1 GiB, 估算峰值的 20%)` 余量；同盘按阶段峰值与并存对象求和，不能重复扣减或只看镜像下载大小。inode 同样预留。下载、检查点、迁移前各重新检查，超预算中止到安全阶段。2 GiB 档位串行准备镜像/候选，候选构建使用现有资源准入，不同时启动新旧完整栈压测。

默认连接超时 10 秒、下载空闲超时 60 秒；每项动作提供有界 deadline 并留记录。迁移 deadline 由受测发行要求给出，有固定本地上限，超时不能直接跳过或标成功。排空默认 10 分钟。安装前刷新信任元数据，固定校验时点；有效期必须覆盖预计维护窗口，否则先刷新，不自动延长过期元数据。

下载取消只停止该下载；准备阶段取消移除临时引用。排空取消仅在确认没有在途外部动作且尚未创建候选时恢复原门；迁移及之后取消请求返回不可取消，用户可查看恢复方案。任何超时都先核对实际动作结果再决定重试。

## 5. 升级检查与浏览器呈现

| 检查组 | 必须证据 |
| --- | --- |
| 来源 | TUF root/roles 有效、撤销状态、仓库 ID、附件与镜像签名/摘要，端点重定向安全 |
| 兼容 | 两套发行的明确升级边、schema/配置范围、平台与运行时映射、当前主题兼容、宿主能力 |
| 现场 | 安装归属、固定锁、资源/config revision、空间/inode、任务排空、旧 runtime 可访问 |
| 检查点 | 一致性 SQLite、全文件引用、密钥材料可恢复、镜像可用、manifest 可校验 |
| 候选 | migration ledger、领域不变量、真实核心/console/后台资源、认证和固定执行器握手、隔离渲染/媒体/主题构建 |
| 激活 | 实际容器身份、配置/库世代、维护门、committed 高水位、恢复 worker 后健康与原任务回执 |

主页面用普通表格显示版本和操作；阻塞信息在对应操作旁出现，不堆诊断卡片。详细检查可展开，原始日志只对 owner 可见并按游标限量读取；默认每页最多 100 事件、64 KiB 文本，不回传 env、token、签名下载 URL 或秘密路径内容。系统操作列表展示最近 20 条并分页，网关只显示被授权的一条。

编辑器维护响应统一为可识别的 `MAINTENANCE_ACTIVE`，HTTP 503 和合理 Retry-After，保留用户输入与幂等键；不要触发自动登出或把未保存草稿标记为已保存。只读请求可继续由旧核心提供直到停止。第一版不承诺切换期间可登录，新登录在正常核心恢复后完成；已有进度授权与本机 CLI 不受此限制。

后台资源携带 build identity，核心状态提供支持的管理契约版本。更新后旧标签页遇到契约不兼容时，先保存本地未提交输入，再提示刷新；不能自动刷新丢稿，也不能让陈旧管理请求绕过新校验。候选 helper 通过本操作一次性执行令牌在维护门内运行固定的 migrate/verify 命令；普通 serve/CLI 不能借“候选模式”跳过实例写者锁。

## 6. 实施划分

任务继续归于原 T0–T7 体系：T0 记录范围与证据，T1 承接主题/构建契约，T3 承接核心与后台，T5 承接发行及发布恢复约束，T6 承接实例升级与上线准备。下列 U 编号仅为本设计工作包，不替换原任务编号。实施启动时按原始资料第 6 节要求冻结接口与文件归属后再并行。

| 工作包 | 负责文件（拟新增者用代码路径标识） | 出口条件 |
| --- | --- | --- |
| U0 契约与基线 | 集成者维护 `packages/contracts/src/updates.ts`、生成导出、数据库/状态版本、共享 fixture | TS/Go 同一输入向量、未知 schema 拒绝、身份和幂等规则冻结 |
| U1 发行和可信获取 | `tools/release/`、`.github/workflows/release-*.yml`、`apps/core-go/internal/updatefeed/` | 私有 GitHub 制品下载演练、TUF/cosign 校验、目录最后晋级、两架构摘要映射 |
| U2 宿主更新器 | `apps/core-go/cmd/sedge-updater/`、`internal/updater/` | 持久状态、IPC、锁、下载、配置世代、模拟断点与实际 Docker 切换 |
| U3 核心迁移与任务门 | `internal/database/`、`internal/operations/`、`internal/executor/`、HTTP/worker 入口 | 候选迁移、升级检查点、跨世代单写者、全部写入口与旧任务恢复 |
| U4 接管与进度 | `tools/install/`、`internal/installation/`、宿主 gateway/supervisor | 已有安装接管、浏览器独立进度、故障凭据、updater 自升级与退回 |
| U5 主题在线获取与后台 | `internal/themes/`、相关 HTTP、`apps/admin` 主题及维护页面 | 新包并存、配置迁移、预览发布、权限/窄屏/失败恢复 |
| U6 集成与交付 | 集成者维护测试矩阵、文档、CI、发行演练 | 本节所有首版必需项有证据，剩余外部条件明确，操作手册从实际命令生成 |

共享 Go module、锁文件、schema、生成基线和 fixture 由集成者独占；U2/U3 通过冻结协议协作，不能各自增加锁或备份机制。U4/U5 不自行创造 owner/进度认证模型。契约变更先更新本文和唯一 contracts，再通知所有调用方。

## 7. 验收矩阵

“必须”是首版完成条件；计划窗口/补丁自动安装为第二期条件。单测覆盖确定性协议分支，真实环境覆盖进程、容器、文件系统和浏览器，不能用全量单测通过替代一次真实升级。

| 编号 | 场景 | 必须观察的结果 | 层级 |
| --- | --- | --- | --- |
| F01 | 错仓库、同名重建仓库、错误签名、错误 digest | 发现或安装前拒绝，无 Docker 变更 | 单测＋获取集成 |
| F02 | 过期 timestamp、旧 snapshot、混合元数据、系统时间回退 | 新安装被阻止，旧站服务继续；不清空高水位 | TUF 集成 |
| F03 | 根/制品签名密钥轮换、旧客户端跨多个根版本更新 | 按旧新阈值链推进；未知根拒绝，无信任静默重置 | TUF 集成 |
| F04 | 401/403/429/5xx、断网、ETag 304、分页 | 区分无更新和检查失败；有界退避、缓存不过期冒充当前 | HTTP fixture＋GitHub |
| F05 | GitHub 附件 200/302、跨主机重定向、SSRF/DNS 变化 | 正常下载通过；凭据不外泄、非允许端点拒绝 | HTTP 集成 |
| F06 | 两架构 OCI index/platform/config 与 runtimeDigest 不匹配 | 即使容器可启动也拒绝错误绑定 | 镜像集成 |
| F07 | Release 缺附件、镜像未就绪、晋级失败、重复发行 | 目录不提前可见；同版本不同字节拒绝；不覆盖已发布制品 | 隔离发行 |
| F08 | 私有下载、凭据失效、公开后匿名下载 | API/Packages 权限分别验证，移除凭据后仍通过同一验签策略 | GitHub/GHCR |
| A01 | 非 owner、缺 CSRF/step-up、授权过期/撤销 | 系统停机前拒绝，下载不自动授权安装 | HTTP＋浏览器 |
| A02 | 同操作重复、同 ID 不同参数、并发 apply | 只有一个实例事务；同键同结果，异参数冲突 | race＋IPC |
| A03 | 核心/网关 token 混用、日志窃读、票据重放 | 网关只能读单操作，无任何宿主写权限 | IPC＋浏览器 |
| S01 | 从支持的 N-1 到 N，无迁移及有迁移 | 数据/配置/账号/主题/媒体/任务不变量保留，固定镜像齐套 | Linux 两架构 |
| S02 | 未知 schema、超跨度、手改 Compose/资源 pending-host | 预检阻止，给出具体冲突，无静默覆盖 | 集成 |
| S03 | 下载/备份/迁移空间不足、inode 满、只读盘 | 原服务可用或停在可恢复状态，无全局清理 | Linux 故障注入 |
| S04 | 正在写稿、上传、定时任务、评论、机器请求 | 最后成功写入进检查点；拒绝请求保留输入/幂等键，无双写 | HTTP＋浏览器 |
| S05 | 云部署 unknown、上传确认丢失、runner 不响应 | 不切换、不重复投递；恢复旧模式保留屏障 | 协议＋隔离容器 |
| S06 | 各状态边界 SIGKILL、宿主重启、Docker 重启 | 按实际身份续接，维护门持久；无隐式初始化/双写 | Linux 真实进程 |
| S07 | 迁移中断、候选健康失败、切换一半失败 | 未提交自动恢复旧套，旧库及新写入前检查点一致 | 故障注入 |
| S08 | committed 落盘后、开放确认丢失、开始产生新写入 | 一律保留新库；不因少一条成功事件恢复旧备份 | 故障注入 |
| S09 | 提交后兼容程序回退与不兼容数据恢复 | 前者保留全部新写入；后者独立批准并保留现场 | 真实恢复 |
| S10 | 活跃核心与旧 CLI、候选库 CLI 同时启动 | 固定实例 writer.lock 阻止第二业务写者 | 进程并发 |
| S11 | core 镜像缺后台、console/runner 启动失败 | 独立网关仍能查看已授权进度，本机 CLI 可恢复 | 浏览器＋Linux |
| S12 | 旧 runtime/主题被发布或备份引用，执行器协议变化 | 无误删；旧发布按冻结环境重建，旧队列受控恢复 | 真实构建＋恢复 |
| S13 | 自动启动服务绕过更新器、journal/active 损坏 | 维护门/锁阻止不安全启动，要求恢复，不新建库 | Linux 故障注入 |
| S14 | updater 自升级失败、supervisor 重启、旧日志格式 | 恢复上一 updater，可继续查询原操作，不回滚业务库 | Linux |
| S15 | 同宿主两个实例、伪造容器标签、共用下载缓存 | 只操作本实例登记对象；锁/凭据不串用，总资源预算有效 | Linux |
| T01 | 同版本不同包、恶意 ZIP、错误来源、SDK 不兼容 | 不执行主题代码，旧包与原外观保持 | 归档＋集成 |
| T02 | 配置字段新增/删除/改型/改名、并发编辑 | 旧配置完整保留；明确重置/删除差异，冲突不覆盖 | 领域＋浏览器 |
| T03 | 安装后不发布、内置主题随系统升级 | 所有发布目标仍显示旧外观 | 构建＋浏览器 |
| T04 | 新主题预览成功，发布前权限/媒体/目标世代变化 | 拒绝陈旧发布；部分目标失败分别回显，不乱序覆盖 | 发布集成 |
| T05 | 恢复旧主题，旧快照中有已撤回文章/评论 | 使用当前允许内容重建，不复活已撤回数据 | 真实构建 |
| T06 | 系统更新与主题安装、清理同时发生 | 共用协调门；无悬空包引用和运行时错配 | race＋恢复 |
| P01 | 375px、键盘、屏幕阅读顺序、断线和重连 | 能完成更新/配置预览；输入不丢，阶段可理解，无秘密暴露 | 浏览器 |
| P02 | 核心关闭时读取静态正文/公式/导航/必要媒体 | 原已发布内容仍可读，动态功能恢复提示准确 | 静态离线阅读 |
| P03 | 更新后保留旧管理标签页、契约不兼容 | 提示刷新但保留草稿，不提交错误格式或丢弃未保存输入 | 浏览器 |
| W01 | 定时策略撤权、超窗、DST、时钟跳变 | 不越权/重复/追赶安装，错过窗口提示 | 第二期 |
| W02 | autoEligible=true 但有迁移/来源变化/信任变化 | 自动安装仍拒绝，需手工计划 | 第二期 |

适用检查沿用 `npm run verify`、`npm run verify:go`、`npm run test:go:native`、安装器和隔离 Docker smoke；新增 updater 故障注入、TUF fixture 和两架构升级流水线。只用合成库、专用临时 GHCR 包/Release 和隔离实例进行发行验收；创建标签、公开制品和生产安装按既有发布授权边界执行。完成开发不等于本次已获准公开仓库或升级生产。

验收记录必须列明源/目标 commit、发行摘要、架构、环境、故障注入位置及实际状态；第一期实际运行命令和恢复步骤在实现后补入运维手册。当前设计检查只验证文档一致性，不能填写本矩阵为运行通过。
