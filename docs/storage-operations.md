# 存储配置与恢复

面向站点所有者及运维人员。接口与任务绑定约定见 [多存储实施契约](multi-storage-implementation-contract.md)。后台的“存储位置”管理权限属于 owner/admin，修改、设默认和连接检查需要近期登录方式验证；普通成员只能选择允许自己角色和素材类型的位置。

## 配置存储位置

| 类型     | 连接配置                                                                                        | 使用前检查                                                                                          |
| -------- | ----------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------- |
| OSS      | bucket、HTTPS endpoint、独立公开媒体 URL、对象前缀；兼容历史无协议 endpoint，网络请求统一 HTTPS | 可读桶版本状态，从未开启版本控制（已暂停也拒绝）；写入后核对最终公开响应                            |
| COS      | bucket 含 APPID 后缀、region（如 `ap-shanghai`）、HTTPS endpoint、公开媒体 URL、前缀            | 使用独立媒体凭据；允许读取桶版本状态，从未开启版本控制（已暂停也拒绝）；不复用 EdgeOne 部署临时凭据 |
| S3       | bucket、region、HTTPS endpoint、公开媒体 URL、前缀，按服务端要求选择 `forcePathStyle`           | 先执行写入测试，确认签名、分片、条件拒绝覆盖、元数据、完整 SHA-256 与公开交付                       |
| 本地随站 | 不需要远端连接或云凭据                                                                          | 公开版本保存后随引用它的站点版本发布；显示“已保存，待随站发布”                                      |

默认位置只决定后续上传。上传和版本固定到策略 ID、修订、驱动与地址身份；修改 bucket、endpoint、prefix 或公开 URL 不会改写旧文章或在途任务。后续派生版本沿用原绑定，跨位置移动使用显式转存并产生新版本地址。旧 OSS 绑定固定为 `legacy-oss` 的修订 1，不随默认位置改变。

OSS/COS 的版本状态查询用于确认厂商防覆盖头的适用条件。不要为了通过检查自动修改桶版本控制、ACL、CORS、防盗链、CDN 或生命周期。已开启或已暂停版本控制均不满足当前驱动前提，详见 [OSS 版本控制限制](https://www.alibabacloud.com/help/en/oss/user-guide/overview-78/)。当前驱动使用不覆盖对象的条件创建；检查失败时停止上传并由管理员处理配置。

## 凭据与独立挂载

凭据只由核心进程读取。推荐使用服务端环境引用：在服务端秘密配置中设置 `SEDGE_STORAGE_CREDENTIALS_<NAME>`，值为 JSON 对象 `{ "accessKeyId": "...", "secretAccessKey": "...", "sessionToken": "..." }`，可省略 `sessionToken`；策略中填写 `env:<NAME>`。`NAME` 只接受大写字母、数字和下划线，必须以字母开头。避免在终端命令参数、日志或 Git 中写入实际值。

历史 `env:legacy-oss` 读取 `OSS_ACCESS_KEY_ID`、`OSS_ACCESS_KEY_SECRET` 和可选 `OSS_STS_TOKEN`。历史地址由首次初始化写入不可变修订；改变环境地址不会自动迁移已绑定素材。

后台录入凭据要求有效的 `SEDGE_SECURITY_KEYRING_FILE`。凭据使用现有 keyring 的 AES-256-GCM、独立 `storage` 用途及独立引用作为认证数据，保存到 `SEDGE_STORAGE_SECRETS_FILE`。SQL 仅保存不透明引用和能力校验指纹，不保存 AK、secret 或 session token；API 不回传凭据。没有 keyring 时仍可使用已配置环境引用，不能把后台输入退回明文保存。

已有账号安全 keyring 时复用原文件，不重新生成或覆盖。新安装可在宿主机先创建独立文件（以下命令使用 `wx`，目标已存在时会停止）：

```sh
node --input-type=module -e 'import {mkdirSync,writeFileSync} from "node:fs"; import {randomBytes} from "node:crypto"; mkdirSync(".local/keys",{recursive:true,mode:0o700}); writeFileSync(".local/keys/security-keyring.json",JSON.stringify({active:"initial",keys:{initial:randomBytes(32).toString("base64")}}),{mode:0o600,flag:"wx"})'
```

本地核心通过 `SEDGE_SECURITY_KEYRING_FILE` 指向该文件。Compose 部署可使用受保护的 override 文件补充只读秘密挂载，并与原 Compose 一起启动：

```yaml
services:
  core:
    environment:
      SEDGE_SECURITY_KEYRING_FILE: /run/secrets/security_keyring
    secrets:
      - security_keyring
secrets:
  security_keyring:
    file: .local/keys/security-keyring.json
```

当前 [Compose](../compose.yaml) 使用独立 `storage_credentials` 卷挂载 `/storage-secrets`，并把文件设置为 `/storage-secrets/credentials.json`。该目录由核心的 `node` 用户写入；秘密文件以 0600 权限原子替换并刷盘。不要把该卷合并进 `/data` 或素材目录。非 Compose 默认文件位于数据库目录的上级 `keys/storage-secrets.json`，同样不能位于数据或素材备份范围内。

并发凭据更新通过短期锁文件保护；进程异常退出后若遗留 `.lock`，先确认没有存活写入进程，再由运维移除该文件。不要删除凭据正文或 keyring 来解决锁冲突。凭据轮换会生成新引用；云端废止旧密钥前，应先核对仍绑定旧修订的任务。

## 写入测试与公开交付

只读检查不创建对象。写入测试在当前前缀下预留唯一探针路径，保存操作号与对象归属，执行分片上传、元数据及完整字节摘要核对，随后检查公开 URL。S3 还会对同一个本次探针执行第二次条件写入，要求服务端明确以条件冲突拒绝覆盖，并再次核对原始字节。普通素材不会执行这种能力探测。

S3 能力回执绑定策略修订、地址身份和当前服务端凭据指纹；配置或凭据改变后，普通上传选择及任务的异步鉴权都会重新要求写入测试。厂商不支持所需条件写入时不开放此路径。AWS SDK 使用 `WHEN_REQUIRED` 校验配置作为固定兼容协议设置，应用另外执行完整 SHA-256 校验；不会在遇错后动态关闭校验或把 ETag 当内容摘要。

公开交付检查使用独立公开 URL，拒绝重定向并把经过校验的 DNS 结果用于实际 TLS 连接。检查 MIME、长度、`X-Content-Type-Options: nosniff`；PDF 需要 `Content-Disposition: attachment`；音视频还需正确响应 `Range: bytes=0-0`。对象写入头并不证明 CDN 已返回相同头。源站上传成功而公开 URL 返回 404、错误类型或错误响应头时，附件任务与写入测试不会被当作交付完成；图片任务沿用原有源站校验，公开域仍需通过写入测试及实际显示检查。

自托管 S3 内部 endpoint 默认被拒绝。确有需要时，只在服务端 `SEDGE_STORAGE_PRIVATE_CIDRS` 中填写精确授权网络（逗号分隔），保留 HTTPS 证书校验。该设置仅适用于 S3 API，不允许公开媒体 URL 指向内网；云元数据及链路本地地址仍拒绝。不要配置全网放行或通过代理绕过地址检查。

探针只按本次对象归属及完整摘要清理，并清理已记录的分片会话。清理暂未完成时响应带 `retrySameOperation: true`，后台保留同一个操作号供继续核对；不要通过不断创建新测试代替旧探针清理。若上游在创建分片会话后丢失了响应、未能返回 uploadId，服务端不能从本地记录确认该未知会话；按数据库保存的唯一对象键在云端核对，不把未知结果称为清理完成。

## 备份恢复

完整应用备份包含策略描述、不可变修订、素材绑定及受保护的本地文件，不含存储凭据文件和 keyring。秘密卷和 keyring 必须通过独立受控流程管理，不能与可下载的应用备份一同分发。

恢复后会停止未完成素材任务，禁用 OSS/COS/S3 写入策略，删除 S3 能力回执；经逐文件校验恢复的本地随站策略保留状态。未完成探针保留对象键、归属和分片记录，标为待核对，不能仅因数据库恢复而宣称云端对象已经清理。已发布旧 URL 和本地恢复文件不因此改写。

恢复步骤：

1. 恢复应用数据库和匹配的素材文件，完成现有登录方式恢复检查。
2. 单独恢复或重新配置环境引用、凭据文件与对应 keyring。若旧引用无法恢复，重新录入凭据生成修订；旧探针仍按其冻结位置及归属通过云端工具核对，不能擅自用新位置替代清理。
3. 核对 bucket、endpoint、region、prefix 与公开媒体 URL，再明确启用对应外部策略；执行只读和唯一写入测试。S3 必须取得新能力回执。
4. 对已取消任务重新上传或创建新版本；处理待核对探针及分片。不自动恢复任何未知远端写入。

## 本轮验证记录

`tests/storage-policies.test.ts` 覆盖固定绑定、角色/类型/禁用、加密文件与环境引用、幂等修订、SSRF、断点恢复、未知完成核对、S3 实际 SDK 的本地 TLS 协议和条件头、凭据变更使能力回执失效、API 的近期验证门槛。原素材回归同时保留。

2026-09-06 的隔离 OSS 新 adapter 唯一合成对象测试通过了桶只读状态、分片写入、归属与完整摘要、防覆盖拒绝、冲突后摘要、归属清理、源站 404 和已记录分片清理。公共 `https://img.kai233.top` 对新探针 HEAD 返回 404，公开交付检查失败；新旧代码均以同一公开 baseURL、`sorkai` 前缀和对象键拼接，未修改域名、桶或 CDN 配置。脱敏诊断保存在本机被忽略的 `.local/storage-e2e/latest-oss-proof.json`，不把源站删除当成 CDN 缓存已清空。

COS 与实际 AWS/S3 媒体桶凭据尚未提供；本地 SDK 协议测试不替代其云端验收。官方条件写入规则见 [AWS S3 条件写入](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-writes.html) 与 [COS Complete Multipart Upload](https://cloud.tencent.com/document/product/436/7742)。
