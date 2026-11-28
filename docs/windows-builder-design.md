# Windows 本机构建器设计（方案 A）

> 状态：设计冻结（P0）。实施阶段见 [实施契约](windows-builder-implementation-contract.md) 与根目录 `task_plan.md` 的「Windows 本机构建器」一节。
> 本文只描述目标与判断，不描述当前是否已实现；已实现部分以代码、测试和证据文件为准。

## 1. 问题

发布与主题预览需要把冻结的 `bundle.json` + `theme.zip` 构造成静态站点。这一步由 Astro、Pagefind 和 PWA 生成器完成，实测峰值内存 1–1.5 GiB，首次构建（含依赖冷启动与杀毒软件扫描）可达 3–5 分钟。

现有资源预设把它放在执行器容器里：

| 档位 | 内存预算 | 核心 | build 执行器内存 | build CPU | 超时 | build 并发 |
|---|---|---|---|---|---|---|
| compact | 1536 MiB | 256 MiB | 1024 MiB | 1.5 | 10 分钟 | 1 |
| standard | 3072 MiB | 384 MiB | 1536 MiB | 1.5 | 10 分钟 | 1 |
| balanced | 6144 MiB | 512 MiB | 2048 MiB | 1.5 | 10 分钟 | 2 |
| throughput | 12288 MiB | 1024 MiB | 3072 MiB | 1.5 | 10 分钟 | 3 |

（来源：`apps/core-go/internal/resources/config.go` 的 `Preset` 与 build 执行器覆盖值。这些是容器限制，不等于整机实测。）

2 GiB 内存的低配服务器落在 compact 档。核心、控制器、执行器、数据库页缓存、媒体处理共用 1536 MiB 预算时，一次构建会挤掉其他部分：构建期间后台不可用、部署被推迟、系统可能触发 OOM。把构建移出服务器是唯一不削减功能的选择。

## 2. 目标

1. 站点设置「构建位置 = 本机构建器」后，发布与主题预览的构建由已配对的 Windows 设备完成。
2. 服务器在 2 GiB 内存下完成一次完整发布（不含构建），峰值不超过现有 compact 预算。
3. 设备可配对、可撤销、可离线重来；任务有租约、超时、幂等与「结果未知」语义。
4. 服务端对客户端产物保持完整的独立校验，信任模型明确为「客户端不可信」。
5. 每一步都有可打开的证据：命令、输出、截图、日志路径。

## 3. 选型：为什么是独立 builder 通道

候选方案有两种：

| 方案 | 形态 | 阻塞点 |
|---|---|---|
| A. 复用 controller 的 `placement: remote` | 核心主动连执行器，mTLS 双向证书，blob 传输改造，跨主机 epoch/fence | 典型客户端在 NAT 后、没有公网入站，也不该为当构建机开端口；核心要保存并轮换客户端证书 |
| B. 独立 builder 通道 | 设备出站长轮询 + HTTPS + Bearer 设备令牌 | 需要新表、新路由、新客户端；协议语义可以完全借用执行器 |

选 B。理由：

- **方向正确**：构建机在用户家里/办公室，只有出站能力。轮询天然穿透 NAT，不需要端口映射、动态 DNS 或内网穿透。
- **语义可复用**：输入仍是 `bundle.json` + `theme.zip`，仍然按 sha256 校验，产物仍是一个 zip，产物校验仍走同一套 `internal/build` / `theme-tools` 实现。改变的是传输形态，不是构建契约。
- **失败面更小**：设备令牌可以单独撤销，作用域只有「领任务、下载输入、上传产物、报错」，拿不到管理接口、发布权限、部署凭据。
- **controller 的 remote 保留原义**：`REMOTE_PLACEMENT_REQUIRED` 不动，它是给「第二台受控 Linux 服务器」留的路径，不是给客户端。

代价：多一套设备与任务状态机；长轮询需要避免占用写事务；上传入口要单独放宽请求体上限。这些在实施契约里逐条写明。

## 4. runtimeDigest 模式（本方案最关键的技术判断）

`packages/theme-tools/src/runtime.ts` 的 `runtimeDigest()` 是「构建输入 + profile 身份」的摘要：

```
sha256(JSON({
  profile: 'astro-static-v1',
  node:     trusted-local ? process.versions.node : '24.20.0',
  platform: trusted-local ? process.platform     : 'linux',
  architecture: process.arch,
  files: [{path, sha256}]  // package-lock.json、apps/site、
                           // packages/{contracts,render,theme-sdk,theme-tools}、
                           // tools/theme-runner-entry.ts
}))
```

### 4.1 默认模式：digest 兼容

客户端**不设置** `SEDGE_THEME_BUILD_MODE=trusted-local`。于是：

- `node` 恒为 `'24.20.0'`，`platform` 恒为 `'linux'`，与容器一致；
- `architecture` 取真实 `process.arch`，Windows x64 上为 `'x64'`，与容器相同；
- 文件摘要只取决于仓库内容。`.gitattributes` 是 `* text=auto eol=lf`，Windows 检出仍是 LF，逐文件 sha256 一致。

结论：**同一 commit、LF 检出、x64、不设 trusted-local 时，Windows 算出的 digest 与 Linux 容器逐字相同。** 因此 `themes/service.go`、`publishing`、`build.go` 三处冻结逻辑**零改动**，`verifyThemeInput` 直接通过。

前提（客户端 `doctor` 必须逐条自检）：

1. 在 Windows 上执行 `npm ci` 安装依赖，不复制 Linux 的 `node_modules`；
2. `git config core.autocrlf false`，仓库内文件保持 LF；
3. `process.arch === 'x64'`；
4. 不设置 `SEDGE_THEME_BUILD_MODE=trusted-local`；
5. `node --version` 为 `24.20.0`（入口自身要求，与 digest 无关）。

### 4.2 语义与诚实性

- `runtimeDigest` 表示「构建输入 + profile 身份」，**不表示执行平台**。实际执行平台另记为 `built_by`。
- `go_artifact_builds` 新增非摘要字段 `built_by`（`{type:'builder'|'executor', deviceId?, name?, platform, nodeVersion, arch}`），manifest 与后台发布记录都显示本次由哪台设备构建。
- **不得**对外声称该产物「与容器产物逐字节相同」或「可被容器精确重建」。相同的是输入与 digest，不是字节。Astro 与 Pagefind 在不同平台可能产生不同的空白、哈希与二进制布局，这是预期内的。

### 4.3 严格模式（本次不实现）

客户端设 `trusted-local` 会得到真实的 Windows 指纹（`platform: 'win32'`、真实 node 版本）。要支持它，核心需要「多构建运行时集合」：按 `runtimeDigest` 选择对应镜像，并改 `themes/service.go`、`themes/preview.go`、`themes/packages.go`、`build.go` 的比对语义。这会改变既有冻结语义，列为后续选项，不在本轮动手。

`doctor` 检测到 `trusted-local` 时明确报错并给出关闭方法，避免用户以为自己「配好了」而实际每次都被 `THEME_RUNTIME_MISMATCH` 拒绝。

## 5. 数据流

```
admin 点发布/预览
  → 核心冻结 bundle（不变）
  → placement = builder 时：为一个「已在线、commit 一致」的设备创建 builder 任务
  → 设备长轮询 claim → 下载 bundle.json + theme.zip（验 sha256）
  → 设备本地执行同等构建（Astro + Pagefind + PWA）+ 自验产物
  → 设备上传 zip（带 X-Content-SHA256）
  → 核心：大小/zip/保留路径/私有文件/路由完整性/容量 全量复验
  → 核心继续：合并本地媒体 → _headers → release.json → manifest → 逐目标部署（完全不变）
```

**媒体不经过构建器**：`localAssets` 的源文件只在核心侧，`PublicBundle` 会去掉 `sourcePath` 再发给客户端，客户端产物不含 `/_media/**`。合并、容量预检、逐目标部署全部留在核心。

## 6. 状态机

### 6.1 构建任务

```
queued ──claim──▶ claimed ──upload 校验通过──▶ uploaded ──构建服务 finalize──▶ verified
   │                 │                            │
   │                 ├──fail（可重试）──▶ queued   │
   │                 ├──fail（终态）────▶ failed  │
   │                 └──租约超时────────▶ queued（attempt+1，3 次后 failed）
   └──设备撤销/发布撤回──────────────▶ cancelled
```

| 状态 | 含义 | 退出条件 |
|---|---|---|
| `queued` | 已入队，等待设备领取 | claim 抢占成功 → `claimed`；设备撤销/发布撤回 → `cancelled` |
| `claimed` | 某设备持有租约 | 上传通过校验 → `uploaded`；显式 fail → `queued` 或 `failed`；租约到期 → `queued`（attempt+1） |
| `uploaded` | zip 已落盘并通过结构校验，等待构建服务完成 finalize | finalize 成功 → `verified`；finalize 失败 → `failed` |
| `verified` | 产物已提交到 `releases/<id>`，可部署 | 终态 |
| `failed` | 失败且不再重试 | 终态 |
| `expired` | 超过最大尝试次数或总时限 | 终态 |
| `cancelled` | 发布被撤回或设备被撤销 | 终态 |

规则：

- 租约 15 分钟，`extend` 最多续到 60 分钟（自 claim 起算）。
- 超时 → 任务回 `queued`，`attempt+1`；3 次后 `failed`，发布 `failed` 并写原因。
- 同 `X-Content-SHA256` 重复上传 → 幂等返回 `verified`；不同 sha 且已验证 → `409 ALREADY_VERIFIED`。
- 每设备同时只允许 1 个在跑任务。
- `claim` 长轮询不得占用写事务；用条件更新抢占（`UPDATE … WHERE state='queued'` 看影响行数），避免双写。
- 设备心跳显示 `runtimeDigest`/`commit` 与服务端记录不一致 → 设备 `drifted`，不再派发，直到重新配对。

### 6.2 发布

在现有状态机（`queued → building → built → deploying → deployed`，失败 `failed`，撤回 `revoked`）上**新增一个值** `awaiting_builder`，不改变既有值的语义。后台显示「等待本机构建器（设备名，剩余 X 分钟）」。

```
jobs.state=queued
  → releaseworker 取到 job
  → placement=builder：有可用设备 → releases.state=awaiting_builder，job 保持 queued 等待
                       无可用设备 → releases.state=failed（BUILDER_UNAVAILABLE）
  → 设备上传并通过校验 → releases.state=building（复用现有构建态）
  → 其余 finalize / 部署 / 屏障完全沿用现状
```

`awaiting_builder` 不占部署屏障：它没有部署记录，releaseworker 的部署阶段不会看到它。设备撤销或超时走既有失败收敛路径（`releases.state='failed'` + `jobs.state='failed'`）。

## 7. 信任模型

| 主体 | 能力 | 边界 |
|---|---|---|
| 设备 | claim 任务、下载冻结公开包、上传产物、报错 | 不能读管理接口、不能触发发布、不能改设置、拿不到任何凭据 |
| 核心 | 冻结、派发、全量复验、合并媒体、部署、记账 | 对客户端产物零信任 |
| 管理员 | 配对、撤销、切换 placement | 变更需 step-up（沿用现有敏感操作规则） |

设备令牌只存 sha256，明文只在配对响应里返回一次。撤销立即生效（下一次请求 401），并立刻断开在建任务（回 `queued`，`attempt+1`）。

## 8. 失败恢复矩阵

| 场景 | 核心行为 | 设备行为 | 用户可见结果 |
|---|---|---|---|
| 设备离线 | 租约到期 → `queued`，`attempt+1` | 恢复后退避重连，重新 claim | 发布停在 `awaiting_builder`，显示剩余时间 |
| 3 次超时 | 任务 `failed`，发布 `failed` | 停止该任务，日志留 1 MiB | 发布失败，原因「构建设备多次超时」 |
| 构建中断网 | 任务保持 `claimed` 直到租约到期 | 指数退避 1s→30s，不丢任务、不重复上传 | 恢复后继续，无需人工 |
| 上传中断 | 未收到完整 zip，状态不变 | 重新上传同一 zip（同 sha 幂等） | 无感 |
| 重复上传同 sha | 幂等返回 `verified` | 停止重试 | 无感 |
| 重复上传异 sha | `409 ALREADY_VERIFIED` | 记录日志并丢弃 | 管理员可查任务记录 |
| 产物校验失败 | 任务 `failed`，发布 `failed`，**旧站不动** | 保留最后一次构建日志 | 失败原因指向具体校验项 |
| 设备撤销 | 在建任务 `cancelled` 并回队列，其他设备可接 | 下一次请求 401 | 设备列表显示 `revoked` |
| 核心重启 | 任务与租约从数据库恢复；`uploaded` 的产物做幂等 finalize | 自动重连 claim | 无感 |
| 结果未知（上传后响应丢失） | 按 `X-Content-SHA256` 查询任务状态，不重复执行 | 用同 sha 重传或查询 | 不重复构建 |
| digest 漂移 | 设备 `drifted`，不派发 | `doctor` 报具体不一致项 | 需重新配对 |

## 9. 数据表与迁移

Go 迁移 v16（additive，`LatestGoSchema` 15 → 16）：

```sql
builder_devices(
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  token_sha256 TEXT NOT NULL UNIQUE,
  code_sha256 TEXT, code_expires_at TEXT,
  source_commit TEXT NOT NULL, node_version TEXT NOT NULL,
  platform TEXT NOT NULL, arch TEXT NOT NULL,
  runtime_digest TEXT NOT NULL,
  source_manifest_sha256 TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL,              -- active | revoked
  created_at TEXT NOT NULL, last_seen_at TEXT, revoked_at TEXT
);

builder_tasks(
  id TEXT PRIMARY KEY,
  release_id TEXT NOT NULL,
  generation INTEGER NOT NULL,
  state TEXT NOT NULL,
  attempt INTEGER NOT NULL CHECK(attempt>0),
  input_bundle_sha256 TEXT NOT NULL,
  input_theme_digest TEXT NOT NULL,
  runtime_digest TEXT NOT NULL,
  claimed_at TEXT, lease_expires_at TEXT, device_id TEXT,
  output_sha256 TEXT, output_path TEXT,
  error_code TEXT, error_message TEXT,
  created_at TEXT NOT NULL, updated_at TEXT NOT NULL
);

CREATE INDEX builder_tasks_state ON builder_tasks(state, created_at);
CREATE INDEX builder_devices_state ON builder_devices(state, last_seen_at);
```

`go_artifact_builds` 增加：

```sql
ALTER TABLE go_artifact_builds ADD COLUMN built_by TEXT NOT NULL DEFAULT '';
ALTER TABLE go_artifact_builds ADD COLUMN builder_task_id TEXT;
```

`built_by` 是 JSON 文本，不参与任何摘要；`builder_task_id` 与 `executor_task_id` 互斥，二者之一非空。

## 10. 协议

完整端点、请求/响应 JSON、错误码、限流与幂等规则见 [Windows 本机构建器实施契约](windows-builder-implementation-contract.md)。本文只定形状：

- 设备侧：`/api/builder/v1/{pair,heartbeat,tasks/claim,tasks/{id}/input/{name},tasks/{id}/result,tasks/{id}/fail,tasks/{id}/extend}`，`Authorization: Bearer <device-token>`，无 Cookie、无 CSRF。
- 管理侧：`/api/admin/builder/{pairing-codes,devices,tasks}` 与既有 `/api/admin/settings` 的 `build.placement`。

## 11. 非目标

- 不做浏览器内构建（见附录 A）。
- 不让客户端直连 Cloudflare / EdgeOne 部署（凭据、容量预检、每目标状态机、unknown 核对都在服务端）。
- 不动 Node 兼容核心 `apps/server` 的构建路径：它遇到 builder placement 直接返回 `409 BUILDER_UNSUPPORTED`，并在文档里写清。
- 不做多租户，不做「任何人可当构建机」。
- 不改 `runtimeDigest` 算法。

## 12. 本轮不做与未闭合项

| 项 | 状态 | 说明 |
|---|---|---|
| 2 GiB 实例峰值内存实测 | **未执行** | 本机没有可用容器运行时，也没有 2 GiB 目标机；P6a 只完成了服务端全链路的进程内验收。 |
| 真实 Windows 上的完整构建 | **未执行** | 本机未开启符号链接权限，`apps/site/scripts/build.mjs` 创建 `node_modules` 链接时报 `EPERM`；`doctor` 的前提项已在本机用 Node 24.20.0 全绿。 |
| 主题预览接入 builder | **本轮不做** | 预览仍走容器/runner；本通道只接发布。后台在 preview 请求上返回 `BUILDER_UNSUPPORTED` 或保持容器路径，写进交接。 |
| 构建器分发包与自更新（P6b） | 可选，**未做** | 命令保持「从仓库检出运行」。 |
| 严格模式（trusted-local） | 后续选项 | 需要核心支持多构建运行时集合，改动面见 4.3。 |
| 多设备负载均衡 | 不做 | 先只支持「一台在职」，其余置 standby。 |
| 托盘/安装器 | 不做 | 命令行 + 可选本机状态页。 |

## 附录 A：为什么不做浏览器内构建

1. `lightningcss` 只有各平台原生包（`package-lock.json` 中无 wasm 兜底），Astro 的 CSS 转换在纯浏览器环境无法完成。
2. `pagefind` 的 Node API 调平台原生命令（`@pagefind/windows-x64` 等），搜索索引是构建必做项，跳过等于砍功能。
3. 执行器强制 Node 24.20.0，浏览器无法保证；构建峰值 1–1.5 GiB，WASM 线性内存与 OPFS 不够稳。

结论：浏览器适合「改主题看效果」，不适合作为发布路径；正确形态是浏览器 UI + 本机小服务（本方案）。

## 附录 B：Windows 本机已知限制

- 无符号链接权限：涉及 symlink 的构建/打包步骤在本机失败属环境限制，以 `go-core` 流水线为准。
- 无 POSIX 权限位：`mode: 0o600` 等在本机被忽略，不影响产物内容。
- 缺 ClamAV：扫描相关用例跳过，不当成通过。
- `fsync`/`EBUSY`：Windows 上偶发，重试或改用 `FILE_FLAG_WRITE_THROUGH` 之外的路径；不因此放宽服务端校验。
- Windows Defender 首次构建 3–5 分钟：`doctor` 提示把工作目录加入排除项；不把超时设得刚好卡线。
