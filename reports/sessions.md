# 业务 Session 和项目解析测试报告

2026-12-10，使用版本锁中的 PostgreSQL 17.12、Go 1.26.8 和官方 MCP Go SDK v1.9.1。测试入口为 `bash scripts/test-control-plane.sh`。[使用文档](../docs/CONTROL_PLANE_USAGE.md#业务-session)

| 场景 | 实际验收 |
| --- | --- |
| `TestPostgresSessionRESTMCP` | REST 创建后跨 MCP 协议重连与重放，核对相同 Session 和同键 Workspace，新键从固定基线生成另一份 Workspace。验证未注册 namespace、跨用户和跨租户访问、工作区写租约冲突、远端模式的来源校验、发布前的 needs_sync 及授权计划读取。 |
| `TestPostgresSessionRESTMCP` 项目解析及绑定 | 同名候选，已登记 manifest，授权候选隔离，多个证据冲突，显式项目及仅凭另一项目 revision 或 checkpoint 的冲突。并发绑定同一版本，仅一个请求成功。解绑和关闭后文件副本保留，旧绑定写请求重放可见原结果。 |
| `TestPostgresSessionCheckpointRestoreAndArchivedBinding` | 使用实际上传、租约、文件编辑和 checkpoint 保存 UTF-8 字节。会话从 checkpoint 创建独立副本，tar 导出核对数据和 dirty 状态。绑定项目归档后，向旧 Session 提交其他项目基线返回冲突，旧引用和工作区保留。 |
| `TestPostgresUnbindIdempotencyTargetsBinding` | 删除旧 binding 后重新绑定相同项目。复用删除键指向新 binding 返回冲突。MCP 用原版本和键重放 REST 删除，返回原结果且新 binding 仍有效。 |

## 从业务会话启动 Sandbox

迁移 `0023` 将固定环境计划、Workspace 独占租约、Sandbox 和持久创建操作与会话关联。通过 REST `POST /api/v1/sessions/open` 或 MCP `session_open` 创建，初始的 `starting_sandbox` 提供 operation 与 Sandbox ID。轮询真实操作，或使用相同输入和幂等键重读就绪状态。 `TestPostgresSessionOpenLaunchesAndContinuesWorkspace` 使用真实 PostgreSQL、REST、官方 MCP Go 客户端与 Native 协议夹具，核对跨传输只启动一次、同会话继续已占用的副本、另一会话抢占该副本失败、Guest 导入并读回原字节、固定资源与期限、环境历史、终止后跨会话恢复，以及项目计划固定到工作区后在派发前取消。最终定向回归八项通过，耗时 20.830 秒。 [复验命令](../scripts/test-control-plane.sh)

2026-12-11，更新后的 `TestNativeGitWorkspaceKVM` 在 `kvm2` 通过 Firecracker v1.16.2、Guest Linux 6.1.155 与真实 PostgreSQL 实跑。REST 会话打开返回持久操作，官方 MCP 客户端同键重读得到 `ready`。两台 Guest 分别恢复 Git HEAD、暂存内容和 `MM` 状态，验证分支引用隔离。两台终止后，新业务会话从原工作区启动第三台 Guest，恢复原分支、index 和 dirty 工作树。用例在 13.03 秒内通过。测试容器、内部网络、Firecracker 进程和本次远端暂存目录均已清理。复验入口为 `bash scripts/test-native-playwright.sh git`。 [Native 运行报告](native-runtime.md)

直接从远端 Git ref 获取受控版本继续跟踪。 [任务清单](../openspec/changes/build-microvm-studio-v3/tasks.md)

## 管理台

2026-12-11 运行 `bash scripts/test-console.sh --grep 'business session'`，退出 0。真实 Chromium、Go 控制面和 PostgreSQL 执行以下流程。项目详情打开会话，按当前 revision 创建独立副本，读取实际环境准备阶段和 Workspace。用同一会话继续相同副本，检查后台版本前进且 Workspace ID 保持一致。尝试切换项目前先收到 `BINDING_CONFLICT`。显式重绑、解绑和关闭均验证了服务端状态，原副本继续可读，另一租户返回 404。390 px 手机视口通过横向溢出检查。 [手机截图](assets/management-console/session-mobile.png)

在固定 E2B Embed 上，`RUNISLE_UI_TEST_E2B=1 bash scripts/test-console.sh --grep 'open a business session and observe'` 覆盖镜像探测、按保存项目版本开启会话、等待四项就绪条件，以及直接重访会话路径时重新读取沙箱就绪信息。同一用例经 Guest 文件编辑、业务检查点保存及内容清单核对确认 SHA-256 和 generation，最后终止并对账。与沙箱生命周期用例联合复验 2 项通过，耗时 17.6 秒。 [E2B 报告](e2b-runtime.md) · [Guest 检查点报告](guest-workspace-checkpoint.md)
