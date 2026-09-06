# 接口契约

所有 JSON 成功响应为 `{data: ...}`，错误 `{error:{code,message,details?}}`。字段定义以 `packages/contracts/src/index.ts` 和其导出的 `themes.ts` 为准。下列路径挂在核心根地址；管理界面同源部署 `/admin/`。

管理会话使用 HttpOnly SameSite=Strict Cookie。GET `/api/admin/session` 返回 `{username,csrfToken}`，未登录 401。POST `/api/auth/login` `{username,password}` 同样返回会话；POST `/api/auth/logout` 注销。所有管理写操作发送 `X-CSRF-Token`。浏览器不存管理员令牌。

- GET `/api/admin/contents` → `AdminContent[]`；GET `/api/admin/contents/:id` → `AdminContent`。
- POST `/api/admin/contents` `ContentInput` → 新 `AdminContent`；PUT `/api/admin/contents/:id` `ContentInput`（必须 baseRevision，冲突409）→ 新修订。
- GET `/api/admin/contents/:id/revisions` → `{revision,createdAt,content:ContentInput}[]`。POST `/api/admin/preview` `{format,body}` → `{html,toc:[{id,text,depth}],text,warnings:string[]}`。
- POST `/api/admin/publish` `{selections:[{id,revision}],targets?:string[]}` → `{releaseId,generation}` 202。空 selections 只刷新既有选定修订与设置、互动。未配置云目标时只构建产物，不显示已上线。
- POST `/api/admin/contents/:id/withdraw` `{}` → `{releaseId,generation}`。撤回使包含该内容的历史包禁止回滚，并生成清理发布。
- GET `/api/admin/releases` → `ReleaseSummary[]`（含冻结 `theme`，旧发布为 `null`）；POST `/api/admin/releases/:id/retry` `{}`，POST `/api/admin/releases/:id/rollback` `{}`。结果未知的目标必须先核对，不能盲重试。
- GET/PUT `/api/admin/settings` → `SiteSettings`。
- GET `/api/admin/comments?status=pending|approved|hidden` → 评论数组（含 email/status 仅管理）；PATCH `/api/admin/comments/:id` `{status}`；POST `/api/admin/comments/:id/reply` `{body,operationId}` → 新评论（保留同操作重试；兼容旧客户端省略 operationId 时不承诺重试去重）。
- GET `/api/admin/media` → `{id,url,originalUrl,name,mime,size,createdAt}[]`；POST 同路径 multipart `file` → 新媒体（真实 OSS）；不配置时503。
- GET `/api/admin/export` → 全量私有可移植 JSON 下载；POST `/api/admin/backups` `{}` → `{id,createdAt,size,format,mediaCount,releaseCount,themeCount}`；GET `/api/admin/backups` → 列表；GET `/api/admin/backups/:id` → 含 SQLite、已登记上传图片、最近五次发布产物、已安装主题源码及原始归档、主题配置与构建环境引用、校验清单的 tar.gz 下载（历史 sqlite 格式仍支持）。列表含 format。恢复为离线 CLI，避免在线覆写。

## 主题、配置与整站预览

下表中的路径均位于 `/api/admin` 下，沿用管理会话、CSRF 和 JSON 响应封装。配置只允许 schema 声明的字符串、数字和布尔值，不接受额外字段。

| 方法与路径 | 请求 | 返回 |
| --- | --- | --- |
| GET `/themes` | — | `ThemeState` |
| POST `/themes/install` | multipart `file`（`.sedge-theme.zip`）、`trusted=true` | `InstalledTheme`，201 |
| PUT `/themes/selection` | `{packageDigest,baseRevision}` | `ThemeState` |
| PUT `/themes/:digest/config` | `{baseRevision,options}` | `InstalledTheme` |
| POST `/themes/:digest/copy-config` | `{fromDigest,baseRevision}` | `{theme:InstalledTheme,resetFields:string[]}` |
| DELETE `/themes/:digest` | — | `{disabled:true}` |
| POST `/themes/restore` | `{releaseId,baseRevision}` | `ThemeState` |
| GET `/themes/:digest/screenshot` | — | PNG/JPEG 图片，无 JSON 封装；无截图时 404 |
| POST `/theme-previews` | `{packageDigest,configRevision,selectionRevision,selections?:[{id,revision}]}` | `ThemePreview`，202 |
| GET `/theme-previews/:id` | — | `ThemePreview` |
| POST `/theme-previews/:id/access` | `{}` | `{url,expiresAt}` |
| POST `/theme-previews/:id/publish` | `{targets?:string[]}` | `{releaseId,generation}`，202 |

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

## 发布包与构建

新发布使用 `ContentBundle.schemaVersion=2`，其 `theme` 固定 `id/version/packageDigest/themeApiVersion/settingsSchemaVersion/configRevision/options/runtimeDigest`。预览包另有 `preview:true`，正式发布时移除；原 v1 JSON 与既有摘要不改写。

发布器边界：从数据库取冻结 `ContentBundle`；`buildRelease(bundle,outputDir)` → `{directory,manifest}`。`deployArtifact(target,artifactDir,releaseId)` → `{deploymentId,url}`；`reconcileDeployment(target,deploymentId,releaseId)` → `{state,url?}`。任何未知上传不得自动再发；由核心持久调度与每目标阻塞保证顺序。详情以发布器导出类型为准。


构建任务使用冻结包对应的主题和运行环境，经独立 runner 生成并核对产物；没有可用构建服务时返回失败，不自动使用另一主题。内部产物 manifest 记录主题包及运行环境摘要，站点主题资源位于 `/_themes/<packageDigest>/`。v1 发布可复用已保存并校验通过的产物；当前发布器对缺失产物返回 `LEGACY_RUNTIME_REQUIRED`，精确重建需恢复原构建环境。配置和开发命令见[主题构建服务](theme-builder.md)与[主题开发](theme-development.md)。

完整备份保留主题包、配置、源码及运行环境引用；构建镜像在独立运行环境仓库保留，不能仅凭博客备份中的镜像描述重建。恢复会清除后台/预览会话及一次性票据，既有预览标为过期并要求重新生成。离线恢复和镜像保留步骤见[运行与备份恢复](operations.md)及[主题构建服务](theme-builder.md)。
