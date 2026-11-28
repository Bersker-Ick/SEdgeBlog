# 查询 CNB 的 CI 状态

日常验证跑在 CNB 云原生构建上，配置见[`.cnb.yml`](../.cnb.yml)。本文说明**为什么以前「有时能读、有时读不到」**，以及现在固定用哪条命令。

## 直接结论

```sh
npm run ci:status                    # main 上最近一次构建
npm run ci:status -- --sha 3ab7daf   # 指定提交（短 SHA 可用）
npm run ci:status -- --sn cnb-vmc-1k83op1ni
npm run ci:status -- --watch         # 轮询到全部结束
npm run ci:status -- --json          # 原始返回，给别的脚本吃
```

退出码：`0` 全部成功、`1` 有失败或取消、`2` 还有流水线没结束、`3` 查询本身出错（没登录、token 过期且刷新失败等）。所以 `npm run ci:status && echo ok` 这种写法是安全的。

输出长这样：

```
构建 cnb-56d-1k83okvtn  3ab7daf1  main  push  成功  6m59s  fix(security): 升级四个受影响依赖…

流水线                    状态      耗时      失败阶段
validate                  成功      3m40s
go-core                   成功      6m42s
browser-e2e               成功      5m38s
…
共 11 条流水线：11 成功、0 失败/取消、0 未结束
```

## 为什么以前「有时候能读、有时候不能」

**根因是 token 只有一天有效期，而只有 `cnb` CLI 会替你续期。**

`~/.cnb/token` 里存的是 `auths["cnb.cool"]` 一个对象：

| 字段 | 含义 |
| --- | --- |
| `access_token` | 调 API 的 Bearer token，约 24 小时有效 |
| `expires_at` | 过期时间（Unix 秒） |
| `refresh_token` | 用来换新 access_token，有效期更长 |
| `platform_url` | `https://cnb.cool`，刷新接口在这个域下 |
| `login_host` | `https://api.cnb.cool`，业务接口在这个域下 |
| `client_id` | `cnb_cli` |

`cnb` CLI 每次调用前会判断：没过期就直接用；过期了就拿 `refresh_token` 去换，换完写回同一个文件。**手写 `curl` 不会做这件事**——同一份 token，命令行里 `cnb xxx` 一直正常，隔天用 `curl -H "Authorization: Bearer …"` 就 401。看起来就像「CI 有时候能读有时候不能」，其实只是时间过去了。

这次排查还确认了两件容易踩的事：

1. **网页路径不是 `/-/build`。** 那次用内置浏览器打开 `https://cnb.cool/sorkai/SEdgeBlog/-/build` 得到「页面不存在或暂无访问权限」，两个原因叠在一起：路径不对，且内置浏览器没有 CNB 登录态。CNB 的构建页依赖登录 Cookie，用没登录的浏览器去看私有仓库一定是这个提示。
2. **API 只在 `api.cnb.cool`，不在 `cnb.cool`。** `https://api.cnb.cool/` 本身返回的是 OPENAPI Playground 页面，不是 JSON 根；真正的接口是 `https://api.cnb.cool/{owner}/{repo}/-/build/…`。拿 `cnb.cool/{repo}/-/build/logs` 去请求会 404，容易误判成「没有这个接口」。

## 底层接口

需要写别的脚本时可以直接用（都要 `Authorization: Bearer <access_token>`）。完整定义在 `https://api.cnb.cool/swagger.json`。

| 用途 | 接口 |
| --- | --- |
| 构建列表 | `GET /{owner}/{repo}/-/build/logs?targetRef=main&page_size=50` |
| 单次构建详情 | `GET /{owner}/{repo}/-/build/status/{sn}` |
| 某阶段日志 | `GET /{owner}/{repo}/-/build/logs/stage/{sn}/{pipelineId}/{stageId}` |
| 单条流水线日志 | `GET /{owner}/{repo}/-/build/logs/{sn}` |
| 手动触发 / 停止 | `POST /{owner}/{repo}/-/build/start`、`POST …/build/stop/{sn}` |

`build/logs` 支持的过滤参数：`sha`（**要求完整 40 位**）、`sn`、`targetRef`、`sourceRef`、`status`、`event`、`createTime`、`endTime`、`title`、`page`、`page_size`（默认 30，上限 100）。`sha` 传短 SHA 会直接查不到，所以脚本改成拉列表后本地按前缀匹配。

`build/status/{sn}` 返回的 `pipelinesStatus` 是一个以流水线 ID 为键的对象，每条含 `name`、`status`、`duration`、`metricDuration` 和 `stages[]`（每个 stage 也有 `status`、`duration`、`name`）。**失败时先从 `stages` 里找出红的那一步**，再去 `build/logs/stage/...` 取日志，比翻整份日志快得多。

状态取值：构建级是 `pending` / `success` / `error` / `cancel`；流水线级还会出现 `running` 之类。脚本把它们统一成「成功 / 失败 / 取消 / 等待 / 进行中」。

**构建级字段比流水线级晚一拍**：11 条流水线全绿后，`build/logs` 里的 `status` 仍可能是 `pending`（2026-11-28 实测，全绿后 6 分钟依然如此）。所以脚本显示的状态按 `pipelinesStatus` 统计推导，不直接取那个字段；`--json` 仍输出原始值。退出码一直用的是流水线级判定，没有受影响。

## 令牌刷新（脚本里已实现）

```text
POST https://cnb.cool/oauth2/token
Content-Type: application/x-www-form-urlencoded

grant_type=refresh_token&refresh_token=<refresh_token>&client_id=cnb_cli
```

响应给新的 `access_token`、`expires_in`、`refresh_token`。脚本把 `expires_at` 重算成 `now + expires_in` 并写回 `~/.cnb/token`，文件权限保持 `0600`。**刷新失败或没有 `refresh_token` 时，执行 `cnb login` 走设备授权流重新登录**——这是唯一需要人工介入的情况。

## 路径过滤：什么时候只有 1 条流水线

2026-11-28 起 `.cnb.yml` 的十条构建类流水线带 `ifModify`，只改 Markdown 时不跑：

| 改动类型 | 跑什么 | 大约耗时 |
| --- | --- | --- |
| 只改 `.md` | 只有 `validate` | 1.5–2.5 分钟 |
| 改了任何非 `.md` | 11 条全跑 | 5–6 分钟 |

`validate` 故意不过滤——它跑的 `check:repository` 与 `check:private` 正是检查 Markdown 文档本身的规则，跳过它等于把该防的放过。

排除规则用的是 `**` 加 `!(**/*.md)`、`!*.md`，只排除 Markdown，不排除整个 `docs/`：`docs/dependency-licenses.json`、`docs/go-dependency-licenses.json` 与 `.txt` 是门禁比对的产物，改它们必须重跑，而它们不是 `.md`。

**三个会退回全跑的情况**（都是「宁可多跑」方向）：

- 新建分支的 `push` 没有对比基准，平台忽略 `ifModify`；
- `tag_push` 不属于可统计变更的事件，打标签发版时全跑；
- 单次变更超过 300 个文件时，超限部分不参与匹配。

所以看到「11 条全跑」不一定是过滤失效，先看这次改动是不是上述三种之一。

## 边界

- **不要打印 token，也不要把 `~/.cnb/token` 复制进仓库或日志。** 里面是货真价实的凭证；`check:private` 扫的是仓库内容，扫不到你终端里的输出。
- **`--sha` 只搜最近 50 次 `main` 构建。** 更早的提交请从网页翻，或者把 `page_size` 调到 100（上限）。
- **`image-*` 与检查流水线是并行的，互不等待。** `latest` 标签只代表最新构建，不代表最新通过检查；判断能不能部署要看 `validate`、`go-core`、`browser-e2e` 与目标镜像那一条，不是看 `latest` 有没有更新。
- **`go-core` 有时会等较久**（本次 5 分钟以上仍显示「等待」）。它要装 libvips/ffmpeg 再编译，排在并行队列后面是正常的，不要当成卡死。
- **跳过的流水线算「已结束」。** 统计行会把它们单列为「跳过」，全部 `success` 或 `skipped` 时构建级状态显示成功，`--watch` 不会一直转。退出码 0 表示没有失败、也没有未完成。
