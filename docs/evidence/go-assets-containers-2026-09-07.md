# Go 素材与容器本地验收 · 2026-09-07

本记录是本地测试证据，不表示生产部署或生产内容导入。

## 核心与控制器

新增 `Dockerfile.core`、`Dockerfile.runner`、`compose.go.yml`、`deploy/go/` 配置示例及 `tests/go-containers-smoke.py`。固定构建基线为 Go 1.27.0、Node 24.20.0（仅后台构建阶段）、Debian bookworm 和 Docker CLI 28.5.2；Dockerfile 中锁定 manifest 摘要。

`python3 tests/go-containers-smoke.py --report .local/go-container-smoke.json` 通过：

- 在独立数据库和 UID 1000 下首次建号。
- 核心与控制器通过共享 Unix socket、实例 token、执行 epoch 握手后，health、密码登录及 session 成功。
- 编译后台与 Vue history fallback 返回 HTML，缺失 JavaScript 仍为 404。
- CSRF 错误的写请求被拒绝。
- 核心镜像含编译后台文件，不含 Node、ffprobe、ffmpeg、vips、ClamAV 数据库和 Docker CLI；动态库完整。核心不挂 Docker socket，控制器的固定 Docker CLI 可访问 daemon。
- 两个服务使用非 root、只读 rootfs、cgroup 内存限制；本次未发生 OOM。
- 核心重启后持久会话和控制器 epoch 恢复；登出后会话失效。

本次核心镜像 `sha256:1f37374097f7ce510078fdb81da777c165d13e5f61b36712d62a51510bfcf09c`；控制器镜像 `sha256:66db1400c1153ca5853f734b5b4e0662f0d6b8605dd770190678194f1c5f4358`。这些镜像是在并行集成期间构建，后续源文件变化应重建后重跑验收，不能用该记录替代最终镜像验收。

`docker compose --env-file deploy/go/compose.env.example -f compose.go.yml config -q` 通过。未使用这些示例启动生产环境。上传工作盘需按实际 Linux 文件系统提供容量/inode 限制与显式 Compose mount；默认没有扫描模板或病毒库。

## 素材与存储

`go test ./internal/assets ./internal/storage` 通过。测试使用合成数据库、临时素材和本地 TLS 服务端；云存储测试通过官方 OSS/COS/S3 SDK 对该本地端点执行签名请求、分片、归属及完整摘要检查，没有读取或写入实际云 Bucket。

`go test -tags docker ./internal/assets -run TestDockerNativeAndLegacyAssetRecovery -count=1 -v` 通过。该测试使用同一个控制器、同一个 Manager：

1. 新 PNG 使用原生镜像完成上传和版本入库。
2. 合成旧任务保留 `sharp-0.35.4-vips-8.18.6-recipe-1`、身份 hash 和存储冻结绑定，经 `FrozenMediaExecutor` 明确选择控制器保留的旧镜像。
3. 执行器结果已持久接受后，故意中断业务接收；重试复用同一个 execution ID，最终版本为 ready。
4. 断言任务冻结的 executor digest 为旧镜像、kind 仍是 `media`，并校验所有备份素材文件的存在和摘要。

历史图片执行器采用独立锁定 Sharp 依赖和无网络容器。未配置历史处理器时任务失败关闭，不用新算法生成同身份的不同字节。

## Linux 媒体执行器

`python3 tests/media-executor-smoke.py --build-scan` 在 Docker Linux arm64 上通过 8 组检查，完整结果保存在 `.local/go-media-smoke.json`：原生 PNG 旋转/裁剪/响应式 WebP、动画帧/时长/循环/预览、EXIF 自动方向与去元数据/AVIF、真实 ffprobe 音频识别及伪造容器拒绝、旧 Sharp 与冻结 Node 基线输出逐字节一致、处理器版本不匹配拒绝、截断二进制输入拒绝、ClamAV 合成签名下的 clean/rejected 及缺少扫描器的 unavailable。

本次原生镜像 `sha256:16f679fe211c7181f3bf93df126fe7b0d04a3c59bf6e19c742cd4815fbda0f98`，历史 Sharp 镜像 `sha256:da1acf3a76a3a50e35be3860c2f6fbd3921f952647db521d8199b3812072bc55`；分别报告 `govips-2.18.0-vips-8.14.1-recipe-2` 与 `sharp-0.35.4-vips-8.18.6-recipe-1`。合成扫描镜像仅验证流程，不用于业务扫描或病毒覆盖率结论。

## 浏览器测试环境

本轮另在 `.local/go-migration/browser-env` 保留独立的合成数据环境供集成者进行实际浏览器验收。该环境启用原生媒体、历史 Sharp、Astro render/build 和主题检查，设置本地默认存储，扫描关闭、外部目标为空。实例、凭据和精确容器/卷归属记在私有目录，完成浏览器验收后按清单停止；此处不记录秘密。

## 附件扫描策略与独立补扫

`go test ./internal/assets -count=1`、`go test -race ./internal/assets ./internal/security ./internal/operations` 与 `go vet ./internal/assets ./internal/security` 通过。新增受控回归覆盖：

- 从关闭切换到开启时，对已接收上传、检查执行中的附件、尚未交付版本持久添加必扫要求；保留最初冻结绑定。外部交付前与最终 ready 事务内再次检查，切换发生在最后提交边界时任务回到处理状态并完成扫描。
- 扫描器不可用留下等待状态；随后关闭策略和普通重试不能放行。所有者完成二次验证并以素材、策略 revision 显式重试后，才按关闭策略继续。`rejected` 始终拒绝这种放行。
- 所有者补扫使用独立持久任务与相同操作幂等，检查素材 revision、摘要、账号安全版本与扫描策略 revision。并发补扫拒绝；不可用不覆盖已有回执；恢复备份取消待执行补扫。
- 补扫不重写已 ready 的历史版本。检测拒绝后，素材清单、后续冻结及已冻结发布的交付检查、原始附件下载和本地 GET/HEAD 均拒绝继续提供该素材；已经在站点/CDN 交付的字节不由该操作撤回。

`go test -tags docker ./internal/assets -run 'TestDockerAttachmentRescan|TestDockerNativeAndLegacyAssetRecovery' -count=1 -v` 通过。附件补扫经 Go Manager、Unix socket 控制器及隔离媒体容器实际执行，合成 PDF 分别得到 clean 和 rejected；扫描镜像使用仅用于流程验证的合成签名，不代表生产病毒库配置或覆盖率。

补充恢复回归：`TestRescanCancellationResumesDurableExecution` 通过，核心取消时任务回到 queued、释放租约，重新执行复用同一持久执行记录。所有者素材投影提供最近补扫 ID，便于页面重开后核对记录。

兼容 Node 回退回归 `npx tsx --test tests/rollback-scan.test.ts` 与 `npx tsc --noEmit` 通过：合成 ready 附件切换为 rejected 后，保持历史版本但从清单排除；原件、本地 GET/HEAD、含查询/片段的已知云 URL 冻结和已排队发布构建均拒绝。Node worker 同时在构建提交、部署和核对回执边界检查冻结清单。该结论仅适用于含本次兼容修复的 Node 源码，不能推广到任意历史镜像。

受影响 Node 回归 `tests/rollback-scan.test.ts tests/local-storage.test.ts tests/assets.test.ts tests/core.test.ts` 共 30 项通过，`tests/release-capacity.test.ts` 与增强后的回退隔离测试共 9 项通过。回退测试覆盖排队部署阻断以及 unknown/verifying 保持未确认状态且不调用外部服务。对尚未登记的历史素材 ID，不抢先替代已有容量/素材完整性检查；已知 rejected 素材仍明确拒绝。

集成浏览器环境已在上述修复后重建为核心 `sha256:6e6ba15f2231c9ca219db7efb1d4c7adeaf3b810f6f2efa87e12d0d483efa39e`、控制器 `sha256:ebd6b844ceb8239be20c57aa38304a826fe3673151c567d9a53a2618aa24ccf5`，按当前配置重新计算资源修订并更新执行器绑定。保留原合成数据库、会话凭据及端口，health/admin 返回 200，扫描仍关闭。此处仅记录环境刷新，实际浏览器操作结果由集成验收记录承载。

浏览器验收进一步发现正文 Worker 使用了两个依赖的 DOM 浏览器入口。`apps/admin/vite.config.ts` 已保留默认客户端条件并增加依赖明确支持的 `worker` 条件，不改正文渲染实现。新增 `apps/admin/tests/preview-worker-bundle.test.ts` 实际构建完整后台并在没有 `document`、`DOMParser` 的 Worker 中加载产物，验证 Markdown 表格、任务列表、实体、KaTeX、Shiki 及 HTML 净化与共享 `renderContent` 输出一致；该测试与 TypeScript 检查通过。随后重新构建核心供控制器停机状态下的浏览器复验。

最终容器收尾：核心已再次重建，包含上传通配路由、浏览器上传非 JSON 错误处理及 Go 依赖许可分发，镜像为 `sha256:4a061af81add69fcecc7f3d4388eb206a3f79c906fa10c31b1713a6f1c52fa90`。刷新原环境后 health/admin 均为 200；按集成者指令停止本次 `f2424b7eb82b` 核心和控制器，确认两者状态为 exited。合成数据库、上传记录和分片、素材、凭据、镜像与卷均保留，重启顺序及私有配置位置记在 `.local/go-migration/browser-env/README.md`。生产环境未执行任何部署或切换。
