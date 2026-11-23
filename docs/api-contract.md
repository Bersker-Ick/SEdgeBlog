# 接口契约

所有 JSON 成功响应为 `{data: ...}`，错误 `{error:{code,message,details?}}`。字段定义以 `packages/contracts/src/index.ts` 和其导出的 `themes.ts` 为准。下列路径挂在核心根地址；管理界面同源部署 `/admin/`。

管理会话使用 HttpOnly SameSite=Strict Cookie。GET `/api/admin/session` 返回 `{username,accountId,csrfToken}`，未登录 401。POST `/api/auth/login` `{username,password}` 同样返回会话；POST `/api/auth/logout` 注销。所有管理写操作发送 `X-CSRF-Token`。账号稳定标识用于隔离浏览器恢复副本和操作回执，删除并重建同名账号不会继承旧副本。

Go 专有的[安装维护流程](installation-console-design.md)、[机器操作契约](ai-operations-implementation-contract.md)与[在线更新契约](online-update-implementation-contract.md)分别定义安装、HTTP/MCP/CLI 和宿主更新接口。机器入口使用受限 Bearer 身份，不能复用本节 Cookie；实际字段分别由 `installation.ts`、`agent-operations.ts` 和 `updates.ts` 导出。

写作操作幂等、媒体分页与引用、定时发布、自动备份和账号管理的新增接口见[写作与维护契约](writing-operations-contract.md)，类型由 `packages/contracts/src/index.ts` 导出。

- GET `/api/admin/contents` → `AdminContent[]`；GET `/api/admin/contents/:id` → `AdminContent`。
- POST `/api/admin/contents` `ContentInput` → 新 `AdminContent`；PUT `/api/admin/contents/:id` `ContentInput`（必须 baseRevision，冲突409）→ 新修订。
- GET `/api/admin/contents/:id/revisions` → `{revision,createdAt,content:ContentInput}[]`。POST `/api/admin/preview` `{format,body}` → `{html,toc:[{id,text,depth}],text,warnings:string[]}`。
- POST `/api/admin/publish` `{selections:[{id,revision}],targets?:string[]}` → `{releaseId,generation}` 202。空 selections 只刷新既有选定修订与设置、互动。未配置云目标时只构建产物，不显示已上线。
- POST `/api/admin/contents/:id/withdraw` `{}` → `{releaseId,generation}`。撤回使包含该内容的历史包禁止回滚，并生成清理发布。
- GET `/api/admin/releases` → `ReleaseSummary[]`（含冻结 `theme`，旧发布为 `null`）；POST `/api/admin/releases/:id/retry` `{}`，POST `/api/admin/releases/:id/rollback` `{}`。结果未知的目标必须先核对，不能盲重试。
- 搜索推送：GET `/api/admin/search-push` → `{settings, revision, credentials, limits}`；`credentials` 只回答每个通道的凭据文件是否存在，不返回令牌内容；`limits` 给出单次 URL 上限、重试次数、Google 批量与凭据目录。PUT 同路径 `{settings, revision}`，修订冲突返回 409。GET `/api/admin/releases/:id/search-push` → 该次发布逐通道的结果；POST `/api/admin/releases/:id/search-push/retry` `{engine?}` 只把失败或跳过的通道改回排队，不在请求内发网络请求。
- GET/PUT `/api/admin/settings` → `SiteSettings`。
- GET `/api/admin/comments?status=pending|approved|hidden` → 评论数组（含 email/status 仅管理）；PATCH `/api/admin/comments/:id` `{status}`；POST `/api/admin/comments/:id/reply` `{body,operationId}` → 新评论（保留同操作重试；兼容旧客户端省略 operationId 时不承诺重试去重）。
- GET `/api/admin/media` → `{id,url,originalUrl,name,mime,size,createdAt}[]`；POST 同路径 multipart `file` → 新媒体（真实 OSS）；不配置时503。
- GET `/api/admin/export` → 全量私有可移植 JSON 下载；POST `/api/admin/backups` `{}` → `{id,createdAt,size,format,mediaCount,releaseCount,themeCount}`；GET `/api/admin/backups` → 列表；GET `/api/admin/backups/:id` → 含 SQLite、已登记上传图片、最近五次发布产物、已安装主题源码及原始归档、主题配置与构建环境引用、校验清单的 tar.gz 下载（历史 sqlite 格式仍支持）。列表含 format。恢复为离线 CLI，避免在线覆写。

## 主题、配置与整站预览

下表中的路径均位于 `/api/admin` 下，沿用管理会话、CSRF 和 JSON 响应封装。配置只允许 schema 声明的标量、对象和数组，不接受额外字段；递归深度、字段数量、数组长度和总大小均受限，见[主题开发说明](theme-development.md)。

| 方法与路径                         | 请求                                                                           | 返回                                           |
| ---------------------------------- | ------------------------------------------------------------------------------ | ---------------------------------------------- |
| GET `/themes`                      | —                                                                              | `ThemeState`                                   |
| POST `/themes/install`             | multipart `file`（`.sedge-theme.zip`）、`trusted=true`                         | `InstalledTheme`，201                          |
| PUT `/themes/selection`            | `{packageDigest,baseRevision}`                                                 | `ThemeState`                                   |
| PUT `/themes/:digest/config`       | `{baseRevision,options}`                                                       | `InstalledTheme`                               |
| POST `/themes/:digest/copy-config` | `{fromDigest,baseRevision}`                                                    | `{theme:InstalledTheme,resetFields:string[]}`  |
| DELETE `/themes/:digest`           | —                                                                              | `{disabled:true}`                              |
| POST `/themes/restore`             | `{releaseId,baseRevision}`                                                     | `ThemeState`                                   |
| GET `/themes/:digest/screenshot`   | —                                                                              | PNG/JPEG/WebP 图片，无 JSON 封装；无截图时 404 |
| POST `/theme-previews`             | `{packageDigest,configRevision,selectionRevision,selections?:[{id,revision}]}` | `ThemePreview`，202                            |
| GET `/theme-previews/:id`          | —                                                                              | `ThemePreview`                                 |
| POST `/theme-previews/:id/access`  | `{}`                                                                           | `{url,expiresAt}`                              |
| POST `/theme-previews/:id/publish` | `{targets?:string[]}`                                                          | `{releaseId,generation}`，202                  |

`ThemeState` 包含主题清单 `themes`、外观草稿选择 `selectedDigest/selectionRevision`、按目标记录的 `current`、历史主题快照 `history` 和 `previewAvailable`。`current` 只列各目标最近确认成功的发布；失败、排队或未知状态见发布记录，不能用外观草稿选择代替线上状态。

每个安装包有自己的 `config.revision/options`。选择及恢复的 `baseRevision` 对应 `selectionRevision`，保存及复制配置的 `baseRevision` 对应目标包的 `config.revision`；冲突返回 409。复制配置只保留通过目标 schema 校验的字段，其他字段使用默认值并列在 `resetFields`。相同主题 ID/版本不能安装不同内容；卸载选中的主题返回 409，其余卸载只停用选择，保留发布和备份所需的包与配置。

预览创建时冻结包、配置、通用设置、明确选择的内容修订和互动快照，异步状态为 `queued → building → ready`，也可能为 `failed` 或 `expired`。`ThemePreview` 还返回 `theme`、`stale`、`contentCount`、创建/过期时间，以及可选的 `error/publishedReleaseId`。预览有效期为两小时。

省略 `selections` 时沿用已选公开修订；显式列表覆盖对应文章的选择，其他已选文章仍保留。预览不改变公开修订选择，不创建公开发布任务，也不自动带入更新的私有草稿。后续编辑未选草稿不会替换已冻结修订；通用设置、历史跳转、内容选择、主题选择/配置或构建环境改变时，旧预览标记 `stale=true`。内容撤回或快照留言隐藏后，相关预览不可再访问或发布。

`access` 返回的一次性入口在一分钟内有效，须在该预览的独立来源打开。入口 `GET /__preview/enter?ticket=...` 以 303 跳转到站点根，并换取最长十五分钟、且不超过预览剩余寿命的 HttpOnly 会话；HTTPS 使用 `__Host-sedge_preview`。会话绑定预览主机，不能跨预览复用。预览服务只接受 GET/HEAD，响应禁止缓存；SDK 仅显示快照，不创建访客或发送互动请求。配置方式见[构建与预览服务](theme-builder.md)。

发布要求预览已就绪、未过期且 `stale=false`，同时再次核对冻结主题与配置。发布重用冻结内容和外观，生成新的发布身份；相同预览、相同目标重试返回同一个结果，更换目标返回 409。`targets` 省略时使用全部已配置目标，空数组只构建产物；重复或未配置目标返回 400。常见恢复入口为：`THEME_CONFIG_CONFLICT` / `THEME_SELECTION_CONFLICT` 重新读取并合并选择，`THEME_PREVIEW_STALE` / `THEME_PREVIEW_EXPIRED` 重新生成预览，`PREVIEW_UNCONFIGURED` 先配置预览来源。

普通内容发布沿用最近明确发布的主题快照，首次发布使用初始化时保存的 Paper 配置基线，不携带仅保存的外观草稿。“恢复主题配置”只新建配置草稿和改变外观选择，不修改内容选择；“回滚内容发布”则保留当前发布主题。恢复后的预览使用当前允许发布的内容和可见留言。

## 公开互动

公共请求以 `X-Visitor-Token` 匿名主体作用域；POST `/api/public/visitor` `{}` 返回 `{token}`（浏览器保存本地，可清除，不是跨设备实名身份）。GET `/api/public/subjects/:id` 返回 `{snapshot,commentEnabled,liked,likeSequence}`；GET `/api/public/subjects/:id/comments?cursor=...` 返回 `{comments,nextCursor}`。GET `/api/public/operations/:operationId` 仅查本主体 → `OperationReceipt`。

POST `/api/public/subjects/:id/comments` 发送 `CommentInput`；首次201，重试同载荷200，异载荷409。发送和重试需要保留同一 operationId 与字段。PUT `/api/public/subjects/:id/like` 发送 `LikeInput` → `{likes,liked,sequence}`。POST `/api/public/subjects/:id/view` `{}` → `{views}`，同主体同日仅一次。访客失败保留本地草稿、相同操作身份，不声明保存成功。邮箱、主体令牌、IP 不进入快照；公开评论 body 为纯文本。

`PublicComment` 预留了可选的 `provider` / `subject`，用于将来的第三方登录：这一对值由服务端在完成 OAuth 后写入，匿名评论不带这两个键。客户端在 `CommentInput` 里提交同名字段会被契约丢弃，不能借此声明身份；`/api/public/*` 目前也不会返回它们。站点构建把这两个字段列入白名单，将来核心写入后不会被构建期投影静默裁掉。存储列与写入路径随登录功能一起加，本轮不加。

## 发布包与构建

新发布使用 `ContentBundle.schemaVersion=2`，其 `theme` 固定 `id/version/packageDigest/themeApiVersion/settingsSchemaVersion/configRevision/options/runtimeDigest`。预览包另有 `preview:true`，正式发布时移除；原 v1 JSON 与既有摘要不改写。

发布器边界：从数据库取冻结 `ContentBundle`；`buildRelease(bundle,outputDir)` → `{directory,manifest}`。`deployArtifact(target,artifactDir,releaseId)` → `{deploymentId,url}`；`reconcileDeployment(target,deploymentId,releaseId)` → `{state,url?}`。任何未知上传不得自动再发；由核心持久调度与每目标阻塞保证顺序。详情以发布器导出类型为准。

构建任务使用冻结包对应的主题和运行环境，经独立 runner 生成并核对产物；没有可用构建服务时返回失败，不自动使用另一主题。内部产物 manifest 记录主题包及运行环境摘要，站点主题资源位于 `/_themes/<packageDigest>/`。v1 发布可复用已保存并校验通过的产物；当前发布器对缺失产物返回 `LEGACY_RUNTIME_REQUIRED`，精确重建需恢复原构建环境。配置和开发命令见[主题构建服务](theme-builder.md)与[主题开发](theme-development.md)。

完整备份保留主题包、配置、源码及运行环境引用；构建镜像在独立运行环境仓库保留，不能仅凭博客备份中的镜像描述重建。恢复会清除后台/预览会话及一次性票据，既有预览标为过期并要求重新生成。离线恢复和镜像保留步骤见[运行与备份恢复](operations.md)及[主题构建服务](theme-builder.md)。

## 内容扩展与订阅任务

扩展类型以 [extensions.ts](../packages/contracts/src/extensions.ts) 为准，配置步骤见[内容扩展维护](extensions-operations.md)。下表管理路径均以 `/api/admin` 为前缀，沿用会话 Cookie、写操作 CSRF 和 `{data:...}` 封装。

| 方法与路径                                           | 请求                               | 返回                                                           |
| ---------------------------------------------------- | ---------------------------------- | -------------------------------------------------------------- |
| GET `/plugins`                                       | —                                  | `PluginState[]`                                                |
| PUT `/plugins/:id`                                   | `{baseRevision,enabled,settings}`  | `PluginState`；修订冲突 409                                    |
| GET `/contents?kind=post\|page\|link\|moment\|album` | 可省略 `kind`                      | `AdminContent[]`                                               |
| GET `/feeds`                                         | —                                  | `FeedSource[]`                                                 |
| POST `/feeds`                                        | `{title,url,enabled}`              | `FeedSource`，201                                              |
| PUT `/feeds/:id`                                     | `{baseRevision,title,url,enabled}` | `FeedSource`；修订冲突 409                                     |
| DELETE `/feeds/:id`                                  | —                                  | `{ok:true}`                                                    |
| POST `/feeds/:id/refresh`                            | `{}`                               | `{jobId}`，202；复用同源尚未结束的抓取                         |
| POST `/contents/:id/summarize`                       | `{revision}`                       | `{jobId}`，202                                                 |
| GET `/extension-jobs`                                | —                                  | 最近 200 项 `ExtensionJob[]`                                   |
| GET `/extension-jobs/:id`                            | —                                  | `ExtensionJob` 加 `result`                                     |
| POST `/extension-jobs/:id/retry`                     | `{}`                               | `{jobId}`，202                                                 |
| GET `/subscribers`                                   | —                                  | 最近 1,000 项 `{id,maskedEmail,state,createdAt,confirmedAt}[]` |

`PluginState` 提供 `id/name/description/version/enabled/revision/settings/capabilities/configured`。当前 ID 为 `links/moments/photos/feeds/ai/mail/music`，不是任意第三方 ID。配置可保存为未配齐状态；需要服务凭据的任务在 `configured:false` 时返回 503 `PLUGIN_UNCONFIGURED`。停用后相关写入及新任务返回 409 `PLUGIN_DISABLED`，已有数据仍可在后台读取。

`link/moment/album` 沿用内容保存、不可变修订、选定发布和撤回接口；互动仍使用内容 UUID。友链必须有 `features.link.url`，相册至少有一张 `features.photos` 图片。普通整站发布过滤停用插件内容，显式选择停用功能的修订则拒绝请求。订阅源删除或配置变化会使现存私有预览过期。

`ExtensionJob` 包含 `id/pluginId/kind/state/attempts/createdAt/error` 与可选 `contentId`。状态为 `queued/running/succeeded/failed/unknown`。重试仅接受 `failed` 且 `attempts<3`，其余返回 409 `JOB_NOT_RETRYABLE`；`unknown` 不允许再次发送。任务列表不返回载荷、邮箱、令牌或服务密钥。详情的 `result` 仅对 AI 返回 `{summary,sourceRevision,draftRevision?}`，其他任务为 `null`。

摘要请求冻结指定文章修订。同一文章修订和插件配置修订重复请求返回原任务。成功写入新草稿及 `draftRevision`，不自动发布；期间发生编辑冲突时任务失败、保留 `summary/sourceRevision` 供取回，当前草稿保持原状。

公开订阅不要求访客令牌，但受来源检查、IP/邮箱限流和蜜罐字段约束：

| 方法与完整路径                                        | 请求                                                   | 返回                                          |
| ----------------------------------------------------- | ------------------------------------------------------ | --------------------------------------------- |
| POST `/api/public/subscriptions`                      | `{email,operationId,honeypot?}`；`operationId` 为 UUID | `{data:{message}}`，202，通用已接收说明       |
| GET `/api/public/subscriptions/confirm?token=...`     | 邮件中的 43 字符随机令牌                               | HTML 确认表单，不改变订阅状态                 |
| POST `/api/public/subscriptions/confirm`              | JSON 或表单 `{token}`                                  | JSON 为 `{data:{message}}`；表单提交返回 HTML |
| GET `/api/public/subscriptions/unsubscribe?token=...` | 邮件中的随机令牌                                       | HTML 退订确认表单，不改变订阅状态             |
| POST `/api/public/subscriptions/unsubscribe`          | JSON 或表单 `{token}`                                  | JSON 为 `{data:{message}}`；表单提交返回 HTML |

订阅状态为 `pending/confirmed/unsubscribed`，`confirmedAt` 可为 `null`。相同订阅操作不会重复排队，公开响应不透露邮箱是否已有记录。未确认邮箱收到确认邮件，已确认邮箱的主动申请收到管理订阅邮件（`mail.manage`），可用来恢复过期或已撤销的退订入口；管理邮件发送本身不改变订阅状态。确认和退订 POST 消费一次性令牌，重复、过期或恢复前的令牌返回 400 `SUBSCRIPTION_TOKEN_INVALID`。退订在邮件功能停用时仍可执行；新确认要求邮件功能启用。恢复会撤销全部订阅令牌，将未完成邮件任务转为 `unknown`，并把备份内所有发布和文章记入通知基线，避免恢复后重新生成旧通知；订阅状态保留。

v2 发布包新增可选 `extensions:{schemaVersion:1,plugins,capabilities,collections?,feeds,music}`。`plugins` 只包含公开 ID、版本和配置修订；集合设置、RSS 条目与音乐列表都是冻结数据，不带邮件或 AI 私有配置。集合默认路径为 `/links`、`/moments`、`/photos`、`/friends`，支持匹配模板页面作为容器及分页。启用集合所需能力必须出现在主题清单中，否则排队前返回 `THEME_CAPABILITY_REQUIRED`；发布主题绑定的运行环境与当前环境不同则返回 `THEME_RUNTIME_UPGRADE_REQUIRED`，须通过新预览更新已发布外观。历史发布包和缺少扩展字段的 v1/v2 包保持不变。
