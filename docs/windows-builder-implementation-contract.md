# Windows 本机构建器实施契约

> 状态：冻结（P0）。设计背景见 [Windows 本机构建器设计](windows-builder-design.md)。
> 本文件是设备侧、管理侧、共享类型的**唯一契约**。实现与测试以本文件为准；改动契约必须先改本文件。

## 1. 通用约定

### 1.1 地址与鉴权

- 设备侧前缀：`/api/builder/v1/`。
- 鉴权：`Authorization: Bearer <device-token>`。令牌是 32 字节随机数的 base64url（无填充，43 字符），**只在配对响应里返回一次**；服务端只存 `sha256(token)` 的十六进制。
- 设备侧不使用 Cookie、不校验 CSRF、不经过管理会话中间件，也不进入维护门禁（与现有 `/api/internal/updates/` 同样处理）。
- 管理侧沿用现有 Cookie 会话 + CSRF，前缀 `/api/admin/builder`。

### 1.2 信封与内容类型

- 成功：`{"data": ...}`；失败：`{"error": {"code": "...", "message": "...", "details": ...}}`，`details` 可省略。
- 设备侧 JSON 请求必须 `Content-Type: application/json`；`result` 例外，为 `application/octet-stream`。
- JSON 请求体上限 64 KiB；`fail` 的 `log` 字段上限 1 MiB（整包上限 64 KiB + 1 MiB）。
- 时间一律 RFC3339（UTC，`Z` 结尾）。

### 1.3 限流（按设备计）

| 端点 | 上限 |
|---|---|
| `tasks/claim` | 30 次/分钟 |
| `tasks/{id}/result` | 6 次/分钟 |
| 其余设备端点 | 60 次/分钟 |

超限返回 `429 BUILDER_RATE_LIMITED`，带 `Retry-After` 秒数。

### 1.4 令牌与设备状态

- 设备记录状态列存 `pending` / `active` / `revoked`；`pending` 只是尚未使用的配对码，不是设备，不出现在设备列表里。对外的 `status` 是计算值：
  - `revoked`：已撤销；
  - `drifted`：`commit` 或 `runtimeDigest` 与服务端当前值不一致；
  - `offline`：`last_seen_at` 早于 90 秒前；
  - `online`：其余情况。
- 撤销立即生效：下一次请求返回 `401 BUILDER_TOKEN_INVALID`；在建任务被 `cancelled` 并回到队列。
- `drifted` 设备不参与派发，直到重新配对（产生新设备记录）。

## 2. 设备侧端点

### 2.1 配对

```
POST /api/builder/v1/pair
```

请求：

```json
{
  "code": "7Q2M9XK4TP8R5VWZ3YB6ND1HCFJ0SGAE",
  "name": "书房台式机",
  "commit": "b248dc4a1f0e5c9d2b7a6e4f3c1d0b9a8f7e6d5c",
  "nodeVersion": "24.20.0",
  "platform": "win32",
  "arch": "x64",
  "runtimeDigest": "64 位十六进制",
  "sourceManifestSha256": "64 位十六进制"
}
```

字段约束：

| 字段 | 约束 |
|---|---|
| `code` | 32 字符，来自管理员生成；10 分钟有效；仅可使用一次 |
| `name` | 1–64 字符，去掉首尾空白后非空 |
| `commit` | `^[a-f0-9]{7,64}$` |
| `nodeVersion` | `^\d+\.\d+\.\d+$` |
| `platform` | `win32` / `linux` / `darwin` |
| `arch` | `x64` / `arm64` |
| `runtimeDigest` | 64 位十六进制 |
| `sourceManifestSha256` | 64 位十六进制；与 `runtimeDigest` 使用的 `{path,sha256}` 列表做规范化 JSON 后的摘要 |

成功 `200`：

```json
{ "data": { "deviceId": "dev_...", "token": "43 字符 base64url", "serverCommit": "...", "serverNodeVersion": "24.20.0" } }
```

> `serverCommit` / `serverNodeVersion` 是本实现的补充字段，供客户端 `doctor` 在领取任务前比对；不改动请求形状。

失败：

| 码 | HTTP | 场景 |
|---|---|---|
| `BUILDER_PAIRING_CODE_INVALID` | 401 | 码不存在、已使用或已过期 |
| `VALIDATION` | 400 | 字段不合法 |
| `BUILDER_RATE_LIMITED` | 429 | 超限 |

并发使用同一码：只有一个成功，其余 `401 BUILDER_PAIRING_CODE_INVALID`。配对码在事务内以 `UPDATE … WHERE code_sha256=? AND state='unused'` 的影响行数为准。

审计：配对成功写 `security_events`（`builder.pair`），不记录令牌或配对码明文。

### 2.2 心跳

```
POST /api/builder/v1/heartbeat
```

请求：

```json
{ "commit": "...", "runtimeDigest": "...", "busy": false }
```

成功 `200`：

```json
{ "data": { "state": "online", "pendingTasks": 2, "serverTime": "2026-11-29T00:30:00Z", "serverCommit": "..." } }
```

- `state` ∈ `online` / `drifted` / `revoked`。
- `pendingTasks` 是全站队列深度，不含载荷，用于客户端退避提示。
- 每次心跳更新 `last_seen_at`；`revoked` 设备返回 401（令牌已失效），不再返回 `revoked`。

### 2.3 领取任务（长轮询）

```
POST /api/builder/v1/tasks/claim
{ "waitSeconds": 25 }
```

- `waitSeconds` 取值 0–50，缺省 0；超过 50 返回 `400 VALIDATION`。
- 无任务且等待结束时返回 `204 No Content`。
- 有任务时 `200`：

```json
{
  "data": {
    "task": {
      "id": "bld_...",
      "kind": "build",
      "releaseId": "rel_...",
      "generation": 7,
      "bundleSha256": "...",
      "themePackageDigest": "...",
      "runtimeDigest": "...",
      "input": {
        "files": [
          { "name": "bundle.json", "size": 12345, "sha256": "..." },
          { "name": "theme.zip", "size": 234567, "sha256": "..." }
        ]
      },
      "attempt": 1,
      "leaseExpiresAt": "2026-11-29T00:45:00Z"
    }
  }
}
```

规则：

- 设备已有未过期租约的在跑任务时，**返回该任务**而不是新任务（重连可恢复，不丢任务）。
- 抢占必须用条件更新：`UPDATE builder_tasks SET state='claimed', device_id=?, attempt=attempt+1, claimed_at=?, lease_expires_at=?, updated_at=? WHERE id=? AND state='queued'`，以影响行数为准；为 0 表示被别的设备抢走，继续找下一条。
- 长轮询期间**不得持有写事务**：每轮只做一次短事务，其余时间睡眠（建议 1 秒）。
- 每设备同时只允许 1 个在跑任务。
- 设备 `drifted` 返回 `409 BUILDER_DEVICE_DRIFTED`，不派发。

### 2.4 下载输入

```
GET /api/builder/v1/tasks/{id}/input/{name}
name ∈ { bundle.json, theme.zip }
```

- 成功 `200`，`Content-Type: application/octet-stream`，`Content-Length`，`X-Content-SHA256`。
- 只允许任务持有者、状态 `claimed`、租约未过期。
- 返回的字节与任务创建时冻结的 `bundle.json`（已去掉 `localAssets[].sourcePath`）与 `theme.zip` 一致。

失败：`404 BUILDER_TASK_NOT_FOUND`、`409 BUILDER_TASK_LEASE_LOST`、`403 BUILDER_TASK_FORBIDDEN`。

### 2.5 上传产物

```
POST /api/builder/v1/tasks/{id}/result
Content-Type: application/octet-stream
X-Content-SHA256: <64 位十六进制>
Body: zip 字节
```

- 上限 96 MiB（`archiveio.ArtifactLimits.Archive`）。超限 `413 BUILDER_OUTPUT_TOO_LARGE`，连接被截断，不落盘。
- 缺头或格式错误 → `400 VALIDATION`。
- 流式落盘并同时计算 sha256；与头不一致 → `422 BUILDER_OUTPUT_INVALID`（`details.reason="sha256_mismatch"`）。
- 服务端校验顺序（任一步失败即 `state='failed'` 并返回 `422 BUILDER_OUTPUT_INVALID`，`details.reason` 指到具体项）：
  1. 大小（96 MiB）；
  2. zip 条目数（15000）、单文件（25 MiB）、展开总量（160 MiB）、压缩比；
  3. 解包：禁符号链接、目录穿越、重复条目、大小写冲突；
  4. 保留路径：`_media/`、`_headers`、`_redirects`、`_worker.js`、`_routes.json`、`edgeone.json`；
  5. 私有文件：`.env*`、`*.sqlite|db|pem|key`、`.git`、`node_modules`；
  6. 路由完整性、`404.html`、`rss.xml`/`sitemap.xml`/`robots.txt`、`pagefind/`、PWA 资源（非预览时）、head 唯一、canonical、`data-pagefind-body`；
  7. 校验使用**冻结 bundle**（从 `releases.bundle` 读取），不是客户端声称的值。

成功 `200`：

```json
{ "data": { "state": "verified" } }
```

幂等：

| 情况 | 结果 |
|---|---|
| 已 `verified` 且 sha 相同 | `200 {state:"verified"}`，不重复落盘 |
| 已 `verified` 且 sha 不同 | `409 BUILDER_ALREADY_VERIFIED` |
| 租约已过期 | `409 BUILDER_TASK_LEASE_LOST`，需重新 claim |
| 非本设备任务 | `403 BUILDER_TASK_FORBIDDEN` |

服务端把 zip 落到 `DataDir/builder/<taskId>/output.zip`，先写 `.tmp` 再原子重命名。

### 2.6 上报失败

```
POST /api/builder/v1/tasks/{id}/fail
{ "code": "BUILDER_BUILD_FAILED", "message": "Astro 构建退出码 1", "log": "…≤1 MiB…" }
```

- `code` 必须是下表之一，否则 `400 VALIDATION`：
  - 可重试：`BUILDER_BUILD_FAILED`、`BUILDER_TIMEOUT`、`BUILDER_NETWORK`、`BUILDER_WORKDIR`
  - 终态：`BUILDER_RUNTIME_MISMATCH`、`BUILDER_INPUT_INVALID`、`BUILDER_UNSUPPORTED`
- 可重试且 `attempt < 3` → 任务回 `queued`（租约清空、设备解绑），响应 `{state:"queued"}`；
- 可重试且 `attempt >= 3` 或终态码 → `failed`，响应 `{state:"failed"}`，发布收敛为 `failed`。
- `log` 超过 1 MiB → `413 BUILDER_LOG_TOO_LARGE`；日志只保存在任务记录/工作目录，不进仓库。

### 2.7 续租

```
POST /api/builder/v1/tasks/{id}/extend
{}
```

成功 `200`：`{ "data": { "leaseExpiresAt": "..." } }`

- 每次续 15 分钟，自 `claimed_at` 起最多 60 分钟；到顶返回 `409 BUILDER_TASK_LEASE_LOST`（需要客户端尽快完成或上报失败）。

## 3. 管理侧端点

均要求现有管理会话；配对码生成与设备撤销按现有敏感操作规则要求 step-up。

| 方法 路径 | 说明 | 成功响应 |
|---|---|---|
| `POST /api/admin/builder/pairing-codes` | 生成一次性配对码（32 字符，10 分钟） | `{data:{code, expiresAt}}` |
| `GET /api/admin/builder/devices` | 设备列表 | `{data:{devices:[…]}}` |
| `DELETE /api/admin/builder/devices/{id}` | 撤销 | `{data:{state:"revoked"}}` |
| `GET /api/admin/builder/tasks?state=&limit=&cursor=` | 最近任务（只列无载荷元数据） | `{data:{tasks:[…], nextCursor}}` |
| `GET/PUT /api/admin/settings` | 新增 `build` 字段 | 现有设置响应 |

设备对象：

```json
{
  "id": "dev_...",
  "name": "书房台式机",
  "commit": "b248dc4…",
  "platform": "win32",
  "arch": "x64",
  "nodeVersion": "24.20.0",
  "runtimeDigestPrefix": "9f2c1a07",
  "status": "online",
  "lastSeenAt": "2026-11-29T00:29:40Z",
  "currentTask": { "id": "bld_...", "releaseId": "rel_...", "state": "claimed" },
  "createdAt": "2026-11-28T09:00:00Z"
}
```

任务列表项：

```json
{
  "id": "bld_...",
  "releaseId": "rel_...",
  "generation": 7,
  "state": "claimed",
  "attempt": 1,
  "deviceName": "书房台式机",
  "createdAt": "...",
  "updatedAt": "...",
  "errorCode": "",
  "errorMessage": ""
}
```

设置新增字段（`SiteSettingsSchema`）：

```json
{ "build": { "placement": "local", "allowLocalFallback": false } }
```

- `placement`：`local`（默认，容器内构建）或 `builder`（本机构建器）。
- `allowLocalFallback`：默认 `false`。为 `false` 时设备不可用直接失败，**不静默降级**。

## 4. 共享类型

- 设备、配对、任务、上传响应的类型定义在 `packages/contracts/src/builder.ts`，由 `packages/contracts/src/index.ts` 导出。
- Go 绑定由 `tools/migration/export-go-contracts.ts` 生成，更新 `tools/migration/go-bindings.lock.json`；**不手写第二套 schema**。
- 版本：`schemaVersion: 1` 用于设备/任务对象；新增字段必须可选，旧客户端忽略未知字段。

## 5. 错误码

| 码 | HTTP | 含义 |
|---|---|---|
| `BUILDER_UNAVAILABLE` | 409 | 没有在线且 commit/digest 一致的设备 |
| `BUILDER_DISABLED` | 409 | 站点未配置 builder placement |
| `BUILDER_UNSUPPORTED` | 409 | 请求落在不支持的实现上（Node 兼容核心、未接入的预览路径） |
| `BUILDER_DEVICE_DRIFTED` | 409 | 设备源码/运行时与登记不符 |
| `BUILDER_TOKEN_INVALID` | 401 | 令牌无效或已撤销 |
| `BUILDER_TASK_LEASE_LOST` | 409 | 租约已过期，需重新 claim |
| `BUILDER_OUTPUT_TOO_LARGE` | 413 | 产物 zip 超 96 MiB |
| `BUILDER_OUTPUT_INVALID` | 422 | 产物结构/校验失败（`details.reason` 给具体项） |
| `BUILDER_RUNTIME_MISMATCH` | 422 | 客户端算出的 runtimeDigest 与任务不符 |

本实现补充的辅助码：

| 码 | HTTP | 含义 |
|---|---|---|
| `BUILDER_PAIRING_CODE_INVALID` | 401 | 配对码不存在/已用/过期 |
| `BUILDER_ALREADY_VERIFIED` | 409 | 任务已验证，拒绝不同 sha 的二次上传 |
| `BUILDER_TASK_NOT_FOUND` | 404 | 任务不存在 |
| `BUILDER_TASK_FORBIDDEN` | 403 | 任务不属于本设备 |
| `BUILDER_LOG_TOO_LARGE` | 413 | `fail` 的日志超过 1 MiB |
| `BUILDER_RATE_LIMITED` | 429 | 超限 |

## 6. 与服务端校验的关系

- 客户端自验（`validateArtifactFiles`）只是提前失败，**不能替代**服务端复验；服务端对每个产物都跑第 2.5 节的完整顺序。
- 服务端不复用客户端上传的任何清单或摘要声明；只信自己算出的字节摘要与自己的解包结果。
- 产物大小上限、容量预检、逐目标部署顺序、unknown 结果先核对再动——全部保持现状。
