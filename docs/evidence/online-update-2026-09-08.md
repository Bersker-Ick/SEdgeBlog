# 在线更新集成验收记录（2026-09-08）

## 实现与环境

本轮从私有 `main` 的 `22e3076985daf85658881705e74de551be69aefe` 开始实施在线系统更新、主题更新、来源切换和受限 AI 更新流程。验收镜像内嵌该基线提交及隔离版本号，但包含本轮尚未提交的实现，不能作为该 Git 提交的可复现正式发行。没有创建 GitHub Release、推送 GHCR 包、公开仓库或切换生产。

宿主为 Apple Silicon macOS，真实升级运行在独立 Docker-in-Docker Linux/arm64 实例 `sedge-update-e2e-dind` 内。数据全部为新建合成账号、文章、主题配置及测试任务；发布目标为空。测试源仅在该隔离环境的 HTTPS 回环地址开放，使用专用 TLS CA 与 `sedge-local-test` TUF 根。客户端通过实际签名快照、分离签名、OCI 对象下载和 Docker 导入，不跳过 TLS、签名或镜像摘要检查。

本机私有日志与制品位于 `.local/online-update-review/`；实例内恢复证据位于 `/opt/sedge-update-evidence/`。这些目录、合成凭据和测试签名私钥不入库。详细来源测试见[来源证据](online-update-feed-2026-09-08.md)。

## 已完成的真实业务路径

| 路径 | 实际结果与证据 |
| --- | --- |
| 接管安装 | Linux 安装器创建五类固定镜像的合成实例，完成浏览器建号，再接管为宿主管理的数据库世代。宿主 root 更新进程与 UID 1001 的独立只读网关分离。 |
| 检查和下载 | 后台读取本机签名源，按计划下载系统更新，核验 OCI index/manifest/config、平台和运行时绑定。初次错误镜像归档及本地磁盘耗尽均产生失败回执，未当作下载成功。 |
| 提交前失败 | 从 `0.0.0-rc.2` 安装 `0.0.0-rc.3` 时，在候选容器启动处用隔离 Docker 包装器注入一次失败。操作 `19dfc78d-893c-4421-8628-d7a85890fd38` 最终为 `rolled_back`，`committed=false`，错误 `CANDIDATE_FAILED`。独立浏览器进度页显示恢复原版本。 |
| 正常升级 | 同一合成实例随后成功升级到 `0.0.0-rc.3`，活动世代为 `91859085-6529-40b0-a5cc-71154d6a74b1`，旧世代 `c3bca80e-feb5-4831-aef0-1d3023458dbb` 保留。核心恢复后，原浏览器会话及独立 API 会话仍可使用。 |
| 数据保留 | 失败回滚与正常升级前后，对账号 ID、TOTP、通行密钥表、恢复码、会话、安全状态、机器授权、主题配置与主题状态九组表做排序摘要比较，全部一致；SQLite 完整性检查通过。通行密钥表为空，因此这不是实体 Passkey 升级验收。证据为 `before-apply-rc3.json`、`after-rollback-rc3.json`、`after-upgrade-rc3-preservation.json`。 |
| Docker 真实重启 | 宿主磁盘耗尽后 Docker Desktop 出现存储错误，恢复空间后停止并重启 Docker，再仅恢复本轮隔离实例。保留原数据库、信任根及高水位，SQLite 完整性通过；发现并修复 runner 遗留 Unix socket 导致重启失败的问题。没有使用全局镜像或卷清理。 |
| 历史构建 | 新核心使用当前运行时 `061c5d79cc5d28647248688cbbe5a60b877ccdbf84b88b31f77a5ff0d09285b9`，仍以冻结的旧运行时 `705b595d614bc76d009d6fbb0f77febbe9c55b79dab7122ed630d955309f9def` 构建 Paper 1.1.1。发布 `b3993d41-4353-46a7-ae54-1df8b55e8f17` 为 `built`，HTML 和 KaTeX 公式存在，目标为空。 |
| 主题升级 | Paper 1.1.2 因运行时不匹配被阻止；兼容的 1.1.3 经后台实际安装，旧配置与已发布快照保持。选择新版后沿用颜色、目录和正文宽度配置，预览 `815a828f-69bb-46d8-b170-4cab2d156ff0` 为 `ready`；浏览器检查首页与含公式文章，然后确认发布并完成本地构建。没有外部发布目标成功记录。 |
| 来源切换 | 输入不存在的元数据目录后，三部分探测不可用且不能保存；恢复有效目录后，目录/附件/镜像均可用，经过 MFA 和二次确认保存。`local-fixture` 来源修订从 1 变为 2，旧计划失效，受信根与发行者不变。 |
| AI 批准约束 | 实际 CLI 使用独立 PAT 完成状态与主题目录查询。未获本人批准时拒绝执行；批准后若系统基线或来源修订已变化，返回 `PLAN_STALE`。修复机器实例 UUID 与宿主安装 UUID 混用造成的进度预留错误，并以两种真实不同 UUID 的 HTTP 测试验证。 |

## AI 安装与停机续接

最终 CLI 配置分别绑定机器实例 UUID 与宿主安装 UUID，未把浏览器会话转成机器凭据。使用 `updates.download` 实际下载 rc.4 后，创建新的安装计划并由测试所有者通过密码/TOTP 批准，再执行原 `plans.execute`。

首次实测发现下载计划和后续安装计划没有共享已准备 bundle。修复后，安装计划只借用相同签名发行、来源修订和平台下的已验证缓存；缺少下载仍拒绝，不会代替用户联网下载。成功实测复用了先前下载的 611,992,634 字节制品，没有再传输 OCI blob。

操作 `6b932e0f-29b9-4aed-9f6c-f489aa13ac51` 从 rc.3 升级到 rc.4，最终世代 `fde41957-692e-4b0e-8838-ec4af3b4bc51`。通过隔离包装器在候选启动前暂停 20 秒；这时实际核心 `/health` 返回 502，CLI 使用私有进度句柄从独立网关读取到 `migrating`，随后 `switching` 和 `succeeded`。CLI 输出仅包含公开句柄，不含能力凭据。重复原计划/摘要/操作编号返回同一已成功的宿主回执，未再次安装。

升级前后九组认证、机器授权及主题表的摘要全部相同，SQLite 完整性为 `ok`。相关证据为 `ai-rc4-final-execute.json`、`ai-rc4-progress-observations.json`、`ai-rc4-reconcile.json` 及实例内 `before-ai-rc4-final.json` / `after-ai-rc4-final.json`。

原测试机器授权的累计探测预算耗尽时，准备新计划被拒绝。测试所有者创建了具有明确更高预算的新授权后继续，没有清零原授权的预算记录或扩展其权限。

## 兼容程序回退与提交后崩溃恢复

真实兼容回退首次发现只读检查点没有 WAL sidecar 时，旧核心无法打开候选库。修复为使用 SQLite backup 创建独立 DELETE journal 检查点，源库继续保持 WAL；只读文件及目录回归通过。操作 `3b9783a8-a81e-4f99-ba9f-f76ded392619` 成功从 rc.4 回到 rc.3，保留升级后新增草稿。最终更新器再次完成同一路径，操作 `0f29224f-2b04-4e0a-a1b0-dfd313562c5e` 成功，新库来自当前检查点。这不是历史备份的数据恢复。

最终 S08 操作 `8547b4f6-ca78-4d96-a4ba-d0afa0db08d9` 再次升级至 rc.4。隔离代理将核心实际提交后的 30 次 HTTP 200 确认全部替换为 502，使持久状态达到 `committed=true`、`recovery_required`。此时通过正常后台 API 创建草稿 `76ae2d46-54ea-4002-833e-79781ea053a2`，随后对 root 更新器执行 SIGKILL，恢复原控制地址并启动最终程序。

恢复沿用已提交世代 `f603525b-814d-45c4-b7e1-4e5ec1c3b341`，没有选择旧数据库。原 CLI 私有进度句柄返回 `succeeded`，旧错误被清除，result 包含 rc.4 和正确世代，恢复动作为空。此次及前轮确认丢失后创建的两篇草稿，正文、元数据和修订均经正常 API 对照保留；九组认证/主题表摘要一致，SQLite 完整性通过。前轮还验证了耗尽重试前杀进程的同一路径。

私有证据包括 `ai-s08-final-progress-after-restart.json`、`s08-final-business-writes-preserved.json`、`post-lost-ack-final-draft.json`，实例内 `s08-final-before-kill.json`、`commit-ack-dropped.json` 和 `before-s08-final.json` / `after-s08-final.json`。最后一组摘要在提交后、杀进程前取基线；跨版本完整表保留另由此前升级与回退证据支持。测试结束已撤销故障标记并恢复直接控制地址。

## 浏览器与静态阅读

真实浏览器完成系统更新、主题配置/预览、来源失败恢复与 MFA 确认。375×812 视口下检查系统状态及来源基本/高级表单，页面无横向溢出，检查后恢复默认视口。

将已构建的历史发布原文件提供为独立只读静态目录，在核心实际停机期间重新打开文章。标题、正文、KaTeX 公式、归档及导航可见；动态统计和留言显示重连入口。此合成站点没有需要验收的真实 OSS 图片，不能据此声称验证了生产媒体域的离线可读性。

## 检查状态

本轮 `npm run verify` 通过：430 项测试通过、无跳过，并完成管理端构建。最终 `npm run verify:go` 通过全包 race、36 项 HTTP 差分及 3 阶段接管；其后仅成功恢复回执修复通过定向 race 与上述实际 S08 验收。`npm run test:go:native` 通过。安装器 Python 9 项、发行工具 8 项、AI 包检查器 7 项通过，10 个技能与 78 个共享能力校验通过。

rc.4 的 core、runner、executor、media、upload 五类镜像均完成 linux/arm64 与 linux/amd64 构建及实际镜像身份检查。最终宿主程序两架构均完成构建、容器运行与 SQLite 检查，最终制品位于 `.local/updater-release-receipt-final/`；arm64 SHA-256 为 `de0c9644a6c1b056ca60b9978f0c56f7471ae140cf8cff91c16edeae8918c610`，amd64 为 `87c93ea95ada6a9564e4194b0cc1e813664359fea480860b5b6b262fedf1bac2`。最终真实恢复使用该 arm64 程序。

## 私有仓库保存与 CI

实现提交 `4147f0549a22003e634336b761087474cefc4b15` 已推送私有 main。[Validate 34235905966](https://github.com/Sorkai/SEdgeBlog/actions/runs/34235905966) 的 validate、container、go-core 三个任务全部通过，包含 Go 完整验证、native、安装器和安装 API/恢复 smoke。基础 CI 为 429 项通过、1 项 ffprobe/ClamAV 环境跳过；本机为 430 项无跳过。仓库路径、私有路径及本机凭据精确值比对通过：954 路径、4 个私有值、0 违规。该检查不将凭据内容写入日志。

## 证据边界

Linux/arm64 完成了上述实际升级和浏览器路径。Linux/amd64 镜像与宿主程序在本机通过 Docker 模拟架构构建、运行身份和 SQLite 检查；这不等于原生 amd64 宿主全套升级验收。故障状态机的自动化集成测试与真实进程/Docker 故障分别记录，不把内存 fake 的测试写成断电验收。

GitHub/GHCR 私有下载、凭据失效、仓库与包分别公开后的匿名下载、正式密钥轮换、境内服务器网络，以及目标服务器不同资源档位的持续运行仍需要相应外部环境。这些操作没有借本次本地开发执行。生产更新目录须使用独立维护者根、确切提交和发行审批，不能部署本轮 fixture 私钥或合成发行。
