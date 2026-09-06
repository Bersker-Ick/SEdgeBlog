# 第三方组件与来源

项目通过 npm 依赖复用 Astro、Vue、Hono、CodeMirror、unified/remark/rehype、KaTeX、Shiki、Pagefind、ali-oss、better-sqlite3、Wrangler 和 COS SDK 等组件。依赖树及准确版本由 `package-lock.json` 固定，已有组件的包声明许可证记录在[依赖清单](docs/dependency-licenses.json)。各包随附的 LICENSE、NOTICE、版权与字体／语法授权仍然适用；发布源代码、容器或重新分发其文件时应保留这些文件。

主题归档与兼容性检查新增 `fflate 0.8.3`（MIT）、`parse5-sax-parser 8.0.0`（MIT）和 `semver 7.8.5`（ISC），由 `packages/theme-tools/package.json` 锁定。它们分别处理 ZIP、HTML token 检查与版本范围；分发主题开发工具或构建镜像时保留依赖包的许可文件。Astro、Pagefind、KaTeX 等构建依赖继续由宿主/SDK 提供，不复制到内置主题源码包中。

Dream `1.22.7` 是界面和功能设计的参考，本项目没有复制其主题模板、整包脚本或壁纸。原始设计材料保存在 `资料/`，引用和上游版本证据见 [开源复用说明](docs/open-source-reuse.md)。博客文章、图片与用户资料的许可由各自作者决定，不随软件依赖许可证变化。

Paper 与 Column 的模板和样式由本项目编写，各自主题包声明 MIT 并附有[Paper 许可](themes/paper/LICENSE)和[Column 许可](themes/column/LICENSE)。该声明适用于对应主题包，不把整套核心、SDK、博客文章或图片改为 MIT。

扩展功能复用 `fast-xml-parser 5.11.1`（MIT）解析 RSS/Atom、`nodemailer 10.0.0`（MIT-0）发送 SMTP 邮件、`qrcode 1.5.4`（MIT）在构建时生成分享二维码。准确依赖树与许可见上述清单，随包保留原许可文件。新增 Dream 参考主题同样由本项目编写，并附有 [Dream 许可](themes/dream/LICENSE)。

进阶能力复用 `@simplewebauthn/server 14.0.1`、`@simplewebauthn/browser 14.0.0`、`otplib 13.5.0`（均 MIT）处理认证，`sharp 0.35.4`（Apache-2.0）处理图片，`file-type 22.0.2`（MIT）识别类型，`@milkdown/kit 7.22.1`（MIT）提供可视化编辑，`hash-wasm 4.12.0`（MIT）校验上传。完整依赖与传递依赖许可已更新到依赖清单；Sharp 原生组件随包许可继续保留。核心镜像使用系统 ClamAV 扫描附件，其程序及病毒库按各自随附条款提供，不随本项目许可改变。

多存储功能新增 `@aws-sdk/client-s3 3.1127.0` 与 `@smithy/node-http-handler 4.12.1`，均声明 Apache-2.0；分别用于 S3 对象协议与可注入 DNS 校验的 Node.js HTTPS 传输。既有 `cos-nodejs-sdk-v5 3.0.0`（ISC）扩展用于独立媒体存储。相关传递依赖继续按各自包内 LICENSE/NOTICE 分发；准确版本与声明以 `package-lock.json` 及依赖包为准。

本文件记录组件来源及已存在的主题包许可，不改变仓库整体许可。仓库目前为私有仓库；公开发布及其余自有代码许可仍由项目所有者决定。
