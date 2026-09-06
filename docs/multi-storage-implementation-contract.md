# 多存储实施契约

2026-09-06。用户已要求开始开发，基线a3c9582，主库一致备份35条内容/31选定；实现依据multi-storage-design.md。当前共享接口由Root统一维护。

## 共享接口

- 类型位于packages/contracts/src/storage.ts。StoragePolicyBinding为policyId/policyRevision/driver/identity；策略修订不可变，任务固定绑定，不跟随默认位置变化。
- storage-policies.ts由存储任务负责。导出initStoragePolicies(db)、selectStoragePolicy(db,actor,policyId?,kind?)、authorizeStorageBinding(db,actor,binding)、getStoragePolicyConfig(db,binding)、storagePolicyPage(db,actor)。select返回StoragePolicyBinding；get配置返回StorageConfig；authorize复核成员允许范围、当前禁用状态与不可变身份。
- asset-storage.ts保留无参数assetStorage()兼容旧OSS。新增storageAdapter(db,binding): AssetStorage，对象驱动支持OSS/COS/S3；local-bundle由Root在素材任务中处理，不向远端发送。驱动identity匹配绑定；测试注入旧AssetStorage仍兼容。
- 注册registerStorageRoutes(app,db)位于storage-routes.ts。GET /api/admin/storage-policies => {data:StoragePolicyPage}; POST创建 => {data:StoragePolicyView}; PATCH /:id使用StoragePolicyPatch =>同上；POST /:id/default {operationId,baseRevision} =>同上；POST /:id/probe {operationId,mode:'read'|'write'} => {data:{ok:boolean,message:string}}。所有修改requireStepUp，统一授权新增storage.manage；列表可供media.write用户选择，但普通成员不返回连接配置。
- 凭据通过可选credentials字段只写提交，必须放独立秘密文件并用现有keyring按存储用途加密，不写普通SQL/响应/日志；支持服务端credentialRef。文件路径通过SEDGE_STORAGE_SECRETS_FILE指定，默认数据目录之外的keys/storage-secrets.json。无keyring时仅允许已配置的环境秘密引用，不能明文写入。此路径不进入完整数据归档。存储任务实现并提供恢复重绑说明。
- Root给AssetUploadSchema增加可选storagePolicyId，AssetItem/AssetVersion增加storagePolicyId/storageName/deliveryMode；AssetVersion新增版本交付信息可选，保留ready代表可用于写作，local文案必须“已保存，待随站发布”。
- 显式转存POST /api/admin/assets/:id/versions/:versionId/transfer {operationId,storagePolicyId} => {data:AssetJob}，Root负责；生成新版本地址，不自动改旧文章。
- 本地URL格式 /_media/<versionId>/<fileId>.<ext>，PDF使用 /_media/<versionId>/pdf/<fileId>.pdf。源路径仍为versions/...；服务端鉴权GET /_media/*供后台图片读取，所有权/共享权限复核，不允许原件、扫描前或未知文件。公开与预览在构建中复制到同路径。Root负责核心路由与资产状态。
- ContentBundle新增可选localAssets: BundledAssetFile[]，Root负责从选定内容和发布设置提取实际引用。sourcePath只存在受保护冻结包；publisher发给不可信runner前移除sourcePath。构建后可信合并，使用buildRelease(bundle,directory,{assetRoot?})第三可选参数。旧调用兼容，无本地素材时不要求root；有素材且无法验证根/路径时拒绝构建。
- publisher任务负责packages/publisher/src/bundled-assets.ts及storage-preflight.ts，导出preflightArtifact(directory,targets): Promise<DeploymentCapacityReport[]>；targets使用现有DeploymentTarget。report指纹绑定产物清单及配额。本机最终产物预算160MiB/15000文件/25MiB单文件，ZIP96MiB由实际打包路径检查，不能盲目提高。EO按25,000,000字节保守单文件值；共享余量默认unknown并发出warning（含localAssets时）。本轮不启用高于现有本机预算的CF付费提额。
- Root负责worker在所有目标外部写入前持久保存预检，阻止known hard limits；发布记录GET /api/admin/releases/:id/capacity => {data:{reports,acknowledged}}，POST /:id/capacity/acknowledge {operationId,fingerprints:string[]} =>同上，需要content.publish+对应发布授权。有新warning的定时/自动任务停在等待处理，不能后台自动确认。
- admin任务消费以上API实现存储管理页、上传选择、转存及发布容量风险。Root负责核心集成；修改API需先发消息对齐，不各自猜接口。

## 文件分工

- 存储任务：storage-policies.ts/storage-routes.ts/asset-storage.ts及其新驱动文件与专项测试。不得修改assets.ts、db.ts、app.ts、package-lock.json。
- 发布任务：packages/publisher、packages/theme-tools必要产物校验、theme-preview-server.ts及相关测试。不得修改worker.ts、content.ts、app.ts、assets.ts或共享契约。
- 后台任务：apps/admin、必要局部样式/测试。不得改共享contracts；源码路径以此契约为准。
- Root：共享契约、数据库调用点、素材处理/转存/引用闭包、app/worker/恢复、站点URL支持，依赖安装与最终联调验收。

代码修改在隔离数据库验收，主核心暂停到升级完成。已有runner和静态预览保留；不部署真实文章、不改桶策略、不用EO临时桶冒充素材COS。新COS/AWS S3测试凭据尚待用户提供，继续其他实现，不虚构实云结果。
