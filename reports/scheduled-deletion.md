# 沙箱定时删除与提醒验收

2026-12-12，在真实 PostgreSQL、REST、Chromium 和回环 E2B 协议夹具上执行 `set, clear and observe scheduled Sandbox deletion`，通过，耗时 14.4 秒。用户从 `/lifecycle` 进入沙箱并设置删除时间，返回总览读到与数据库 API 相同的时间。取消后重设，后台调度实际发出提醒、回收沙箱并持久化操作。总览在 390 px 屏宽能打开对应回收操作。

迁移 `0031_sandbox_scheduled_deletion.sql` 为沙箱保存独立的删除时间、提醒策略及已发提醒回执。提醒和回执在 PostgreSQL 同一事务提交。调度器复用硬期限的持久操作、租约和运行实例所有权校验。REST/MCP 合同沿用现有策略操作，运行详情额外提供删除时间与回收原因。

| 测试 | 环境与结果 |
| --- | --- |
| 定时删除和权限 | PostgreSQL 17.12，`TestPostgresScheduledDeletionRESTMCP` 退出 0，10.76 秒。通过 REST 设置、清除定时规则，通过真实 SDK 驱动 MCP 修改并重放。旧版本冲突、同租户项目成员的删除操作返回 403、另一租户返回 404、提醒期间状态仍为 RUNNING。到期后验证一次 Provider DELETE 和一次提醒事件。Provider 使用回环 HTTP 夹具。 |
| 与硬期限的关系 | `TestPostgresHardExpiryReclaimsAndPreservesWorkspace` 含四条分支均通过。E2B 已确认休眠时硬期限先保留快照，达到独立的定时删除时间后再经原 Provider 删除。缺确认回执时保持 UNKNOWN 与工作区 fencing。命令回归统一使用真实 PostgreSQL 和回环 Provider 夹具。 |
| 控制台 | 真实 Chromium 用例 `set, clear and observe scheduled Sandbox deletion` 退出 0，13.5 秒。操作界面完成设置、取消、重新设置，读取持久策略和提醒事件，并核对定时回收证据。API 和 PostgreSQL 为真实进程，Provider 使用协议夹具。 |
| Native 实机 | 本机 x86_64 KVM 和 Firecracker v1.16.2，`RUNISLE_NATIVE_SMOKE_PTY=1 bash scripts/test-native-kvm.sh` 退出 0。经真实 REST 配置三秒后删除，观察 PostgreSQL 提醒和回收证据，确认 Native Host 运行目录消失。共 7.08 秒，容器自动移除。 |
| 兼容性 | 空数据库连续迁移两次及第二次校验通过。MCP 2025-11-25、2026-07-28 的 HTTP/stdio、OpenAPI、原 Runtime 接口定向回归和 Go vet 通过，132 项工具的 JSON 合同摘要不变。 |

此前一轮页面回归发现同一沙箱的详情子组件用了重复 React key，在读取刷新和保存时渲染出旧组件副本。分别绑定生命周期、定时设置和事件组件的 key 后，真实 Chromium 通过。此轮验证覆盖平台调度闭环，真实 E2B 定时删除和控制面断联场景仍需实测。 [使用说明](../docs/LIFECYCLE.md#定时删除与提醒)
