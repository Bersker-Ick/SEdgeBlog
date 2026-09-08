# 浏览器安装与维护验收 · 2026-09-07

本轮从干净的 `main`、`bd9b15d` 开始，使用独立合成账号、数据库、安装目录与 Docker 环境。交付流程见[安装维护设计](../installation-console-design.md)，操作者入口见[浏览器安装与维护](../browser-installation.md)。

## 浏览器流程

在独立 Chromium 中操作实际 Go 控制台，检查真实 DOM、网络响应与截图：

- 错误安装凭证被拒绝；密码不一致保留在建号步骤；正确凭证完成站点配置和建号，随后正常登录。
- 配置保存、完整备份创建与下载通过。375px 窄屏无横向溢出，可见按钮、输入和折叠入口达到 44px；两轮均无 JavaScript 异常。
- 合成账号启用 TOTP 后通过登录；恢复码登录后敏感备份操作返回 403，经 TOTP 二次验证后创建备份返回 201。
- 所有者停止核心后，可在短期维护会话内重新启动；业务会话和控制台会话退出均成功。测试结束清除合成账号的 TOTP。

私有证据：`.local/installation-review/browser/ui-evidence/proof.json`、`ui-auth-evidence/proof.json` 及相邻截图。浏览器使用独立测试配置，没有操作用户日常浏览器资料。实体 Passkey 尚需设备验收。

最终定向复核确认：取消二次验证不会创建备份，页面退出等待状态；重新验证后可正常备份。合成 TOTP 已移除，测试浏览器与 53820/53821 父子进程已停止，数据与备份保留。

## 实际 CLI 与 HTTP 故障恢复

可重跑的 `tests/installation-console-smoke.py` 启动同版本二进制、真实回环 HTTP 与独立数据库。第一轮完整回归 9 个场景、31 项检查通过，耗时 83.63 秒；二进制 SHA-256 为 `68887e8bfd8b8f8e6d0f656d73ec4c631f28a2de0f92c23d417004b89bb2e86b`。

覆盖正常初始化、来源/CSRF/权限拒绝、完整备份、前台 CORS、独立预览来源、配置冲突与真实数据库站点字段恢复、停止意图跨父进程重启、恢复凭证轮换。未知 SQLite、损坏 SQLite 和已有管理员均不进入新安装，原数据库摘要保持不变。

缺失后台文件及目录外 `index.html` 符号链接跳转维护页；符号链接目标未泄露。执行器配置损坏时，业务写入被拒绝，但原账号可登录维护并下载完整备份。持久配置日志在中断后恢复原站点设置；尚未应用的资源候选回退时，保留等待期间从工作台修改的标题、地址和页脚。

私有证据：`.local/installation-review/http/final-report.json` 和其指向的逐场景回执、数据库及备份。HTTP 响应体、密码、cookie 和凭证不写入测试日志。

补充修复后，二进制 `126fc9273b8b9f61e331046694851e92bba7ee2800a8ffe96dd1c63acece25d2` 通过 3 个定向场景、14 项检查（53.687 秒）：资源待应用时旧预览域继续可用、新域尚不启用；宿主档位信号改变后遇到站点编辑冲突进入可登录维护，回退仍保留编辑；已装实例数据库丢失、损坏替换或未知 SQLite 替换时，即使显式恢复启动也不创建新库、不启动业务子进程。执行器故障的登录/备份回归继续通过。新增场景使脚本共覆盖 11 个独立场景。

该项仅模拟宿主档位环境信号以验证配置状态机，未冒充不同容量主机测试。证据 `.local/installation-review/http/release-targeted-report.json`。

最终状态修补使用 `ea393d7c00fa11194f7352ea5ae30a6f75354c1488f6e58a3d4cc3cc2a261384` 定向复测通过（15.432 秒）：候选等待宿主应用时，页面正确报告旧业务核心仍运行，而 `/health` 继续返回 503 表示候选尚未应用；回退保留业务编辑。证据 `status-targeted-report.json`。上述完整与定向检查分别对应其固定二进制，不合并为同一版本的全量执行。

## 隔离 Linux 安装

使用独立 Docker-in-Docker、专属新数据卷与安装目录，没有挂载外层 Docker socket或既有业务数据。环境为 Linux/arm64，Docker 28.5.2、Compose 2.40.3，外层 Docker Desktop 可见约 3.33 GiB 内存及 10 CPU，选择 compact 档；不是 2 GiB 整机性能测量。

安装器准备五种固定镜像及专用 ext4 上传工作盘，实际可见容量 1,033,285,632 字节、16,384 inode，具有 nosuid/nodev/noexec 挂载标志。core/controller 均以非 root、只读根运行，只有控制器持有 Docker socket；实际 cgroup 内存与 CPU 限制单独记录。

实际业务链通过建号与重放拒绝、登录和会话、Node 正文公式/代码渲染、Go/libvips PNG 上传处理、PDF 分片上传与原生检查，以及 Astro 静态主题构建和独立预览。预览域拒绝管理 API。安装器资源重新部署与幂等复跑通过；本轮没有足够可见内存做真实跨档升级。

合成 TLS 上传测试完成 6,500,000 字节、8 次 HTTPS 请求和 2 个 multipart 分片，验证 network=none、元数据 CONNECT 拒绝、中断后回执恢复与秘密不落盘；测试使用派生镜像添加测试 CA，不是实云上传。

证据位于 `.local/installation-review/linux/`：`report.json`、`business-smoke.log`、`container-isolation.json`、`upload-isolation.log`。systemd 服务文件与显式启用入口已实现；DinD 不包含运行中的 systemd，系统重启验收留给目标服务器。

最终 core 镜像 `sha256:91fc1538759d9593af41a6b3274f1ef19d2888e0b57aa3d7c7644d93045d6c92` 替换本轮已有测试实例后，健康检查、原所有者登录、后台文件和控制台状态通过。此前生成的 Astro 预览仍为 9,881 字节，SHA-256 `550f0a7d6309f65519b6752514ab9297c188290b370d23240c05c16a22c916ee` 保持一致，预览管理 API 隔离继续通过。该定向结果记录于 `final-core-report.json`，完整业务报告保留原镜像身份。

## 常规检查与兼容容器

- `npm run verify` 通过：仓库/私有路径、类型、Node 与前端回归、Vue 构建。
- `npm run verify:go` 通过：Go vet/race、共享生成契约、36 个 Node/Go HTTP 差分，以及三阶段数据接管回退演练。
- 安装器 7 项单测通过；覆盖私有文件保护、冲突拒绝、失败恢复和复制后的独立管理入口。
- Node 兼容镜像 `sedgeblog:installation-review` 构建及实际 smoke 通过：UID 1000、只读根、认证/MFA、重启持久化、完整备份恢复。证据 `.local/installation-review/node-docker-smoke.log`。
- Linux CI 新增安装器与控制台真实 CLI/HTTP 回归步骤；运行结果见下文。

## 修复的实际集成问题

配置应用现在先记录恢复日志、停止写者、修改同一份站点设置，再探测业务健康；宿主资源尚未应用时保留旧运行配置。等待期间的站点修改发生冲突时不能被旧快照覆盖。显式停止意图先持久化，父进程重启不擅自恢复发布。

维护子进程使用完整 compact 资源配置，避免清空配置文件后混用 balanced 预算而无法启动。新实例可以保留空上传目标授权列表，控制器仍能启动；实际上传继续拒绝未知授权引用，不增加默认云目标。

本轮不代表生产服务器验收。真实 2/4/8/16 GiB 整机与持续负载、云平台配置、SMTP、实体认证设备及生产迁移切换仍按既有发布条件分别验证。

实现提交 `4c06a3a` 已推送私有 main。测试浏览器与其父子服务已停止；本轮 DinD 容器停止、专用 loop 卸载，容器、卷、安装数据及固定镜像全部保留，归属见私有 `linux/objects.json`。

[Validate 34174356642](https://github.com/Sorkai/SEdgeBlog/actions/runs/34174356642) 对实现 `4c06a3a` 的 `validate`、`container`、`go-core` 三项任务均通过。Node CI 为 413 项中 412 通过、1 项因未安装 ffprobe/ClamAV 的环境测试跳过，该项本机已执行通过；Go 综合与 native 通过。最终 Linux CI 同一二进制完整执行 11 个安装/恢复场景、42 项检查全部通过，耗时 151.512 秒，弥补本地分批定向验证的版本差异。
