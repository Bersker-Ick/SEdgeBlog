# 写作、媒体与日常维护扩展

2026-09-06 用户授权实施差距分析的前两项。本轮服务写作者上传插图、恢复编辑、安排发布、整理内容，以及站长维护账号、备份和留言。保留现有后台排版，界面直接呈现内容、状态及恢复动作。

## 冻结接口与协作边界

- 媒体：保留 `GET/POST /api/admin/media` 数组/单项响应兼容；新增搜索、分页、名称/替代文本/分组编辑、批量管理与引用查询。上传增加客户端操作 UUID，重复操作核对内容摘要后返回同一对象；对象始终唯一、不覆盖旧媒体。编辑器统一使用 `apps/admin/src/media-upload.ts` 的上传能力；粘贴、拖拽、选择文件自动插入到稳定编辑位置，失败可重试，成功后才写永久 URL。媒体移除默认仅归档，已引用媒体及旧 OSS 对象不删除。新表由 `initMedia(db)` 初始化，routes 由 `registerMediaRoutes(app,db)` 注册。
- 写作：新模块 `writing.ts/writing-routes.ts` 与 `contracts/src/writing.ts`；`initWriting(db)`、`registerWritingRoutes(app,db)`。自动保存真实服务端草稿，并按用户+内容保留浏览器恢复副本；冲突停止自动覆盖，网络未知的新建可用操作 UUID 核对。修订对比比较正文及元数据。批量更新/发布须基于选定修订且整批验证。SEO 放在现有 `features` 中可选 `seo`，字段为 title、description、canonical、noindex，历史缺失保持原输出。静态 head 消费相同冻结字段。
- 运维：新模块 `operations.ts/operations-routes.ts` 与 `contracts/src/operations.ts`；`initOperations(db)`、`registerOperationsRoutes(app,db)`、`runOperations(db)`。定时发布冻结内容 ID+修订+目标，UTC 时间持久化，执行时走现有 queueRelease；撤回、插件停用等仍校验。单事务排队并记录 releaseId，重启不重复；取消和失败重排显式可操作。`SchedulePublish.vue` 接收 contentId、revision、disabled，在编辑器挂载。
- 备份：现有完整归档按计划执行，私有异地存储须独立服务端环境配置，默认不启用；不得把含草稿/凭据的归档写入公开图片桶。持久执行记录、摘要校验、重启恢复及未知状态核对；本地保留策略只删除本功能归属的过期备份。`OperationsPanel.vue` 用于设置与备份入口；站内磁盘/任务失败告警持久去重，可确认与恢复。
- 账号与留言由集成任务负责：当前密码验证、会话管理、账号管理；保留最后账号和恢复入口。反垃圾配置、审核原因、回复通知持久任务，SMTP 复用现有 TLS 发送能力；历史导入和备份恢复不补发旧邮件。没有服务端配置时如实显示未启用，不实际向第三方发测试邮件。

共享 `db.ts`、`app.ts`、`worker.ts`、`archive.ts`、contracts index 和全局导航仅集成任务修改；各模块自主维护自有初始化函数，集成后统一登记 migration 4。编辑任务独占 Editor/CodeEditor/ContentList 与 SEO 静态 head；媒体任务独占 MediaPicker/Media/media-upload；运维任务独占新运维组件。全局样式使用组件 scoped，避免并行覆盖。测试只用隔离数据库、合成素材和归属可核对的 OSS 探针。

## 管理接口索引

以下接口统一位于 `/api/admin`，使用管理会话及写操作 CSRF 校验。请求字段以相应 contracts schema 为准。

| 接口 | 用途 |
| --- | --- |
| `POST /writing/save`、`GET /writing/operations/:id` | 保存与同账号操作回执核对 |
| `POST /writing/batch` | 最多 100 项，按修订整批修改或发布 |
| `GET /media/query`、`GET /media/groups` | 分页筛选、可用分组 |
| `POST /media`、`GET /media/uploads/:id` | multipart 图片上传及原操作核对 |
| `PATCH /media/:id`、`POST /media/batch` | 图片信息和批量归档、恢复、分组 |
| `GET /media/:id/references` | 当前内容、历史修订、发布和主题引用 |
| `GET/POST /publish-schedules`、`DELETE /publish-schedules/:id` | 查询、创建、取消计划 |
| `POST /publish-schedules/:id/reschedule` | 以原修订和目标重新安排 |
| `GET/PUT /operations` | 备份计划、记录与告警 |
| `POST /operations/backups` | 排队完整备份 |
| `POST /operations/backups/:id/retry`、`POST /operations/backups/:id/reconcile` | 明确失败重试、未知结果只读核对 |
| `POST /operations/alerts/:id/acknowledge` | 确认告警 |
| `GET/POST /accounts`、`DELETE /accounts/:username` | 管理账号 |
| `PUT /accounts/password` | 修改当前账号密码并撤销其全部会话 |
| `GET /account/sessions`、`DELETE /account/sessions/:id` | 查看、结束自己的会话 |
| `GET/PUT /moderation` | 反垃圾设置、通知配置与记录 |
| `POST /moderation/notifications/:id/retry`、`DELETE /moderation/notifications/:id` | 重试明确未发送的回复通知、取消通知 |

## 验证范围

覆盖上传幂等/错误重试/引用保护，粘贴拖拽插入及刷新恢复，自动保存冲突与账号隔离，定时任务重启与取消，批量操作原子性，SEO 冻结渲染，账号会话撤销，反垃圾和邮件去重，备份恢复后旧任务不重发。最后运行项目类型检查、完整回归、后台构建和真实浏览器流程。生产切换与外部通知配置保持原授权边界。
