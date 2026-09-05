# 首版接口契约

所有 JSON 成功响应为 `{data: ...}`，错误 `{error:{code,message,details?}}`。字段定义仅以 `packages/contracts/src/index.ts` 为准。下列路径挂在核心根地址；管理界面同源部署 `/admin/`。

管理会话使用 HttpOnly SameSite=Strict Cookie。GET `/api/admin/session` 返回 `{username,csrfToken}`，未登录 401。POST `/api/auth/login` `{username,password}` 同样返回会话；POST `/api/auth/logout` 注销。所有管理写操作发送 `X-CSRF-Token`。浏览器不存管理员令牌。

- GET `/api/admin/contents` → `AdminContent[]`；GET `/api/admin/contents/:id` → `AdminContent`。
- POST `/api/admin/contents` `ContentInput` → 新 `AdminContent`；PUT `/api/admin/contents/:id` `ContentInput`（必须 baseRevision，冲突409）→ 新修订。
- GET `/api/admin/contents/:id/revisions` → `{revision,createdAt,content:ContentInput}[]`。POST `/api/admin/preview` `{format,body}` → `{html,toc:[{id,text,depth}],text,warnings:string[]}`。
- POST `/api/admin/publish` `{selections:[{id,revision}],targets?:string[]}` → `{releaseId,generation}` 202。空 selections 只刷新既有选定修订与设置、互动。未配置云目标时只构建产物，不显示已上线。
- POST `/api/admin/contents/:id/withdraw` `{}` → `{releaseId,generation}`。撤回使包含该内容的历史包禁止回滚，并生成清理发布。
- GET `/api/admin/releases` → `ReleaseSummary[]`；POST `/api/admin/releases/:id/retry` `{}`，POST `/api/admin/releases/:id/rollback` `{}`。结果未知的目标必须先核对，不能盲重试。
- GET/PUT `/api/admin/settings` → `SiteSettings`。
- GET `/api/admin/comments?status=pending|approved|hidden` → 评论数组（含 email/status 仅管理）；PATCH `/api/admin/comments/:id` `{status}`；POST `/api/admin/comments/:id/reply` `{body,operationId}` → 新评论（保留同操作重试；兼容旧客户端省略 operationId 时不承诺重试去重）。
- GET `/api/admin/media` → `{id,url,originalUrl,name,mime,size,createdAt}[]`；POST 同路径 multipart `file` → 新媒体（真实 OSS）；不配置时503。
- GET `/api/admin/export` → 全量私有可移植 JSON 下载；POST `/api/admin/backups` `{}` → `{id,createdAt,size,format,mediaCount,releaseCount}`；GET `/api/admin/backups` → 列表；GET `/api/admin/backups/:id` → 含 SQLite、已登记上传图片、最近五次发布包和校验清单的 tar.gz 下载（历史 sqlite 格式仍支持）。列表含 format。恢复为离线 CLI，避免在线覆写。

公共请求以 `X-Visitor-Token` 匿名主体作用域；POST `/api/public/visitor` `{}` 返回 `{token}`（浏览器保存本地，可清除，不是跨设备实名身份）。GET `/api/public/subjects/:id` 返回 `{snapshot,commentEnabled,liked,likeSequence}`；GET `/api/public/subjects/:id/comments?cursor=...` 返回 `{comments,nextCursor}`。GET `/api/public/operations/:operationId` 仅查本主体 → `OperationReceipt`。

POST `/api/public/subjects/:id/comments` 发送 `CommentInput`；首次201，重试同载荷200，异载荷409。发送和重试需要保留同一 operationId 与字段。PUT `/api/public/subjects/:id/like` 发送 `LikeInput` → `{likes,liked,sequence}`。POST `/api/public/subjects/:id/view` `{}` → `{views}`，同主体同日仅一次。访客失败保留本地草稿、相同操作身份，不声明保存成功。邮箱、主体令牌、IP 不进入快照；公开评论 body 为纯文本。

发布器边界：从数据库取冻结 ContentBundle；`buildRelease(bundle,outputDir)` → `{directory,manifest}`。`deployArtifact(target,artifactDir,releaseId)` → `{deploymentId,url}`；`reconcileDeployment(target,deploymentId,releaseId)` → `{state,url?}`。任何未知上传不得自动再发；由核心持久调度与每目标阻塞保证顺序。详情以发布器导出类型为准。
