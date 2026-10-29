# 在线更新选型与现有实现依据

核对日期：2026-09-08。设计起点为 `main/9ce1349`。本文记录选择依据；目标流程见[设计](online-update-design.md)，接口、故障恢复和验收见[实施规格](online-update-spec.md)。

用户追加镜像/自定义地址与 AI 协作后，基于 `6886ad6` 扩展[来源与 AI 规格](online-update-sources-ai.md)。GitHub 是发行原源，下载端不再要求直连；镜像传输不能更换签名身份。现有 [AI 实施契约](ai-operations-implementation-contract.md)、[统一操作目录](../packages/contracts/src/agent-operations.ts)和[技能检查器](../integrations/ai/tools/check-bundle.py)支持复用，新更新操作和第十个 skill 后续已在 `4147f05` 实现；本文保留当时调研依据，当前行为见[更新指南](online-update-guide.md)和[实施契约](online-update-implementation-contract.md)。

## 现有代码如何接入

| 入口 | 本轮核对到的行为 | 设计影响 |
| --- | --- | --- |
| [Linux 安装器](../tools/install/install.py) | 固定 core/runner/executor/media/upload 五类本地镜像 ID，生成 Compose、资源与执行器绑定；命令含 install/start/stop/status/apply-resources/enable-service；安装根有独占锁 | 复用配置生成和归属检查，新增升级事务；不能把 apply-resources 当作镜像升级 |
| [console 入口](../apps/core-go/cmd/sedge/console.go)、[安装认证](../apps/core-go/internal/installation/auth.go) | 父进程与子核心同在 sedge 镜像；维护入口可在子核心失败时工作；本机签发短期恢复凭据 | 镜像替换会影响父进程；新增宿主 updater 和独立进度网关，恢复身份不能自动扩大权限 |
| [安装配置契约](../packages/contracts/src/installation.ts)、[配置日志](../apps/core-go/internal/installation/journal.go) | 既有修订和受限配置模型，原子文件及恢复机制 | 扩展唯一契约；宿主更新状态独立于业务数据库 |
| [数据库启动](../apps/core-go/internal/database/store.go)、[Go 迁移](../apps/core-go/internal/database/migrations.go) | Open 会初始化空库、检查基线并执行 Go 迁移 | 必须增加禁止隐式迁移的只检查/启动模式；未知库不变成新安装 |
| [实例 CLI](../apps/core-go/cmd/sedge/instance.go) | 离线操作持有数据库路径关联锁 | 候选数据库改变路径后须新增固定实例写者锁，不能只靠每库锁防止双写 |
| [快照工具](../apps/core-go/internal/operations/files.go)、[完整备份](../apps/core-go/internal/operations/archive.go)、[数据库备份](../apps/core-go/internal/operations/backup.go) | 快照和文件清单已有；备份流程会处理统计快照，恢复还具有授权撤销等业务语义 | 提取不改变业务数据的升级检查点模式；不直接拿普通恢复操作做候选库迁移 |
| [主题契约](../packages/contracts/src/themes.ts)、[包校验](../apps/core-go/internal/themes/packages.go)、[主题服务](../apps/core-go/internal/themes/service.go) | 严格 manifest、三段版本、路径/类型/大小校验、内容摘要和同 ID/版本冲突检查 | 独立在线发行描述，不塞 updateUrl；ZIP 字节摘要与 packageDigest 分开 |
| [主题配置指南](theme-development.md)、[主题发布接口](../apps/core-go/internal/httpapi/themes.go) | 同 theme ID 升级可迁移配置；预览发布创建冻结主题/内容的新构建 | 新增在线获取后复用领域流程；不能把下载、安装或预览称为已上线 |
| [主题快照](../apps/core-go/internal/themes/snapshot.go)、[runtime 绑定](../apps/core-go/internal/executor/runtime_binding.go) | 快照保留旧包及固定 runtime；历史执行器绑定目前主要针对 media | 保留镜像不等于恢复可用，须核对历史各任务 kind 的路由和协议兼容 |
| [当前 CI](../.cnb.yml) | 2026-10-29 起日常验证跑在 CNB，六个流水线与原 GitHub 作业一一覆盖；PR 属不可信事件，令牌只读。GitHub 侧只剩两个手动发行工作流 | 新增独立发行工作流和最小发布权限；提交设计不等于发布更新 |

## 平台与规范核对

| 官方依据 | 已确认事实 | 本项目选用方式 |
| --- | --- | --- |
| [GitHub 不可变 Release](https://docs.github.com/en/code-security/concepts/supply-chain-security/immutable-releases) | 不可变发布锁定 tag 与附件；说明及 latest/prerelease 标记仍可调整 | 草稿集齐附件后发布；渠道和撤销信息放签名目录，不根据页面标签信任版本 |
| [Release assets API](https://docs.github.com/en/rest/releases/assets) | 下载支持 200 或 302；私有资源可用限定 Contents read 的相应 API 凭据，公开资源可匿名 | 固定 asset ID 和摘要，适配直传/重定向；跨主机不泄露授权头 |
| [Contents API](https://docs.github.com/en/rest/repos/contents) | 可按 ref 读取仓库内容，支持私有仓库访问控制 | 元数据分支每次固定 commit 读取；无需依赖私有 Pages |
| [GHCR 使用说明](https://docs.github.com/en/packages/working-with-a-github-packages-registry/working-with-the-container-registry) | 支持 OCI、公开镜像匿名读取；Actions 可用 GITHUB_TOKEN 发布，宿主私有拉取采用适用 Packages 认证 | 系统五类镜像独立包，公开性和权限分别核对；下载账号不授予写/删权限 |
| [包权限与可见性](https://docs.github.com/en/packages/learn-github-packages/configuring-a-packages-access-control-and-visibility) | 支持细粒度权限的包可以单独配置访问与公开性 | 仓库转公开不视作所有包已完成公开，执行无凭据拉取验收 |
| [REST 最佳实践](https://docs.github.com/en/rest/using-the-rest-api/best-practices-for-using-the-rest-api) | 支持 ETag/条件请求；认证条件请求得到 304 时不计主限额；限流需遵守响应头并退避 | 默认每天错峰检查、缓存与有界重试，不宣称匿名 304 必然免费 |
| [GitHub 构建来源证明](https://docs.github.com/en/actions/how-tos/secure-your-work/use-artifact-attestations/use-artifact-attestations)、[attestation 概念](https://docs.github.com/en/actions/concepts/security/artifact-attestations) | 私有仓库的原生证明有套餐条件；公有与私有使用的 Sigstore 实例不同 | 首版固定公钥验签；公开后不静默改信任策略，不以未核实套餐为前置基础 |
| [TUF 元数据](https://theupdateframework.io/docs/metadata/)、[安全模型](https://theupdateframework.io/docs/security/) | root/targets/snapshot/timestamp 分工，版本和有效期用于抵御重放、冻结与不一致 | 首版即使用标准客户端；维护签名元数据刷新任务和本机已见版本 |
| [go-tuf 官方仓库](https://github.com/theupdateframework/go-tuf)、[客户端实现](https://github.com/theupdateframework/go-tuf/blob/master/metadata/updater/updater.go) | v2 提供元数据、委派和客户端更新流程；Updater 实例不支持无同步并发使用 | 每源串行 refresh/互斥访问，采用单根和固定委派；实施时锁定已核对稳定版及 go.sum，补许可 |
| [Cosign 验签](https://docs.sigstore.dev/cosign/verifying/verify/) | 能验镜像和 blob；identity 验证需限定 issuer/identity，固定公钥也可验证 | 私有/公开阶段先统一维护者公钥模式；策略中分离制品签名密钥与 TUF 角色 |
| [Docker 按摘要拉取](https://docs.docker.com/reference/cli/docker/image/pull/) | 镜像可以按 digest 固定读取 | 清单提供每架构 OCI/镜像配置映射，安装后探测实际 executor/runtime 绑定 |
| [SQLite Backup API](https://www.sqlite.org/backup.html) | SQLite 提供一致性备份机制 | 复用仓库已有快照能力；不把活动 WAL 库主文件复制当作完整检查点 |
| [Docker Hub 镜像说明](https://docs.docker.com/docker-hub/image-library/mirror/) | 文档中的 registry-mirrors 针对 Docker Hub，不能直接推导任意 GHCR registry 已加速 | OCI 使用显式映射及受控获取，不修改全局 daemon 配置 |
| [OCI Distribution 规范](https://github.com/opencontainers/distribution-spec/blob/main/spec.md) | index/manifest/blob 按 digest 分发，实际内容及 mediaType 须校验 | 镜像复制保留字节/摘要，签名验证保持逻辑原源身份，物理地址可替换 |

上述事实支持架构选择，不证明本仓库已启用不可变 Release、发行环境、GHCR 权限或签名服务。本轮没有读取账户计费套餐、创建发布、修改可见性或写入平台配置。

## 取舍与后续核对

- 不使用源码现场编译和浮动镜像自动重启：当前存在五类镜像、资源修订、数据库迁移和冻结主题 runtime，需要以发行组合控制。Docker pull/up 只是执行手段，不承担完整事务。
- 原源签名目录放独立 Git 分支，镜像可复制成标准 HTTPS 快照目录，省去新的动态版本服务。需定期刷新 TUF 短期元数据，长期密钥续签要有维护者提醒；镜像不能自行延长签名有效期。所有源都失效时只影响新更新，不影响当前实例运行。
- 使用候选库切换：停写窗口比在线双栈迁移简单，适合 SQLite 单实例；取舍是额外磁盘与维护时长。后台检查点时间、迁移规模应来自真实演练，不给未经测量的秒数承诺。
- 两层身份验证：TUF 决定哪些版本与元数据可接受，Cosign 绑定制品来源。业务批准再决定何时应用。下载可信、用户批准和组件可用性是三个独立检查。
- 第一版只管理本站维护者发行的主题：已有主题允许构建代码，签名不等于代码审查；后续第三方源应使用受限委派，不复制全权更新源。
- 开始实施时重新核对 go-tuf/Cosign 稳定版及安全公告，锁定依赖；本文不宣称已选定并验证某个最新版本。GitHub 功能按实际仓库套餐与权限检测，缺失时停留在制品准备或采用明确的维护者手工晋级，不跳过验签。
- 正式公开仍由所有者执行相应决定：全历史与镜像/附件扫描、总体许可证及第三方许可核对、发行身份和根密钥保管、GHCR 各包公开、无凭据下载验收。设计过程不提前实施这些平台变更。

## 本轮文档检查

执行结果统一写入 [progress.md](../progress.md)，仅包括文档链接、私有路径与 diff 检查；不把历史业务测试或本方案验收矩阵写为本轮运行通过。源码读取时定位了 CI 为 `ci.yml`、备份为 `internal/operations`，后续以本页链接为准。
