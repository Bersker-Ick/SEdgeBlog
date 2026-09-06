# 五项能力选型研究

核对日期：2026-09-06。以下来源用于核对组件能力与约束；与 SEdgeBlog 的集成方式是本项目设计判断，尚未进行安装、性能测试或生产接入。总览见[五项设计](advanced-capabilities-design.md)，数据和接口见[实施规格](advanced-capabilities-spec.md)。

## 登录安全

| 候选             | 一手资料确认的能力                                                                                               | 本项目判断                                                                        |
| ---------------- | ---------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------- |
| SimpleWebAuthn   | 提供登记/认证选项与响应验证，独立凭据记录包含公钥、计数器、传输和备份状态；当前文档为 14.0.x，Node 22 LTS 及以上 | 与现有 Node 24 和 TypeScript 合适，使用库校验协议；认证强度和恢复策略仍由核心实现 |
| otplib           | TypeScript HOTP/TOTP 库，MIT，提供多运行时支持                                                                   | 用于验证器口令，不自行编写 OTP 算法；配置加密、重放控制和限流不能交给浏览器       |
| 改换完整认证平台 | 需要重新接入现有 Cookie、管理 API、账号和恢复流程                                                                | 当前没有 SSO 或多站账号要求，本轮保留现有会话与密码层                             |

来源：[SimpleWebAuthn server](https://simplewebauthn.dev/docs/packages/server)、[Passkey 用户验证说明](https://simplewebauthn.dev/docs/advanced/passkeys)、[otplib 源仓库与许可](https://github.com/yeojz/otplib)。这里采用 user verification required 是管理后台的设计选择，不是把示例默认值照搬。

[OWASP MFA 指南](https://cheatsheetseries.owasp.org/cheatsheets/Multifactor_Authentication_Cheat_Sheet.html)强调恢复和更换因素可能成为绕过入口。因此将离线恢复、因素更换、备用码与日常登录一起设计，不能先上线 MFA 按钮、以后再考虑设备丢失。

## 媒体处理

| 候选             | 优点                                                          | 代价与选择                                                        |
| ---------------- | ------------------------------------------------------------- | ----------------------------------------------------------------- |
| Sharp/libvips    | Node 接口；旋转、裁剪、缩放、编码和元数据控制；有输入像素限制 | 首选。固定处理器版本并限制子进程资源，原件与实际输出都纳入备份    |
| OSS 动态处理参数 | 可减少本机编码负担，当前图片地址已有处理样式                  | 保留已有地址；不把新增图片版本/恢复一致性完全绑定到可变的云端样式 |
| 视频转码流水线   | 可处理多编码、多码率和流式播放                                | 本轮不建立此平台；先实现限定编码的文件上传、播放和下载            |

来源：[Sharp constructor](https://sharp.pixelplumbing.com/api-constructor/)说明像素限制、方向处理和动图帧输入；[输出选项](https://sharp.pixelplumbing.com/api-output/)说明默认移除元数据及显式保留元数据。库支持某种输入不代表本系统应向上传者开放所有格式。

[OWASP 文件上传指南](https://cheatsheetseries.owasp.org/cheatsheets/File_Upload_Cheat_Sheet.html)为类型白名单、存储分离与扫描提供依据。项目据此建议对 PDF、音视频增加检查管线；当前图片签名检查不直接等价为完整附件安全检查。

## 编辑体验

| 候选              | 一手资料与匹配点                                                       | 选择                                                                                           |
| ----------------- | ---------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------- |
| Milkdown          | WYSIWYG Markdown 框架，基于 ProseMirror/remark，MIT；提供 Vue 集成资料 | 首选。与现有 remark 渲染更接近，但仍必须实测语法往返                                           |
| Tiptap            | 成熟的结构化编辑器接口；Markdown 扩展可在 Markdown 与 JSON 之间转换    | 备选。Markdown 文档当前标注 Beta，并说明评论和表格子节点限制；不能据双向转换接口就宣称旧稿无损 |
| 仅增强 CodeMirror | 最大程度保持源码行为，现有自动保存/插图已实现                          | 保留作为源码视图；单独增加工具栏不等于完成可视化编辑目标                                       |

来源：[Milkdown 源仓库](https://github.com/Milkdown/milkdown)、[Vue 集成](https://milkdown.dev/docs/recipes/vue)、[Tiptap Markdown 与限制](https://tiptap.dev/docs/editor/markdown)。

因此不采用“JSON 与 Markdown 同时各自保存并自动同步”的方案。Markdown/HTML 是当前系统可携带的正文；可视化 AST 应是编辑态。任何库对本项目原 HTML、公式、复杂列表和特殊语法的保真能力，都需要后续原型证据。

## 访问统计

| 方案                       | 部署与数据能力                                                               | 本项目取舍                                                                             |
| -------------------------- | ---------------------------------------------------------------------------- | -------------------------------------------------------------------------------------- |
| 核心轻量采集 + SQLite 汇总 | 自定义实现有限事件/汇总，无新常驻服务，能把已确认订阅与内容 UUID 结合        | 默认方案；必须限制功能、保留周期和写入量，不扩展成通用分析平台                         |
| Umami                      | 自托管统计系统，具有事件和查询 API；安装文档提供应用加 PostgreSQL 的部署方式 | 如将来需要更丰富分析可对接；当前引入另一套运行环境和数据库偏重                         |
| GoatCounter                | 单独可执行服务，可使用 SQLite 或 PostgreSQL，有 API                          | 比较轻，可作为独立统计服务候选；仍需额外进程、升级备份和账号集成，不直接复用其数据库表 |

来源：[Umami 安装](https://docs.umami.is/docs/install)、[Umami 事件 API](https://docs.umami.is/docs/api/events)、[GoatCounter 自托管说明](https://github.com/arp242/goatcounter#self-hosting-goatcounter)、[GoatCounter API](https://www.goatcounter.com/api.html)。

选原生方案主要依据本仓库的一核心/SQLite 部署约定和目前所需指标，而非断言它功能强于现成统计产品。统计采集、保留周期与浏览器标识应作为可配置产品行为；“无 Cookie”本身不能推导出无需任何隐私说明或用户选择。

## 多人协作

[OWASP 授权指南](https://cheatsheetseries.owasp.org/cheatsheets/Authorization_Cheat_Sheet.html)要求默认拒绝并在每个请求校验权限。项目采用固定角色 + capability + 对象归属，覆盖旧端点、回执、预览与 worker。

本项目的审核冻结、权限变更版本、发布授权和恢复策略来自现有修订/队列机制的延伸；无需引入实时 CRDT、外部策略服务或通用工作流引擎。后续若出现跨站组织、复杂授权委托或实时共同编辑，再单独评估这些组件。

## 实施时需补齐的证据

- 从来源仓库/包注册表锁定精确版本、许可和完整性摘要，更新依赖清单；本设计不把“文档当前版本”视为已安装版本。
- 用本项目正文样本比较 Milkdown 和现有渲染器，先验证不损失，再决定是否开放旧文档可视化保存。
- 在目标 Docker 架构测 Sharp 的峰值内存、超时和输出一致性；附件 CDN MIME/下载响应与分片恢复实际验证。
- 压测统计采集与写作并发，测量 SQLite 写锁与备份体积。结果达不到预算时先限流/降采集频率，不自动引入新基础设施。
- Passkey 在实际管理域名和设备上登记、登录、删除及恢复；动态口令时钟和秘密密钥恢复单独演练。
