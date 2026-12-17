# 沙箱命令、长输出与快照回收

适用于 0074。以下为 MCP `tools/call` 参数，实际编号使用本人沙箱和实际回执。先用 `tools/list` 核对可用能力。其他成员和管理员不能代读本人执行输出。

## 提交一次，按编号查询

调用 `sandbox_exec_start`，兼容入口 `sandbox_exec` 使用相同的异步受理和幂等规则。

```json
{"sandbox_id":"sandbox_example","executable":"/bin/sh","args":["-c","printf 'hello\\n'; printf 'note\\n' >&2"],"working_dir":".","timeout_seconds":60,"idempotency_key":"one-command-01"}
```

- 使用沙箱内存在的绝对可执行路径，参数单独传递。MCP 工作目录只支持 `.`，对应工作区根。不要传 stdin、凭据或系统保留变量。Native 最多 256 个参数，每个最多 16,384 字节，含有效环境的程序请求还有总量限制。超时范围为 1 至 86,400 秒，不能突破沙箱的更早硬期限或预算。
- 受理时保留 `execution_id` 和 `operation_id`。网络中断时可用原参数与原幂等键找回回执，切勿换键盲重发。异参复用同键会冲突。收到工具调用错误时先看错误码，参数、权限、额度、Guest 状态不合格可在提交前拒绝。无响应不能推断未受理。
- 用 `sandbox_exec_get` 传 `sandbox_id` 和 `execution_id` 查询，或用 `operation_get` 核对操作。工具成功代表获得回执。以 `outcome`、`state`、`operation_state`、`error_code` 和 `exit_code` 判断实际结果。进程非零退出可以有成功的操作回执。
- `sandbox_exec_cancel` 传本人执行与沙箱编号和独立幂等键，查询原操作直到终态。支持进程检查的 Native 上，`sandbox_process_kill` 仅管理员本人可用，须匹配当前执行编号和真实 PID（大于 1），仅支持 `KILL` 整个执行组。普通用户用取消工具，不支持 `TERM`。

| outcome | 判断 |
|---|---|
| pending、running | 继续按原编号轮询 |
| succeeded、nonzero_exit | 已取得退出码，分别为零或非零 |
| timed_out、cancelled | 超时或取消，缺失退出码不能解释成成功 |
| start_failed、failed | 可执行程序启动失败，或其他有明确依据的失败，结合错误码处理 |
| unknown | 不能确认最终效果，保留编号，检查原操作和实际副作用后再决定 |

仅在取得可信退出码时报告 `succeeded` 或 `nonzero_exit`。进程被信号终止而没有可信退出码时，执行记为 `failed`，`outcome=unknown`、`exit_code` 为空，操作错误码为 `EXECUTION_OUTCOME_UNKNOWN`，不能当作普通非零退出或成功。

## 运行中分块读取

`output_mode=live` 表示本次执行启用持久输出。用同一个 `sandbox_exec_get` 工具，首次读取省略游标。

```json
{"sandbox_id":"sandbox_example","execution_id":"exec_example","output_stream":"stdout","max_output_bytes":65536}
```

1. 每路单独保存 `page.next_cursor`，下次作为 `output_cursor` 原样传入，不能混用 stdout、stderr 或其他执行的游标。每页最多 262,144 字节。`offset` 是起始字节，`size_bytes` 是本页字节数。按偏移拼接解码后的 `data_base64`。UTF-8 可能跨页，使用增量解码器或拼接后再解码。重读同一段时按偏移去重。
2. 运行中没有新字节时本页可以为空，保留原位置，稍后再读。`eof=true` 才表示该路已确认读完保留的前缀。`incomplete=true` 表示执行已结束但未能确认所有输出，不能标成完整。出现这种情况保留已收到数据和原编号，切勿仅为补读而重复执行有副作用的命令。
3. 每路保留前 8 MiB，超出后继续排空并标 `page.truncated=true`。省略流参数可取短文本预览，顶层 `output_truncated` 表示预览不能代表全部内容。旧镜像 `output_mode=legacy` 只提供短预览，不支持流参数。升级服务不会改变已发布镜像，使用带新 Guest 的已验证新修订才能启用该能力。
4. 新版提交时按租户对象额度预留两路共 16 MiB，结束后按实际保留量计，操作结束后保留 24 小时。角色和项目授权仍需有效。跨连接或本人换 Key 可以继续。到期后 `output_mode=expired`，分块请求返回 410，后台清理。命令输出可能包含敏感数据，避免把凭据写入命令、环境、输出或文件。
5. REST 可读 `GET /api/v1/executions/{id}?output_stream=stderr&max_output_bytes=65536`，后续增加 `output_cursor`。命令输出与[显式保存的沙箱产物](V4_SANDBOX_ARTIFACTS.md)各自独立。

## 目录变化

用 `sandbox_watch_directory` 提交 `sandbox_id` 和工作区相对 `path` 得到初始 `next_cursor`。下次对相同路径和同一运行代际传入 `cursor`，可选 `wait_seconds` 为 0 至 30。无变化时返回空列表。发生变化时 `items` 提供 `event_id`、`occurred_at`、`type=directory.changed` 与 `message`（观察的目录）。这是目录观察结果，不包含精确的文件变更历史。请重新列目录确认当前文件。

## 仅回收已消费且无引用的快照

独立的 `sandbox_snapshot_create` 使用 `kind=vm_full`，原实例可按受支持的 `sandbox_resume` 的 `resident` 模式继续。休眠实例用 `sandbox_unhibernate` 恢复。资源管理和恢复仍按原权限。消费不会自动删除快照。已恢复的运行实例可能仍引用原内存文件。

本人具备当前项目写权限时，可从快照列表选择单条记录，确认沙箱、快照、原逻辑大小和影响后回收。以 `can_reclaim` 和最终回执为准。仍在使用、引用未清除、归属不明、未消费或 Host 不可核实时不得强行操作。实际独占大小不可据逻辑大小推算，保留的备份也可能仍占用磁盘。

- 回收前会在 Host 重新校验快照文件摘要，大快照可能需要较长时间；页面、REST 或 MCP 请求超时后先按原记录核实结果，不要盲目重复提交。
- MCP 通过 `sandbox_snapshot_list` 查询本人的沙箱，选定后用 `sandbox_snapshot_reclaim` 提交 `sandbox_id`、`snapshot_id`、`idempotency_key`。
- REST 使用 `DELETE /api/v1/sandboxes/{id}/snapshots/{snapshot_id}`，请求头传 `Idempotency-Key`，无请求体。只处理该快照的文件，保留历史、原逻辑大小和审计。不会销毁沙箱或自动清除其他记录。
- `reclaim_state` 为 retained、reclaiming、failed、reclaimed。结果不明先查原记录，用同一键核实。明确失败后核对 `reclaim_error` 和阻断原因，处理引用或主机问题后重新确认并用新键重试。缺失或不一致的文件不能当成成功回执。已回收文件无法恢复。
