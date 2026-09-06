# 主题系统验收记录

日期：2026-09-05（本机时区）。本轮在独立合成数据库验证开发、安装、预览、发布和恢复，再接入本机常用后台。没有执行生产服务器部署、域名切换或向云端发布真实文章。

实现提交 `b1b4fa0`，GitHub [Validate 34010649631](https://github.com/Sorkai/SEdgeBlog/actions/runs/34010649631) 成功。

## 自动化与构建

- `npm run check` 通过，包含核心、后台依赖类型与 SDK 浏览器代码检查。
- `npm test` 共 77 项通过，包含原系统回归及主题配置冻结、首发默认外观、过期预览、撤回、并发修订、归档校验、版本身份、SDK 互动和路由检查。
- 管理端构建通过；Paper/Column 和独立 SDK 组件均完成真实 Astro/Pagefind 构建。
- 核心镜像 `sedgeblog:theme-final-20260905` 以 UID 1000、只读根运行，通过登录、保存、显式 `trusted-local` 构建、完整备份恢复、健康检查及重启持久化。容器内 Node 24.20.0、SQLite 3.53.4；没有源码私有输入目录。

## 主题开发与站长流程

起步包解压到仓库外，独立 `npm install`、`npm run check` 和 `npm run pack` 通过，构建 25 页。开发服务实际完成模板变更热更新，Pagefind 脚本可读取。最终可分发包为 `.local/exports/sedge-theme-starter.tgz`。

后台浏览器完成 Column 选择、强调色和正文宽度保存、持久预览、一次性入口、独立预览主机访问及发布。正式发布保持同一主题包、配置修订和运行环境，私有草稿没有进入冻结包。Paper 历史恢复只改变外观草稿，原内容选择和已发布 Column 快照不变。

随后从后台文件选择器上传仓库外打包的 `example.my-theme 1.0.0`，完成安装、选择与隔离构建预览。手机 390px 视口实测文档宽 375px，没有页面横溢；顶部导航在自己的容器内横向滚动。

SDK 组合组件的真实浏览器操作在独立 Hono/SQLite 实例得到 1 个访客、1 次浏览、1 次点赞和1条待审核留言。仅点赞与仅留言页面也分别完成提交，未依赖组合组件的 DOM。

## 私有预览

匿名、其他预览主机、过期入口和重复使用票据被拒绝；恢复后注销预览会话。预览只接受 GET/HEAD，并拒绝 Service Worker 注册。核心拒绝预览来源的互动和后台写请求。

浏览器发现 sandbox 拦截搜索表单提交事件后，补充允许该事件、继续禁止实际表单导航；只放行 Pagefind 的专用 worker 路径。静态搜索实测返回匹配正文，字体与搜索 worker 没有加载错误。浏览预览后，访客、浏览、点赞和留言数据库记录均保持零。

## 隔离构建与恢复

固定 builder image ID：`sha256:c78b69317d6b4c63f0b18e1e6912812e9453b5e3174a2831ab51a48b04e05521`。

运行环境：Linux/arm64、Node 24.20.0，runtimeDigest 为 `6481e3670e22be7fd7ec58f401e46751c375ffe49774a87dbdb63526e8496ca0`。

真实容器探针确认：UID 1000，宿主探针文件、核心源码、数据库与 socket 不可读，核心与 runner 密钥不在主题环境中；写只读根返回 EROFS，临时目录写满返回 ENOSPC，外网连接返回 ENETUNREACH。实际 cgroup 限额为内存 1536 MiB、2 CPU、128 个进程，临时空间为 256 MiB `/work` 与 64 MiB `/tmp`。任务容器已清理。

镜像已实际保存为 257 MiB 的归档，校验 SHA-256 后执行 Docker 加载并运行镜像，环境身份一致。后台完整备份恢复到新目录，保留 3 个主题、2 个发布及配置修订，旧管理和预览会话失效。通过恢复后的主题 ZIP 和已加载镜像重新构建 Column，95 个产物文件与原发布逐项 SHA-256 一致。归档同时保留 Dockerfile 所需的项目配置文件；仅用恢复出的构建源码另行构建 builder 镜像，实际运行后 runtimeDigest 与原环境一致。

完整数据归档保存主题源码、ZIP、配置和运行环境描述；镜像 tar 单独保留。不能把数据归档本身当作包含全部 Docker 镜像。历史 v1 原产物可核对后复用，缺少原产物和旧环境时不会用新主题伪造历史重建。

## 当前环境与证据位置

本机常用后台 `http://localhost:3000/admin/themes` 已配置 runner 和独立预览来源，并为 31 篇选定内容生成 Paper 私有预览。4 篇私有内容未进入预览，云目标文件仍为空数组。

技术回执与截图保留在 `.local/theme-final-e2e/`，隔离探针和镜像加载回执在 `.local/theme-builder-test/`。这些目录不进入 Git。此处 Docker 证据来自本机 Linux/arm64 容器；目标 Linux 服务器的 systemd、Unix socket 挂载和 TLS 仍需部署时验证。macOS Docker Desktop 的目录挂载不能直接连接宿主 Unix socket；本机 Node 核心通过回环 HTTP 与 runner 通信。
