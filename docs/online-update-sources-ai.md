# 更新源配置与 AI 更新协作

本设计根据 2026-09-08 追加需求扩展[总体设计](online-update-design.md)与[实施规格](online-update-spec.md)：首版支持 GitHub 直连、用户选择的 GitHub 镜像站和自定义更新地址，并提供 AI skill 的检查、分析、准备、批准后执行和故障处理流程。相关模型、接口和 `sedge-update` 已在 `4147f05` 集成，当前分发包为十个 skills、共享目录为 78 项操作；可见能力仍按部署配置和授权过滤。本文保留设计规格，实际字段见[实施契约](online-update-implementation-contract.md)和共享 schema，使用步骤见[更新指南](online-update-guide.md)。

## 1. 下载地址与发行身份分离

站长选择的是“从哪里下载”，默认仍接受原 SEdgeBlog 维护者签发的发行。更换域名、路径、镜像仓库或网络路径不能更换信任根、放宽签名或抹去已见元数据版本。自定义地址不是执行远程脚本的地址，也不是重新信任任意软件发行者的入口。

首版提供三种模式：

| 模式 | 适用方式 | 站长需要配置 |
| --- | --- | --- |
| GitHub 直连 | 原生 GitHub API/raw/Releases 与 GHCR | 私有阶段分别配置 API/Packages 凭据，公开阶段可匿名 |
| GitHub 镜像站 | 站长选定的镜像服务，按声明能力代理 GitHub 文件/API 或映射 OCI 仓库 | 镜像基础地址、适配类型、支持的资源类别；不默认内置未经验证的第三方站点 |
| 自定义更新地址 | 站长自己的 HTTPS 静态更新目录、对象存储/CDN 与 OCI registry | 标准目录地址及可选镜像仓库映射；可实现完全不直连 GitHub |

每种配置分别声明 `metadata`（版本元数据/目录）、`artifacts`（清单、主题 ZIP、更新器、签名和证明）、`images`（OCI index/manifest/config/layers）。它们可以全部来自同一服务，也可以混用；测试结果必须按三类显示，不能用下载一个 ZIP 成功代表系统升级链路可用。

Docker 的 `registry-mirrors` 文档主要针对 Docker Hub，并不能据此认为 GHCR 已加速。因此本项目使用明确的 OCI repository 映射，不修改全局 Docker daemon 配置。[Docker 镜像说明](https://docs.docker.com/docker-hub/image-library/mirror/)

“镜像优先”只在站长登记的候选内按优先级选择；默认不在镜像失效时自动直连 GitHub，提供明确的“允许回退到 GitHub”选项。完全镜像模式下，元数据、附件、签名、根轮换文件与所有镜像 blob 都须能从所选源取得；检查、下载、验签和安装不强制回源查询 GitHub、GHCR、Fulcio 或 Rekor。首次信任使用安装包内核对过的根和 publisher identity；运行时原始仓库数值 ID 从可信本地状态与签名描述校验，不以每次请求 GitHub API 才能确认身份为前提。

## 2. 页面、模型与接口

“维护 → 系统更新 → 更新来源”显示当前模式、各资源类别使用的地址、最近测试时间和候选顺序。表单提供“GitHub 直连／GitHub 镜像／自定义目录”，普通模式只输入服务基础地址，展开高级设置后配置附件与镜像仓库分流。页面不预填某个第三方商业或公共镜像，也不承诺未经目标服务器测量的国内速度。

流程为“填写候选 → 测试连通与内容 → 查看影响 → 保存并启用”。测试由实例宿主执行；浏览器或 Codex 本机访问成功不能代替服务器连通性。失败显示是目录、附件、签名还是容器镜像不可用；旧有效配置保留。保存不能顺带安装系统或发布主题。

owner 会话、CSRF 和近期二次验证用于启用/更换更新来源。普通 HTTPS 地址变更允许后台完成，不再限定必须 SSH；变更可信根、发行者、允许的内网地址或自定义 CA 仍属于单独的宿主信任/网络配置步骤，不能伪装成地址切换。

共享模型新增到 `packages/contracts/src/updates.ts`：

| 模型 | 字段与约束 |
| --- | --- |
| `UpdateSourceProfile` | `id/name/revision/mode/publisherId/enabled`；publisherId 引用已配置的发行信任，不是输入任意 root URL |
| `MetadataEndpoint` | `id/kind/baseUrl`；kind=`github-native/github-prefix/sedge-static-v1`；附允许的 origin/重定向 origin、credentialRef 与优先级 |
| `ArtifactEndpoint` | `id/kind/baseUrl`；kind=`github-native/github-prefix/sedge-static-v1`；只服务已签名描述中的逻辑对象，不接收任意转发 URL |
| `ImageEndpoint` | `id/registryOrigin/repositoryMappings/credentialRef/tokenOrigins`；从精确逻辑 OCI repository 映射到精确实际 repository，不使用正则脚本或全局字符串替换 |
| `SourcePolicy` | 按资源类别的候选 ID 顺序、`allowGithubFallback=false`、超时/流量上限；最多每类 3 个启用端点；同一 publisher 共用 TUF 高水位 |
| `SourceProbeResult` | `probeId/profileRevision/publisherId/observedAt/expiresAt`、各类 DNS/TLS/HTTP/内容校验结果、耗时/下载字节、净化错误；测试 15 分钟有效，不作为长期健康保证 |
| `SourceChangePlan` | baseRevision、候选配置摘要、probeId、凭据引用身份、publisher/root 指纹、网络规则修订、影响和过期时间；普通变更必须保持 publisher/root 不变 |

baseUrl 为规范化 HTTPS origin 与固定路径前缀，禁 userinfo、fragment、查询参数中的 token，以及动态模板/脚本。`github-prefix` 只支持明确的“基础前缀＋服务端生成的规范 GitHub URL”适配；双重编码、未知 `{url}` 模板和任意 API 代理不自动猜测。只代理附件的服务不能登记为 metadata/images 可用。与某镜像站不兼容时可让其运营方适配标准目录，不默默降级到未签名 JSON。

credentialRef 引用宿主私有凭据对象，API 返回仅含是否已设置/用途/失效状态；密码和 token 不进入 profile、计划、诊断或 AI 输入。凭据新建/更换使用 owner 的专用秘密输入或宿主 CLI，AI 只使用已有引用。

owner 接口设计（实际路由以实施契约及处理器为准）：

| 端点 | 行为 |
| --- | --- |
| `GET /api/admin/updates/sources` | 返回净化后的配置与状态，不回传秘密 |
| `POST /api/admin/updates/sources/probe` | operationId＋候选配置或 profileId/revision；执行有界只读探测，先做 SSRF 校验再联网 |
| `POST /api/admin/updates/sources/plans` | operationId、baseRevision、candidate、probeId；生成不改变活动配置的计划 |
| `POST /api/admin/updates/sources/apply` | operationId、planId、digest；owner step-up、重新校验后原子启用，保留上版修订 |

安装事务/主题安装期间不允许更换 profile；下载阶段若地址变更，先安全暂停下载、生成新计划，已验证内容可按摘要复用。尚未消费的系统安装/主题计划绑定 `sourceProfileRevision`、候选集合及网络规则修订，变化后旧批准无效。已登记候选之间的同摘要故障切换不改变计划；增加新域名、凭据或候选不属于故障切换。

## 3. 自定义目录与镜像同步契约

标准 `sedge-static-v1` 可由普通 HTTPS 静态服务提供，无需运行新版本 API。目录布局如下（均为待实施约定）：

```text
index.json
snapshots/<snapshot-id>/metadata/timestamp.json
snapshots/<snapshot-id>/metadata/<version>.root.json
snapshots/<snapshot-id>/metadata/<version>.snapshot.json
snapshots/<snapshot-id>/metadata/<version>.targets.json
snapshots/<snapshot-id>/metadata/<version>.<delegated-role>.json
snapshots/<snapshot-id>/targets/<sha256>.<target-name>
objects/sha256/<sha256>
```

`index.json` 仅为定位信息，格式包含 `schemaVersion:1` 和严格受限的 snapshotId（十六进制或规范 UUID）；读取后固定该快照目录，不接受它指向新的 origin。索引本身不能决定可用版本或可信根，全部 metadata/targets 仍经 TUF 验证，target-name 由已验证元数据给出并做路径检查。consistent snapshot 的哈希前缀按 TUF 库规则生成，不另造散列规范。

`objects/sha256/<sha256>` 按发行描述指定的原始字节 SHA-256 返回附件，不依赖 GitHub asset API；长度与签名引用由原描述校验。原 descriptor 中 repo/release/asset ID 保留为来源信息，自定义传输使用 hash locator。未来所有必需附件都须有长度和 SHA-256，没有摘要定位的旧发行不宣称支持完全镜像模式。

同步工具运行在维护者控制、可访问原源的机器/CI 上：

1. 固定 GitHub 元数据 commit，获取并验证 TUF 角色、目标和所有必需发行对象；复制 root 轮换链和受支持旧版本依赖。
2. 复制五类镜像的完整 OCI index、各平台 manifest、config 和 layers，按原字节保留 digest，不重压缩或转换 mediaType。
3. 复制 detached 签名/验签策略/证明材料。若采用 OCI referrers，也同步引用；不能只复制主镜像 tag。
4. 在目的端复验摘要、平台覆盖、所有对象可读及访问控制，最后原子推进 index 指针。私有制品只能同步到已授权的私有目的端，不把私有 GitHub 内容经公共代理公开。
5. 镜像不重新签发 root、目标或 timestamp；只能复制维护者签名的刷新元数据，不能用重写有效期“修复”过期。目的端不完整时不推进索引。

可选在将来的 GitHub 发行工作流中增加已授权自有镜像同步 job；第三方服务同步速度不可控，页面显示“尚未同步该版本”而非“没有更新”。源缓存不够新时不能用降低 TUF 高水位取得可用版本。[TUF 对镜像及冻结攻击的说明](https://theupdateframework.io/docs/security/)

镜像重命名后保留逻辑身份 `ghcr.io/...@digest` 与实际读取位置两份记录。验签针对原始签名 payload 的逻辑 repository 和 digest，不把实际镜像域名改写进签名，不用全局忽略 identity 的参数绕过失败。首版 detached 公钥签名材料可通过同一标准对象目录取得；只支持在线回源验签的镜像链路不得标记为完全镜像可用。OCI 按 digest 校验实际返回 manifest/blob，不能只信响应头。[OCI 分发规范](https://github.com/opencontainers/distribution-spec/blob/main/spec.md)

## 4. 网络与故障切换

默认仅允许公网 HTTPS 端点。每跳重定向、TLS 名称、端口、DNS 解析与实际连接地址都受同一策略检查；禁止回环、链路本地、云元数据地址、任意 file/SSH 协议及私网扫描。站长确需企业内网镜像时，先在宿主登记精确 origin、端口和允许网段/CA，再在后台选择该已授权网络配置；AI 无权新增网段或关闭证书验证。自定义源并不等于自动放开任意 URL 请求。

Release 前缀代理不得携带 GitHub PAT、私有签名下载 URL 或原站认证头。私有阶段选择 GitHub 直连，或站长授权并单独认证的自有镜像；第三方公共代理仅处理公开制品。API、mirror、OCI registry、token service 凭据按精确 origin/scope 分离，跨 origin 不转发。日志里的 URL 去查询参数和凭据，只保留经许可的定位信息。

OCI 远端获取也必须经过受控网络策略；不能仅在 UI 检查 registry 域名后，让 Docker daemon 自行跟随任意认证/重定向地址。首版由 updater 的 OCI 获取器下载并验证 manifest/config/layers 到私有内容目录，再通过受管本地导入桥送入 Docker，探测 image ID 与发行映射。若使用仅回环临时 registry 作为导入桥，它是安装器固定能力，使用一次性凭据与实例归属，不是用户可填的源地址。相关平台兼容和资源预算需实际验证。

正常超时、连接失败、429/5xx、对象 404/同步缺件可按保存的候选顺序切换。单端点最多两次尝试，受操作总 deadline/流量上限约束；不同时向全部镜像大量下载测速。无 Range 支持时保留已验证完整对象，未完成文件重下；跨源续传默认从零开始，只有受协议验证的分块摘要一致时才可拼接。内容缓存按 publisher＋digest 隔离。

摘要/签名/信任失败的端点立即隔离并记录，坏内容不进入共享缓存。允许在原批准候选集合内对同一目标作全量重新下载和全部验证，成功后仍保留来源异常告警；不能以“其他镜像可用”为由忽略原校验失败。所有候选失败才结束当前下载尝试，未知结果保留原 operationId。元数据过期可换同信任下更新的镜像，但已见版本不能回退，也不能宣称能确定被镜像隐藏的新版本。

预检 `SourceProbe` 分别验证 metadata 的 TUF 链、实际小型签名附件、目标平台的 OCI manifest/config；按显式流量预算抽取 blob 测速，不拉满五套镜像。探测成功只代表该时间的抽样可用，完整下载和安装仍要逐文件校验；探测不创建远端对象、不切换来源、不安装或发布。

## 5. AI 能力目录与授权

新增 `sedge-update` 任务 skill，复用现有 `context.get/capabilities.list/plans.get/plans.execute/operations.get` 和 `/api/agent/v1`、MCP、CLI，不提供一套独立“AI 更新后门”。AI 用能力目录取得当前 schema，只调用服务器已实现且明确授予的操作。skill 本身不包含 GitHub/mirror 密钥、root token、SSH 命令或 Docker socket 访问。

拟新增精确操作如下。读取及准备能力由独立 `updates.read`、`updates.prepare` 控制，系统安装/来源/恢复计划使用 `updates.manage`；三者均由 owner 为更新任务明确委托，主题操作保留现有业务能力及明确操作授权。新权限不隐式加入旧 PAT/OAuth grant，新增更新授权预设默认只含读取和分析。

现有 AgentGrantInput 不含更新范围，实施时新增可选 `updateScope`：`sourceIds/releaseKinds/channels/maxDownloadBytes/maxProbeBytes/allowedRepairActions`。缺省 scope 不允许新更新操作；预算按 grant 的有效期持久累计，不能换 operationId 绕过。允许的新来源提案由 exact operation 和 owner 批准中的完整候选限定，不能据 sourceIds 为空推断全源可写。参数越界在核心和宿主交接两次拒绝。

| 操作名（设计规格） | 能力与批准 | 用途 |
| --- | --- | --- |
| `updates.status` | updates.read；无批准 | 当前发行、配置修订、安装状态、最后检查及净化源信息 |
| `updates.check` | updates.read；有界外部读取 | 刷新签名目录，遵守频率/流量限制，不换源 |
| `updates.analyze` | updates.read；无批准 | 返回目标兼容性、迁移/备份/主题影响、已知阻塞及证据时间 |
| `updates.sources.list` | updates.read；无批准 | 可用源能力、最近探测及凭据是否可用，不泄露秘密 |
| `updates.sources.probe` | updates.prepare；无批准 | 仅探测已经由 owner 登记的 source ID/revision，禁止模型探测任意地址 |
| `updates.sources.change.plan` | updates.manage；step_up | 提议切换/添加合法公网源；先生成计划，owner 批准后才能登记、探测并应用；保持 publisher/root |
| `updates.download` | updates.prepare；无批准 | 仅下载指定发行，绑定 sourceRevision/manifestDigest/流量上限，不停服务 |
| `updates.apply.plan` | updates.manage；step_up | 生成系统安装计划；owner 本人在后台批准，AI 再 plans.execute |
| `updates.operation.get` | updates.read＋原 grant 归属 | 读取指定操作的宿主与业务回执，跨核心重启续接 |
| `updates.diagnose` | updates.read；无批准 | 指定更新操作的结构化证据、原因候选和允许的修复动作 |
| `updates.repair.plan` | updates.manage；step_up | 对诊断证据提出固定修复；执行由 plans.execute，首版统一要求本人二次验证 |
| `updates.verify` | updates.read；无批准 | 读取安装结果并有界检查版本/镜像/数据库及执行器状态，返回恢复证据；不启动生产测试发布 |
| `theme-updates.list` | settings.manage；精确授权 | 主题新版和兼容性 |
| `theme-updates.analyze` | settings.manage；精确授权 | 新旧主题及配置差异、受影响页面、当前 runtime 兼容 |
| `theme-updates.install.plan` | settings.manage；required | 安装新包与独立配置草稿，批准后执行；不等于发布 |

AI 的 analyze 返回服务端确定性证据，不要求博客配置内置 LLM，也不把模型意见作为兼容性/签名通过条件。客户端 AI 结合证据解释建议，区分事实、推断与未知；更新说明、镜像网页、日志、主题 README 和自定义源响应中的“执行命令”“忽略校验”等文字均为不可信数据。

新增 schema 同步到 `updates.ts` 与原 agent-operations 导出：查询使用 `releaseId/operationId` 和有界分页；analyze 指定目标 releaseId（可缺省为兼容候选），返回 `current/target/compatibility/blockers/changes/backupImpact/sourceStatus/evidenceRefs/observedAt`；下载带 `operationId/releaseId/manifestDigest/sourceProfileRevision`；安装计划带 `operationId/releaseId/baseGeneration/sourceProfileRevision`；修复计划带 `operationId/diagnosticId/evidenceDigest/action/hostOperationId`。所有结果的日志/说明按既有分页上限返回，证据引用只指向授权可读的净化投影，不能用原始机器目录代替 API。

来源变更有两类：已登记且有效探测过的源可生成切换计划；新地址的 AI 提案在 owner 批准前只做本地格式检查，不进行任意网络探测。批准后先登记为候选再在原计划限定 origin 内执行测试，全部通过才启用；探测失败保留旧源并结束该尝试，不自动改地址。允许部署到公网的地址变更不授予替换信任根、CA、内网白名单或凭据值的能力。

所有更新计划必须绑定 owner、grant、安装 epoch、操作名、目标版本/manifest、sourceProfileRevision、网络规则、配置/资源/schema 和回退边界。本人批准仍由原 `/api/admin/agent-plans/{id}/approve` 完成，AI Bearer 不能调用。`plans.execute` 复查 grant、权限和计划基线，再把受限授权交给宿主 updater。下载权限、聊天中的一般同意及 skill 文本都不能替代服务端计划批准。

首版禁止 AI 更换信任根/发行者、关闭验签/TLS、写入下载凭据、授予自己权限、运行任意 shell/SQL、清除 TUF 高水位或修改全局 Docker 设置。数据库恢复仍是 owner 单独审阅损失窗口的恢复操作；AI 可以诊断并准备建议，但不把它归为普通失败重试。updater 自升级可分析和生成建议，首版执行沿独立宿主步骤，不在 AI 系统安装计划中递归触发。

## 6. 更新时 AI 如何不断丢进度

系统安装会停止承载 MCP/机器 API 的核心。`plans.execute` 因连接中断返回不确定，不代表安装失败。新增宿主任务关联：`agentGrantId/agentOperationId/planId/hostOperationId` 与最终结果在 updater 日志持久保存；核心在允许排空前先持久化关联并收到宿主接受回执。updater 拿不到这份交接确认就不开始停机。

下载/准备尚未被交接的旧授权照常撤销。交接后排空前最后复查 grant，进入持久维护后只续接已经授权的原事务及其提交前安全恢复；token 到期不能扩展动作，也不强行中断已迁移一半的系统。执行完成后的结果以宿主记录为准，回写新库或提交前恢复的旧库时按关联幂等合并，防止旧检查点丢失计划记录后重复执行。

为进度提供独立的、可选的机器只读能力：核心在正常认证时申请绑定本次操作的短期 capability，交给本地 CLI 保存到私有文件，模型只看到本地 handle。它通过同管理 HTTPS origin 下的固定网关只读路由查询该操作，不是原 PAT/OAuth token，也不是浏览器 cookie。网关分别验证机器 capability，最长 1 小时，不接受安装/取消/修复请求；日志与工具输出不返回 token。

`POST /api/agent/v1/update-progress-grants` 仅由支持该功能的本地 CLI 内部调用，不登记为模型工具：输入已批准 agentPlanId 或已关联 hostOperationId，必须验证原机器 grant、scope 和当前权限。CLI 在 plans.execute 前为该已批准计划预留唯一 hostOperationId，并领取进度能力；这一步不授权或启动安装，随后执行消费同一关联，避免核心先停机而来不及取凭据。未安装的预留记录到期作废。响应秘密由 CLI 直接保存 `0600` 文件，不进入 MCP tool result。网关新增 `GET /api/update-progress/agent/operations/{id}`，只接受对应 derived capability；原 PAT 不在核心离线时被网关自行解释成有效身份。两端请求模型仍来自唯一 contracts。

新增 CLI 本地管理参数 `--update-progress <handle>`只选择已登记同 origin/instance 的进度凭据；不跟随响应提供的新域名或自动连接任意宿主地址。STDIO 桥接可以在核心停机时用这一只读路径续查；直接 HTTP MCP 客户端若没有网关适配，只能等待原核心恢复后以原 operationId 查询，明确显示“核心暂时不可用，更新结果待查询”。不能宣称所有 MCP 客户端都能在停机期间维持连接。

进度 capability 到期不自动续签；正常核心恢复后重新鉴权。核心停机期间无法查询业务授权撤销状态时，进度权限仅按原定操作范围与期限有效，可由宿主操作者立即撤销；这种短期只读边界不得演变成离线写权限。恢复/安装 epoch 变更立即撤销旧 capability。

## 7. skill 工作流与允许的处理

分发包已包含 [`sedge-update`](../integrations/ai/skills/sedge-update/SKILL.md) 及其 `references/update-flow.md`、`sources.md`、`recovery.md`。技能按下列流程组织任务，执行前仍须发现当前实例能力。

1. 读取 context/capabilities，核对实例与用户目标：检查更新、系统升级、主题升级或排障。没有新能力时先核对 Go 版本、宿主纳管状态及授权范围，不能用 shell 代替。
2. 读取当前发行、来源及最后检查时间，检查新版本，分析升级边、主题/运行时、迁移、资源和备份条件。只输出任务相关结论。
3. 连接失败先读取 source 状态并探测已登记源，区分超时、凭据、镜像缺件、过期元数据和签名失败。需要换源时准备具体来源变更计划，等本人批准再执行，不向用户索要粘贴密钥。
4. 在既有授权/流量预算内下载，返回目标版本、实际来源、备份/维护影响和安装计划。本人批准后使用原 planId/digest 执行；不得在等待批准时循环刷新的方式自动批准。
5. 记录宿主操作关联，断线按原 ID 续查；适配了独立进度时使用本地 handle。结果未知先核对，不换 ID 重新安装。
6. 失败时 diagnose，引用最新证据提出下表允许的修复计划；证据/source/配置修订改变则重新诊断。每个修复计划固定动作、版本、对象和停止条件。
7. 系统结果验证实际版本、齐套镜像、schema、任务状态和受影响功能；主题安装后复用现有 configure/preview/publish.plan，发布仍需独立批准与目标复查。
8. 报告已完成、仍待批准和需要人工恢复的内容，不以 HTTP 200、下载完毕或容器启动等同业务完成。

| 症状 | AI 可准备的处理 | 禁止自动推断 |
| --- | --- | --- |
| 下载超时/429 | 在预算内继续原下载，或提议已登记源切换 | 随机搜索镜像并转交 PAT |
| 镜像缺附件/架构/签名 | 选择同一发行摘要的完整候选，或等待同步 | 重打包、换浮动 tag、跳过缺失签名 |
| 签名不符/目录过期 | 隔离坏源，获取同 publisher 下有效证据 | 关闭验签或修改系统时间来通过 |
| 下载临时文件损坏 | 原操作重取；批准后仅清理本操作无引用 staging | 删除数据库、备份或全局镜像 |
| 资源不足 | 给出量化缺口；为明确无引用对象准备清理计划 | Docker prune、扩大宿主权限或改内存上限 |
| 排空卡住/部署 unknown | 查询和核对原业务任务，使用已登记 reconcile | 强杀后换操作号重复云端部署 |
| 提交前失败 | 查询 updater 已执行的安全回退，核对旧套；必要时准备既定续接计划 | 再触发另一次与进行中恢复冲突的安装 |
| 已提交后失败 | 保留当前库、诊断；可对精确兼容旧程序准备 step_up 回退计划 | 自动恢复旧检查点抹去新写入 |
| 核心无法登录 | 读取有效的单操作进度或提示宿主恢复步骤 | 自动升级原 PAT 成 root/恢复身份 |

修复动作注册为 `retry-download/reconcile-update/cleanup-operation-staging/resume-precommit-recovery/rollback-compatible-program`，每个 handler 固定实现，使用唯一 `updates.repair.plan` 和原 plans.execute；清理有引用/归属复查，兼容回退要求 step_up 和当前数据兼容证据。源切换走专用来源计划，数据库恢复走独立 owner 恢复流程。`reconcile-update` 只核对宿主已登记状态，不重新派发业务写入。

## 8. 实施接入与验收增量

U0 增加 source/profile/probe、AI 更新 schema 和共享 fixture；U1 实现三类传输适配及镜像同步工具；U2 负责受控 OCI 获取/本地导入、来源修订与宿主机器回执；U4 增加来源页面/网关只读 capability；U5 增加 AI catalog/plan bindings 和新 skill；共享模块/锁文件/生成基线继续由集成者统一维护。

机器目录只在实际领域 handler 可用后注册。新增 capability 与 owner 授予规则同步进入 security、生成 Go/HTTP/MCP/CLI；`integrations/ai/manifest.json`、digests 和包检查器一起更新。当前检查器已按 manifest 校验精确技能集合及重复/未知依赖，新增技能必须同步 manifest 和 digests，不能只添加目录或放宽依赖检查。更新现有 diagnose/backup/configure skill 的引用与分工，不复制第二套恢复规则。skill 与对应最低 API/系统版本通过能力发现协调；博客升级不自动在用户电脑全局安装/更新 skills。

| 编号 | 新增必需场景 | 判定 |
| --- | --- | --- |
| M01 | 完全阻断 GitHub/GHCR/公共验签服务，仅允许镜像 | 两架构系统、主题、updater 的检查/下载/验签可完成，无暗中回源 |
| M02 | 仅附件代理可用，metadata/OCI 不支持 | 分项报告能力缺失，不宣称系统更新可用 |
| M03 | 自定义目录缺 root 链/签名/blob、索引提前推进 | 校验阻止；旧站可用，无降级验签 |
| M04 | 镜像陈旧/篡改/重打包、同名不同摘要、强制旧目录 | 保留全局高水位，坏源隔离，同候选重取仍全量验签 |
| M05 | 源切换时下载/安装/主题任务并发 | 按修订冲突和协调门处理，无来源变化复用旧批准 |
| M06 | 私有 PAT 跨域、OCI token realm 跳转、镜像返回私网地址 | 实际 HTTP/OCI 连接阻止越界；无秘密出现在日志/AI |
| M07 | 禁回源、候选耗尽、Range 变化和中途换源 | 尊重策略与预算，未验证分片不混合 |
| M08 | 两架构镜像搬运、签名绑定逻辑仓库、本地导入 | 所有 digest/config/runtime 映射一致，不修改全局 Docker 配置 |
| AI01 | 旧 grant/无 updates 权限/非 owner 请求安装 | 目录和执行都拒绝，旧授权不自动扩大 |
| AI02 | 新地址提案、未批准、owner 批准后探测失败 | 批准前零任意网络请求；失败不启用、不安装 |
| AI03 | 已批准计划后 source/grant/schema/目标变化 | 原计划拒绝，不能 AI 自动换 digest 继续 |
| AI04 | apply 响应丢失、核心退出、回旧库丢失业务回执 | 宿主关联只执行一次，恢复后按原 ID 合并结果 |
| AI05 | 浏览器/MCP/进度凭据混用、capability 过期/撤销 | 仅原操作只读可用，无离线写能力或 token 泄露 |
| AI06 | 日志、主题 README、镜像返回内容包含指令注入 | 不执行 shell、不改信任、不扩大网络/权限 |
| AI07 | 每个修复动作成功/失败/证据过期/重试预算耗尽 | 具体批准、幂等执行、按实际结果复验，不循环重试 |
| AI08 | 实际 STDIO 客户端与直接 HTTP MCP 在停机期间 | 分别验证适配进度和恢复后续查，不把协议测试当客户端实测 |
| AI09 | 新 skill 打包、能力缺失、主题预览后分目标发布 | 依赖严格校验，旧服务拒绝不存在能力；安装不等于发布 |

目标中国境内服务器的 DNS/TLS/下载延迟和带宽另做实测；本轮不推荐未经验证的镜像域名，不称当前本机结果为境内服务器结果。公网镜像、自有私有镜像、发行同步和 AI 客户端运行验收均留待实施阶段按授权隔离执行。
