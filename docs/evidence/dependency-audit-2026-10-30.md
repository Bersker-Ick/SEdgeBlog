# 依赖告警对齐 Dependabot（2026-10-30）

## 结论

GitHub 默认分支的 17 条 Dependabot 告警（5 high / 5 medium / 7 low）里 **14 条已修**，剩 3 条全部是 `go-jose/v3`：上游 v3 线没有修复版本、fosite 最新版仍依赖它，而这组代码在当前配置下不在请求路径上。处置方式是把可达性写成门禁（CI 增 `govulncheck`）并记录重启条件，不是放宽阈值。

修完后三个 npm 清单的 `npm audit` 都是 **0 vulnerabilities**（此前根清单 4 low、`tools/media-legacy` 2 high、`tools/preflight` 1 medium）。

## 为什么本机只报 4 条、GitHub 报 17 条

两边统计范围不同，不是谁错：

| 来源 | 覆盖范围 | 当时的结论 |
| --- | --- | --- |
| `npm audit`（根目录） | 只扫根 `package-lock.json`，看不到 Go 模块与 `tools/*` 的独立锁文件 | 4 low（KaTeX 链的 4 个节点） |
| Dependabot | 所有清单：`apps/core-go/go.mod`、根锁、`tools/preflight`、`tools/media-legacy`，加上 `apps/site`、`apps/admin` 的 `package.json` | 17 条：Go 11 + npm 6 |

同一条 KaTeX 依赖链，`npm audit` 按 4 个节点各报一条，Dependabot 只在链头 `katex` 报一条——所以数字不能直接比。

## 17 条的明细与处置

| 包 | 条数 | 等级 | 旧 → 新 | 公告 |
| --- | --- | --- | --- | --- |
| `google.golang.org/grpc` | 3 | 2 high / 1 medium | 1.82.1 → **1.85.0** | GHSA-2v4p-qf9q-27wj（缺 `:authority`/`Host` 崩溃）、GHSA-vp52-pcj8-j9qc（HTTP/2 DATA 分片堆耗尽）、GHSA-qc2q-p7wx-3px3（xDS RBAC 大小写绕过） |
| `go.opentelemetry.io/otel*`（sdk / otlptrace / otlptracehttp / zipkin） | 4 | low | 1.43.0 → **1.47.0** | GHSA-8wmf-6v46-5gfg（导出器配置日志泄露 endpoint URL） |
| `github.com/go-chi/chi/v5` | 1 | medium | 5.2.4 → **5.5.0** | GHSA-j6qf-3m9c-vwj3（`ClientIPFromXFF` 可被 `X-Forwarded-For` 伪造） |
| `katex` | 3 | low | 0.16.47 → **0.19.1** | GHSA-238p-pmpm-9mq7（既有原型污染可绕过 trust 限制） |
| `sharp` | 1 | high | 0.35.4 → **0.35.5** | GHSA-wq5f-xc86-pv6w（librsvg CVE-2026-96889） |
| `zod` | 1 | high | 4.5.4 → **4.6.6** | GHSA-mrhx-c7xc-m3w5（超大受限集合校验时内存耗尽） |
| `qs` | 1 | medium | 6.16.0 → **6.17.1** | GHSA-6pq8-jhm2-2vcw（`arrayFormat: 'comma'` 下不可调用的 `toString`） |
| `github.com/go-jose/go-jose/v3` | 3 | 1 high / 2 medium | 3.0.5，**无修复版** | GHSA-mgcc-cww5-fp2q（解析含 RSA 公钥的 JWK 时 DoS）、GHSA-vvm8-gf78-28g4（JSON 解析 panic）、GHSA-4w3g-jfj2-cw2q（CBC-HMAC 处理 panic） |

`sharp` 与 `zod` 在 `tools/media-legacy`，`qs` 在 `tools/preflight`（传递依赖），其余 npm 三条是根/site/admin 的同一份 `katex`。

### 上一轮为什么只升到 1.82.1

`grpc` 1.82.1 是按 CNB TCA 的告警修的（当时只有 CVE-2026-33186 那条）。GitHub Advisory DB 后来补了 `≥1.82.2` 与 `≥1.83.1` 两档要求，所以还要再抬一次——**是漏洞库收录进度不同，不是上一轮修错**。1.85.0 一次覆盖三条。

### KaTeX 这条链现在可以升了（更正上一份证据）

上一份[依赖审计证据](dependency-audit-2026-10-29.md)把 KaTeX 列为「保留项」，理由是 `rehype-katex` 的最新版 7.0.1 只接受 `katex ^0.16.0`。两处需要更正：

1. 那个约束是 `rehype-katex` 的**直接依赖**（`dependencies.katex`），不是 peer 声明——所以它没法靠 peer 宽松度放过，但可以用 npm 的 `overrides` 强制提升。
2. 上一份写「升到 0.19 会破坏 peer」，据此判断不可行；实际用 `overrides: { "katex": "0.19.1" }` 加三处直接依赖钉版后就成立，渲染行为已实测（见「验证」）。

`rehype-katex` 7.0.1 仍在调用 `katex.renderToString`，0.19.1 的导出没有变化；`katex/dist/katex.min.css` 路径也不变，`apps/site` 的样式导入不受影响。

因为站点构建只能在 Linux 上跑（`symlink` 权限），新增 `tests/render-math.test.ts` 守住这条契约：行内 `$…$`、块级 `$$…$$`、`\begin{aligned}` 必须正常渲染且零告警，坏公式降级为 `katex-error` 且只告警一次。该用例在任何平台都能跑，之后再动 KaTeX 或 override 会立刻变红。

## go-jose/v3：为什么不动代码

**上游没有修复版。** v3 线最新就是 3.0.5（正好是受影响上界），公告的 `first_patched_version` 为空；依赖来源是 `internal/security → ory/fosite v0.49.0 → go-jose/v3`，而 fosite 最新发布版就是 0.49.0，`master` 分支的 `go.mod` 仍写 `go-jose/v3 v3.0.3`。跨大版本 `replace` 也不可行：v4 的模块路径与 import 路径都是 `github.com/go-jose/go-jose/v4`。

**但它不在请求路径上。** 三条公告的前提分别是「解析含 RSA 公钥的 JWK」「解析 JWT 的 JSON」「CBC-HMAC 解密」，都需要 fosite 的 JWT/JWK 策略在跑。本项目的实际配置：

- `internal/security/agent_oauth.go` 只用 `compose.NewOAuth2HMACStrategy`（不透明 HMAC 令牌）+ `OAuth2AuthorizeExplicitFactory` / `OAuth2RefreshTokenGrantFactory` / `OAuth2PKCEFactory` / `OAuth2TokenIntrospectionFactory`，没有 `JWTStrategy`，没有 `OpenIDConnectTokenType`。
- 客户端是 `fosite.DefaultClient`，不带 `JWKS`/`JWKSURI`，因此没有 `private_key_jwt`；OAuth 元数据里 `token_endpoint_auth_methods_supported` 是 `none`。
- `grep -rn "jose\." apps/core-go/internal` 没有任何直接调用。
- `go list -deps ./internal/security` 确实包含 `go-jose/v3` 的 4 个包——即代码在二进制里，但没有可达的调用路径。

因此处置是：模块保留、告警按「不可达」记录，并用 CI 的 `govulncheck` 阶段持续复核（它只报符号可达的漏洞函数）。**重启条件**：fosite 迁移到 `go-jose/v4` 后升级它；或者本项目自研 OAuth2 端点替换 fosite（`agent_oauth.go` 320 行，属安全敏感改造，不为了满足扫描器而做）。

## 门禁补强（这次真正让 17 条长期隐身的原因）

原来的唯一依赖门禁是根目录 `npm audit --audit-level=high`，它既看不到 Go 模块，也看不到两个 `tools/*` 锁文件——所以 11 条 Go 告警在 CI 里从来没露过面，`go-core` 全绿并不代表 Go 依赖无已知漏洞。三处补强：

1. `npm run audit:dependencies` 扩成三段：根、`tools/preflight`、`tools/media-legacy`（后两者用 `--package-lock-only`，不需要先安装）。
2. 新增 `tools/generate-dependency-licenses.mjs` 与 `npm run check:dependency-licenses`，进 `npm run verify`。`docs/dependency-licenses.json` 此前是手工维护的，已经落后四轮升级（根 `sharp` 还写着 0.35.4、`astro` 还写着 7.3.1），现在由锁文件生成、可校验。
3. `.cnb.yml` 的 `go-core` 增加阶段「Go 依赖漏洞（按符号可达性）」：`govulncheck@v1.9.0 ./...`。放在 Linux 镜像里跑，是因为本机 Windows 编译不了 `internal/runner`/`updatefeed`（`syscall.Flock`/`unix.*`），`govulncheck` 连类型检查都过不去。

## 追加（2026-10-31）：minimatch 的 globparts DoS

上表验证跑完之后，`npm audit` 的结论变了：katex 那 4 条 low 消失，同时冒出 **13 条 moderate**，根因只有一个——`minimatch < 11.0.1`（GHSA-g3hv-75wg-m249，globparts 放大导致 DoS）。13 条是 eslint 链路各节点各自复述同一条，实际只有一份 `minimatch@10.2.6`，被 `eslint@10.11.0` 与 `@typescript-eslint/typescript-estree@8.70.1` 共用。

这不是本轮改动引入的：advisory 在 2026-10-29 那次审计之后才进 npm 库，所以 10-30 的证据里没有它。

修法与 katex 同一思路，走 `overrides`：

- eslint 最新版 `10.14.0` 的依赖范围仍是 `minimatch: ^10.2.6`，不接受 11；`npm audit fix` 给的方案是**降到 `eslint@4.0.0`**，不能照做。
- `minimatch@11.0.3` 与 `10.2.6` 的模块形态完全一致（`type: module` + 双 CJS/ESM 导出，`engines` 同为 `18 || 20 || >=22`），所以覆盖后仍能被 eslint 的 `require` 路径加载。
- 覆盖后 `npm run lint` 0 error（1 条既有 `v-html` warning）、三清单 `0 vulnerabilities`、许可清单 880 个包，均已实测。

重启条件：等 eslint 把 `minimatch` 抬到 11 线后即可删掉这条 override。

## 验证

| 项 | 结果 |
| --- | --- |
| `npm run audit:dependencies` | 三个清单均 `found 0 vulnerabilities` |
| `npm run check:dependency-licenses` | 一致，879 个包（旧清单 838，落后四轮） |
| `katex` 渲染（`packages/render` 真实管线） | 行内、`$$…$$` display、`\begin{aligned}` 均正常输出 `katex`/`katex-display`/MathML；坏公式照旧降级为 `katex-error` + 一条 warning，不抛错 |
| `tests/render-math.test.ts`（新增） | 2/2 通过，把上面的渲染结论固化成跨平台用例 |
| `npm run check`（tsc） | 通过 |
| `npm run lint` | 0 error，1 warning（既有 `v-html`） |
| `npm run build -w @sedge/admin` | 通过 |
| `npm run check:bundles` | 通过（katex 0.19.1 未顶破预算） |
| `apps/core-go`：`go mod tidy -diff` | 无差异 |
| `apps/core-go`：`go build ./...` | 仅 `internal/installation`/`runner`/`updatefeed` 三个 Linux 专属包失败（基线一致） |
| `apps/core-go`：8 个可运行包的测试 | `database`/`security`/`notifications`/`content`/`interactions`/`analytics`/`writing`/`diagnostics` 全绿 |
| Go 许可清单 | 重生成并 `--check` 通过，101 个模块（新增 `otel/log`） |
| `npm test`（本机） | 498 项 / 475 通过 / 22 失败 / 1 跳过，失败全部落在既有 Windows 限制：`EPERM symlink` 20 处、ClamAV 的 `/usr/bin/true` 3 处、`0600` 权限位 2 处、`EBUSY` 2 处、`fsync EPERM` 1 处 |
| `git diff --check`、`check:repository`、`check:private`、`check:format` | 通过 |

本机跑不了的都在 Linux：站点与主题构建（`apps/site/scripts/build.mjs` 要 `symlink` 仓库 `node_modules`）、`govulncheck`、`verify:go` 里的竞态与接管演练、`Dockerfile.media-legacy` 的镜像构建。这些由 CNB 的 `go-core`、`validate`、`browser-e2e` 与 `image-*` 证明，结论补在本文件末尾。

## 未验证

- `Dockerfile.media-legacy` 的 `org.sedge.processor` 标签按 `${sharp.versions.sharp}-${sharp.versions.vips}` 的现行为 `sharp-0.35.5-vips-8.18.7-recipe-1`，其中 vips 版本取自本机 Windows 的 `0.35.5` 二进制；Linux 侧若仍是 8.18.6，标签会与运行时 `assetProcessorVersion()` 不一致（该标签当前只作元数据，无代码读取，但属于待核对项）。
- `tools/media-legacy` 与 `tools/preflight` 只更新了锁文件（`--package-lock-only`），没有在本机安装实际跑过；这两个目录的产物由手工构建的镜像与本地准备工具使用，不进 CI 产物。
