# 静态发布与恢复

后台的发布动作先冻结选定正文修订、公开评论快照、通用设置及不可变主题快照。构建完成后，同一个目录分别交给 Cloudflare Pages 与 EdgeOne Makers；后台分别显示两个目标的状态。

## 配置目标

使用专用 Direct Upload 测试项目，将准确的项目名称、账户或项目 ID、环境写入服务端目标配置。Cloudflare 配置 `CLOUDFLARE_API_TOKEN`、账户 ID 和生产分支；EdgeOne 配置 `EDGEONE_PAGES_API_TOKEN`、项目 ID 和 `china` 或 `global` 区域。密钥只能由服务端环境或秘密挂载提供。适配器核对既有项目，不会自动创建项目、绑定域名或修改 DNS。

`SEDGE_TARGETS_FILE` 指向一个 JSON 数组文件。没有云目标时使用 `[]`；Compose 默认从 `.local/deploy/targets.json` 挂载。以下是两个测试目标的结构示例，使用前替换项目身份：

```json
[
  {
    "id": "cloudflare-preview",
    "provider": "cloudflare-pages",
    "projectName": "sedgeblog-test",
    "accountId": "00000000000000000000000000000000",
    "environment": "preview",
    "branch": "sedge-preview",
    "tokenEnv": "CLOUDFLARE_API_TOKEN"
  },
  {
    "id": "edgeone-preview",
    "provider": "edgeone",
    "projectName": "sedgeblog-test",
    "projectId": "replace-with-project-id",
    "environment": "preview",
    "region": "china",
    "tokenEnv": "EDGEONE_PAGES_API_TOKEN"
  }
]
```

每个 `id` 应唯一且稳定，发布计划和记录用它识别目标。Cloudflare `accountId` 必须是实际账户的 32 位小写十六进制 ID；项目名只使用小写字母、数字和连字符。Cloudflare 目标必须显式设置合法 `branch`：预览分支必须区别于平台生产分支，生产分支必须与平台实际生产分支一致。不要将 Git 仓库当前分支直接视为平台生产分支；配置变更后必须重新核对目标身份。

EdgeOne `projectId` 用于额外核对同名项目身份，`region` 应与项目所属区域一致。可选 `projectUrl` 用于指定读者访问域名，须已在对应项目配置并提供 HTTPS；省略时使用平台项目域名。`tokenEnv` 只填写环境变量名；省略时默认分别读取 `CLOUDFLARE_API_TOKEN` 与 `EDGEONE_PAGES_API_TOKEN`。JSON 不保存密钥。

配置文件在 worker 读取时生效，因此先完成项目身份核对，再把它连接到可发布内容的核心实例。测试目标和生产目标分别保存，生产切换按[迁移指南](migration.md)执行。

EdgeOne 的预设测试域名要求临时访问凭据时，适配器通过 `DescribePagesEncipherToken` 获取短期凭据，在服务端内存中放入 `eo_token`、`eo_time` Cookie 后核对产物。凭据不落盘、不进入返回地址。测试域匿名访问可能为 401；此时不代表部署失败，也不能把该地址当作永久公开入口。正式读者访问仍需要可公开访问的项目域名。

## 随站素材与容量

新素材可保存在 OSS、COS、S3 或随站本地位置，旧链接保持原样。选择本地位置的素材由发布器按冻结引用复制到产物，并加入 MIME、下载及缓存响应头规则。所有选定目标完成容量预检后才开始上传：硬超限需调整内容，警告需有发布权限的成员确认当前产物；重新修改内容或目标后要重新核对。具体预算、音视频读取差异和恢复操作见[随站素材与发布容量](multi-storage-publishing.md)。

## 发布、未知状态与回滚

`buildRelease(bundle, outputDir)` 默认调用独立主题 runner，在固定 Docker 镜像中运行 Astro 与 Pagefind。一次性构建容器使用非 root、只读根、无网络、资源限额，不挂载核心数据或秘密；仅接收冻结的公开内容和主题 ZIP。主题包摘要、配置修订、配置 schema 版本与 runtimeDigest 随内容封存。构建日志由宿主 runner 私下保存，不进入网页。配置方法见 [主题构建器](theme-builder.md)。完成后保存不可变目录及旁置的 `.manifest.json`；清单覆盖所有公开文件的路径、大小和 SHA-256，上传前再次校验。同一内容包可幂等复用完成目录，目录改名后意外中断的构建会通过 `.manifest.pending.json` 校验恢复。公开 `release.json` 仅用于内容包身份核对，不包含完整数据库、草稿或密钥。

`deployArtifact(target, artifactDir, releaseId)` 返回平台部署 ID 与待核对状态。SQLite 调度器必须在调用前提交 `uploading`，调用后持久保存 ID，并通过 `reconcileDeployment` 核对平台状态与公开 `release.json`。进程中断、超时或丢失回执必须阻塞同目标的后续上传。平台查询没有找到部署不表示从未部署，不能直接重试。

已知部署 ID 可持续核对；没有 ID 时，Cloudflare 使用提交消息中的发布 ID，EdgeOne 在最近部署公开文件中核对发布 ID。平台不可查或短期鉴权失败时保持未知，交由操作者在对应项目中核对，不能推断失败。`readDeploymentResource(target,path,deploymentId?)` 可供本机验证代理读取指定远端部署，返回净化响应，不返回 Cookie 或签名 URL；浏览器代理应只监听 127.0.0.1，并明确其内容来自远端部署。调度器还需持久记录代次，禁止旧意图覆盖新意图。

回滚先检查撤回清单和目标顺序，再将所选历史发布中的正文修订冻结为新的发布包，生成新的 `releaseId` 与递增代次。评论取当前公开状态，外观沿用最近明确发布的主题快照，防止恢复已经隐藏的留言或意外上线仅保存的外观草稿。它不恢复旧数据库、不减少代次，也不覆盖作者后来保存的草稿。

主题变更使用“主题 → 保存配置 → 生成预览 → 发布此预览”。预览冻结内容及配置，过期、撤回、配置或内容选择变化后须重新生成。主题恢复仅将某次发布的外观复制成草稿，保留当前内容选择；经预览后发布新代次。安装及开发说明见 [主题开发](theme-development.md)。历史 v1 产物可验证并复用；没有原产物且缺少旧运行环境时明确拒绝重建。

## 搜索推送

发布全部目标成功后，核心会把本次新增与变更的公开地址推给搜索引擎。只在 Go 核心实现：回退到 Node 兼容核心时不会推送，需要等待切回 Go 核心的下一次发布。

三条通道各自独立开关，后台「搜索推送」页配置。仅推送内容页（文章、独立页面、瞬间、相册、友链与集合页），不推首页、归档、标签与分类，也不重复推全站。单次上限 200 条，超出只推最新的一批并在发布详情标注。

凭据放在 `$SEDGE_ROOT/credentials/search`，按需创建，不写入数据库、不出现在日志里，改完无需重启：

| 文件 | 用途 |
| --- | --- |
| `baidu.token` | 百度站长平台「普通收录 → 推送接口」的 token |
| `indexnow.key` | IndexNow 密钥（同时需要把 `<key>.txt` 放在站点根目录，或填「IndexNow 密钥地址」） |
| `google-service-account.json` | Google 服务账号 JSON，需含 `client_email` 与 `private_key` |

这份目录在数据目录的上一级（容器内即 `/credentials/search`，与 `/data` 平级），**不进完整备份**。换主机恢复后三个通道会显示「未配置」，需要重新放置；后台只读文件是否存在，改完文件不必重启核心。

行为约定：请求超时 10 秒；百度与 IndexNow 直连，Google 可走「Google 代理」（只支持 HTTP(S)，不能带账号密码、路径与查询参数）；网络错误与 5xx 最多重试 3 次（1 分钟、5 分钟、15 分钟退避），4xx 不重试；结果只记录状态码、提交条数与一句说明，不保存响应全文。

**Google 只保证招聘与直播类页面。** 普通文章提交后可能返回 200 却不进索引，配额约 200 条/天。因此它默认关闭，启用时必须在后台确认这条限制，且每次只提交最新的 5 条。不要把它当成「提交即收录」。

推送结果在「发布记录 → 发布详情 → 搜索推送」里，失败或跳过的通道可单独重试；`(releaseId, engine)` 唯一，重试不会重复入库。

入队发生在部署状态提交之后，进程若正好在这个间隙退出，这次发布会漏推。所以核心每 5 分钟做一次对账：扫描最近 7 天内「全部目标成功、但没有任何推送记录」的发布并补入队，每轮最多 5 条，同一条不会重复处理。窗口是刻意收窄的——刚启用推送时不至于把几个月前的历史地址一次性倒给搜索引擎。

## 撤回与历史清理

撤回公开内容后，需要生成不含该内容的新包，并禁止恢复所有含该内容的历史包。当前公开部署替换完成后，`removeDeployment` 可核对 Cloudflare 部署归属并删除该项目的非当前历史部署。删除回执未知时保留清理任务。

EdgeOne 1.6.33 官方 CLI 没有可核实的历史部署删除命令，当前适配器返回 `blocked`；操作者需在指定项目控制台清理历史部署并核对访问。此项没有完成前，不能宣称旧预览地址上的内容已经完全撤回。关闭业务核心不影响已保存的静态正文、公式、导航和搜索，OSS 图片仍依赖 OSS 可用。

### 撤回后的人工清理步骤

撤回的自动部分只负责生成不含该内容的新包并发布到各目标；把已经分发出去的字节追回来是人工步骤。每次撤回按目标逐项走完下面四步，任一步没做完，就在[上线验收账本](release-acceptance-ledger.md)的"历史副本清理"一栏记为未关闭并写明负责人。

1. 确认自动部分已完成。发布记录中该撤回产生的新 `releaseId` 在每个目标上都是当前代次，且没有处于未知状态的目标。未知目标先按上文"发布、未知状态与回滚"核对，不要直接重传。
2. 平台侧清理历史部署。Cloudflare Pages 由 `removeDeployment` 核对归属后删除该项目的非当前历史部署；EdgeOne 需要登录[配置目标](#配置目标)中记录的那个项目的控制台，逐个删除本次撤回之前的历史部署，并记录删除前后的部署标识。项目身份、区域和 `projectId` 必须与目标配置一致，不要在同名项目的另一个区域操作。
3. 核对可达性。对每个历史 URL 实际访问一次，确认返回不可读或已被新代次替换；同时检查边缘缓存是否仍能命中旧字节。需要清缓存时按平台控制台的缓存刷新入口处理，并记录刷新时间。这一步不能只靠平台状态字段推断。
4. 核对入口。RSS、搜索索引、站点地图和站内链接里可能仍指向历史地址。重新发布或撤回后确认 `rss.xml`、`sitemap.xml` 与搜索索引不再出现已撤回内容；站内跳转使用新的稳定地址，不保留指向历史部署的链接。

清理完成前，保持相关素材的外发下载关闭（见[素材处理与恢复](asset-operations.md)），并把负责人和未完成项写进验收账本。撤回不会删除已交付给读者的本地缓存或读者已保存的副本，这一点需要在向读者说明时如实写明。

## 平台接口依据

- [Cloudflare Direct Upload CI](https://developers.cloudflare.com/pages/how-to/use-direct-upload-with-continuous-integration/)：锁定 Wrangler 4.140.0 的 `pages project upload` 上传既有静态目录，短期上传凭据同时通过 `CF_PAGES_UPLOAD_JWT` 与 `CLOUDFLARE_API_TOKEN` 子进程环境提供（Wrangler 的通用鉴权流程要求后者）；随后单次 POST 创建部署，避免完整 `pages deploy` 内部的创建重试。
- [Cloudflare deployments API](https://developers.cloudflare.com/api/resources/pages/subresources/projects/subresources/deployments/methods/list/)：查询、核对与删除指定项目部署。
- [EdgeOne Makers CLI](https://pages.edgeone.ai/document/edgeone-cli)：Direct Upload、明确 production/preview 环境。2026-09-05 核对 npm `edgeone@1.6.33` 发布包，采用其 `DescribePagesProjects`、`DescribePagesCosTempToken`、`CreatePagesDeployment`、`DescribePagesDeployments` 协议与 COS SDK 上传流程。适配器对创建部署只发送一次，避免 CLI 通用网络重试造成未知部署重复提交。此协议跟随厂商 CLI，升级时需重新进行测试项目验证。
