# 静态发布与恢复

后台的发布动作先冻结选定正文修订、公开评论快照与外观设置。构建完成后，同一个目录分别交给 Cloudflare Pages 与 EdgeOne Makers；后台分别显示两个目标的状态。

## 配置目标

使用专用 Direct Upload 测试项目，将准确的项目名称、账户或项目 ID、环境写入服务端目标配置。Cloudflare 配置 `CLOUDFLARE_API_TOKEN`、账户 ID 和生产分支；EdgeOne 配置 `EDGEONE_PAGES_API_TOKEN`、项目 ID 和 `china` 或 `global` 区域。密钥只能由服务端环境或秘密挂载提供。适配器核对既有项目，不会自动创建项目、绑定域名或修改 DNS。

EdgeOne 的预设域名可能要求临时访问令牌。适配器不会保存或返回带令牌地址；若该域名无法直接读取 `release.json`，部署保持待核对，需要配置项目的可公开访问域名后再次核对。

## 发布、未知状态与回滚

`buildRelease(bundle, outputDir)` 在独立目录运行站点的 Astro 与 Pagefind 构建脚本，使用固定 Node 参数及有限超时，不传递服务端密钥。构建诊断保存在旁置的 `.build.log`（0600 权限），不会发布到网页。完成后保存不可变目录及旁置的 `.manifest.json`；清单覆盖所有公开文件的路径、大小和 SHA-256，上传前再次校验。同一内容包可幂等复用完成目录，目录改名后意外中断的构建会通过 `.manifest.pending.json` 校验恢复。公开 `release.json` 仅用于内容包身份核对，不包含完整数据库、草稿或密钥。

`deployArtifact(target, artifactDir, releaseId)` 返回平台部署 ID 与待核对状态。SQLite 调度器必须在调用前提交 `uploading`，调用后持久保存 ID，并通过 `reconcileDeployment` 核对平台状态与公开 `release.json`。进程中断、超时或丢失回执必须阻塞同目标的后续上传。平台查询没有找到部署不表示从未部署，不能直接重试。

已知部署 ID 可持续核对；没有 ID 时，Cloudflare 使用提交消息中的发布 ID，EdgeOne 在最近部署公开文件中核对发布 ID。平台不可查或访问受限时保持未知，交由操作者在对应项目中核对，不能推断失败。调度器还需持久记录代次，禁止旧意图覆盖新意图。

回滚先检查撤回清单和目标顺序，再创建新的发布意图，重新上传允许恢复的冻结产物。它不恢复旧数据库、不减少代次。重新上传同一冻结包时使用包原有 `releaseId` 做产物核对，新意图身份由调度器单独保存。

## 撤回与历史清理

撤回公开内容后，需要生成不含该内容的新包，并禁止恢复所有含该内容的历史包。当前公开部署替换完成后，`removeDeployment` 可核对 Cloudflare 部署归属并删除该项目的非当前历史部署。删除回执未知时保留清理任务。

EdgeOne 1.6.33 官方 CLI 没有可核实的历史部署删除命令，当前适配器返回 `blocked`；操作者需在指定项目控制台清理历史部署并核对访问。此项没有完成前，不能宣称旧预览地址上的内容已经完全撤回。关闭业务核心不影响已保存的静态正文、公式、导航和搜索，OSS 图片仍依赖 OSS 可用。

## 平台接口依据

- [Cloudflare Direct Upload CI](https://developers.cloudflare.com/pages/how-to/use-direct-upload-with-continuous-integration/)：锁定 Wrangler 4.129.0 的 `pages project upload` 上传既有静态目录，短期上传凭据通过子进程环境提供；随后单次 POST 创建部署，避免完整 `pages deploy` 内部的创建重试。
- [Cloudflare deployments API](https://developers.cloudflare.com/api/resources/pages/subresources/projects/subresources/deployments/methods/list/)：查询、核对与删除指定项目部署。
- [EdgeOne Makers CLI](https://pages.edgeone.ai/document/edgeone-cli)：Direct Upload、明确 production/preview 环境。2026-09-05 核对 npm `edgeone@1.6.33` 发布包，采用其 `DescribePagesProjects`、`DescribePagesCosTempToken`、`CreatePagesDeployment`、`DescribePagesDeployments` 协议与 COS SDK 上传流程。适配器对创建部署只发送一次，避免 CLI 通用网络重试造成未知部署重复提交。此协议跟随厂商 CLI，升级时需重新进行测试项目验证。
