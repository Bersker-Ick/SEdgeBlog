# 系统与主题更新

## 系统

读取 `updates.status`、`updates.sources.list`，按需要执行 `updates.check`，遵守返回的 Retry-After。用 `updates.analyze` 核对目标版本、升级边、平台、主题运行时、迁移、空间、备份和证据时间；有 blocker 先处理对应前置条件，不尝试绕过。

使用 `updates.download` 准备指定 releaseId，绑定 manifestDigest、sourceProfileRevision 与实际预算。来源或配置变化后重新分析、规划，不更换旧计划 digest 继续执行。下载完成后调用 `updates.apply.plan` 生成具体安装计划，说明维护影响、备份和回退条件。通过 `plans.get` 确认本人已批准且未过期，才用原 planId/digest 调用 `plans.execute`。禁止轮询等待来自动满足批准。

安装可能停止核心，事先保存操作关联。支持独立进度的 CLI 在执行前领取限定凭据到私有文件，仅向模型返回 handle；handle 不是授权安装的替代品。安装结果用 `updates.operation.get` 和 `updates.verify` 核对版本、齐套镜像、schema、执行器与检查结果。HTTP 成功、下载完成或容器启动不等于更新完成，不为验证而发起生产测试发布。

## 主题

读取 `theme-updates.list`，用 `theme-updates.analyze` 比较主题 ID、当前配置修订、目标包和 runtime。`theme-updates.install.plan` 的本人批准仅允许安装独立版本和配置草稿；使用 `plans.execute` 后核对安装回执及 packageDigest。

安装后的配置修改交给可用的 `themes.configure.plan`，保留菜单和未请求修改；字段改名不猜测映射。通过 `themes.preview` 生成预览，读取可用预览结果后使用 `themes.publish.plan` 为所选目标准备发布；缺少对应能力时让本人在“主题与外观”检查配置、生成预览，再选择发布目标。发布仍需独立计划、本人批准和目标复查。各目标结果分别读取，unknown 先核对；旧版本回退也需新预览并以当前允许发布的内容发布。
