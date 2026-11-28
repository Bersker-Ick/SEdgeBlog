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
