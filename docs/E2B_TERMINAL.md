# E2B Guest 终端与命令取消

## 部署和兼容性

先备份控制面数据库与对象目录、保存原模板及固定摘要，并排空旧 worker。升级 API 与 worker 并执行迁移 `0052_envd_terminals.sql`。原有 Native 终端保留原处理路径。E2B 使用[固定版本的 envd](https://github.com/e2b-dev/runtime/tree/08b89af151af03fd58f215de5f776412a35684e8/packages/envd/internal/services/process)和 [E2B Python SDK 2.46.0](https://pypi.org/project/e2b/2.46.0/)。按[部署说明](DEPLOYMENT.md)以新模板名构建。使用独立、已授权的 Embed 实例和指定的固定基础版本，勿覆盖现有模板、密钥或基础镜像。

~~~bash
CGO_ENABLED=0 go build -buildvcs=false -trimpath -o /private/path/runisle-workspace ./cmd/runisle-workspace
/private/path/e2b-build-venv/bin/python scripts/e2b-embed.py build-template \
    "$BASE_BUILD_REF" runisle-terminal-v2 /private/path/runisle-workspace /private/path/e2b-api-key
~~~

将返回的固定构建、标记摘要、helper 摘要和 Guest 用户分别配置为 `RUNISLE_E2B_BUILD_REF`、`RUNISLE_E2B_BUILD_MARKER_SHA256`、`RUNISLE_E2B_WORKSPACE_HELPER_SHA256` 和 `RUNISLE_E2B_GUEST_USER`。API 与 worker 使用同一版本和绑定。不要给老模板配置新摘要。先保存工作区，再从新构建启动独立实例。

运行时校验所有权、团队范围、根用户持有且无组或其他用户写权限的标记文件、helper 及其父目录。终端只接受实际运行的 `envd 0.10.0`、用户 `runisle`、已验证的固定 helper 和可用的受保护 envd 凭据。控制面在真实 PTY 中执行 `supervise-v2 probe`，确认非 root 身份、可用的子进程收养能力、终端设备及预期版本回执。helper 必须可执行。旧模板的文件、目录、检查点和普通命令按各自能力继续工作。未验证终端时，`pty_supported` 为假，控制台隐藏打开按钮，直接打开返回 `UNSUPPORTED_CAPABILITY`。旧模板命令取消无法证明清理时会报告 `EXECUTION_CANCELLATION_UNVERIFIED`。

## 使用终端

在运行中的沙箱详情选择“打开终端”。浏览器使用 `/bin/sh -i`，工作目录为 `/workspace`。已选择的环境计划必须有效且工具已就绪。用户需有项目写权限，关联的会话和工作区租约仍有效。终端的执行权限不会授予宿主机权限。可按以下方式调用同一服务，写请求均使用独立幂等键。

| 操作 | REST，基于 `/api/v1/sandboxes/{id}/ptys` | MCP |
| --- | --- | --- |
| 打开 | `POST`，绝对路径、参数数组、工作目录、行列数 | `sandbox_pty_open` |
| 读输出 | `GET /{pty}?cursor=0`，后续传返回的 `output_cursor` | 通过授权 REST 流程读取 |
| 输入 | `POST /{pty}/input`，标准 Base64 与 `sequence` | `sandbox_pty_write`，按合同传文本 |
| 改尺寸 | `POST /{pty}/size`，行列分别为 1 至 1000 | `sandbox_pty_resize` |
| 关闭 | `DELETE /{pty}`，跟踪返回的操作到终态 | `sandbox_pty_close` |

同一租户、用户、原 API Key、成员版本、项目授权、业务会话、工作区租约、Guest 身份和运行代次须匹配。原密钥失效后，另一把密钥不能续读、写入或改尺寸。原用户持其他有效凭据且仍有项目写权限时可以发起关闭。已授权入队的清理不会因事后撤权而取消。终端以创建时的可运行期限、密钥到期和 24 小时上限中的最早值为界。访问依然要通过当前沙箱预算与生命周期检查。

输入最多 64 KiB，`next_input_sequence` 从 0 开始。客户端丢失 API 回执时可以用完全相同的幂等键和原请求查询结果。数据库先登记待确认序号，再向 envd 发送一次。HTTP 409 与 `PTY_INPUT_PENDING` 表示发送结果尚不确定。不能推定执行成功或失败，禁止重发内容。请关闭该终端，检查命令实际副作用后再决定后续操作。浏览器遇到这类响应会停用输入和重试。普通网络中断且未收到该响应时，重试沿用原幂等键。

终端输出为 Base64 字节，控制面在内存保留最近 256 KiB。单个 provider 每个 API 进程最多缓存 256 个流，连续 45 秒未访问会脱离观察。刷新页面可以按游标继续。API 切换、重启或流断开时通过 [Connect](https://github.com/e2b-dev/runtime/blob/08b89af151af03fd58f215de5f776412a35684e8/packages/envd/internal/services/process/connect.go) 续接。envd 不回放早期数据，服务会将中断标为 `truncated=true`，并预留一个游标单位表示缺口。请直接使用返回游标。若无法确认原进程，界面显示丢失或错误。多 API 实例建议使用会话亲和路由减少断流。切换后不得假定可补齐全部输出。

## 命令、撤销和审计

用 `sandbox_exec_start` 创建执行，`sandbox_exec_get` 查结果，`sandbox_exec_cancel` 请求取消。受理后继续查询操作和执行状态。执行命令使用绝对路径和独立参数。只有明确选择 shell 并传脚本时才按 shell 解释命令。用户非交互命令的标准输入接到空设备，固定监督进程独占 envd 输入管道。控制面只用 [SendInput](https://github.com/e2b-dev/runtime/blob/08b89af151af03fd58f215de5f776412a35684e8/packages/envd/internal/services/process/input.go) 传一个停止指令。用户进程发出的 HUP 或 TERM 不会形成有效的取消回执。

监督进程禁止提权，禁止转储，自身以非特权用户运行。停止非交互命令时先确认子进程仍存活且已停止，再终止并等待退出，收养并清理分离的后代，直至没有子进程。已结束的用户命令保留其退出码，包括 221 至 224。没有控制面取消请求、回执损坏、无法核实清理、退出码转义尾部丢失时不能报告成功取消或猜测退出码。正常退出、命令超时和已确认取消分别查看 `exited`、`timed_out` 和 `cancelled`。重连导致输出不全时标记截断。旧实例被替换后不能接管原执行。

在操作详情和审计中核对终端 ID、打开、已确认输入与关闭操作。使用 REST 读取当前行列数。控制面仅保存终端元数据、请求摘要、游标、序号与授权状态，不保存终端输入和屏幕内容。普通命令的操作参数、环境及有界标准输出和错误输出是独立的持久化业务记录。不要在命令、参数或环境中传入秘密。来宾应用、shell 历史、文件和内存快照也可能留存内容。

退出前确认终端关闭操作成功。密钥撤销阻断后续访问，但不会立刻终止已启动的命令。若无法确认关闭或执行清理，请先检查操作与沙箱状态，按授权流程保存必要数据并回收该沙箱。停止、失联和实际销毁须分别核实。不要单凭无法读取终端判断 Guest 已释放。[验收与复现](../reports/e2b-terminal.md)
