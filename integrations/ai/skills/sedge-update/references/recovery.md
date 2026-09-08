# 进度与恢复

核心连接中断时按原 operationId/hostOperationId 续查。已适配的本地 CLI 可使用 `--update-progress <handle>` 查询同 origin/instance 的只读网关；不要读取、打印或要求模型传递文件中的 capability。直接 HTTP MCP 没有适配时，说明核心暂时不可用、结果待查询，等待原核心恢复后读取原回执。capability 过期不自动续签，原 PAT 不能作为离线网关身份。

失败先调用 `updates.diagnose`，以 diagnosticId、evidenceDigest、原 hostOperationId 和最新修订准备 `updates.repair.plan`。首版所有修复均要求本人二次验证与原计划批准，再 `plans.execute`：

| 动作 | 允许的范围与停止条件 |
| --- | --- |
| retry-download | 原发行摘要、来源候选和剩余预算内继续；候选耗尽或预算耗尽停止 |
| reconcile-update | 只核对已有宿主状态；未知业务部署不重新派发 |
| cleanup-operation-staging | 只清理本操作无引用临时文件；归属或引用不符停止 |
| resume-precommit-recovery | 只续接已登记提交前恢复；基线改变则重新诊断 |
| rollback-compatible-program | 精确受测兼容旧程序配当前库；兼容证据缺失停止 |

证据、授权或配置变化使旧计划失效，重新诊断并让本人审阅新计划，不自动沿用批准。运行 `updates.verify` 核对修复结果；重复同因失败且无新证据时不要循环重试。

已提交后的失败保留当前数据库。恢复数据库检查点可能丢失新写入，必须由 owner 单独审阅损失窗口及恢复流程，不能归入普通 AI 修复。核心无法登录时只读有效进度，或提示本人使用宿主恢复入口；不能把 PAT 升格为恢复权限。一般业务故障使用现有诊断能力；系统更新事务使用这里的更新诊断，避免两套恢复同时操作。
