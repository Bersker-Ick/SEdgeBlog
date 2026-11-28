# 工具链与依赖升级方案

核对时间：2026-11-23。基线 `c4da6a1/main`。本文先给方案，批次 A 已按方案执行，执行结果与偏差写在对应小节。

## 执行状态

| 批次 | 状态 | 说明 |
| --- | --- | --- |
| A 安全补丁 | ✅ 2026-11-23 | 范围从 hono 扩到 astro 与 fast-xml-parser——升完 hono 后 audit 才显出这两条，见 P0-1 |
| B Go 依赖 | ✅ 2026-11-23 | 直接依赖 18 项；`-u=patch` 实际按 major 升级，连带换掉 `gobuffalo/pop` |
| C npm 低风险补丁 | ✅ 2026-11-28 | 直接依赖 23 项（比方案多出 hono 4.13.23 及若干前进的补丁号）；`vite` 8.4.0 属 minor 行为变化，留批次 D |
| D npm 行为变化项 | ✅ 2026-11-28 | `better-sqlite3` 13.2.0（改 prebuilds）、`pagefind` 1.6.0（ICU4X，行为实测不变）、`@playwright/test` 1.65.1（chromium 改 Chrome for Testing）、`vite` 8.4.0（worker chunk 进 manifest） |
| E 文档与环境 | ✅ 2026-11-28 | 本机 Node 24.22.3 + libvips 8.18.7 已补；`CONTRIBUTING.md` 写清 Node 切换、libvips 的 keg-only 坑与「缺组件时以 go-core 为准」；parity 状态与 go-jose 论证已复核 |

## 0. 先回答「Go 升到最新」

**不需要改。** 官方 `https://go.dev/dl/?mode=json&include=all` 当前最高稳定版就是 `go1.27.4`，没有更高补丁，1.28 连 rc 都没发（列表顶部仍是 `go1.27rc3`）。以下三处已经一致：

- 本机 `go version` → `go1.27.4`；
- `apps/core-go/go.mod` 的 `go 1.27.4`；
- 六个 Dockerfile 的 `golang:1.27.4-bookworm@sha256:4fa7c96…` 与 `.cnb.yml` 的 `golang:1.27.4`。

`tools/generate-go-notices.py --check` 通过（101 个模块），说明 `docs/go-dependency-licenses.json` 的 `goVersion` 也没有漂移。**结论：Go 工具链这条线没有可执行动作，风险不在这里，在下面。**

另外确认过 `govips@v2.20.0` 要求 `go 1.25.0`、`sigstore@v1.11.4` 要求 `go 1.27`、`mcp go-sdk@v1.8.0` 要求 `go 1.25.0`，都 ≤ 1.27.4，升级不会反向抬高 Go 版本要求。

## 1. 问题清单

### P0-1 Hono 落在已修复公告的影响区间（唯一真实安全洞）——已完成

> 已升到 4.13.20。用 4.13.14 临时对照：4 个编码行终止符路径中间件全部被跳过；4.13.20 全部生效。回归测试落在 `tests/hono-wildcard-middleware.test.ts`，断言真实 `createApp` 在这四种路径上仍输出 `/api/*` 第一层中间件的响应头，且未认证不返回 200。

`npm ls hono` = 4.13.14，而 **CVE-2026-126358 / GHSA-h7mg-cq63-vhpq** 的影响范围是 `>= 4.1.4, <= 4.13.15`，修复版 4.13.16，当前最新 4.13.20。

这个洞不是「理论存在」：它说的是 **RegExpRouter（默认 SmartRouter 会选它）在三种情况下跳过通配中间件**，其中一种就是 `app.use('/admin/*')` 这类挂在通配路径上的鉴权中间件不生效，未认证请求直接落到 handler 或 404。本仓库的用法正好踩在边界上：

| 位置 | 用法 | 相关性 |
| --- | --- | --- |
| `apps/server/src/app.ts:100/160/242` | `app.use('/api/*')`、`app.use('/api/admin/*')` | 鉴权与 zod 校验挂在这层，属于受影响模式 |
| `apps/server/src/theme-preview-server.ts:55` | `app.use('*')` | 直接命中「编码换行符导致通配不匹配」那一类 |
| 全局 | 没有 `/admin*`（无斜杠）形式的路由注册 | 第 2 种触发条件不成立，但不等于其他两种不成立 |

`@hono/node-server` 同期从 2.1.5 到 2.1.11，一并跟上。

**升完 hono 后 audit 又显出三条**（此前被 hono 的计数遮住，不是本次引入）：`astro <=7.4.6` 的动态标签名属性注入（GHSA-mh32-jxcr-mh9f）与 `@astrojs/node` 图片端点读大小写变体兄弟目录（GHSA-r3h5-4585-7x3w），以及 `fast-xml-parser <=5.11.2` 的二次方 CPU 消耗（GHSA-474x-hrwr-fgx4）。三条都是安全公告，已一并纳入 A 批次，分别升到 astro 7.4.13、fast-xml-parser 5.12.1——把「安全批次」留一半洞不合逻辑。

### P0-2 CI 注释把审计结论写反了

`.cnb.yml` 文件头的审计说明写着：

> 剩 4 条 low 全出自 KaTeX 0.16 那条链……要修就得等它发布支持 KaTeX 0.19 的版本

实际 `npm run audit:dependencies` 现在是 **4 条（1 low + 3 moderate），全部来自 hono**，KaTeX 已经被 `overrides` 顶到 0.19.1，那条链早就不存在了。数字「4」巧合对上了，内容完全是另一回事——这种注释比没有注释更危险，会让人认定「这 4 条是修不了的 low」而放过 P0-1。**已重写**，记录当前 0 条与该轮三条公告，保留「阈值不动、不红也要逐条核对」。

### P1 Go 直接依赖 27 项落后

`go list -u -m` 里 `not .Indirect` 的部分：

| 档次 | 模块 | 当前 → 目标 | 风险点 |
| --- | --- | --- | --- |
| 补丁 | `aliyun/alibabacloud-oss-go-sdk-v2` | 1.6.0 → 1.6.1 | 低 |
| 补丁 | `mattn/go-sqlite3` | 1.14.52 → 1.14.53 | 需重建 cgo |
| 补丁 | `go-webauthn/webauthn` | 0.18.0 → 0.18.2 | 登录路径，跑 security 用例 |
| 补丁 | `tencentyun/cos-go-sdk-v5` | 0.7.75 → 0.7.77 | 低 |
| 补丁 | `golang.org/x/{crypto,net,sys,text,mod}` | 见 `go list` | 安全相关，优先 |
| 次版本 | `golang.org/x/image` | 0.43.0 → 0.48.0 | 图像解码，`test:go:native` |
| 次版本 | `davidbyttow/govips/v2` | 2.18.0 → 2.20.0 | **需 libvips ≥ 8.10；bookworm 是 8.14，满足**；要跑媒体测试 |
| 次版本 | `sigstore/sigstore` | 1.10.6 → 1.11.4 | 在线更新签名验证，`tools/update-release/test_updater.py` + `check_updater.py` |
| 次版本 | `modelcontextprotocol/go-sdk` | 1.7.0 → 1.8.0 | AI 操作的 MCP 服务端 |
| 次版本 | `aws/aws-sdk-go-v2` + `credentials` + `service/s3` | 1.46.0/1.20.3/1.111.0 → 1.48.0/1.21.3/1.116.0 | S3 checksum 默认值有历史变更，跑存储用例 |
| 次版本 | `fxamacker/cbor/v2` | 2.9.3 → 2.10.0 | 更新回执编码 |
| 次版本 | `lukechampine.com/blake3` | 1.4.1 → 1.5.3 | 摘要计算，验证产物指纹不变 |
| 不动 | `chi`、`jsonschema-go`、`uuid`、`fosite`、`go-tuf/v2`、`yaml.v3` | — | 已是目标版本 |

### P1 npm 依赖 40 项落后，但 dist-tag 有坑

**Astro 的 `latest` 标签停在 7.4.1，实际最高补丁是 7.4.13（2026-11-18 发布）。** 所以 `npm outdated` 显示的是「current 7.4.4 > latest 7.4.1」，看起来像超前，其实落后 9 个补丁。

这意味着：

- 千万不要用 `npm update astro`，它按 `latest` 走会**降到 7.4.1**；
- 必须显式 `npm install astro@7.4.13 -w @sedge/site`；
- `apps/site/package.json` 现在是精确锁 `"7.4.4"`，升级后继续保持精确锁定，不要改成 `^`。

**Pagefind 1.5.2 → 1.6.0 是这批里唯一会改变行为的中风险项。** 1.6.0 把中日泰分词从旧依赖换成 ICU4X，官方说法是「与浏览器 `Intl.Segmenter` 的分词结果更接近」，但**分词结果变了就等于索引变了**。本仓库对 Pagefind 做了大量定制（`data-pagefind-body`/`ignore`/`meta`、集合列表页排除、瞬间独立成页、中文整词与词前缀命中），升级必须重建索引并重跑搜索断言，不能只看 CI 绿。

### P2 明确不做的大版本

| 包 | 当前 → 最新 | 为什么本轮不做 |
| --- | --- | --- |
| `typescript` | 6.0.3 → 7.0.2 | 7.x 是原生重写（tsgo），全仓类型检查基线与 `tsc --noEmit` 行为都会变，要单独一轮 |
| `vue-router` | 4.6.4 → 5.5.1 | 主版本，路由守卫与滚动行为变化，后台要回归 |
| `prettier-plugin-astro` | 0.14.1 → 1.1.2 | 格式化规则变，`format:audit` 会一次性红一片，得和全仓 reformat 一起做 |
| `@milkdown/kit` | 7.22.1 → 7.23.0 | 编辑器行为，需人工回归双模式编辑 |
| `@simplewebauthn/server` | 14.0.1 → 14.1.0 | 认证路径，需实体设备，当前没有设备验收条件 |

### P3 环境与文档一致性

1. **本机 Node 是 v22.23.3，`engines` 要求 `>=24.16.0 <25`。** 每次本地验证都得先切版本，这是「跑不起来」的头号原因，但一直只写在交接文档里。**已补装 24.22.3**，并用它跑完本轮全部前端验证。
2. **本机曾缺 `pkg-config` 与 `libvips`**：`go vet ./...`、`imageprocess` 测试、`govulncheck` 三样当时都跑不了。**2026-11-23 已补**（libvips 8.18.7，CI 是 8.14，govips 2.20 同时支持两者），现在 `go build ./...`、`go test ./internal/...`、`govulncheck` 均可本机跑通，只剩 `test:go:native` 需要 ffmpeg。注意 libarchive 是 keg-only，`PKG_CONFIG_PATH` 要带上它，否则 `pkg-config --cflags vips` 会断。
3. `docs/parity-upgrade-plan.md` 第 3 行仍写「状态：待评审」，而同文件第 187–193 行已经不是待评审了。**已改为已实施。**
4. `.cnb.yml` 的 `golang:1.27.4` 没有像六个 Dockerfile 那样锁 digest。注释解释了原因（生成脚本要比对版本），属于可接受的取舍，但要在方案里记一笔，免得下次又当成遗漏。

## 2. 分批执行

每批独立可验证、可回滚、可单独提交。顺序按「安全 > 工具链 > 前端行为 > 文档」。

### 批次 A：安全补丁 ✅ 2026-11-23

实际执行（比原计划多两个包，原因见 P0-1）：

```sh
npm install hono@4.13.20 @hono/node-server@2.1.11
npm install fast-xml-parser@5.12.1
npm install astro@7.4.13 -w @sedge/site
node tools/generate-dependency-licenses.mjs     # 依赖树变了，清单必须重生成
npm audit                                        # 0 vulnerabilities
```

`apps/site/package.json` 的 astro 继续保持精确锁定，没有改成 `^`——`latest` 标签停在 7.4.1，用范围约束随时可能被带到更低版本。

新增 `tests/hono-wildcard-middleware.test.ts`。它断言的不是「路由匹配了」，而是「第一层中间件确实跑了」：即使路径不合法返回 404，`Cache-Control: no-store` 与 `X-Content-Type-Options: nosniff` 也必须在。用 4.13.14 对照时这条测试会红，所以它防的是回归，不是给绿加一条。

验证结果：

| 检查 | 结果 |
| --- | --- |
| `npm audit` | 0 条（升级前 4 条） |
| `npm run check` / `lint` | 通过（lint 仅 1 条既有 `v-no-html` warning） |
| `npm test` | 523 项：522 通过、1 跳过、0 失败 |
| `check:ai` / `check:repository` / `check:private` | 通过（1071 路径、1045 文件扫描、0 违规） |
| `check:format` / `check:dependency-licenses` | 通过（909 个包） |
| admin 构建 + `check:bundles` | 通过 |
| `build -w @sedge/site` | 通过（空内容骨架构建，8 页） |
| `npx playwright test --project=chromium` | 8 项：7 通过、1 次重试后通过、0 失败 |

唯一未一次通过的是 `draft-recovery.spec.ts` 的「两个页面同时编辑」：`saveDraft` 等 `.save-state` 变「已保存」超时 45s，重试后通过。这是既有工时序 flaky（配置本来就设了 `retries: 1`），与本轮依赖无关——但值得记下来，它出现频率如果变高，要先查自动保存节流而不是查 hono。

回归重点（`/api/*` 鉴权、`/api/admin/*` 权限、预览服务器 `app.use('*')`）由新增测试 + security 单测 + step-up e2e 三处覆盖。

### 批次 B：Go 依赖 ✅ 2026-11-23

实际执行：

```sh
cd apps/core-go
go get -u=patch ./...                     # 直接依赖升到各自 major 内最新
go get github.com/aws/aws-sdk-go-v2/credentials@v1.21.3 \
       github.com/aws/aws-sdk-go-v2/service/s3@v1.116.0 \
       github.com/davidbyttow/govips/v2@v2.20.0 \
       github.com/fxamacker/cbor/v2@v2.10.0 \
       github.com/modelcontextprotocol/go-sdk@v1.8.0 \
       github.com/sigstore/sigstore@v1.11.4 \
       golang.org/x/crypto@v0.59.0 golang.org/x/image@v0.48.0 \
       golang.org/x/mod@v0.43.0 golang.org/x/net@v0.63.0 \
       golang.org/x/sys@v0.50.0 golang.org/x/text@v0.44.0 \
       lukechampine.com/blake3@v1.5.3
go mod tidy
python3 tools/generate-go-notices.py      # 101 → 102 个模块
```

**`-u=patch` 的真实语义是「升到同一 major 内最新」**，不是「只动补丁号」。所以 `aws-sdk-go-v2` 从 1.46 直接到了 1.48，`ory/x` 从 0.0.665 到 0.0.729，连带把 `gobuffalo/pop/v6` 换成了 `ory/pop/v6`。这不是意外，是 Go 把 v0/v1 里的 minor 当兼容升级处理。真正被这条排除的只有跨 major（比如 fosite 没有 v2、go-tuf 没有 v3）。

不推荐 `go get -u ./...` 的理由仍然成立：它会把 `cloud.google.com/go` 那条链从 v0.110 抬到 v0.123，diff 不可审。

验证结果：

| 项 | 结果 |
| --- | --- |
| `go build ./...`、`go vet ./...` | 通过 |
| `go test -race ./...` | 通过 |
| `npm run test:go:native` | 通过（本机新装 ffmpeg 9.0.2） |
| `govulncheck ./...` | 0 条符号可达 |
| `npm run verify:go` | 通过：HTTP 差分 36 例、接管演练 3 阶段 |
| `test_updater.py` | 4 项通过 |

`check_updater.py` 不是独立测试，它要 `--binary/--arch/--version/--commit/--evidence-directory`，属于发行流程的一步，这里跳过；对应能力由 `internal/updater` 的竞态测试覆盖。

口径不变：**本机 libvips 8.18.7、CI 8.14**，govips 的版本分支不同，最终以 `go-core` 流水线为准。

### 批次 C：npm 低风险补丁（半天）

一条命令收齐（保持 lock 可审）：

```sh
npm install \
  @codemirror/state@6.7.6 @smithy/node-http-handler@4.14.2 \
  @types/ali-oss@6.23.4 @types/node@26.6.6 @types/nodemailer@8.0.2 \
  @vitejs/plugin-vue@6.0.11 eslint@10.15.0 eslint-plugin-vue@10.12.1 \
  fast-xml-parser@5.12.1 file-type@22.3.0 globals@17.14.0 hash-wasm@4.13.0 \
  hast-util-to-text@4.0.5 nodemailer@10.6.1 otplib@13.6.0 \
  parse5-sax-parser@8.0.1 prettier@3.10.1 semver@7.8.6 shiki@4.6.0 \
  tar@7.5.23 tsx@4.23.15 typescript-eslint@8.73.0 unist-util-visit@5.2.0 \
  vite@8.3.8 vue@3.5.46 vue-tsc@3.3.14
```

升级后必须重新生成 npm 许可清单（`verify` 里含 `check:dependency-licenses`）：

```sh
node tools/generate-dependency-licenses.mjs
```

验证：`npm run check && npm run lint && npm test && npm run build -w @sedge/admin && npm run check:bundles`。shiki 升级会改代码高亮产物，顺手对一篇带代码块的文章做构建 diff。

### 批次 D：npm 行为变化项（1–2 天，单独提交）

四个包，每个都能让构建产物或断言变样，合在一起会分不清是哪個引起的。建议一个包一个提交：

1. **`better-sqlite3@13.2.0`**：原生模块，`npm rebuild` 后跑 `npm test`（SQLite 相关用例最多）。
2. **`astro@7.4.13`**（`-w @sedge/site`）：`npm run build -w @sedge/site` + 产物快照对比；注意别被 `latest` 标签带到 7.4.1。
3. **`pagefind@1.6.0`**（`-w @sedge/site`）：重建索引后跑 `tests/theme-search.test.ts` 与 `tests/dream-search.test.ts`（原文写的 `tests/search-quality.test.ts` 不存在），再用浏览器实拍中文查询（整词、词前缀、词中片段三种）。**注意：原文「词中片段不命中」的记载是错的**——2026-11-28 用 1.5.2 实测，`发模`（并发模型中间两字）与 `据库`（数据库后两字）都命中；1.6.0 下结果完全一致。索引体积也记一笔，1.6.0 顺带改了分词块大小。
4. **`@playwright/test@1.65.1`**：`npx playwright install` 重装三引擎，CI 的 `PLAYWRIGHT_DOWNLOAD_HOST` 镜像路径要确认仍有对应 revision。

`wrangler`、`@aws-sdk/client-s3`、`@simplewebauthn/server`、`@milkdown/kit` 可跟随这批或下一批，验证成本不高但要各自跑一次对应旅程。

### 批次 E：文档与环境（半天）

1. 改 `docs/parity-upgrade-plan.md` 第 3 行的状态，指向 §实施进度。
2. 在 `CONTRIBUTING.md` 写清 Node 版本切换（`fnm use 24` 或等价命令），以及「本机缺 libvips 时哪些检查必然失败、以哪条流水线为准」。
3. `CHANGELOG.md` 按 `## 2026-11-23` 单日期 + 多条 `###` 记录，注明每批的验证范围与未验证项（尤其 govulncheck 与 native 只在 CI 跑过）。
4. 如果决定装 `pkg-config` + `vips` 解锁本地验证，先单独确认——这会改本机环境，不属于仓库改动。

## 3. 不做的事

- **不动 Go 版本**：已是最新，改任何一处都会让三处版本声明失去一致性。
- **不跑 `npm audit fix --force`**：它会为了修 4 条 moderate 把依赖树按 semver 大版本重排，包括把 Astro 带到 `latest` 标签（7.4.1，降级）。
- **不用 `go get -u ./...`**：理由见批次 B。
- **不动 `typescript` / `vue-router` / `prettier-plugin-astro`**：理由见 P2。
- **不为了「绿」调 `audit:dependencies` 的阈值**：阈值是 high，hono 的 4 条本来就不会让它红，正因为不会红才需要人盯着——这也是 P0-2 那条注释必须改的原因。

## 4. 代码层闭合不了的（引用，不重复展开）

`docs/release-readiness.md` §4 的 12 项里，只有两项属于「代码已就绪、缺真实执行」：

- 搜索推送三条通道各跑一次真实请求（需站长凭据放 `/credentials/search`）；
- 后台「搜索推送」页的浏览器实拍。

其余（真实内容导入、域名切换、云存储实云、备份/SMTP/AI/Passkey、历史部署撤回、目标机压力、Claude Code 客户端、在线更新发行源、历史计数写入、最终授权）都需要环境或授权，不在本方案的修改范围内。依赖升级不会让它们前进一步，也不会让它们后退一步。

## 5. 建议的提交划分

| 批次 | 提交信息 | 预期 CI |
| --- | --- | --- |
| A | `fix(security): hono 升到 4.13.20，修通配中间件跳过鉴权` | 11/11 |
| A | `docs(ci): 审计注释按当前公告重写` | 11/11 |
| B | `chore(go): 直接依赖升到当前补丁与次版本` | go-core 为准 |
| C | `chore(deps): npm 直接依赖升到补丁与兼容次版本` | 11/11 |
| D1–D4 | `chore(deps): better-sqlite3 / astro / pagefind / playwright` 各一条 | 各自相关流水线 |
| E | `docs: 升级记录与环境前提` | 11/11 |

批次 A 应当先合，不要等其他批次——它是唯一带 CVE 的项。
