# Go 迁移实施边界

开发起点 `2af82c3`。用户已授权完整迁移；本文件记录本轮并行归属和共享约定，现有公开接口仍以 packages/contracts 及既有实施契约为准。

- Go module：`github.com/Sorkai/SEdgeBlog/apps/core-go`；统一 `apps/core-go/go.mod` / `go.sum` 由集成修改。
- `internal/cryptox`：纯认证编码函数与兼容测试；不访问主库、环境秘密或修改公开契约。
- `internal/runner`、`internal/resources`、`cmd/sedge-runner`：Go 任务控制/资源管理，执行协议先使用设计 v2 元数据与执行身份；不访问业务库。
- `tools/migration`、`tests/fixtures/migration`：从真实 Node 代码生成合成基线和契约向量，不能读取私有输入。
- 集成独占 `internal/database`、`internal/httpapi`、`cmd/sedge`、共享 contracts、新增迁移与根配置；后续按阶段调整归属。
- 公共 API 保持路径、封装、HTTP 语义与请求正常化；业务侧不能代理旧 Node API 冒充 Go 实现。
- 新增认证、扫描状态和 runner 模型仍由集成加入 packages/contracts，其他方向只引用统一输出。
- 任务执行唯一键为 instanceId/executionEpoch/jobId/attempt，fence 是可更新所有权，业务数据库和控制器职责分离。
- 所有测试使用独立临时目录/合成库；阶段提交不代表完整迁移完成，状态记入 task_plan.md 和 progress.md。
