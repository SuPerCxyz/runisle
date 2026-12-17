# 并行 AgentTask 与 AgentRun

通过 `POST /api/v1/agent-tasks` 或 MCP `agent_task_create`，传入活动 Session、其中已绑定的 Project、任务目标和并行数量。可指定固定聚合项目版本，或选择同项目已释放写租约的 Workspace 作为初始副本。每个 Run 获得私有 Workspace、独立租约和已验证的初始 checkpoint。没有可执行环境时 Run 保持 blocked，并可在 `agent_run_get` 查看原因或在平台编辑副本。

任务返回固定环境计划时，按返回顺序使用对应的计划和 Workspace。使用现有 Sandbox 创建和 Guest exec 接口执行明确的命令。Run 的 `operation_ids` 记录实际发生的运行步骤。执行结果与日志从对应的 Sandbox 和 Execution 接口读取。任务创建保存目标和执行上下文，调用者选择具体执行步骤。

使用 `workspace_checkpoint` 或 `POST /api/v1/workspaces/{id}/checkpoints` 保存 Guest 中的工作文件。传入工作区版本、幂等键和 `target_durability=host_local`。Guest 持有租约时，操作由租约的当前主体发起，无需另传租约 ID。查询 `operation_get` 的 `result_checkpoint` 获取已确认的恢复点。 [Workspace API](API_SPEC.md)

`POST /api/v1/agent-runs/{id}/finish` 使用当前 Task 的 `If-Match` 和幂等头，接受 `state`、`result_summary` 和可选 `checkpoint_id`。成功要求最近 Guest 命令退出零、随后保存的当前 checkpoint 和对象校验。记录失败时保留可恢复 checkpoint。

用 `agent_task_cancel` 请求停止运行。取消先拦截新运行和副本写入，等待 Runtime 确认执行树清理，再从仍有有效写入租约的 Guest 捕获工作文件。无法取得确认时，保留该副本的最近 checkpoint。之后可独立管理 Sandbox 生命周期。 [Guest checkpoint 报告](../reports/guest-workspace-checkpoint.md)

`POST /api/v1/agent-runs/{id}/retry` 使用当前 Task 的 `If-Match` 和幂等头。失败或已取消的 Run 从确认 checkpoint 派生新尝试和私有 Workspace，过去的 Run、操作和字节可继续查询。没有必要通过 Git 远端发布任务状态。
