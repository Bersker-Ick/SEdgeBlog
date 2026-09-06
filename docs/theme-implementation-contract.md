# 主题首版实施契约

本文件固定本轮并行开发接口；总设计见 `theme-system-design.md`。用户已授权实施。公共类型与 schema 以 `packages/contracts/src/themes.ts` 为准，由集成任务统一协调。

## 模块归属与边界

- 集成：contracts、服务器主题仓库登记/配置/预览/发布、数据库与备份恢复、总体回归。
- 前台：`apps/site`、`packages/theme-sdk`、`themes/paper`、`themes/column`，使用公开 `ThemePageModel`；不改服务器和发布器。
- 工具与构建：`packages/theme-tools`、发布器 `build.ts`、runner 与开发 CLI；不改数据库、后台、前台页面。
- 后台：`apps/admin` 的主题工作流与发布显示；不改 API 实现和公共契约。

## 静态构建接口

- `buildRelease(bundle, outputDir)` 签名保持兼容；v2 的主题由不可变 packageDigest 和 runtimeDigest 决定。
- 宿主通过 `SEDGE_THEME_DIR` 指向单个已验证主题包目录，前台 `astro.config.mjs` 生成静态导入别名 `virtual:sedge-theme`。`SEDGE_BUNDLE_PATH` 与 `SEDGE_OUTPUT_DIR` 保持原用途。
- 主题入口静态导出 `Layout` 与 `Home/Article/Page/Listing/Archive/Taxonomy/Search/Guestbook/NotFound`；统一接收 `{ page: ThemePageModel }`，Layout 使用默认插槽。宿主拥有 html/head 和重定向，不允许主题改变路由集合。
- `bundle.preview === true` 时 SDK 禁止所有互动写请求，并使用快照展示。配置与资源仍和正式构建相同。PageModel.assetBase 为 `/_themes/<digest>/`。
- 前台本地空包/v1 包默认使用 Paper；构建器对历史 v1 重建必须区分 legacy 环境，不能声称当前源码提供精确历史重建。

## 主题工具库公共接口

`@sedge/theme-tools` 导出下列接口，`root` 均是主题仓库根目录（默认 `${SEDGE_DATA_DIR}/themes`）：

```ts
inspectThemeDirectory(directory: string): ThemePackage;
ensureBuiltinThemes(root: string): ThemePackage[]; // 同步，只登记/复制自带主题，不执行模板
readThemePackage(digest: string, root?: string): ThemePackage; // 同步且重新核对摘要
installThemeArchive(bytes: Uint8Array, root?: string): Promise<ThemePackage>;
packTheme(directory: string): Promise<Uint8Array>;
validateThemeOptions(schema: ThemeSettingsSchema, input: unknown): ThemeOptions;
runtimeDigest(): string; // 当前构建环境对应的固定摘要
```

ThemePackage.directory 是根目录下摘要寻址的包目录。确保包可以离线备份和重新取得，不将 zip 原件缺失当作合理安装状态。检查不执行主题代码；安全归档和 schema 校验由工具库负责。安装信任记录、ID/版本唯一性由服务器负责。

packageDigest 是按路径排序的文件 SHA-256 与长度清单的 SHA-256，排除生成的清单自身，避免压缩参数和时间戳改变内容身份。仓库同时保留原始 zip；每次读取核对目录和原件的相同内容摘要。

## 后台 API

所有 API 位于 `/api/admin` 下，沿用会话、CSRF 和 `{data}` / `{error}` 封装。以下返回类型均来自 contracts。

| 方法与路径                         | 请求                                                                               | 返回                                                 |
| ---------------------------------- | ---------------------------------------------------------------------------------- | ---------------------------------------------------- |
| GET `/themes`                      | —                                                                                  | ThemeState                                           |
| POST `/themes/install`             | multipart `file`、`trusted=true`                                                   | InstalledTheme                                       |
| PUT `/themes/selection`            | `{packageDigest, baseRevision}`，baseRevision 为 selectionRevision                 | ThemeState                                           |
| PUT `/themes/:digest/config`       | `{baseRevision, options}`                                                          | InstalledTheme                                       |
| POST `/themes/:digest/copy-config` | `{fromDigest, baseRevision}`                                                       | `{theme: InstalledTheme, resetFields: string[]}`     |
| DELETE `/themes/:digest`           | —                                                                                  | `{disabled: true}`，已选主题禁止卸载；引用中的包保留 |
| POST `/theme-previews`             | `{packageDigest, configRevision, selectionRevision, selections?: [{id,revision}]}` | ThemePreview，202                                    |
| GET `/theme-previews/:id`          | —                                                                                  | ThemePreview                                         |
| POST `/theme-previews/:id/access`  | `{}`                                                                               | `{url, expiresAt}`，一次性入口交换只读 cookie        |
| POST `/theme-previews/:id/publish` | `{targets?: string[]}`                                                             | `{releaseId,generation}`，202                        |
| POST `/themes/restore`             | `{releaseId,baseRevision}`                                                         | ThemeState；只恢复外观草稿，预览后发布               |

预览后台异步执行、状态持久。过期/失败提供重新生成入口。`stale=true` 时禁用发布并提示重新预览。无明确 selections 时沿用选中发布修订；不可自动发布最新私有草稿。发布接口幂等绑定 preview ID，成功返回同一个 release ID。配置或通用设置/内容选择已改变、引用被撤回时不能把旧预览与新输入混合。

`ThemeState.current` 按目标展示最近已确认成功的主题；未知或失败的任务另见发布记录。普通内容发布沿用最近明确发布的主题快照，不能把仅保存的外观草稿意外带上线。恢复主题只改变外观草稿，不改变内容选择。

## 工作台与读者界面

站长主要任务是识别当前外观、选择候选、配置并预览。一个主标题、主题截图、明确按钮与保存状态；摘要、内部 ID 和日志在技术详情。保留每目标发布事实，不用“已启用”覆盖草稿/构建/部署差异。读者表面只呈现文章、导航和可用互动。

此接口确定后开始并行实现；实现发现必须调整接口时先通知集成任务，更新统一类型与本文件，再同步其他任务。
