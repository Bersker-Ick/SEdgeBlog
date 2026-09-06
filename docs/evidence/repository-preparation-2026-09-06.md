# 发布前仓库整理验证

日期：2026-09-06。整理前基线 `2ebd119`，私有 `main` 与 `origin/main` 一致，工作区干净。本轮没有修改业务源码、主数据库、运行中的核心/runner 配置或线上服务。

## 已完成的整理

- 历史 findings、task_plan、progress 归档至 `docs/archive/`，根文件改为当前状态；新建文档导航、协作指南和发布准备步骤，修正当前入口中的过期说明。
- 补充 Git 与 Docker 对数据库旁置文件、私钥、备份、测试报告、主题包和缓存的排除；保留 `.env.example`、源码、锁文件、fixture 和主题许可。
- 清除根目录与 `资料/` 下两份 `.DS_Store`。`.local/` 约 4 GB 的数据、配置、恢复材料保留，现有依赖和阅读预览产物保留。
- 配置样例改用媒体位置占位值并对齐 EdgeOne 默认变量；部署目标、主题目录、runner socket、ClamAV 病毒库及恢复安全锁步骤按代码补齐。
- 新增只读仓库检查与边界回归，`npm run verify` 统一本地和 CI 命令。本机凭据精确值扫描改为显式选项，CI 不读取本机私有资料。

## 本轮验证

| 检查 | 结果 |
| --- | --- |
| 仓库与文档 | 当前一方 Markdown 相对文件链接通过；未发现已跟踪的忽略路径；`.env.example`、锁文件及主题许可保持可跟踪 |
| 私有输入 | 精确比对本机已知 4 个凭据值，无命中；输出不包含原值。该检查不代表完整秘密扫描 |
| 原始来源 | `资料/MANIFEST.json` 的 8 份文件大小与 SHA-256 一致；3 份归档除提示及相对链接调整外逐字保留 |
| 基础验证 | `npm run verify` 通过：路径/链接检查、类型检查、397 项回归无失败无跳过（包含 4 项仓库规则回归）、后台构建 |
| 核心 Docker | `sedgeblog:release-prep` 构建成功；非 root UID 1000、只读根、登录/TOTP、102 文件本地构建、图片处理、重启持久和完整备份恢复通过；检查未发现私有输入 |
| Builder Docker | `sedgeblog-theme-builder:release-prep` 构建成功；实际运行镜像身份检查，与当前源码运行时摘要一致 |

Builder image ID：`sha256:9949b0fe172612b925368ec66e77e3ac2bde28a9111420706ea2dbe387ac26a5`。运行时摘要 `bc0125fc7da4a314c7f3ce63659c9a17954148b747bffbd4d1666703db492308`，与整理前相同；本轮文档与根脚本修改未改变已冻结的主题运行时。

本地日志保存在忽略目录 `.local/release-prep/`。核心 smoke 回执为 `.local/docker-smoke/sedgeblog-smoke-60a546bf.json`，测试创建的临时容器和卷已由脚本按归属清理。

## 结果的适用范围

后台构建仍提示大型编辑器分包，构建成功；本轮不为文档整理扩大到编辑器优化。核心 smoke 的附件扫描器未挂病毒库，状态为 unavailable、附件未启用；真实扫描本机回归通过，生产仍须挂载有效病毒库。

核心 smoke 使用明确的 `trusted-local` 模式，不替代独立 runner 的完整主题发布与恢复业务验收。本轮验证 builder 镜像身份和源码摘要；业务代码未变，隔离重建沿用[上一轮证据](full-review-2026-09-06.md)。本轮没有执行云部署、生产迁移、域名切换、邮件发送或设备登记。[发布准备](../release-readiness.md)维护后续步骤；Git 提交及 CI 结果见[执行进度](../../progress.md)。

## Git 与 CI

实现提交 `aa8f27d` 已推送私有 `origin/main`。对提交树的 405 个路径检查未发现私有输入或生成产物。[Validate 34051889295](https://github.com/Sorkai/SEdgeBlog/actions/runs/34051889295) 两项任务成功；Linux 的 397 项测试中 396 项通过、1 项实际 OGA/Opus + ffprobe/ClamAV 环境测试跳过，后者有本机通过结果。此后的提交只补充本记录与计划进度。
