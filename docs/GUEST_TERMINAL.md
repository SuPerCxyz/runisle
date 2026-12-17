# Guest 终端

Native Guest Agent 启动时探测 devpts。已核验构建且探测成功的 Sandbox 在 `GET /api/v1/sandboxes/{id}/readiness` 返回 `pty_supported: true`。更新 Guest Agent 后重新构建、登记固定模板并启动 Sandbox。需要交互 shell 的镜像应提供 `/bin/sh`。工作项目目录为 `/workspace`，打开请求可用 `.` 或相对路径。

| REST 路径 | 字段和行为 |
| --- | --- |
| `POST /api/v1/sandboxes/{id}/ptys` | 提交 `executable`、可选 `args`、`working_dir`、`rows`、`cols`。返回 200 和当前终端。 |
| `GET /api/v1/sandboxes/{id}/ptys/{pty}?cursor=0` | 按字节游标短轮询。将本次 `output_cursor` 用于下次读取。 |
| `POST /api/v1/sandboxes/{id}/ptys/{pty}/input` | 提交标准 Base64 `input` 和 `sequence`，从 0 开始，以最新 `next_input_sequence` 为准。最大 64 KiB 输入。 |
| `POST /api/v1/sandboxes/{id}/ptys/{pty}/size` | 提交 `rows` 和 `cols`，范围 1 到 1000。返回实际尺寸。 |
| `DELETE /api/v1/sandboxes/{id}/ptys/{pty}` | 返回 202 和关闭操作，查询操作后确认进程回收。 |

更改请求使用 `Idempotency-Key`，可用 `If-Match` 检查当前 Sandbox 版本。输入回执不明确时，使用原幂等键、序号和字节重试。改变这些字段会得到冲突。按游标取输出时，`output` 包含标准 Base64 编码的原始字节。一次返回最多 256 KiB，`truncated: true` 表示游标之前的部分所需字节已离开缓冲。进程结束、关闭、过期或丢失时 `state` 分别为 `exited`、`closed`、`expired` 或 `lost`，`eof: true` 表示可停止轮询。

终端绑定到创建者和 Sandbox incarnation。Guest 使用工作区受限目录、固定非 root 用户及现有 cgroup 限制。同一 Native Guest 同时接受一个终端或普通执行任务。关闭需确认 Guest 进程树清理，Guest 硬期限也限制终端存活。控制面记录身份、状态、摘要及关闭操作。最近一个终端的输出保存在 Guest 内的滚动缓冲区；重启 Guest 或在同一 Guest 打开下一个终端会丢失旧输出。每个 Guest 保留最多 256 个回执。

MCP 保留 `sandbox_pty_open`、`sandbox_pty_write`、`sandbox_pty_resize`、`sandbox_pty_close` 的合同。MCP 的 `input` 为 UTF-8 字符串，`output` 为标准 Base64。终端输入输出可通过 REST 游标读取。未核验终端能力的 Sandbox 返回 `UNSUPPORTED_CAPABILITY`。 [实机结果](../reports/native-pty.md)
