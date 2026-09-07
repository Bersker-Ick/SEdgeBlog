# Go 迁移开发验收记录 · 2026-09-07

本轮从 `2af82c3` 的 Node 实现开始，在独立合成库与本地 Docker 中开发和验收。生产内容导入、域名切换、旧站下线没有执行。本文件记录开发和本地验收，与目标环境的上线验收分开。

## 兼容与恢复

- 原 Node 基线导出 109 张表、157 个去重 endpoint，并核对实际 Hono 注册来源。后续新增接口单独维护，不改变历史编码语义。
- `tools/migration/run-http-differential.py` 启动两个真实监听核心；36 个请求场景逐项比较状态、响应和选定响应头。覆盖密码登录、会话、写作正常化、幂等重放/冲突、修订、模板及主要管理列表。双方都先执行 Node 的 analytics 初始化维护，避免测试装配差异。
- Go 有序 JSON、scrypt、AES-GCM、URL、契约正常化、provider 签名/摘要、容量指纹使用 Node 固定向量；共享 schema 图目前导出 80 项。新增规则未知时生成或校验失败。
- [接管与回退演练](../../tools/migration/takeover-rehearsal.md)使用原 Node 建库、Go 接管新增文章/修订/评论、Go 完整备份恢复，再回原 Node 继续写作。旧记录逐字段一致，新记录保留；素材和三个主题文件摘要、会话撤销、安全锁及执行世代轮换通过。

## 浏览器与生成站点

通过 Codex 内置浏览器操作独立 Go 容器后台：

1. 登录、文章列表、新建 Markdown 草稿、保存及自动保存通过。公式 `E=mc²`、Go 代码高亮、列表和中文标题在实际预览中显示。
2. 一次选择两张 JPEG，完成 Go/native 媒体处理并按 `photo-1.jpg`、`photo-2.jpg` 顺序插入。首张冷启动超过前端等待时间，使用“核对并重试”恢复；第二张等待首张完成后插入，无重复引用。刷新后的保存修订包含两张图片。
3. 发布目标为空，后台生成第 1 次发布并显示“已生成页面，尚未上线”；没有调用线上部署。
4. 用独立静态服务器提供该发布目录，停止 Go 核心后刷新文章；正文、公式、代码及两张图片继续可读。浏览器核对两图 `complete=true`、`naturalWidth=760`，归档可导航回文章。

5. 停止独立 runner 后，刷新后台并打开已保存文章；Worker 独立完成公式、代码高亮及图片预览。实际 iframe 元数据 `data-render-engine=browser`、`durationMs≈55.8`，截图排版正确。已修正 Vite 默认 browser 条件误选 DOM 依赖的问题，真实打包 Worker 在无 DOM 环境中的 Markdown/HTML 结果与共享渲染器对照通过。

6. PDF 分片上传修复后，通过“选择原文件继续”完成同一次操作；实际 native 检查后生成本地随站 PDF 版本。详情显示“上传时未启用病毒检查”及前往设置开启补扫的入口，下载文件/原件、版本选择可见；扫描保持关闭。扫描开关、独立补扫 clean/rejected 与隔离已在独立 Docker/HTTP 测试验证，未在该浏览器库修改策略。


## 集成增量与回归

- Go 分发许可覆盖 65 个模块及 Go 标准库，离线生成/篡改/Git 检出检查 5 项回归通过；core/runner/media/upload 四个许可检查镜像已构建并逐文件核对一致。
- HTTP 层设置并发、header/read/write deadline 和流式请求边界；正常与过载响应后的未读请求体排空也有实际 TCP 超时测试。管理员指标不使用高基数/私有标签。
- 前端取消或断开连接后的服务器预览持久登记清理；控制器取消相同 attempt 并等待终态确认，丢失 ACK、重启和清理重试已有测试。普通发布/媒体任务不进入该清理队列。
- 扫描策略切换、独立补扫、已拒绝素材下载/发布隔离和兼容 Node 回退验证通过。外发结果未知时保留目标屏障；补扫拒绝不抹去 provider 已接受但尚未核对的任务。
- 资源 CLI、cgroup 限制探测、配置生成/校验/诊断、SIGHUP 软热更新、旧修订任务及老任务优先级提升通过单测和实际容器/进程检查。
- 浏览器 PDF 上传暴露素材尾路径仍使用 ServeMux 通配语法的问题；HTTP 适配器现转换为 Chi 的多段通配并保留命名参数。新增真实 TCP 分片接收、原操作恢复、重复分片/完成、任务与补扫查询回归，避免只测服务方法而遗漏路由装配。

## 最终本地检查

- `npm run verify`：413 项测试通过，0 失败、0 跳过；类型、仓库/私有路径、主题和后台构建通过。构建保留编辑器/语言包体积提示，未把提示当成运行失败。
- Go `go vet ./...`、`go test -race -tags native ./...` 全模块通过；HTTP/素材新增真实 TCP 路由回归通过。
- `npm run test:migration:http`：36 个真实 Node/Go 请求对照通过；`npm run test:migration:takeover`：3 阶段接管/完整恢复/兼容 Node 新写入保留通过。
- `python3 tests/go-notices.test.py`：5 项通过；离线许可重生成检查通过。最终仓库检查 747 路径、70 当前 Markdown 文档，私有路径检查 0 违规，`git diff --check` 通过。

浏览器合成数据、工作盘和固定镜像保留；验收临时 core、runner 和静态服务器在交接前停止。生产与真实导出预览数据没有据本轮切换。

首次 GitHub CI 的 Node 校验与容器 smoke 成功，Go 任务在许可文本校验停止：Git 首次入库曾将上游 17 处 CRLF 归一化。已按 `.gitattributes` 重新暂存原文，核对 Git blob、工作区和官方 Linux Go 镜像输出字节一致；新增真实 Git 检出回归，修复提交 `131f7ba` 的 [Validate 34096611625](https://github.com/Sorkai/SEdgeBlog/actions/runs/34096611625) 三项任务全部成功；CI Node 412 通过、1 项因未安装 ffprobe/ClamAV 跳过（本机已通过）。Go 综合检查（含竞态、36 项 HTTP 对照、接管回退）与 native 检查均成功。

## 相关证据

- [素材与容器](go-assets-containers-2026-09-07.md)：native 图片、历史 Sharp 复现、容器权限与控制器边界。
- [资源矩阵](go-resource-matrix-2026-09-07.md)：双架构编译、compact 容器真实读写压力与尚缺整机验证。
- [上传隔离](go-upload-isolation-2026-09-07.md)：Linux `network=none` 上传容器、受限 Unix CONNECT、分片回执与重启恢复。

实云 Cloudflare/EdgeOne/COS/S3、SMTP 投递、实体 Passkey，以及真实 4/8/16 GiB 主机压力结果需要对应外部环境，不能用本地模拟服务或配置验证代替。已有 Node 测试、Go 单元/竞态、Docker、浏览器和生产证据分开记录。
