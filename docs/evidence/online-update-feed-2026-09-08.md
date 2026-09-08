# 在线更新来源与发行工具本地证据（2026-09-08）

本文供维护者审查来源验证、离线镜像及发行工具。工作基线为 `main` 的 `22e3076985daf85658881705e74de551be69aefe`，含本轮尚未提交的实现；不代表整个安装、更新、回退流程已完成验收。测试使用独立 TLS 服务、临时签名密钥、合成制品和本机 Docker。

## 来源与信任验证

最终执行 `go test -race -v ./internal/updatefeed -count=1`（工作目录 `apps/core-go`），补充缓存复用后，15 个顶层测试全部通过、无跳过，包结果 `ok .../internal/updatefeed 4.857s`。完整输出保留在 `.local/online-update-feed-evidence/go-updatefeed-cache.log`；较早的 13 项记录保留在同目录 `go-updatefeed.log`。

| 验证面 | 已取得的证据 |
| --- | --- |
| TUF 元数据 | 使用 `go-tuf/v2` 加载实际签名链与 consistent snapshot；root 版本从 1 更新到 2 后重复刷新仍保留版本 2；timestamp 已接受版本 2 后拒绝重放版本 1，并拒绝过期、篡改元数据。该 root 测试使用同一测试密钥，覆盖版本更新与持久化，未模拟生产离线密钥换人或丢失恢复 |
| 分离签名 | ECDSA P-256 分离签名和 Cosign 镜像身份载荷验证通过；载荷篡改、逻辑镜像仓库不匹配拒绝。未把此结果等同于实际 Cosign CLI、Fulcio 或 Rekor 集成 |
| 连接策略 | 实际 HTTPS 请求拒绝未授权 loopback；增加精确 origin/CIDR 后允许连接；跨 origin 重定向不携带 Authorization；解析结果变为 `169.254.169.254` 时拒绝连接。TLS 使用明确测试 CA，不跳过证书验证 |
| 三种来源 | `github-native` 和 `github-prefix` 的合成 API 响应验证一次检查固定同一 commit；`sedge-static-v1` 使用本地完整签名源。代码只遍历配置的候选端点，没有自动补入原站的分支 |
| 镜像不回源 | 两个架构的 OCI 集成均仅配置本地镜像端点，将逻辑 `ghcr.io/sorkai/core` 映射至镜像仓库，并从镜像完成实际 Docker 导入。该测试证明配置镜像可独立完成导入；不是外部断网环境下的生产镜像站验收 |
| 预算与限流 | 零预算元数据检查在联网前拒绝；不足预算拒绝；OCI token realm 未登记时不跟随；预算溢出拒绝；ETag 304 复用相同字节且不增加响应体流量；429 的 Retry-After 窗口内不再次连接该端点 |
| OCI 完整性 | 合成 amd64/arm64 镜像实际校验 index、平台 manifest、config、压缩 blob 和展开层 diff_id，经本地 archive 导入 Docker，再导出检查 config 摘要；篡改 index 后拒绝并隔离该来源。导入返回实际 Docker image ID，不将其假定为 configDigest |
| 本地故障 | 空间不足、配额、只读文件系统及 IO 错误与 Docker 导入故障分别映射安全 sentinel；不继续换源；路径和原始 daemon 异常不外泄，内存诊断上限 4 KiB。宿主/界面错误码映射由对应模块的回归覆盖，不计入本包测试数 |

## 本地缓存再验证

`Service.RevalidateBundle` 由宿主传入已与当前信任元数据匹配的 Release，对 artifact 长度/摘要和各角色归档逐项重新验证。归档采用流式校验，检查 config 摘要、平台、逐层 diff_id、展开字节预算及唯一 manifest/config，不创建另一份完整 tar；拒绝符号链接和调用方传入的替代 artifact 路径。Docker 本地镜像缺失时仅从已验归档重载；containerd image ID 与 configDigest 不同时流式导出核对精确 config 字节。两个架构均通过已有镜像复用及移除测试 tag 后重新加载，网络请求数保持不变。

`DownloadWithBudget` 可继续使用相同目录中已完整验证的 artifact/角色归档；损坏角色仅移除该角色文件后重新下载，本地 Docker 故障保留归档并返回安全错误。测试覆盖配置/层篡改、重复条目、错误平台和展开预算。后续增加缓存文件缺失回归，确认 ENOENT 作为缓存未命中而非宿主存储故障；`go test -race ./internal/updatefeed -run TestCached -count=1` 的 3 项缓存测试通过（1.742s）。`DownloadExpectedWithBudget` 还会在刷新元数据后、创建目录或读取制品前核对宿主计划的 manifest 摘要，目标变化返回 `ErrExpectedReleaseChanged`。缓存容量、引用保护和跨计划身份索引由宿主模块负责，不属于本包结论。

## 发行、镜像同步与测试源

`TestReleaseCatalogAndVerifiedAtomicMirror` 使用实际 2-of-3 root 签名及分离的 targets、snapshot、timestamp、system、theme、updater 角色密钥，生成完整目录并通过独立 root 验证。同步接受版本 2 后拒绝重新推广有效签名的版本 1；篡改准备目录后同步失败，原活动 `index.json` 字节保持不变。这里的 rollback 指元数据防回滚，不是业务数据库回退。

增量测试源使用同一 root、密钥和历史对象生成后续版本；主题制品经过签名验证。隐藏旧候选只影响新活动目录，历史对象保留，后续生成仍继承隐藏记录；即使变更 release ID，也拒绝复用已出现的同一主题版本身份。执行器测试确认 media 与 build 保持各自测得的 config 身份，不共享假定摘要。

最终执行：

```sh
python3 -m unittest discover -s tools/update-release -p 'test_*.py' -v
```

8 项测试全部通过（`Ran 8 tests in 0.006s / OK`），输出保留在 `.local/online-update-feed-evidence/python-release.log`。覆盖 Docker archive 到 OCI 的可重复导出、blob 摘要、错误 diff_id 与符号链接拒绝、registry URL/仓库路径与上传位置限制、静态 ELF 架构及加载器检查、GNU build ID、SQLite 自测不得跳过，以及工作流通过 `Dockerfile.updater` 导出静态 CGO 产物的约束。

## 宿主 updater 双架构产物

通过仓库 `Dockerfile.updater` 顺序构建 `linux/arm64`、`linux/amd64`，版本 `0.1.0`，GNU build ID 为上述基线 commit。编译器使用 Dockerfile 中锁定的 Go 1.27.0 Bookworm 镜像；启用 CGO、静态外部链接及 `netgo,osusergo,sqlite_omit_load_extension`。最终回执修复版两个架构均实际执行二进制 `self-test` 和 `TestCheckpointPreservesWALAndSource`，并检查无动态加载器/动态依赖。Dockerfile 的固定测试正则尚不包含新加入的只读目录回归；该项宿主测试证据另记。

| 平台 | 二进制 SHA-256 | 本地检查回执 |
| --- | --- | --- |
| linux/arm64 | `de0c9644a6c1b056ca60b9978f0c56f7471ae140cf8cff91c16edeae8918c610` | `.local/updater-release-receipt-final/arm64/updater-check-arm64.json` |
| linux/amd64 | `87c93ea95ada6a9564e4194b0cc1e813664359fea480860b5b6b262fedf1bac2` | `.local/updater-release-receipt-final/amd64/updater-check-amd64.json` |

最终代码包含缓存、AI 跨计划制品衔接、SQLite 备份目标改为独立 DELETE 日志模式，以及恢复成功后清理旧错误/恢复动作并补齐结果的修复。最终回执修复版两个架构均已完成。此前 `.local/updater-release-final/`、`.local/updater-release-cache-final/`、`.local/updater-release-plan-final/` 和 `.local/updater-release-recovery-final/` 的旧产物保留，不能替代本表的最后回执修复版。各目录保留二进制、嵌入构建信息、SQLite 自测输出和 Go 许可文件。macOS 本机不能直接运行 Linux ELF，私有 `check_local.py` 复用正式 `check_updater.py`，仅将其二进制执行步骤放入一次性、断网、只读挂载的对应架构 Docker 容器，ELF 和构建信息仍检查同一导出文件。arm64 在本机原生架构执行，amd64 在 Docker 仿真下实际执行；不等同于原生 amd64 CI。构建依次进行；最终 amd64 构建完成时宿主剩余约 18 GiB。

## 外部验证边界

本轮没有执行 GitHub Release 创建/推广、GHCR 上传、正式 TUF 元数据分支更新或生产镜像站同步；手动工作流的受保护环境、审核人设置、实际平台令牌权限和外部不可变 Release 行为仍需独立验收。发行脚本与本地边界测试通过不替代这些结果。

上述 updater 使用当前工作树构建，build ID 记录代码基线，不证明所有工作树修改已包含于该 commit，不能直接作为已审核提交的正式发行制品。生产发行应从最终审核提交重新运行手动构建和推广流程。本文也不宣称正式签名密钥部署、离线根密钥运维、生产安装或完整更新/数据库回退已通过；对应集成证据由主任务单独记录。
