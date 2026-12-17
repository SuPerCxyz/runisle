# AgentTask 与 AgentRun 验证

2026-12-11 使用固定 PostgreSQL 容器、真实 REST 和 MCP SDK 执行以下验证。

- `TestPostgresAgentTaskIsolationAndCancellation` 从同一已绑定 Session 创建两个 Run。相同路径经独立租约写入不同字节，创建幂等重放保持两个 Workspace。项目 editor 无法访问任务、Run、私有 Workspace 或通过导入读取其 checkpoint。取消前两个副本都有未存改动，取消完成后保留不同的确认 checkpoint。重试创建独立的 Run 与 Workspace，读取此前持久化字节。
- `TestPostgresAgentTaskPinnedGuestAndLiveCancellation` 将同一固定环境计划复制给两个独立 Workspace，走实际 Runtime Worker、Guest 归档物化协议和执行日志查询。使用 Native 协议夹具。取消后 Linux 子进程退出并 Wait 回收，Worker 观察到取消且保留两个已确认 checkpoint。真实 Firecracker 及 E2B 的任务场景仍待实机验收。
- 隔离副本运行 `bash scripts/test-control-plane.sh` 退出 0，覆盖此前对象、Runtime、Git、Session、环境和矩阵回归。合入主目录后再次运行该脚本，迁移 0001–0017 重放和回归通过。

Guest 后端保存最新写盘结果、UI、三方合并、持久 commit 和授权远端 push 另有依赖任务。任务取消仅根据可观测的子进程证据结束。活跃 Guest 后端仍保留最近确认恢复点和自己的生命周期状态。
