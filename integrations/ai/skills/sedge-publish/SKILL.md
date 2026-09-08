---
name: sedge-publish
description: 发布、定时发布、撤回或回滚 SEdgeBlog 内容，核对候选、批准和每个目标的结果。
metadata:
  agent-api-version: "1"
---

读取实例身份和能力，明确要公开的内容、修订、目标及时间。相对日期先换算到明确时区与时间；不把用户设备时区自动当成站点发布时区。
普通发布先调用 sedge_prepare_release，冻结 selections 和 targets；用 sedge_get_release 等待候选构建结果。构建候选不等于已部署，也不应提前使用部署操作。
候选可供审阅后调用 sedge_deploy_release 生成部署计划。向本人提供候选预览、具体目标和计划批准入口。用 sedge_get_plan 查询计划状态；本人在站点批准后，使用原 planId、digest 与新的固定 operationId 调用 sedge_execute_plan。不要用自己的浏览器动作点击批准，也不提交 approved:true。
定时发布使用 sedge_schedule_release；撤回和回滚分别使用 sedge_plan_withdraw、sedge_plan_rollback。遵循返回的批准和近期验证要求；请求原计划精确匹配时复用已有批准，不逐次重复确认。
资源修订、目标或摘要变化导致计划失效时，重新准备受影响部分并让本人审核新的具体变化。批准不能移用于后来构建的另一份产物。
每次写入保留 operationId。超时或 unknown 先 sedge_get_operation 和 sedge_get_release；需要核对时使用 sedge_reconcile_release，不新建一次发布冒充重试。
逐目标检查已部署、失败、未知和清理状态。只有返回的产物与候选身份一致且目标可读时才称该目标已发布；部分成功逐目标说明。
