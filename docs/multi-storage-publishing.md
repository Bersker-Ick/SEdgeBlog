# 随站素材与发布容量

随站素材使用 `/_media/<versionId>/<fileId>.<ext>`；PDF 位于 `/_media/<versionId>/pdf/<fileId>.pdf`。冻结发布包只引用选定文章与站点配置实际需要的版本。主题构建输入移除素材的 `sourcePath`，发布器在主题构建结束后按冻结清单复制文件并核对大小、SHA-256；素材目录不会挂载给主题执行环境。

## 容量处理

发布器保留本机处理预算：单文件 25 MiB、全部文件 15,000 个、最终展开产物 160 MiB。隔离构建的 ZIP 传输继续使用 96 MiB 上限；该上限在实际归档生成路径检查。平台限制与本机预算同时生效，不能通过确认风险越过硬限制。

| 目标             | 本轮采用的单文件限制     | 平台文件数                      | 共享容量                                                |
| ---------------- | ------------------------ | ------------------------------- | ------------------------------------------------------- |
| Cloudflare Pages | 25 MiB                   | 20,000；本机预算先限制在 15,000 | 不推断未提供的总额度或余量                              |
| EdgeOne Makers   | 保守采用 25,000,000 字节 | 20,000；本机预算先限制在 15,000 | 免费版站点下所有项目共用 5 GB，无法据此推断当前剩余空间 |

规则依据 2026-09-06 核对的 [Cloudflare Pages 限制](https://developers.cloudflare.com/pages/platform/limits/)与 [EdgeOne Makers 配额](https://cloud.tencent.com/document/product/1552/132789)，快照保存在 `CAPACITY_POLICIES`。本轮没有启用付费提额。

冻结的随站素材自身已超限时，构建前生成 `stage: input` 报告：数量与体积为素材小计，摘要绑定冻结内容包，尚未包含主题和页面。完整产物报告使用 `stage: artifact`，统计全部页面、脚本、字体、搜索索引、素材及响应头配置。最终合并超过预算时保留完整清单的容量报告，并停止生成可部署目录。

达到已知预算 80% 或 90% 时提示风险。包含随站素材的 EdgeOne 发布还会提示共享余量未知。Cloudflare Pages 随站音视频另提示完整下载可能影响起播与拖动进度；可转存到对象存储或选择已验证 Range 的目标。Cloudflare 上传需要另存一份临时产物，预检同时检查临时文件系统的可用空间，并为准备过程预留两倍产物体积。

所有选定目标的报告持久化后才开始上传。任一目标有硬错误时，全部尚未上传的目标停止；有未确认风险时，等待有发布权限的成员确认。修正后的新发布可以继续处理，旧发布仍保持自己的冻结内容和确认状态，不会借用新发布的确认。

报告指纹绑定产物摘要、目标配置和配额版本。确认还绑定账号及其安全、权限版本；目标或产物变化、账号权限变化都会使旧确认不再适用。确认前和实际上传前重新核对文件摘要。已经进入 `unknown` 或 `verifying` 的远端操作仍按原流程核对，不因容量变化重传。

## 工作台接口

- `GET /api/admin/releases/:id/capacity` 返回 `{data:{reports,acknowledged}}`。
- `POST /api/admin/releases/:id/capacity/acknowledge` 接收 `{operationId,fingerprints}`，确认当前全部尚未确认的风险；同一账号、操作编号和内容幂等。
- 两个接口均要求 `content.publish`；确认另复核该发布的授权与撤回状态，沿用工作台登录和 CSRF 检查。
- 硬限制无法确认放行。将对应素材转存到对象存储、更新草稿引用并重新发布；旧修订与旧产物保持原样。

持久记录位于 `deployment_preflights`、`release_capacity_state`、`release_capacity_acknowledgements`、`release_capacity_operations`。目标与额度快照保留在技术记录中，云密钥不进入这些记录。

## 媒体交付

可信发布器生成 Cloudflare `_headers` 与 EdgeOne `edgeone.json`，两者纳入冻结清单与实际上传路径。主题产物不能占用 `_media`、`_headers` 或 `edgeone.json`。配置按后缀分组，设置已检查媒体的 MIME、`nosniff`、不可变缓存；PDF 强制下载为 ASCII 文件名 `document.pdf`，并附带限制性的 CSP。

[Cloudflare 响应头规则](https://developers.cloudflare.com/pages/configuration/headers/)上限为 100 条、单行 2,000 字符；[EdgeOne 配置规则](https://cloud.tencent.com/document/product/1552/127389)限制 header 数量与长度。本轮生成的配置保持在这些限制内。只有线上响应验收才能证明目标平台应用了配置。

私有整站预览每次请求先核对会话，再从产物目录流式读取。图片、PDF、音视频使用对应 MIME；支持 HEAD 和单段 Range，包括后缀范围；无效或越界范围返回 416。预览始终使用 `no-store, private`，撤回、会话过期或预览失效后，媒体请求也立即失去访问。

## 2026-09-06 测试项目交付观察

同一合成 MP4 在 EdgeOne 返回 `206`、正确的 `Content-Range` 和所请求的 32 字节；Cloudflare Pages 返回 `200` 与完整文件。在有无 `Cache-Control`、明确 `Accept-Encoding: identity` 的请求中结果一致。Cloudflare 原生视频可以加载播放，但不能据此认定按需分段读取已通过；此边界已进入发布前风险确认，不自动改用其他存储或新增边缘函数。

Cloudflare HEAD 响应省略 `Content-Length`，仍返回 `200` 与空响应体；EdgeOne 同包 HEAD 提供正确长度。[RFC 9110 第 8.6 节](https://www.rfc-editor.org/rfc/rfc9110.html#section-8.6)允许 HEAD 省略该字段；若提供则必须与对应 GET 的字节长度一致。验收分别记录缺失与实际值，不补写可能破坏 Range 响应的固定长度头。

Cloudflare 将 `_headers` 中的重复路径视作同一配置项；生成器先合并同路径的 MIME、PDF 下载和 CSP，再输出唯一规则，避免后写的 MIME 块覆盖下载策略。测试项目与请求证据留在本地验收记录中，不是生产域切换记录。
