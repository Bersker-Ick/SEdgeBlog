# 双平台持久发布验证记录

2026-09-05 UTC，使用已授权的 `sedgeblog-preview` Cloudflare Pages 与 EdgeOne 测试项目，通过应用 `runWorkerOnce` 默认构建、发布、核对及清理适配器验证。数据为单篇合成文章 `/worker-proof`，与真实文章导入和生产数据库隔离。每次 worker 调度均关闭再打开 SQLite，发布身份和任务进度由数据库恢复。

## 已验证结果

| 阶段 | generation | Cloudflare | EdgeOne |
| --- | --- | --- | --- |
| 首次发布 revision 1 | 1 | 正文包含第一版标记 | 正文包含第一版标记 |
| 发布 revision 2 | 2 | 正文包含第二版标记 | 正文包含第二版标记 |
| 回滚第一版，创建新代次 | 3 | 正文恢复第一版标记 | 正文恢复第一版标记 |
| 撤回清理发布 | 4 | 当前正文返回 404 | 当前正文返回 404 |

撤回后，旧代次均被标记为 revoked，再请求回滚被拒绝。两个平台的构建和发布均由同一持久 worker 完成；此次正常流程没有用合成 provider 响应替代云服务。未知上传不重发的故障分支由单元测试覆盖，不将该测试描述为真实云故障注入。

EdgeOne 测试域需要平台临时访问凭据：服务端通过 API 取得临时令牌，再使用 Cookie 读取内容，凭据不进入浏览器、报告或数据库。读取指定历史部署时要求它自己的 `PreviewUrl`，缺失则失败，不能回落到当前站地址。

## 历史清理尚未完成

Cloudflare 的三个历史部署已通过删除 API 处理，随后部署查询返回 HTTP 404。但 2026-09-05T16:46:50Z 追加核对时，原历史域名仍可读取旧内容；其中旧正文与 `release.json` 均曾返回 200。因此撤销先前依据 API 删除成功生成的 `deleted` 判定，用修复后的真实 worker 重核后，三个任务均为 `unknown`。

EdgeOne 三个历史域名仍可读取旧正文。当前适配器没有已验证的历史部署删除接口，三个任务保持 `blocked`，没有宣称撤回已清除所有历史副本。

修复后的完成条件同时要求平台记录删除与历史资源不可读；原 URL 下的 `/release.json` 及冻结 manifest 中的全部公开文件必须返回 404/410，包括可能保留正文的 Pagefind 索引，以及 HTML 原文件路径、带斜杠和不带斜杠的目录别名。原 manifest 缺失或身份／摘要校验失败时保持 `unknown`，需要先从备份恢复清单。正常的同来源路径规范化重定向会继续核对，不接受跳转到其他来源替代原资源检查。API 记录已经 404 时不再重发 DELETE。持续传播延迟或平台能力缺失留在持久状态中，等待处理。

Cloudflare 文档将部署删除 API 与静态资源缓存行为分别定义；这里依据实际历史域名 HTTP 结果判定清理状态，不假定控制面删除等价于内容立即不可访问。参见 [Pages 资源服务与缓存](https://developers.cloudflare.com/pages/configuration/serving-pages/) 和 [预览部署](https://developers.cloudflare.com/pages/configuration/preview-deployments/)。

## 回执与复核

忽略目录 `.local/cloud-worker-proof/34e124d9-b716-4ad9-a461-0a68175fcd3f/` 保存隔离数据库、`report.json`、状态事件和 `history-access.json`。凭据位于独立私有环境文件，不进入回执。最终报告 outcome 为 `publish-revise-rollback-current-withdraw-passed-history-cleanup-incomplete`。

| generation | Cloudflare deployment ID | EdgeOne deployment ID |
| --- | --- | --- |
| 1 | `a72914a0-d790-4e8c-8c9d-21077a531a25` | `dp3bl36xifuv` |
| 2 | `d3ea786c-d3fb-4311-8ebb-b23068608c75` | `dpn76lh9dflo` |
| 3 | `3c8821c0-0ce5-41bf-866d-3f594e1ed8d3` | `dpu3pg2i9xw6` |
| 4 | `458a96a2-a6e9-400a-bb21-43bb1027b413` | `dpfhczpqkt34` |

最终仓库 TypeScript 检查和 41 项测试全部通过。回归覆盖 API 删除后正文仍可读、marker 已消失但正文仍存在、路径规范化、API 已 404 时禁止重复删除、所有历史路径消失后才完成，以及 EdgeOne 历史 URL 缺失时禁止读取当前站；还覆盖 manifest 缺失或身份不符、尾斜杠及 index.html 别名、Pagefind 残留。

完整 manifest 核对修复后的真实 worker 于 2026-09-05T16:55:46.315Z 再次运行，Cloudflare 三个历史清理仍为 `unknown`，EdgeOne 三个仍为 `blocked`；未出现清单缺失或校验失败，未将缓存残留标记为完成。
