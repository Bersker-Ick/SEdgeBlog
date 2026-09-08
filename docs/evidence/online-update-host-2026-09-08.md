# 宿主更新器验证证据（2026-09-08）

本记录供维护者核对 `online-update-spec.md` 的宿主验收项。缓存主体定稿时执行 `go test -race ./internal/updater ./cmd/sedge-updater`，通过，updater 包耗时 8.892s；此前同一轮 `go test -race ./internal/updater ./cmd/sedge-runner ./internal/aiclient` 也全部通过。随后修复独立下载计划与安装计划的缓存衔接，新增完整 Engine API 回归通过，定向 race 耗时 3.302s。源码没有以 `t.Skip` 跳过这些包的测试。安装器 Python 测试 9 项通过。

后续针对 Linux 兼容程序回退失败，补充了实际只读诊断和 SQLite 检查点格式修复；`go test -race ./internal/updater -run TestCheckpoint -count=1` 两项通过，耗时 2.002s，见下文。

主任务完成整套 `verify:go` 后，又发现提交后恢复成功的回执仍可能保留旧错误或缺少结果。最小修复将 succeeded 回执的 Error/RecoveryActions 清空，并合并填写当前 version/generation，保留已有的兼容恢复字段。`TestCommittedRecoverySuccessClearsFailureAndCompletesReceipt` 覆盖原状态为 recovery_required 的 apply/recovery 两种操作；连同持久边界和损坏日志高水位测试，定向 race 通过（8.124s）。这个回执修复没有重新执行整套验收，也没有修改活动实例。

执行环境为 macOS。以下区分真实文件、SQLite、Unix socket、HTTP/stdio 和子进程测试，以及使用替身 Runtime/Feed 的状态机测试。后者不会因使用了磁盘日志或 `-race`，就变成 Linux 宿主的 SIGKILL、重启或业务数据库恢复验收。

## 可重复执行与原始输出

在 `apps/core-go/` 执行：

```sh
go test -race ./internal/updater ./cmd/sedge-updater
go test -race ./cmd/sedge-runner ./internal/aiclient
go test ./internal/runner -run TestStateLockAndForbiddenDockerArguments -count=1
```

在仓库根目录执行：

```sh
python3 -m unittest discover -s tools/install -p 'test_install.py' -v
git diff --check
```

最后一轮 updater 输出保留于 `.local/online-update-host-evidence/go-updater-cache-race.log`，安装器输出保留于 `.local/online-update-host-evidence/install-python.log`。日志不入版本库。缓存增量验证前后，宿主可用磁盘约 5.7–5.8 GiB；没有为这些测试新建大镜像或操作正在验收的实例。

## 规格对应关系

| 规格项 | 本分工已执行的验证 | 结论的边界 |
| --- | --- | --- |
| A02 幂等与并发 | `TestPlanRawDigestAndOperationIdempotency` 检查计划原始摘要、同下载 ID 的原收据、跨类型 ID 冲突及跨 owner 读取拒绝；`TestActionReceiptSurvivesRevisionChange` 检查来源修订改变后仍返回原操作结果。使用实际持久状态文件并运行 race。 | 这是操作状态机与访问检查；没有据此宣称同一 Linux 实例上的多进程并发 apply 事务计数已验证。 |
| A03 进度权限 | `TestIPCNonceAndReadOnlyBoundary` 用签名请求访问实际 HTTP handler，检查只读入口拒绝 apply；`TestProgressSingleUseScopeEpochAndKind` 检查票据单次交换、操作号、epoch、浏览器/机器类型隔离。CLI 进度测试检查重定向与凭据回显拒绝、私有文件模式、过期和跨实例记录拒绝。 | IPC handler、私有文件及 HTTP/stdio 层通过；浏览器登录态和独立 Linux 网关由集成验收记录。 |
| S02 不兼容起点与手改配置 | `Plan`、`DockerRuntime.Baseline/Revalidate/Preflight` 核对 schema、版本跨度、平台、配置修订和 Compose 摘要。安装器测试验证登记根路径/Compose 摘要、资源候选先校验后停止，以及重建失败恢复部署文件。 | 安装器部分为临时文件和命令替身测试；未知 schema、各类手改 Compose 的 Linux 实例矩阵没有在本分工逐项运行。 |
| S03 空间与文件系统故障 | 缓存测试在真实临时目录执行计量、超额拒绝和有引用目录保留；`TestDownloadLocalFailureReceipts` 注入存储/Docker 错误，检查异步持久收据的安全分类。`TestSharedWriterModeSurvivesRestrictiveUmask` 实测 umask、文件模式和符号链接拒绝。 | 错误 sentinel 注入不等于真实 ENOSPC、inode 耗尽、只读盘三项故障注入；集成过程中实际发生的 Docker/宿主磁盘故障另行记录。 |
| S04 最后写入与检查点 | `TestCheckpointPreservesWALAndSource` 用真实 SQLite WAL 写入 `last-write`，执行 SQLite Backup API 后确认其进入检查点；源库再写入 `after`，检查点仍保持原快照。 | 证明本地 SQLite 备份与源库隔离；不替代编辑器、上传、定时任务、评论和机器请求的端到端排空验证。 |
| S05 unknown 与排空失败 | `TestCrashRecoveryEveryDurablePhase/draining` 确认未停止服务的排空中断只恢复旧模式，状态为 blocked，替身 Runtime 没有重启服务。代码保留 unknown/未确认任务屏障。 | 本分工没有对云部署 unknown、上传确认丢失、真实 runner 超时分别执行容器故障注入。 |
| S06 状态边界与重启 | `TestCrashRecoveryEveryDurablePhase` 在 draining、checkpointing、migrating、validating、switching、committed 六个持久边界触发 `ErrSimulatedCrash`，再调用恢复入口。`TestCommittedEnableResumesSameIdentityWithoutOldDatabase` 与 `TestStartupRecoversCommittedEnable` 检查首次接管提交后续接同 instance/epoch/generation/operation ID。runner socket 测试用实际 Unix listener 留下未清理 socket 后重新监听。 | 状态边界使用替身 Runtime；socket 留存通过关闭时禁用 unlink 构造。没有把这些结果记为六个边界的 Linux SIGKILL 或宿主重启。 |
| S07 提交前失败 | 上述状态机测试检查迁移、验证、切换边界中断后选择旧代次。`TestBootstrapRecoveryWaitsForControllerAndBusiness` 启动实际 Unix HTTP/HTTP 测试服务，检查原 controller 就绪后才启动 core，并确认业务 ready。 | bootstrap 的 Docker 命令为日志脚本替身；候选镜像真实失败后的回滚以主任务 Linux 集成证据为准。 |
| S08 提交后保留新库 | committed 边界测试确认保留 candidate，不启动 original；`TestPostCommitCorruptJournalNeverRestoresOldDatabase` 在 committed 高水位后损坏日志，确认不选择旧库；`TestOldRecoveryCannotReplaceLaterGeneration` 拒绝历史恢复覆盖后来代次。 | 这些断言验证恢复选择与高水位保护，没有在新业务库产生真实新写入后再 SIGKILL，因此不能单独作为“所有新写入完整保留”的数据库实测证据。后续真实 30 次确认丢失及 SIGKILL 结果见[集成验收](online-update-2026-09-08.md)。 |
| S09 程序回退与历史恢复 | `TestCompatibleRecoveryKeepsCurrentCheckpointAndOriginalReceipt` 检查兼容回退使用当前检查点、调用方断开后继续、原成功收据不改写。`TestOwnerCanRecoverRevokedMachineOperationWithoutGrantLeak` 检查 owner 恢复旧机器操作的边界；epoch 测试拒绝旧进度凭据。 | 兼容回退测试的检查点与 Runtime 为替身，本分工未执行真实镜像回退；集成者后续已通过实际兼容回退，见[集成验收](online-update-2026-09-08.md)。历史检查点恢复、共享文件冲突、会话撤销和 root 恢复令牌的完整 Linux 流程仍需独立恢复验收。 |
| S10 单一写者 | `TestStateLockAndForbiddenDockerArguments` 实测 runner state 独占锁；共享 writer 文件模式测试确认 gid 可写且不受 umask 缩窄。启动路径在 `runner.Open` 取得独占锁后才允许处理残留 socket。 | 这里验证 runner 锁与文件权限，不把它当作“活跃 core、旧 CLI、候选库 CLI”三进程竞争 writer.lock 的完整验收。 |
| S11 核心停机后的进度 | `TestUpdateExecutePersistsCapabilityBeforeStopAndCLIResumes` 经实际 CLI 调用与 HTTP fixture，在执行安装前持久化 0600 进度文件，核心返回 503 后通过独立进度路径继续；`TestActualStdioCLIReadsOnlySelectedProgressWhenCoreIsOffline` 经实际 stdin/stdout 管道与 MCP 客户端仅暴露原操作只读工具。 | CLI/协议链实际运行，核心停机由 HTTP fixture 构造；缺后台镜像、console/runner 启动失败的 Linux 场景分别依赖集成证据。 |
| S12 历史运行时 | `TestHistoricalBuildPlanRequiresSignedSupportAndPinnedOrigin` 检查签名 historicalBuild 支持与已保留旧 runtime；`TestCandidatePublishedRuntimeChecksLegacyBaseline` 的 8 个用例覆盖旧核心缺 publishedThemeRuntime、历史运行时缺失、发布引用改变、候选 runtime 不匹配等拒绝条件。 | 这是计划/身份规则验证。主任务另行运行了旧 runtime 的文章构建与主题发布，不能由本表的规则测试代替。 |
| S13 日志与活动状态损坏 | 高水位/损坏日志测试及旧恢复覆盖保护测试通过；实现对无法解析的恢复状态保留维护入口，不以隐式初始化处理。安装器测试确认失败 Enable 留下的 active 指针不能接管原部署。 | 本分工没有逐个破坏 active、journal、自动启动配置并执行 Linux 重启。 |
| S14 updater 自升级 | `TestSupervisorInvalidCandidateFallsBackWithoutReplacingSupervisor` 运行实际 helper 子进程：候选文件缺失时回到记录的 previous updater，验证 ready FD 回报、活动指针和失败收据。业务 Runtime 未参与此测试。 | 该 helper 是短 shell 程序，不是完整 Linux updater/systemd 自升级；旧日志格式、supervisor 中途被杀、接管后继续原业务操作仍需对应 Linux 验收。 |
| S15 同宿主隔离 | 代码按登记根路径、Compose 项目、instance/generation 标签和镜像 ID 限制 Docker 操作；缓存清理测试拒绝符号链接，保留活动操作及恢复材料显式引用。IPC 和 CLI 测试检查 owner、实例身份及凭据隔离。 | 本分工没有在一台 Linux 宿主运行两个完整实例并伪造标签进行破坏性验证；每个实例的缓存预算也不等于跨实例整机资源预算。 |

## 下载缓存与配额修复

缓存索引由受信 manifest 摘要、完整来源配置摘要及宿主平台组成。命中时先核对当前可信发行未撤销、摘要未改变，再重新验证目录文件的大小/SHA-256，并调用 updatefeed 的 `RevalidateBundle` 验证 artifact 与各角色 Docker archive。完整归档复用不产生第二份 staging，也不重复消耗网络下载预算。来源修订或身份改变不会命中旧索引；旧格式 bundle 只能在同来源修订且完整再验证后建立新索引。

AI 流程会为下载和批准安装分别创建 host plan。`Apply` 在新安装计划缺少 bundle 绑定时，只能从现有受信缓存重新验证并借用，再持久化安装操作的租约和该计划的 bundle.json；没有可用下载时返回 `DOWNLOAD_REQUIRED`，不会在安装入口自动发起制品下载。`TestDownloadPlanThenNewApplyPlanBindsPreparedCache` 通过完整 Engine API 执行下载计划 A → 新计划 B → Apply，确认只下载一次、B 持久绑定同一目录且安装完成；另一组测试覆盖未下载、来源变化、平台变化、缓存篡改、发行撤销、外来 owner 六种拒绝，并确认不新增下载、不停止服务。这组回归使用真实临时文件与替身 Runtime/Feed，OCI 归档验证由 updatefeed 的独立实测覆盖。

失败下载按相同签名目标和来源保存续传目录。下次下载可以继续该目录中完整校验通过的 artifact/镜像角色；未完成或损坏的角色由 updatefeed 重新下载。这是按已验证对象继续，不声称支持任意网络字节区间的 HTTP Range 续传。相关 OCI 实测见 [来源与发行工具证据](online-update-feed-2026-09-08.md)。

`MaxCacheBytes` 的真正默认值统一为 8 GiB，status 与执行逻辑读取同一策略。计量包含 staging 与 self-staging 的实际文件；下载前预留签名 artifact 长度、镜像 ExpandedBytes 归档总量和最大的单镜像临时展开/导出峰值。此数值独立于网络下载预算。私有 rc3 arm64 签名制品对应预留约 3.707 GiB，实际五角色缓存约 1.7 GiB，默认 8 GiB 能容纳该目标及现有一份缓存。

清理只触及本实例 `staging` 中登记为终态的目录。有效宿主计划、有效进度预留、正在进行的操作、短期共享文件租约，以及活动世代或保留检查点 JSON 中的显式 staging 路径引用会保护对应目录。未知目录、符号链接和非普通文件不作为可回收对象；数据库、Docker 镜像、信任元数据、活动世代及检查点本身不在清理范围。降低配额时，如果保护对象仍超过新额度，会拒绝保存该策略。配额针对下载工作区，不清理必须保留的恢复日志及已安装程序。

`cache_test.go` 使用真实临时文件验证跨计划/重建 Engine 后复用、同长度篡改拒绝、来源变化隔离、撤销检查、失败目录继续、下载前超额拒绝、策略缩减拒绝，以及活动/计划/预留/checkpoint 引用保护。缓存超额返回 `CACHE_BUDGET_EXCEEDED`，宿主文件系统/Docker 导入错误分别返回安全的本地错误分类。`DownloadExpectedWithBudget` 在落盘前锁定计划 manifest，摘要改变返回 `PLAN_STALE`，防止重新拉取的目标突破按旧签名预留的空间。

## 首次接管与 CLI 身份修复

首次接管在提交前失败时，按原 controller → controller 就绪 → 原 core → 业务 ready 的次序恢复；提交后重新运行 Enable 或启动 daemon，会续接原安装身份和新库，不再重建安装 epoch。shared writer 文件使用明确的 chmod/chown，避免严格 umask 将组写权限缩为只读。runner 仅在独占状态锁已取得、原路径确为 socket、连接明确返回 ECONNREFUSED、再次核对 inode 不变时清理残留 socket；常规文件、符号链接、活动 socket 及不确定连接错误均拒绝。

机器授权 profile 的 instance ID 与宿主安装 instance ID 具有不同含义。CLI 在当前审批有效后，经机器授权读取 `updates.status`，要求受管、启用且有安装身份，再将进度授权对照该身份。私有记录继续绑定原 profile，同时单独保存 hostInstanceId。HTTP/CLI fixture 使用不同的两种 ID，覆盖安装前保存、核心暂不可用、独立进度查询和再次选择进度记录；缺失/未受管/未启用/外来宿主身份等五种情况被拒绝。

主任务已独立报告 rc2 → rc3 正常升级、候选失败回滚、Docker 重启恢复、旧 runtime 构建、主题安装/预览/发布，以及真实 AI rc4 升级、停机阶段 CLI 查询宿主进度和原 plans.execute 幂等核对成功。其业务数据、浏览器与容器日志由主任务单独留存；本记录不将这些报告扩展成所有 S02–S15 故障组合均已完成。

## S09 兼容回退的只读候选故障

主任务在 rc4 写入新草稿后执行兼容程序回退。恢复操作 `4cd82c45-300e-4128-8a8e-e6a7b667ce84` 的实际持久日志显示：候选目录和数据库已创建，进入 validating 后回滚，rc4 活动数据库保留。本分工仅读取该记录，并以一次性、断网、只读挂载候选库的旧 core 容器执行 `update-inspect`，没有停止、重启或改写活动实例。

候选文件的 SQLite journal header 为 `2/2`（WAL），没有 `-wal`、`-shm`；旧核心只读探针返回“版本表无法读取”的脱敏分类。同一候选库通过 `mode=ro&immutable=1` 纯只读检查，版本表存在、`integrity_check=ok`。因此问题是独立 WAL 格式备份在只读目录下不能初始化辅助文件，并非版本表缺失或数据损坏。

`backupSQLite` 现在在完成备份后，只将独立目标切换为 `journal_mode=DELETE`，再继续完整性检查和持久化；不修改源库 journal mode。新增 `TestCheckpointOpensWithoutSidecarsOnReadOnlyDirectory` 使用真实 SQLite 验证最后提交的写入保留、目标 header 为 `1/1`、目标文件 0400/目录 0500 下可按核心同样的 `mode=ro` 查询、没有创建 sidecar，且源库仍为 WAL。

主任务随后报告真实 S09 兼容程序回退成功：操作 `3b9783a8-a81e-4f99-ba9f-f76ded392619` 回到 rc3，升级后新增草稿保留。其后实际 S08 验收通过：代理丢失多次真实 commit 200 响应，在 committed 后写入草稿并 SIGKILL updater，重启保留新世代、两条新草稿及九张业务表，原操作变为 succeeded。这两项是集成者执行的 Linux 验收，不是以上替身 Runtime 测试；历史检查点的数据恢复与其他故障组合仍按各自证据判定。
