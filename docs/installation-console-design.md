# 浏览器初始化与维护流程

本轮目标：让站长启动服务器入口后在浏览器建号、保存站点与运行配置，并在静态站点、Vue 后台或业务核心启动失败时仍能访问维护页。现有实例沿用数据和密钥；生产内容导入、域名切换和旧站下线不属于安装动作。

## 用户流程

1. 宿主安装入口检查 Docker、可用资源、持久目录与端口，准备固定版本运行镜像和执行器配置，启动 Go 控制台。首次安装凭证保存在服务器的私有文件中，不放在 URL 或公共日志。
2. 浏览器进入 `/setup/`，输入安装凭证，检查环境，设置管理员、管理地址、站点名称、前台地址和资源档位。存储与云发布允许稍后配置。
3. 提交前显示本次将保存的配置。后台校验并保存候选配置、初始化空库和密钥、启动业务核心。重复提交不能创建第二个管理员；中断后依据持久状态恢复。
4. 完成后进入 `/admin/`。日常维护入口为 `/maintenance/`，复用原管理员会话、MFA、权限和备份接口。
5. Vue 文件缺失或业务进程不可用时，维护页依然由 Go 内嵌资源提供。正常登录不可用时，需要操作者在服务器显式签发短期恢复凭证；数据库损坏不能被识别成空实例。
6. 配置修改使用修订检查，保留上一份配置。应用需停止旧核心、校验新配置、启动并探测健康；失败显示恢复操作，不能把写文件当成配置已生效。CPU/内存容器硬限制和宿主挂载由安装工具处理，页面明确区分保存与需要宿主应用的配置。

## 进程与权限边界

新增 `sedge console` 作为轻量父进程，先监听 HTTP，再启动同版本 `sedge serve` 子进程。父进程提供内嵌安装/维护页面和受限配置接口，其他请求转发至仅监听回环的子进程。父进程不打开活动数据库，不挂载 Docker socket，也不执行浏览器提供的命令、路径或镜像名。

受管配置、密钥与历史修订存入独立私有目录；数据目录仍由现有核心独占。初始化和离线操作使用同版本 CLI 与现有数据库锁。现有 `serve`、Node 兼容路径和 `compose.go.yml` 保持可用。新增便捷安装入口单独配置，不自动接管旧实例。

安装凭证只允许初始化，成功后失效。正常维护只允许 owner 会话并校验 CSRF；短期恢复凭证由本机明确创建，过期后失效，不能用匿名请求开启。浏览器请求必须匹配显式管理来源；首次 HTTP 仅允许回环或通过 SSH 隧道访问。没有认证时仅返回进入安装/登录所需的最少状态。

## 页面和接口冻结（本轮协作契约）

内嵌页面位于 `apps/core-go/internal/installation/web/`，使用系统字体、语义表单、44px 操作目标、清楚焦点与窄屏布局。不加载 CDN、不依赖 Vue 或 Node；接口返回失败时保留用户输入。首页直接呈现当前任务，不添加介绍横幅。

统一请求模型定义于 `packages/contracts/src/installation.ts`，由已有生成器导入 Go 校验器。新增接口使用 `/api/installation/` 前缀，成功体为 JSON 对象，失败体为 `{error:{code,message}}`。

- `GET status`：公开字段 `installed`、`mode`（`setup/ready/maintenance`）、`authenticated`；认证后附 `settings`、`revision`、`checks`、`coreRunning`、`adminAvailable`。检查项为 `{id,label,state,message}`，state 为 `ok/warning/error`。
- `POST unlock`：`{token}`，安装或显式恢复凭证换取短期 HttpOnly 会话，响应 `{csrfToken,purpose}`（setup/recovery）。凭证不写入 URL、本地存储或会话存储。
- `POST setup`：`{username,password,settings}`，携带 `X-CSRF-Token`；settings 为 `{adminOrigin,siteTitle,siteUrl,previewOrigin,profile}`，profile 为 compact/standard/balanced/throughput。
- `PUT settings`：`{baseRevision,settings}`，owner 或显式恢复会话及 CSRF；响应 `{revision,applied,message}`。服务端保留历史，不接受任意配置路径或环境变量。
- `POST action`：`{action}`，action 为 `start/stop/restart/rollback`；owner 或恢复会话及 CSRF。恢复上一个配置不恢复旧数据库。
- `POST logout`：撤销安装/恢复会话。
- 正常管理员登录和 MFA 复用 `/api/auth/login`、`/api/auth/mfa/verify`、`/api/admin/session`。完整备份列表、创建和下载复用已有接口；恢复先生成隔离候选，不能覆盖运行库。

## 实施顺序与验收

本轮交付完整流程设计及第一套可运行的安装/维护闭环：受管配置、浏览器建号、独立页面、业务进程控制、配置历史、正常认证/显式恢复认证、备份入口和便捷部署入口。宿主硬资源应用、云平台接入和恢复接管必须清楚呈现真实状态，不能用模拟结果代替执行。

验收覆盖无凭证/错误来源/CSRF 拒绝、初始化重放与崩溃恢复、已有数据库保护、配置冲突/失败回退、后台资源缺失、执行器离线、业务进程退出后维护页存活、账号 MFA/owner 权限、窄屏与真实浏览器操作。运行既有 Node/Go 验证，容器修改另做镜像和隔离 smoke。备份或发布仅使用本轮合成数据，所有秘密和产物放入 `.local/`。

## 文件归属

- 集成者：CLI/父进程/HTTP 接口、共享 contracts 与生成文件、Compose 集成、计划和最终证据。
- 页面协作者：仅 `internal/installation/web/` 的 HTML/CSS/JS，使用冻结接口，不自行增加认证或复制业务模型。
- 配置协作者：仅 `internal/installation/store.go` 与对应测试，实现原子修订、密钥保护和持久初始化状态；具体 Go API 与集成者同步。
- 安装协作者：便捷安装方案及宿主准备脚本，限定 `tools/install/` 和操作手册，复用既有资源/执行器契约，不修改核心/共享生成文件。
