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
