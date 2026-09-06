# 五项进阶能力并行实施契约

2026-09-06，用户已授权完整开发，取代上一轮文档的“仅设计”执行状态。功能范围与验收以 advanced-capabilities-spec.md 为准。

## 共享边界

- Root 负责 app.ts、db.ts、worker.ts、archive.ts、accounts.ts、content.ts、writing.ts/writing-routes.ts、operations、所有 package.json/lock、contracts/index.ts、路由和主导航集成；其余模块不得直接修改这些共享文件。
- 统一账号策略在 server/src/authorization.ts：`resolveActor(db, username): AccountActor`，`authorize(db, actor, action, resource?)`。AccountActor 包含 accountId、username、role(owner/admin/editor/author)、securityVersion、permissionsVersion；resource 使用 `{contentId?,mediaId?}`。action 为明确 capability：content.read/write/publish/review、media.read/write、settings.manage、team.manage、backup.manage、analytics.read/manage、security.self、template.read/write。默认拒绝。资源创建调用 `ownContent/ownMedia(db,id,actor)`；媒体共享读由策略控制。
- profiles 表由 Root 初始化：`account_profiles(account_id PRIMARY KEY, role, status, security_version, permissions_version, verified_email, created_at)`。account_ids 兼容现有 username → id；auth.ts 导出 accountId 供 Root 调用。认证模块 initSecurity(db) 在 initAccounts 和 initAuthorization 后调用。
- 根注册各模块 `registerSecurityRoutes(app,db)`、`registerAssetRoutes(app,db)`、`registerTemplateRoutes(app,db)`；模块 init 函数幂等，根负责 openDb 顺序与迁移版本5。
- security 模块接管 `/api/auth/login`、MFA 和 passkey 路由，旧 app.ts 登录块由 Root 移除。auth.ts newSession/getSession 扩展兼容当前 username/csrfToken/accountId，校验当前版本与状态；敏感操作共用 `requireStepUp(db, session)`，session 包含 tokenHash。可使用密码且未启用MFA的近期登录作为首次设置step-up。
- 各新模块契约单独写 packages/contracts/src/security.ts、assets.ts、editor.ts；Root 统一导出。不得向 PublishedBundle 放私有字段。
- 资产模块通过 `assetMediaManifest(db)` 返回公开变体；备份通过模块导出的资产文件清单与 restore hook 接入，具体签名模块实现后通知 Root。所有源文件保存在 DB 同目录的 assets 子目录（内存DB测试显式临时目录）。旧 media API 上传桥接由媒体负责人修改 media.ts/media-routes.ts。
- 编辑器负责人独占 Editor.vue、CodeEditor.vue、新增可视化组件/写作适配器、模板服务及自己的测试；不得修改 auth.ts、api.ts、router.ts、App.vue。保持 Markdown/HTML 为唯一持久正文。
- 安全负责人独占 auth.ts、新增 security*.ts、Login.vue、新 Security.vue、相关测试；账号管理由Root处理，离线恢复命令以新工具模块提供并告知Root。
- 媒体负责人独占 media.ts、media-routes.ts、新增 asset*.ts、Media.vue、新素材组件、相关测试；编辑器插入通过既有媒体响应和新增资产契约对接，不直接修改 Editor.vue。
- Root 负责权限、投稿审核、统计前后端与最终安全/回归/browser/Docker/恢复验收。各分支先提供自测证据；不提交、不推送、不访问主数据、不云发布、不变更外部策略。依赖安装只由Root执行。

## 产品对象

后台面向站长、编辑和投稿作者，首屏围绕写稿、处理素材、审稿和阅读统计；保留当前视觉语言。安全页围绕可用登录手段和恢复；技术凭据与扫描原始日志不放普通首屏。统计默认关闭，无数据不造图。应用 artifact-surface-discipline 与 ui-ux-pro-max。
