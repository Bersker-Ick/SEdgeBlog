# Windows 本机构建器证据（2026-11-29）

只记录原始结果：命令、耗时、结论。跨天换新文件。不写服务器地址、令牌、配对码或私有内容。

## 环境

| 项 | 值 |
|---|---|
| 仓库 | `E:\Edgeblog\SEdgeBlog`（`main`，`origin` = fork） |
| 基线提交 | `b248dc4` |
| Node | `v24.14.0`（本机；`engines` 要求 `>=24.16.0 <25`，Go/TS 检查不受影响） |
| Go | `go1.27.4 windows/amd64`（`GOTOOLCHAIN=auto` 自动取得）；本机不编译核心，见下 |
| npm 依赖 | 首次 `npm ci` 走公网 registry，耗时异常；改用缓存重试 |

## P0 · 设计与契约冻结

命令与结果：

```
$ git diff --check
（无输出，exit 0）

$ npm run check:repository
仓库检查通过：1077 个路径，121 份当前 Markdown 文档。
elapsed=3.1s exit=0

$ node node_modules/tsx/dist/cli.mjs tools/check-private.ts
{"checkedFiles":1081,"mode":"paths+content","sources":[],"privateValuesChecked":0,"contentFilesScanned":1055,"contentMatches":0,"outputFilesScanned":0,"outputMatches":0,"allowlistEntries":10,"violations":0}
exit=0 elapsed=2.2s
```

本阶段不含实现代码，因此没有 Go/TS 测试可跑；`check:private` 的 1081 个文件已覆盖新增的两份文档。

### 本机限制（不当成代码缺陷，也不当成通过）

- Go 核心在本机无法编译：`internal/database` 直接依赖 `mattn/go-sqlite3`（cgo），`internal/runner`、`internal/updatefeed` 使用 `syscall.Flock`/`unix.Flock`，Windows 上没有对应实现。Go 验证改在 WSL Ubuntu（Linux + cgo + libvips）中执行，最终仍以 `go-core` 流水线为准。
- 本机 Node 为 24.14.0，而构建器契约要求 24.20.0；这只影响 P4 客户端的真机自检，不影响服务端。

## P1 · 设备配对与令牌鉴权

Go 验证在 WSL Ubuntu 中进行（本机 Windows 无 cgo/unix 支持）：

```
WSL 环境：Linux 6.6 x86_64 / go1.27.4 linux/amd64（官方 tarball）/ gcc 13.3.0 / libvips-dev 8.15.1 / GOPROXY=goproxy.cn
$ go vet ./...
（无输出，exit 0）

$ go test -race ./internal/builder/... ./internal/httpapi/...
ok  github.com/Sorkai/SEdgeBlog/apps/core-go/internal/builder   1.896s
ok  github.com/Sorkai/SEdgeBlog/apps/core-go/internal/httpapi  13.475s
TEST_EXIT=0
```

TS 与仓库检查（本机 Node 24.14.0）：

```
$ npm run check
tsc --noEmit && tsc -p packages/theme-sdk/tsconfig.json
exit=0 elapsed=19.8s

$ npm run lint
1 warning（apps/admin/src/components/VisualEditor.vue 既有的 v-html 警告），0 error

$ npm run check:repository
仓库检查通过：1082 个路径，122 份当前 Markdown 文档。

$ node --import tsx tools/check-private.ts
{"checkedFiles":1082,...,"violations":0}
```

契约生成：

```
$ node --import tsx tools/migration/export-go-contracts.ts
{"schemas":155,"nodes":992,"bindings":23}
连续两次运行输出一致（幂等）；go-bindings.lock.json 未变（没有新的绑定闭包）。
```

新增用例（`internal/builder/devices_test.go`，8 个）：配对码一次性、过期拒绝、并发同码只成功一次、令牌只存哈希、撤销后 401 且重复撤销幂等、未知设备撤销 404、心跳 drifted 判定、设备通道未知字段 400 / 未认证 401。

### 本阶段修正

- `builder_devices` 的 commit 列改名为 `source_commit`：SQLite 允许在 `CREATE TABLE` 里用 `commit` 作列名，但 `INSERT`/`UPDATE` 的列清单会把它当关键字报 `near "commit": syntax error`。对外 JSON 字段仍是 `commit`。

## P2 · 任务队列、租约与产物复验

原样结果（WSL Ubuntu，go1.27.4 + libvips 8.15.1；命令均带 GOFLAGS=-buildvcs=false）：

    $ go vet ./...
    VET=0

    $ go test -race ./internal/builder/... ./internal/build/... ./internal/releaseworker/... ./internal/httpapi/...
    ok  .../internal/builder          2.700s
    ok  .../internal/build            1.292s
    ok  .../internal/releaseworker    3.464s
    ok  .../internal/httpapi         13.958s
    TEST=0

    $ npm run check
    tsc --noEmit && tsc -p packages/theme-sdk/tsconfig.json
    exit=0

新增用例：

- builder：claim 返回冻结输入且 sha 一致、过期回收 attempt 递增到 failed、同 sha 幂等、异 sha 409、摘要不符 422 且保留 claim、校验失败置 failed、可重试 3 次停止、终态码立即停止、续租上限、后台任务列表不含载荷。
- build：placement=builder 时产物仍走原 finalize（_headers、release.json、manifest），builtBy 落盘且 go_artifact_builds.builder_task_id 有值；placement 解析失败不产生半成品。
- releaseworker：既有「传输中断保留运行中构建」用例改用显式列插入，适配 built_by/builder_task_id 两个新列。

契约生成：157 schemas / 1000 nodes（新增 BuilderClaimSchema、BuilderFailSchema）。

## P3 · 发布按构建位置选择执行环境

    $ go vet ./...
    VET=0

    $ go test -count=1 -race ./internal/builder/... ./internal/build/... ./internal/publishing/... ./internal/releaseworker/... ./internal/httpapi/...
    ok  .../internal/builder          3.112s
    ok  .../internal/build            1.393s
    ok  .../internal/publishing       4.859s
    ok  .../internal/releaseworker    3.927s
    ok  .../internal/httpapi         14.225s
    TEST=0

    $ npm run check   # tsc --noEmit 与 theme-sdk
    exit=0
    $ npm run lint
    1 warning (VisualEditor.vue 既有的 v-html)，0 error

新增用例：

- builder：Available 只认在线且 digest/commit 一致的设备；离线与 drifted 都返回不可用。
- publishing：RequireBuildDevice 返回 BUILDER_UNAVAILABLE 时 Queue 在冻结事务前失败。
- releaseworker：placement=builder 且 Build 返回 BUILDER_PENDING 时，发布状态为 awaiting_builder、job 回队且 deployments 表为空。

契约生成：157 schemas / 1006 nodes（SiteSettingsSchema 新增可选 build 字段，Go 绑定未新增闭包）。

已知边界：Node 兼容核心的 /api/admin/publish 在 builder placement 下返回 409 BUILDER_UNSUPPORTED；该分支由类型检查覆盖，尚无 Node 侧单测。

## P4 · Windows 客户端命令行与服务

    $ npm run check
    tsc --noEmit && tsc -p packages/theme-sdk/tsconfig.json
    exit=0

    $ npx tsx --test tests/builder-client.test.ts
    tests 8 / pass 8 / fail 0
    （参数解析、退避边界、sha256、doctor 六类漂移、状态文件、配对请求体、claim 204 与上传头、fail 日志截断）

本机真机 doctor（仓库外临时 Node 24.20.0，未提交）：

    OK    node           24.20.0
    OK    arch           x64
    OK    platform       win32
    OK    build-mode     digest 兼容模式
    OK    line-endings   core.autocrlf=false
    OK    node-modules   已安装
    OK    commit         1739656…
    OK    digest         aa8c5bbcc70e…
    结论：可以领取构建任务（exit 0）

本机原先 `git config core.autocrlf` 为 true，已在仓库本地改为 false 后重跑；没有改全局配置。

完整 `npm test`（Windows）：

    tests 531 / pass 503 / fail 27 / skipped 1

27 项失败全部落在已知本机限制：符号链接创建 EPERM（日志中 63 处）、媒体/ffmpeg、ClamAV、SMTP TLS 与部分权限断言；没有 builder 相关失败。权威结论以 CI 的 `validate` 与 `go-core` 为准。

依赖安装说明：本机 `npm ci` 在 `better-sqlite3` 的 node-gyp 阶段失败（无 MSVC 工具链，且预编译下载失败），改用 `npm ci --ignore-scripts --registry=<国内镜像>` 完成；客户端测试不需要该原生模块。

## P5 · 后台管理界面

    $ npm run check
    exit=0

    $ npm run build -w @sedge/admin
    ✓ built in 1.64s（Builder.vue 进入路由分包）

    $ node tools/check-bundle-budget.mjs
    分包预算检查通过 (exit 0)

    $ npx tsx --test apps/admin/tests/*.test.ts
    tests 118 / pass 118 / fail 0

    $ go vet ./...            # WSL
    VET=0
    $ go test -count=1 -race ./internal/publishing/... ./internal/releaseworker/... ./internal/httpapi/...
    ok  .../internal/publishing      7.185s
    ok  .../internal/releaseworker   5.422s
    ok  .../internal/httpapi        18.220s
    TEST=0

未在本机执行：窄屏与键盘可达的 Playwright 人工核对（本机无可用浏览器运行环境），交给 CI 的 browser-e2e。

## P6a · 端到端验收（本机可执行部分）

    $ go test -count=1 -race -run TestDeviceBuildEndToEnd ./internal/build/
    ok  github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build  2.504s

用例覆盖的链路：创建配对码 → 配对设备 → 冻结入队（bundle.json + theme.zip 落盘）→ 设备 claim 并在租约内下载两份输入并核对 sha256 → 上传 zip → 服务端解包、复验（必需文件/内容路由/pagefind/head/保留路径）→ finalize 写 `_headers`、`release.json`、manifest。断言：`builtBy` 记录设备名、`go_artifact_builds.builder_task_id` 有值、产物目录含 `index.html`。

四类场景的归属：

| 场景 | 证据 |
|---|---|
| 正常发布 | 本用例 |
| 重复上传 | P2 `TestUploadIsIdempotentAndRejectsDifferentDigest` |
| 设备超时 | P2 `TestClaimServesFrozenInputsAndExpiresToQueue`（attempt 递增到 failed）|
| 断网 | P2 退避与幂等上传用例；没有真机拔网线复现 |

未执行（不得当成通过）：

- 2 GiB 实例上的 `docker stats`/`dmesg` 峰值：本机 Docker 守护进程未运行，也没有 2 GiB 目标机。
- 真实 Windows 上的 Astro 构建：`apps/site/scripts/build.mjs` 在本机因无符号链接权限报 `EPERM`；Node 24.20.0 下的 `doctor` 已全绿，但构建本身没有跑成。
- P6b 分发包与自更新：未做。

结论：服务端对设备产物的完整复验与 finalize 链路已验证；「在低配服务器上实际省下多少内存」与「Windows 上真的能构建出站点」两件事仍缺真机证据，交接与设计文档都已标注。

## 推送与 CI 状态

    $ git push origin main
    b248dc4..90ababf  main -> main     # P0
    90ababf..f371fca  main -> main     # P1
    f371fca..a34c0cf  main -> main     # P2
    a34c0cf..1739656  main -> main     # P3
    1739656..6d7aad7  main -> main     # P4
    6d7aad7..409931e  main -> main     # P5
    409931e..24020cf  main -> main     # P6a

    $ npm run ci:status
    无法从 git 远端推断仓库路径，请设置 CNB_REPO=owner/repo（origin 是 GitHub fork）
    $ CNB_REPO=Bersker-Ick/SEdgeBlog node tools/ci/cnb-status.mjs
    读不到 ~/.cnb/token，先执行 cnb login

**CI 结论未能回填**：本机没有 CNB 登录凭据，工具也无法从 GitHub fork 推断 CNB 仓库。七次推送都成功，但「流水线是否真的跑起来、通过几条」没有证据；需要在本机 `cnb login` 后重跑 `npm run ci:status`，或由有权限的人补填。这条不算通过。

## 追加 · Windows 站点构建（junction + 清理重试）

修复前（同一台 Windows，未开开发者模式）：

    EPERM: operation not permitted, symlink node_modules -> %TEMP%\sedge-astro-*\node_modules
    EBUSY: resource busy or locked, rmdir %TEMP%\sedge-astro-*\apps\site

修复后：

    $ npx tsx --test tests/dream-site.test.ts
    tests 6 / pass 6 / fail 0（33.6s）
    其中「Dream 主题：仓库外冻结主题在四种布局下构建完整可校验静态产物」22.2s 通过

    $ npm run check   -> exit 0
    $ npm run lint    -> 1 warning（既有 v-html），0 error
    $ check:repository -> 1099 路径 / 122 文档通过
    $ check:private    -> 1099 文件，0 违规

改动：`apps/site/scripts/build.mjs` 在 win32+EPERM 时回退 junction；清理临时目录最多重试 5 次，最终失败只告警。Linux 路径不变。

## 追加 · 真实设备端到端构建（首次失败 → 修复后通过）

第一次发布（release `2e990b22`，generation 1）：

    builder_tasks: failed  BUILDER_OUTPUT_INVALID
    releases: failed  "产物未通过服务端校验：主题不得重复生成 html、head、标题或 canonical"

客户端自验通过、服务端拒绝，定位为 `checkHTMLHeads` 的字符串计数假阳性（页面内联脚本里出现 `<html` 字样）。改为 `golang.org/x/net/html` 解析后：

    $ go test -count=1 -race ./internal/build/...
    ok  .../internal/build  3.010s

修复后重新发布（release `d2acf631`，generation 2）：

    publish            202 resolved
    builder_tasks      verified  attempt 1
    releases           built
    jobs               succeeded
    客户端日志          领取任务 a5c07a7d → 已上传（106 个文件，1797909 字节）
    go_artifact_builds {"arch":"x64","deviceId":"c16aa7be-…","name":"书房台式机","nodeVersion":"24.20.0","platform":"win32","type":"builder"}
    manifest builtBy   同上
    产物目录           /opt/sedgeblog/data/releases/d2acf631-…/（含 release.json 与 manifest）

服务器运行时：executor `--describe` 为 commit `d14c5d3c…`、runtimeDigest `4110b8a0…`，与 Windows 客户端 `doctor` 的 digest-match / commit-match 一致。
