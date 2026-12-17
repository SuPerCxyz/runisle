# Native Guest 调试

在 Sandbox 详情中打开 **Guest 调试**。沙箱须处于 `RUNNING`，已完成 Guest Agent 握手并持有附加 Workspace 的写租约。`GET /api/v1/sandboxes/{id}/readiness` 的 `supported_debug_adapters` 列出该 Guest 能使用的适配器。

1. 选择 Go / Delve 或 Python / debugpy。Go 需要位于 Workspace 内、保留调试信息的可执行文件。Python 选择 Workspace 内的 `.py` 文件。
2. 输入程序和工作目录的相对路径。工作目录取 `.` 时使用 Workspace 根目录。每行输入一个 `相对路径:行号`，例如 `cmd/main.go:18`，再启动调试。
3. 进入中断状态后查看调用栈，选择栈帧查看局部变量。可以继续、暂停、单步进入、跳过或退出，也可以替换断点列表。
4. 停止调试后等待清理操作成功。工作区文件仍可继续执行、读取或保存为 checkpoint。

## 镜像部署

重新构建 Native Guest Agent、Host Agent 和控制面，按 Native 部署文档准备只读根盘。在 x86_64 Guest 的 `/opt/runisle/bin/dlv` 安装 Delve 1.26.3。在 `/opt/runisle/bin/python3` 安装支持 debugpy 1.8.22 的 Python 并将包和运行时库一并写入根盘。核对工具版本、授权和根盘摘要，再登记独立模板 revision。生产 Host 的 JSON `Host` 对象中可按实际制品设置 `DebugTools` 为 `["delve", "debugpy"]`。`DebugCPUMillis` 为 Guest cgroup CPU 额度，单位为千分之一 vCPU，默认 `500`，范围 `10` 到 `1000`。 [Native 安装](NATIVE_RUNTIME.md#专用-host-agent)

调试进程在 Guest 内以 UID 1000 启动。Delve 使用同一 Guest 内的私有 Unix socket，debugpy 使用私有管道和 Guest 回环。应用服务按当前用户、沙箱 incarnation 和 Workspace 写租约核对授权。会话最多运行 15 分钟，沙箱更早到期时使用更短的期限。一个 Native Guest 同时容纳一个调试会话或普通执行作用域。每次检查最多返回 32 个栈帧及 80 个变量。

探针只开放 [版本锁](../versions.lock.json) 中已验证的适配器。未安装适配器的模板仍可正常启动。会话到期后返回 `failed` 和 `expired`，再使用停止操作核对进程回收结果。若收到 `DEBUG_BREAKPOINT_UNVERIFIED`，先确认源码路径和行号与当前程序一致，然后重新提交完整断点列表。

遇到 `UNSUPPORTED_CAPABILITY` 时，检查选择的模板、Host `DebugTools` 配置和 Guest readiness。遇到 `INVALID_DEBUG_PATH` 时，检查路径是否在附加 Workspace 内、文件类型是否正确，且各段是普通目录或文件。若状态显示清理未确认，可按原操作 ID 检查最终结果。

## REST 和 MCP

| REST | 用途 |
| --- | --- |
| `POST /api/v1/sandboxes/{id}/debug-sessions` | 提交 `workspace_id`、`adapter`、`program`、`working_dir`，以及可选 `args` 和 `breakpoints`。返回 201 与 `debug_session_id`。 |
| `GET /api/v1/debug-sessions/{id}` | 读取最新状态和调用栈。使用 `include_variables=true` 与可选 `frame_id` 读取变量。 |
| `POST /api/v1/debug-sessions/{id}/actions` | 提交 `action`，可选值为 `continue`、`pause`、`next`、`step_in`、`step_out` 和 `set_breakpoints`。设置断点时提交替换后的 `breakpoints` 列表。 |
| `DELETE /api/v1/debug-sessions/{id}` | 返回 202 和清理操作。用操作接口确认进程回收。 |

写操作使用 `Idempotency-Key`，可携带 `If-Match` 检查 Sandbox 版本。MCP 的 `debug_session_start`、`debug_session_get`、`debug_session_action` 和 `debug_session_stop` 使用同一服务。

## 定向验收

`bash scripts/native-debug-fixture.sh NEW_FIXTURE_DIR` 生成 Go 和 Python 的验证程序。让 Vite 使用已配置隔离 Native 模板的控制面作为 `RUNISLE_UI_API_ORIGIN`，将 `RUNISLE_UI_TEST_URL` 指向测试页面。测试读取 `RUNISLE_UI_TEST_ADMIN_FILE` 和 `RUNISLE_UI_TEST_OUTSIDER_FILE` 中的测试身份。设置 `RUNISLE_UI_TEST_NATIVE_DEBUG_FIXTURE` 指向刚生成的目录，设置 `RUNISLE_UI_TEST_NATIVE_DEBUG_TEMPLATE` 为已登记的 Native 模板 ID，再从 `frontend` 执行 `pnpm test:ui tests/guest-debug.spec.ts`。

第一段验收覆盖 Native Guest 内的 launch 工作流。attach 到既有 Guest 进程、源码版本差异提醒与调试日志由 DEBUG-02 后续验证。 [实机结果](../reports/native-debug.md) · [DEBUG-02 实施状态](../openspec/changes/build-microvm-studio-v3/tasks.md)
