# SEdgeBlog 上线前质量审计与加固报告（2026-11-29）

本报告记录针对 `/Users/sorkai/project/SEdgeBlog` 在 Linux / 1Panel（Docker Compose）正式部署前执行的系统性基线测试、自动化扫描、六大维度深度审计、分批修复与回归验证。

- **审计分支**：`audit/pre-deploy-hardening`（基于 `main` 切出）
- **验证环境**：macOS arm64，Node `v24.22.3`（`fnm use 24`），Go `1.27.4`，Python `3.15.0`，Docker `29.9.3`，libvips `8.18.7`，ffmpeg `9.0.2`
- **环境边界**：宿主层 Linux 权限位（`1000:1000` / `0600` / `docker.sock` GID）与 `prepare-hosted.sh` / `verify-hosted.sh` 实机运行以目标 Linux 服务器为准；本次未触碰 `资料/补充/`、`.local/` 真实凭据，未向现网域名、真实云桶或搜索推送真实端点发起写请求。

---

## 一、基线 vs 修复后量化对比

| 指标 / 门禁 | 审计前基线 | 修复后结果 |
| --- | --- | --- |
| `npm run verify` | 通过（523 单测：522 通过 / 1 跳过；首屏 141.5 KiB raw / 51.1 KiB gzip） | **通过**（523 单测：522 通过 / 1 跳过；首屏 141.5 KiB raw / 51.1 KiB gzip；1081 路径 / 0 隐私违规） |
| `npm run verify:go` | **失败**（`internal/themes` `TestPackageDigestMatchesExistingNodeThemes` 摘要失配） | **通过**（`go vet` + 全包 `go test -race` + 36 例 HTTP 差分 + 3 阶段接管演练全绿） |
| `npm run test:go:native` | **失败**（同上） | **通过**（含 libvips/ffmpeg 原生媒体测试全绿） |
| `npm run audit:dependencies` | 0 高危漏洞 | **0 高危漏洞**（3 份 lockfile 全绿） |
| `govulncheck ./...` | 0 条可达漏洞 | **0 条可达漏洞** |
| `shellcheck -S warning` | 5 处 `SC2154` 告警（`prepare-hosted.sh`） | **0 告警** |
| `hadolint Dockerfile.updater` | 1 处 `DL4006` 告警 | **0 告警** |
| `golangci-lint`（`SA4000` / `SA4006`） | 2 处 | **0 处** |
| 缺失单元测试的 Go 核心包 | `agentapi`、`apierr`、`updateprotocol`、`version` 均无测试 | **全部补齐单元测试** |
| `Security.vue` 认证边界 `any` | 9 处 | **0 处** |
| 本地残留构建缓存 | `themes/dream/.sedge/check-*`（5 目录，12 MiB） | **已清理**，并补齐 `.dockerignore` |

---

## 二、已修复问题清单（按优先级与提交记录）

### Batch 1 — P0 阻断项修复（`d462edf`）

1. **内置主题摘要基线失配**（`apps/core-go/internal/themes/testdata/builtin-digests.json`）：经 Node `inspectThemeDirectory` 与 Go 双端逐字节核对后同步 `paper`/`column`/`dream` 摘要，恢复 `verify:go` 与 `test:go:native` 全绿。
2. **搜索推送后台路由全线 403 与安全缺口**（`apps/core-go/internal/security/authorization.go`、`apps/core-go/internal/httpapi/search_push.go`、`apps/core-go/internal/httpapi/search_push_test.go`、`apps/core-go/internal/searchsubmit/service.go`）：
   - 将 `GET|PUT search-push`（`settings.manage`）与 `GET|POST releases/[^/]+/search-push(?:/retry)?`（`content.publish`）注册进 `capabilityRoutes`。
   - 为 `PUT /api/admin/search-push` 增加 `isStepUpRoute` 与处理内二次鉴权。
   - 移除响应中的真实宿主路径泄露（改为逻辑提示 `$SEDGE_ROOT/credentials/search`），并对设置/重试/凭据读取错误脱敏；新增完整 HTTP 集成测试。
3. **Docker 容器搜索推送凭据路径断裂**（`apps/core-go/internal/searchsubmit/config.go`、`compose.go.yml`、`deploy/go/compose.hosted.yml`）：支持 `SEDGE_SEARCH_CREDENTIALS_DIR` 环境变量（并回退到 `SEDGE_STORAGE_SECRETS_FILE` 同级 `search/` 目录），在两份 Go Compose 中统一声明 `SEDGE_SEARCH_CREDENTIALS_DIR: /storage-secrets/search`。
4. **`agentapi.planView` 运行期 nil-map panic**（`apps/core-go/internal/agentapi/plans.go`、`apps/core-go/internal/agentapi/service_test.go`）：初始化非空 map 防止空/损坏/`null` `plan_json` 触发 panic，并补齐 `internal/agentapi` 单元测试。
5. **Updater 异步 goroutine 失控与优雅停机缺陷**（`apps/core-go/internal/updater/engine.go`、`apps/core-go/internal/updater/actions.go`、`apps/core-go/cmd/sedge-updater/main.go`）：
   - 为 `Engine` 引入 `sync.WaitGroup` 与 `Shutdown(ctx)`，跟踪下载/应用/恢复异步 goroutine，停机时取消在途下载并等待在途切换安全收敛。
   - 为 `sedge-updater serve` 与 `gateway` 补齐 `SIGINT`/`SIGTERM` 优雅停机、HTTP 超时与 `MaxHeaderBytes`、`Serve` 错误通道，并记录所有 `save`/`rollback`/`restoreUnstopped` 落盘错误。

### Batch 2 — P1 安全边界加固（`cfe2623`）

1. **`TRUST_PROXY=1` 伪造 `X-Forwarded-For` 绕过限流**（`apps/core-go/internal/config/proxy.go`、`apps/core-go/internal/config/proxy_test.go`、`apps/core-go/internal/config/config.go`、`apps/server/src/security-routes.ts`）：Go 与 Node 统一改为**从右向左**解析 `X-Forwarded-For`（跳过可信代理跳），并支持 `TRUSTED_PROXY_CIDRS` 严格校验直连对端 IP。
2. **在线主题更新安装缺 step-up**（`apps/core-go/internal/security/authorization.go`、`apps/core-go/internal/httpapi/theme_updates.go`）：将 `/api/admin/theme-updates/install` 加入 `isStepUpRoute` 并在 `runThemeUpdate` 内对浏览器会话强制执行 `RequireStepUp`。
3. **搜索推送 SSRF 与重定向防护**（`apps/core-go/internal/searchsubmit/config.go`、`apps/core-go/internal/searchsubmit/client_test.go`）：禁止 HTTP 客户端跟随重定向（防止百度 query token 泄露与重定向 SSRF），在代理校验与 `DialContext` 中阻断云元数据及链路本地地址（`169.254.0.0/16`、`100.100.100.200`、`fe80::/10`、`fd00:ec2::254`、`metadata.google.internal`）。
4. **Go HTTP 中间件补齐 `Sec-Fetch-Site: cross-site` 拦截**（`apps/core-go/internal/httpapi/app.go`、`apps/core-go/internal/httpapi/app_test.go`）：与 Node 兼容核心对齐，拒绝带 `Sec-Fetch-Site: cross-site` 的非 `GET`/`HEAD` API 请求。

### Batch 3 — P1 Go 稳定性、并发锁与恢复一致性（`d2e349a`）

1. **`runner` 吞错与 warm 槽位卡死**（`apps/core-go/internal/runner/execution.go`、`apps/core-go/internal/runner/warm.go`）：记录 `saveLocked`/`saveWarmLocked` 错误；`cleanupWarmJob` 持久化失败时将槽位标记为 `stopping` 以触发回收而非永久停在 `busy`。
2. **`installation` 控制文件与变更日志吞错**（`apps/core-go/internal/installation/changes.go`）：处理 `writeControl(false)`、`forgetChange()` 与 `Stop(ctx)` 错误。
3. **`database.TryTx` 与 `operations/worker` 心跳锁**（`apps/core-go/internal/database/store.go`、`apps/core-go/internal/operations/worker.go`）：`TryTx` 在恢复 `PRAGMA busy_timeout` 失败时通过 `driver.ErrBadConn` 丢弃连接并在 `Commit` 映射 `ErrWriterBusy`；`operations/worker` 检测到 `ops_lock` 心跳失败或 `RowsAffected != 1` 时立即取消执行上下文。
4. **Supervisor 强杀兜底与恢复一致性**（`apps/core-go/internal/updater/supervisor.go`、`apps/core-go/internal/operations/archive.go`）：`supervisor` 停机等待增加 35s 超时 + `SIGKILL` 兜底；`archive.go` 恢复时重置 `search_submissions` 中 `sending` 状态为 `queued`，并在释放缺失 `artifact_dir` 时同步将带待部署任务的 release/job 重置为 `queued`（与 Node `archive.ts` 对齐）。

### Batch 4 — P1 前端后台内存泄漏与交互缺陷（`55e3852`）

1. **组件卸载后永生轮询与定时器泄漏**（`apps/admin/src/views/Releases.vue`、`apps/admin/src/views/Plugins.vue`、`apps/admin/src/views/Editor.vue`、`apps/admin/src/views/ContentList.vue`）：补齐 `disposed`/`destroyed`/`loadVersion` 守卫与 `onBeforeUnmount` 清理。
2. **后台状态与编辑器竞态修复**（`apps/admin/src/views/SearchPush.vue`、`apps/admin/src/components/AssetLibrary.vue`、`apps/admin/src/components/SchedulePublish.vue`、`apps/admin/src/editor/milkdown.ts`）：
   - `SearchPush.vue`：仅在 `enabled && engines.google` 时校验 `GOOGLE_ACK`，补充 `busy` 防重入与未保存离开确认。
   - `AssetLibrary.vue`：轮询纳入 `'scanning'` 状态并遵守 `document.hidden`；`readJobs` 改用 `Promise.allSettled`。
   - `SchedulePublish.vue`：先清空 `pending.value` 再清理 `localStorage`。
   - `milkdown.ts`：修复块拖拽手柄闭包捕获陈旧 `pos`、`setDisabled` 刷新装饰与控件状态、`compositionend` 微任务补 `destroyed` 守卫、`applyDocument` 清理 `extraProtected`。

### Batch 5 — P2 纵深加固、单测补齐、强类型与卫生清理（`cd159cc`）

- `authorization.go`：`POST writing/templates` 修正为 `template.write`；`extensions/routes.go` 对 `token` 做 `html.EscapeString`。
- `operations/files.go`：`backup.Step(128)` 增加 `SQLITE_BUSY`/`SQLITE_LOCKED` 退避重试；`installation/process.go` 校验 `NewRequestWithContext` 错误；清理 `SA4000` / `SA4006` 静态告警。
- 新增 `internal/apierr/error_test.go`、`internal/updateprotocol/protocol_test.go`、`internal/version/version_test.go`。
- `tools/deploy/prepare-hosted.sh` 预声明 `id_*` 变量使 `shellcheck` 零告警；`Dockerfile.updater` 增加 `SHELL ["/bin/bash", "-o", "pipefail", "-c"]`；`.dockerignore` 补 `**/.workbuddy`、`**/__pycache__`、`**/*.pyc`；清理本地残留 `themes/dream/.sedge/`。
- `apps/admin/src/views/Security.vue` 消除全部 9 处 `any`，补齐强类型接口。

### 依赖更新（`f6ca0fa`）

- npm：`@codemirror/lang-markdown` `6.5.2 → 6.5.3`
- Go：`aws-sdk-go-v2` `v1.48.0 → v1.48.2`、`aws-sdk-go-v2/credentials` `v1.21.3 → v1.21.5`、`aws-sdk-go-v2/service/s3` `v1.116.0 → v1.116.2`、`go-tuf/v2` `v2.4.2 → v2.6.0`
- 同步刷新 `docs/dependency-licenses.json`、`docs/go-dependency-licenses.json` 与 `docs/go-third-party-notices.txt`，`npm audit` 与 `govulncheck` 均 0 漏洞。

---

## 三、生产服务器上线前手动确认清单

1. **域名与 HTTPS 反代**：在 1Panel（OpenResty/Nginx）为管理站配置 HTTPS 反代指向 `127.0.0.1:${SEDGE_PORT}`，透传 `X-Forwarded-For` 与 `X-Forwarded-Proto`，并按实际反代网段配置 `TRUST_PROXY=1` 与 `TRUSTED_PROXY_CIDRS`（如 `127.0.0.1/32,172.16.0.0/12`）。
2. **云凭据轮换与最小权限**：轮换此前测试用的 OSS/COS/S3 与 Cloudflare/EdgeOne 凭据；将搜索推送凭据放置于 `${SEDGE_ROOT}/credentials/search/`（权限 `0600`，属主 `1000:1000`）并在上线后对百度/IndexNow/Google 各执行一次真实推送验证。
3. **独立异地备份桶**：配置独立私有备份桶（不与图片桶混用），演练一次从异地备份恢复到临时目录。
4. **真实内容迁移与切换**：按 `docs/migration.md` 与 `docs/release-readiness.md` 在停写旧站后导出最终数据、核对 4 篇私有内容与 72 条历史媒体状态、写入 `legacy_stats`，验证静态前台核心离线可读后再切换正式域名。

---

## 四、Linux / 1Panel 正式部署执行步骤（Runbook）

```bash
# 1. 在 Linux 服务器登录私有镜像仓库（CNB 制品库按 docs/container-images.md 写 /root/.docker/config.json）
# 2. 用 CNB 构建产出的固定 sha-<8位> 标签生成全部私有配置与 .env（以 root 执行）
sudo bash tools/deploy/prepare-hosted.sh \
  --tag sha-<8位提交哈希> \
  --origin https://admin.example.com \
  --root /opt/sedgeblog \
  --profile standard

# 3. 若使用 1Panel 反代，在 /opt/sedgeblog/.env 追加（按实际反代网段调整）：
#    TRUST_PROXY=1
#    TRUSTED_PROXY_CIDRS=127.0.0.1/32,172.16.0.0/12

# 4. 【必须在启动编排前】初始化管理员账号（避免与 serve 争夺 SQLite 排他锁）
docker compose --env-file /opt/sedgeblog/.env -f /opt/sedgeblog/compose.hosted.yml \
  run --rm --no-deps -T core \
  setup --username=admin --password-file=/run/config/initial-password.txt

# 5. 记下 /opt/sedgeblog/config/initial-password.txt 后立即删除该文件
sudo rm -f /opt/sedgeblog/config/initial-password.txt

# 6. 在 1Panel「容器 → 编排 → 创建编排」名称填 sedgeblog-go，粘贴 /opt/sedgeblog/compose.hosted.yml
#    并填入 /opt/sedgeblog/.env 的环境变量后启动编排。

# 7. 配置 1Panel HTTPS 反代指向 127.0.0.1:3000，执行启动后只读自检：
sudo bash tools/deploy/verify-hosted.sh --root /opt/sedgeblog
```
