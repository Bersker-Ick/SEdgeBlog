# 依赖审计清零（2026-10-29）

> **2026-10-30 更正**：本文「保留项」把 KaTeX 判为不可升，依据是「`rehype-katex` 的 peer 声明是 `katex: ^0.16.0`」——那条约束其实是**直接依赖**，不是 peer。随后用 npm `overrides` 强制到 `katex 0.19.1` 并通过渲染验证，四条 low 已清零。另：`grpc 1.82.1` 之后 GitHub Advisory DB 又补了 `≥1.82.2`/`≥1.83.1` 两档要求，现已升到 1.85.0。详见 [Dependabot 对齐（2026-10-30）](dependency-audit-2026-10-30.md)。本文其余结论保留原样，不事后改写。

## 结论

`npm audit --audit-level=high` 从 **20 条公告（4 low、6 moderate、9 high、1 critical）** 降到 **4 条 low**，high 与 critical 归零。门禁阈值没有放宽，`package.json` 里的 `audit:dependencies` 仍是原来的 `npm audit --audit-level=high`。

剩下 4 条全部出自 KaTeX 0.16 那条链，**留着是受 peer 约束，不是漏改**，理由见「保留项」。

## 处理原则

1. 能靠补丁修的不动大版本；必须跨大版本的，用测试证明没坏。
2. 不放宽阈值、不写 `audit` 忽略列表来换绿灯。
3. 升不动的写清原因和重启条件，不静默略过。

## 直接依赖的四个版本钉（手工改）

| 包 | 旧 → 新 | 触发公告 | 影响面 |
| --- | --- | --- | --- |
| `astro` | 7.3.1 → 7.4.4 | GHSA-98hj-9722-w3j8（JSX/MDX 里未转义 `<script>`/`<style>` 的反射/存储型 XSS，moderate）、GHSA-mpr7-6m5w-76rw（View Transitions 的 CSS 注入，moderate） | `apps/site` 的静态构建 |
| `sharp` | 0.35.4 → 0.35.5 | GHSA-wq5f-xc86-pv6w（librsvg CVE-2026-96889，high） | 服务端图片处理、媒体图 |
| `wrangler` | 4.140.0 → 4.155.0 | 自身 moderate，并连带 `miniflare`/`undici`/`sharp` 三条 high | `packages/publisher` 的发布路径 |
| `happy-dom` | 20.14.0 → **21.0.4**（跨大版本） | GHSA-834v-8h66-3h79（CVE-2026-33943 的不完整修复，high）、GHSA-c8p4-j97h-3vg8（解析不可信 HTML 时 iframe/样式表 SSRF，high） | `apps/admin` 的 DOM 测试环境 |

`happy-dom` 没有停在审计建议的 20.14.6，因为那条 SSRF 公告的范围是 `<=20.14.6`——停在 20.14.6 等于没修。21.0.4 是真正修复的第一个版本，所以按大版本升。实测 `npm run test -w @sedge/admin` 118 项全过，两处 `new Window()` 的用法（`preview-media.test.ts`、`visual-editor.test.ts`，含真实 Milkdown/ProseMirror 实例）不受影响。

## 传递依赖（`npm audit fix`，均在 semver 范围内）

| 包 | 旧 → 新 | 最高等级 |
| --- | --- | --- |
| `dompurify` | 3.4.14 → 3.4.17 | **critical**（GHSA-cg2g-xh64-v4q7，SAFE_FOR_TEMPLATES 绕过；另有 high GHSA-mrv2-3pqr-j5jr）。上游是 `@milkdown/kit` → `@milkdown/components` |
| `nodemailer` | 10.0.0 → 10.3.0 | high（12 条，含 addressparser 的二次回溯 DoS、DNS 缓存跨租户 `servername` 复用） |
| `vite` | 8.2.2 → 8.3.5 | high（含 GHSA-9jrq-w75r-8gcw 跨源脚本执行、`?vite-wasm-instance` 泄露 `server.fs` 外文件前 4 字节） |
| `zod` | 4.5.4 → 4.6.7 | high（GHSA-mrhx-c7xc-m3w5，超大受限集合校验时内存耗尽） |
| `undici` | 8.10.2 → 8.12.3 | high（含 TLS 证书校验可被绕过的两条） |
| `devalue` | 5.9.2 → 6.0.3 | high（7 条，含 `uneval` 稀疏数组的 CPU 放大） |
| `source-map-js` | 1.2.1 → 1.2.2 | high（索引分段偏移导致的 event-loop DoS） |
| `hono` | 4.13.7 → 4.13.14 | moderate（`serveStatic` 二次解码绕过静态路径上的中间件） |
| `@hono/node-server` | 2.1.1 → 2.1.5 | moderate（同上，Node 适配层） |
| `qs` | 6.16.0 → 6.17.1 | moderate（`arrayFormat: 'comma'` 下不可调用的 `toString` 触发未捕获异常） |
| `smol-toml` | 1.8.0 → 1.9.1 | moderate（`parseKey` 每次重扫文档尾部的二次时间） |
| `miniflare` | 5.20260923.0-alpha → 5.20261023.2-beta | high（随 `wrangler` 升级） |

锁文件共 **135 个包版本变化、6 个新增、2 个移除**，`package-lock.json` 从 1022 行改写为 547 行。

## 保留项：4 条 low，全部来自 KaTeX

| 包 | 公告 | 为什么不动 |
| --- | --- | --- |
| `katex@0.16.47` | GHSA-238p-pmpm-9mq7（已存在的原型污染可绕过 trust 限制，low） | 修复版本是 **0.19.1**，跨两个大版本 |
| `rehype-katex@7.0.1` | 同上（依赖 `katex`） | 其 peer 声明是 `katex: ^0.16.0`，升到 0.19 会破坏 peer；npm 上 `rehype-katex` 最新仍是 7.0.1，没有支持 0.19 的版本 |
| `remark-math@6.0.0` → `micromark-extension-math` | 同上 | 同为 `katex` 的传递依赖 |

审计给出的「修复」是**降级** `rehype-katex` 到 1.2.0、`remark-math` 到 3.0.1，那是 2021–2022 年的旧版本，降下去会破坏现有渲染契约，不能当修复。

风险评估：该公告的前提是**已经存在原型污染**，本身不构成独立攻击面；本项目里 KaTeX 只处理作者自己在后台写的公式，`apps/site` 构建期走 `rehype-katex`，`apps/admin` 预览走 `katex.renderToString`。`--audit-level=high` 不因 low 失败，所以门禁不会因此变红。

重启条件：`rehype-katex` 发布支持 KaTeX 0.19 的版本后，一并升 `katex`/`rehype-katex`/`remark-math` 并跑站点构建与主题构建。

## 连带改动：后台分包预算

`npm run check:bundles` 在升级后报 `*updates*` 分块超限：

```
*updates* / assets/updates-*.js raw:  95.8 KiB > 92.8 KiB
*updates* / assets/updates-*.js gzip: 26.9 KiB > 25.4 KiB
```

这个分块的主体就是 `packages/contracts` 生成的 zod 校验器（产物里 `_zod` 出现 333 次）。`zod` 4.5.4 → 4.6.7 是安全修复要求的（最低修复版本 4.6.6，与 4.6.7 体积相同，钉到 4.6.6 省不下任何字节），其解包体积从 5.80 MB 涨到 6.15 MB（+6%），反映到分块就是 +3.0 KiB raw / +1.5 KiB gzip。

处置：把 `*updates*` 的上限从 `95000/26000` 调到 `100000/28200`，并在 `apps/admin/bundle-budget.json` 的 note 里写明触发原因、公告号与「不是新依赖，是审计修复本身」。**没有**改 `chunkSizeWarningLimit`，也没有动其他分块的预算——`index*`、`CodeEditor*`、`VisualEditor*`、`preview-worker*` 与首屏合计仍在原上限内（首屏 139.2 KiB / 144.5 KiB raw，50.0 / 52.7 KiB gzip）。

## 本地验证（Windows）

| 项 | 结果 |
| --- | --- |
| `npm ci` | 通过，锁文件与 `package.json` 一致（CI 走的就是这条路径） |
| `npm audit --audit-level=high` | 通过，4 条 low 不触发 |
| `npm run check`（tsc） | 通过 |
| `npm run lint` | 0 error、1 warning（既有） |
| `npm run test -w @sedge/admin` | 118/118 通过（happy-dom 21 的直接验证） |
| `npm test` | 失败项与升级前**逐条一致**，无新增；全部是本机 Windows 限制（见下） |
| `npm run build -w @sedge/admin` | 通过 |
| `npm run check:bundles` | 调整预算后通过 |
| `npm run build -w @sedge/site` | **本机跑不了**：`apps/site/scripts/build.mjs` 会 `symlink` 仓库 `node_modules`，Windows 无创建符号链接权限，报 `EPERM`。astro 7.4.4 的站点构建只能由 CNB 的 `confidentiality-output` / `validate` 流水线证明 |
| `git diff --check`、`check:repository`、`check:private`、`check:format` | 通过 |

本机 Windows 的既有失败（与升级前的 `.local/verify-20261029/node-test-after.log` 逐条比对，无新增）：

- `附件上传尚未启用，请联系管理员配置扫描组件` —— 本机无 ClamAV。
- `EPERM ... symlink` —— 主题构建与站点构建的 `node_modules` 链接。
- `EBUSY ... unlink` —— Windows 文件锁。
- `0600` 权限位断言 —— Windows 无 POSIX 权限位。

这些不是本次改动引入的，也不该为了让本机变绿去放宽。真正的判据是 CNB 上的 `validate`。

## 远端运行

第三轮构建 `cnb-073-1k63d9dsh`（提交 `b4ed41b`）**五条流水线全绿**，`validate` 第一次完整跑完：

| 项 | 结果 |
| --- | --- |
| `npm ci`（CNB，Linux） | 779 个包，29s |
| `npm run audit:dependencies` | 通过，`4 low severity vulnerabilities` 不触发 `--audit-level=high` |
| `npm run verify` | 108s：**497 项测试、496 通过、0 失败、1 跳过**；`tsc`、lint、主题 XSS、admin 构建、分包预算、站点构建全过 |
| 站点构建（`build -w @sedge/site`） | `8 page(s) built`，astro 7.4.4 的站点构建由此证明（本机 Windows 因 `symlink` 权限跑不了） |
| `check:format` | 通过 |

`browser-e2e` 是「通过但有 flaky」：`draft-recovery.spec.ts` 的「两个页面同时编辑同一篇文章时各自保留未保存正文」首次超时、`retry #1` 通过，23 passed / 1 flaky。计为 flaky，不当全绿。逐阶段耗时见[CNB 迁移证据](cnb-ci-2026-10-29.md)的「第三轮」小节。
