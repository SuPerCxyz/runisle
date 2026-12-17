# Guest 文件目录

目录路径以授权 Guest 的 `/workspace` 为根。根目录写作 `.`，子目录写作 `src` 或 `src/lib`。使用平台身份访问 API。文件路径来自项目授权范围，不能指定主机路径或任意运行时实例。

| MCP 工具 | REST 相对路径 | 输入和结果 |
|---|---|---|
| `sandbox_list_files` | `GET /api/v1/sandboxes/{id}/files/list` | 传 `path`，可选 `limit` 和 `cursor`。按名称顺序返回直接子项和下一页游标。默认 50 条，最多 200 条。 |
| `sandbox_watch_directory` | `GET /api/v1/sandboxes/{id}/files/watch` | 首次传 `path` 取得基准游标。后续传同路径和 `cursor`，可选 `wait_seconds`（0 至 30 秒）。发生变化时返回一条 `directory.changed`，随后刷新目录列表。 |
| `sandbox_mkdir` | `POST /api/v1/sandboxes/{id}/files/mkdir` | JSON 传 `path`，父目录须存在。REST 带 `Idempotency-Key`，可用 `If-Match` 校验 Sandbox 版本。MCP 使用 `idempotency_key` 和可选的 `expected_version`。 |

MCP 的每个请求均须传 `sandbox_id`。同一身份用同一幂等键重试目录创建可收到原回执。不同键创建已存在目录将返回冲突。实际写入遵守项目写权限、Workspace 租约和当前沙箱可写状态。需要持久保留的文件请随工作区保存 checkpoint。

目录列表隐藏受保护的仓库元数据和疑似密钥，显示符号链接类型但不读取链接目标。每次扫描最多 10,000 项，可见路径合计最多 8 MiB。翻页期间元数据改变会返回 `STALE_CURSOR`，应从第一页重读。监听基于当前目录直接子项的元数据摘要，每秒最多轮询一次，不能还原两次采样间已恢复的变化，不递归记录每个子目录的事件。恢复后新 Guest 实例必须重新取得游标。

E2B 模板需构建并固定本版 `cmd/runisle-workspace`，为非特权 Guest 用户配置正确的 helper SHA-256。自 0041 起，普通文件读写、上传、下载均要求 helper 支持 `read-safe` 和 `write-safe`。只有旧文件动词的模板会返回 `UNSUPPORTED_CAPABILITY`，不会回退。目录接口另行检查 `directory`，通过目录检查无法证明可安全读写文件。升级步骤见[模板部署](DEPLOYMENT.md#构建并验证-runisle-模板)和[传输验收](../reports/guest-transfers.md)。

## Native Guest 的文件删除

在控制台的沙箱详情中选择“读取文件”。可进入目录、返回上一级、翻页、记录状态、检查变化和创建目录。选择文件即可读取内容，文本编辑保留原有摘要校验。管理员可删除选中文件或空目录，操作完成后页面重新加载，删除失败时操作详情提供错误原因。

`sandbox_delete_file` 和 `POST /api/v1/sandboxes/{id}/files/delete` 在 Native 上可用。需要租户管理员和项目写权限。输入使用 `path`、可选 `expected_sha256` 和可选 `recursive`。REST 带 `Idempotency-Key` 和可选 `If-Match`，MCP 使用同名业务参数及 `idempotency_key`、`expected_version`。收到 HTTP 202 后用返回的 `operation_id` 查询终态。工作进程开始后不能取消。相同操作回执绑定原 Guest，重放不会删除同名新文件。

使用摘要保护的删除限 1 MiB 内的常规文件。递归删除必须显式设置 `recursive=true`，会先检查最多 10,000 个后代、最多 64 层目录，发现符号链接、受保护路径或特殊文件时拒绝。目录树检查在 Guest 独占写入时执行。物理磁盘故障可能造成局部写入，重要数据请先保存 checkpoint。操作不提交 Git，也不改变已有业务检查点。E2B 目录删除尚未接入。

## 进程、指标和状态日志

| 工具 | 沙箱 REST 子路径 | 适用条件 |
|---|---|---|
| `sandbox_logs_get` | `GET /logs?source=lifecycle` 或 `GET /logs?source=execution` | 查询控制面记录的生命周期或执行状态变更。支持 `since`（RFC 3339）、`cursor` 和 `limit`。不包含命令文本、标准输出、环境变量或 Guest、Firecracker 和 Host Agent 的原始日志。 |
| `sandbox_process_list` | `GET /processes` | Native Guest 的当前作业 cgroup。支持分页。只返回 PID、状态和有权查看的执行 ID。不会枚举宿主机进程。 |
| `sandbox_process_kill` | `POST /processes/kill` | Native 管理员须传 `pid`、`execution_id`、`signal=KILL`，并使用写操作幂等键及可选沙箱版本。平台核验当前 Guest 及执行归属后取消同一执行的整个 cgroup。返回原执行操作，成功取消时终态为 `cancelled`。不接受单独 PID、PTY/调试进程、INT、TERM。 |
| `sandbox_metrics_get` | `GET /metrics` | Native Guest 的单次采样。CPU 取约 100 毫秒采样间隔的总忙时比例，无法计算时为空。内存取总内存减空闲内存，含缓存。工作盘按已占用块统计。时间偏差超过 30 秒标记 `stale`。无网络流量或历史采样，指定历史范围或步长返回不支持。 |

REST 子路径以 `/api/v1/sandboxes/{id}` 开头。启用新能力时需一并重建 Native Host Agent、Guest Agent 和 Guest 根盘，配置新摘要，复核实际就绪状态。既有锁定镜像不会被原地替换。
