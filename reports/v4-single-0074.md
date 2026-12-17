# 0074 单节点执行、产物与快照回收记录

2026-12-16，时间均为北京时间。本记录覆盖受控隔离站的候选代码实测、独立审查修复、浏览器与 MCP 交叉验证及定向后端回归。**正式站尚未升级，正式交付尚未完成，本报告不表示 0074 已全部验收。** 未运行全量 E2E，未修改主机时钟。

[命令、长输出与快照回收](../docs/V4_EXECUTION.md) · [显式保存产物](../docs/V4_SANDBOX_ARTIFACTS.md) · [单机升级](../docs/V4_SINGLE_NODE.md)

## 候选与范围

隔离机 `runisle-rocky-fe87115d` 已由 0073 单行版升级并准入 0074。升级准入后，独立静态审查发现需要修正的问题；本轮修复后重新构建候选 rc3，并在同一隔离机的新隔离项目重新完成完整 MCP 主链、Web 交叉验证、长输出、退出语义和物理核对；本报告的实机数据均取自最终 rc3 轮次。正式站 `runisle-rocky-4ab2af85` 仍保持 0073 加三次 Web 增量，本轮未对其执行升级、登录或业务写入。

独立审查修复项：

1. 休眠快照恢复失败后，Host 在确认新 VM 清理成功后释放已停止 claim 和 `consumed` 标记，使原操作重试或新操作可按同一快照重新恢复；已消费后再次恢复仍被拒绝；残留标记对应无 claim 状态时可完成清理重试。`continued` 标记改为在确认父 VM 仍有效后写入，并处理同步/状态切换失败时的标记清理。
2. 未取得可信退出码的进程（如 Guest 内 `kill -9 $$`）不再报告 `nonzero_exit` 和 `-1`。平台记录执行 `failed`、`outcome=unknown`、空 `exit_code`、操作错误码 `EXECUTION_OUTCOME_UNKNOWN`。
3. 取消请求与后续结果观察使用独立时间预算；即使取消确认返回待定或超时，只要原执行观察已证实结束状态，就采用该终态。
4. 快照回收 REST 与 MCP 请求允许最长 3 分钟，页面回收请求等待 195 秒，与 Host 对快照文件重新计算摘要的时间边界一致。
5. 已保存产物复制的 Guest 写入幂等标签与平台绑定同一套归属范围，同人换 Key 用原幂等键重试仍能命中同一请求；普通上传仍绑定签发凭据。
6. 更新 MCP 目录摘要锁定测试为当前合同文件摘要。离线包中的 `output-guest-agent` 按 0065 先例冻结原基线产物 `c80b7797…`（Guest Agent 代码未改）；因 Guest 入口经连接器间接链接 `internal/platform`，从新源码重建的摘要为 `640c90ca…`，无法由当前源码逐字节复现旧离线件，该重建件未替换离线包或既有镜像绑定。

## 隔离站业务链

通过真实 Web 流程从已发布 r1 创建同系列新修订 r2。上传根盘 2,147,483,648 字节、自带内核 45,191,480 字节，核对 512 个根盘分块、11 个内核分块、源文件未变化、两次冷启动、Guest Agent 绑定与临时操作员撤销。r2 成为当前已发布修订，Guest Agent 摘要 `c80b7797938df387f2a13c80535912bfb0a5fc046be93d883fbeeb07d283f616`；r1 保持已发布且非当前，Guest Agent 为原 `bd19a2e8…`。准入后的旧账户、项目、镜像、沙箱记录、仓库绑定与历史快照目录核对保持；隔离机接口与 16 件 Web 静态资源均按新候选摘要核对。

MCP 主链在新隔离项目按阶段一次执行通过：`create → preflight → basic → cancel → generate → exported → captureA → wakeA → destroyA → createB → reuse → power → captureB → wakeB → destroyB → handoff → reclaim`。

- 输入与终态：`working_dir="."` 工作目录通过；非根目录、超长 UTF-8 参数和保留环境变量在提交前拒绝，`stdin` 明确拒绝。普通成功、仅 stderr、双路参数/中文环境、非零退出 7（操作仍成功）、启动失败、超时、Guest PID 1000、取消与真实 PID 的 `TERM` 拒绝均符合合同。额外实测 `kill -9 $$` 返回 `state=failed`、`outcome=unknown`、`exit_code=null`、操作错误码 `EXECUTION_OUTCOME_UNKNOWN`。
- 幂等、目录与产物：原键重放返回原执行编号，异参同键冲突。目录观察游标返回一次 `directory.changed` 后空读。显式保存 31 字节产物，摘要 `8b5ad836cfe6e08d45a4f8277742f724e789a4b3eb9e2a3c4c4240b92a278fd5`。临时导出引用仅原凭据可读；另一个人收到不可见，管理员也不能代读。同人第二把 Key 在源沙箱销毁后把保存件复制到另一台本人沙箱，原键重放一致，同名冲突拒绝，复制件字节一致；目标停止再冷启动后仍可读取原保存件。
- 快照 A（休眠产生）：`HIBERNATED` 时快照 `ready/retained`、不可回收、执行拒绝、临时资源不可读；物理核对文件存在，memory 201,326,592、vmstate 13,018、work.ext4 536,870,912 字节，硬链接数 1。唤醒后 `RUNNING`、快照 `consumed/retained/IN_USE`，memory 与 vmstate 硬链接数 2。销毁源后 `DELETED`、快照 `consumed/retained/can_reclaim=true` 且文件仍在。
- 快照 B（resident 快照产生）：`PAUSED` 时 `ready/retained/NOT_CONSUMED`；恢复后 `RUNNING`、`consumed/retained/can_reclaim=true`；销毁后保留文件待回收。两台测试沙箱均按精确归属与版本销毁。
- 回收：前端以 `channel=web` 的 A 快照完成一次明确回收，写入跨进程意图与回执记录（同一幂等键摘要、请求次数 1、状态 200、`consumed/reclaimed`）；物理核对 A 目录已不存在，B 目录仍存在。随后后端通过 MCP 回收 B；物理核对两目录均不存在，历史快照目录逐字节未变。`verify` 阶段核对 A/B 记录保留、`文件已回收`、无回收按钮、其他账号不可见；未重发 DELETE。

## 浏览器与 MCP 交叉验证

Chromium 153.0.8010.12 经受信 HTTPS 与固定 TLS 公钥验证 16 件静态资源及候选清单摘要。`artifacts` 阶段以本人两把 API Key 和密码登录分别核对同一产物，下载字节数 31、文件名、大小、Content-Digest、SHA-256 与 MCP 一致；其他账号不可见。密码会话通过账户菜单二次确认退出，断言服务端注销回执 `logged_out=true` 且页面返回 `/login`；API Key 登录退出确认客户端返回登录页。断言失败时浏览器清理流程执行最佳努力注销并关闭上下文。

`reclaim` 阶段在 390 像素宽度验证确认弹窗的快照、来源沙箱、项目、原逻辑大小和不可撤销提示，取消后焦点回到触发按钮；确认后只产生一次 DELETE。`verify` 阶段以新进程核对服务端记录与历史，跨进程记录阻止重复回收。实机确认弹窗截图见下表。

| 场景 | 桌面 | 移动/其他 |
| --- | --- | --- |
| 回收确认（受控样例） | [1440](assets/v4-0074/mock-reclaim-1440.png) | [390](assets/v4-0074/mock-reclaim-390.png) |
| 已回收历史 | [1440](assets/v4-0074/mock-reclaimed-1440.png) | [390](assets/v4-0074/mock-reclaimed-390.png) |
| 快照列表 | [1440](assets/v4-0074/mock-snapshots-1440.png) | [390](assets/v4-0074/mock-snapshots-390.png) |
| 沙箱列表 | [1440](assets/v4-0074/mock-sandboxes-zh-1440.png) | [390](assets/v4-0074/mock-sandboxes-zh-390.png) |
| 实机回收确认 | [隔离站截图](assets/v4-0074/reclaim-confirm.png) | |

本地定向模拟 `lifecycle-snapshots-local.cjs`（1440/390、三次回收尝试、取消回焦、失败重试、权限变化、历史保留与布局单行）及 `sandbox-artifacts-local.cjs`（空文件、8 MiB、摘要/大小异常、403/404/410、文件名清理、双宽度）均通过；类型检查与生产构建通过，Vite 仍有既有大块提示。

## 长输出与新旧 Agent

- r2 双流：运行中先读 stdout/stderr 首段，各做一次空读且游标不变；跨流游标和跨执行游标均拒绝 `INVALID_ARGUMENT`，其他账号 `NOT_FOUND`。同人第二把 Key 重新连接后从 1 字节前缀恢复（覆盖 UTF-8 字符跨页），再分页读完 stdout 237,809 字节（8 页）与 stderr 266,509 字节（9 页），每页按 Base64 解码、offset 与 size_bytes 连续性核对，末页后重复读取为空且游标不变；省略流参数的文本预览标记截断。
- 每路上限：每路发送 8,413,200 字节，实际各保留 8,388,608 字节（32 页），`page.truncated=true`，Guest 继续排空。两路均完成且未把截断前缀当作完整。
- 取消与销毁后续读：运行中读取 13 字节标记后取消，结果为 cancelled、退出码空，已保留前缀完整；源沙箱销毁后，新进程仍可读取双流完整保留内容。旧 r1 使用 `legacy` 短预览，传 `output_stream` 返回 `UNSUPPORTED_CAPABILITY`，不静默升级输出能力。
- 新旧实例均经后端精确核对项目、修订、创建操作资源和版本后销毁；隔离站物理核对无活动测试实例。
- 24 小时边界采用 PostgreSQL 定向测试：完成操作时间回拨 25 小时后，分页返回 410/`EXECUTION_OUTPUT_EXPIRED`，文本预览为 `expired` 且不泄露内容，Worker 清理后 `runtime_execution_chunks` 对应分块不存在。未改系统时钟或声称实际等待 24 小时。

## 定向回归与证据

- 新源码 PostgreSQL 竞态定向：`TestPostgresExecutionOutput`（5.86 秒）、`TestPostgresMCPSharedOperations`（6.68 秒）、`TestPostgresGuestTransfer`（5.14 秒）、`TestPostgresSavedArtifact`（6.66 秒）全部通过，总计 25.435 秒。
- 新源码定向单元：恢复标记释放与 continued 前置校验、未验证退出码、取消观察优先、 Guest 写入幂等标签作用域、REST/MCP 回收超时、MCP 目录摘要均通过；Go 全包编译通过。
- 隔离站复验证据：新候选 MCP 主链/长输出/回收日志与物理核对位于本轮私有验证目录，未进入源码交付；前端实机回收确认记录与安全失败收尾在隔离站临时目录验证。未将凭据、原始命令输出或临时目录写入报告。

## 受验候选摘要（rc3）

| 项目 | SHA-256 |
| --- | --- |
| 29 项离线清单 | `e8ed10bcac7774757818c718994e9ce73efcd91dc1fb7f254ed2c81c38696fd0` |
| 离线压缩包 | `61c6c3a6ccddf2064adea1dbfdf786741949c345addd5541df711e8fede2005c` |
| 升级脚本 | `ff61b0875b178132f17d0f4d37f76ad47a125141651e8f3032f87538b798f1d1` |
| API、Worker 和仓库服务 | `d6cc117971ef7517ff8540ac731bf9c45333186ae56bab4f390a3e1c3ebb5394` |
| Native Host | `377f1de5e68c0a6160d3f6f31835dd3be4f7b7b6bc5aeab797b7b72ce3607cb2` |
| OpenAPI | `28b0b8ab913414ccc551b547ae7793c30c0d7d4a2f3273c671ed63004b4074dc` |
| 离线 Guest 输出代理 | `c80b7797938df387f2a13c80535912bfb0a5fc046be93d883fbeeb07d283f616` |
| 新源码重建输出代理（未替换离线件） | `640c90cadab0214001c50eb6effeb195ae095ac371b4b531bce9dd5888d5db8a` |
| Web 首页 | `70391b9dd626f7383f5ba0648e83ab5a391b9d5dccf2b37cb459867eedf387f9` |
| Web 16 项相对路径清单 | `b78ce68e20d03f37453445e44784dc7cde340902a71718d6990314ae2da61073` |

## 已知边界与后续建议

- 恢复失败清理的集成回归未覆盖：现有新增测试覆盖标记/停止 claim 释放和活跃 claim 保护，但未注入 `RestoreSnapshot` 的 Resume/rebind/Connect 失败或 `resumeCapturedVM` 的同步/状态切换失败。若 Host 在 Kill 写入停止 claim 后、清理标记前中途崩溃，重试仍可能停在原 claim，需要运维先核现场，不能自动重放。
- 失败发生在 VM 已 Resumed 后的 rebind/Connect 阶段时，清理会杀死新 VM 并释放消费标记以允许重试；该阶段 Guest 快照令牌未解除且平台尚未发布新实例，但未对“Guest 已产生外部副作用”的极端重放场景做专门回归。
- `resumeCapturedVM` 在状态已 Resumed、仅 `snapshot_release` 失败后的重复恢复分支未做 KVM 注入回归；正式升级前建议补充 Host 故障注入测试，或在维护窗口继续观察该错误路径。

## 未完成项与正式门禁

1. 正式站仍为 0073 加三次 Web 增量；尚未对最终 rc3 清单执行正式升级前备份/准入流程、正式升级、旧数据与入口基线核验或正式交付校验。
2. rc3 的升级/准入/回退演练未重放（遵循停点不重放约束）；当前只在隔离站完成 rc1 升级/回退后对 rc2/rc3 做受控原地运行更新复验。因此任务 19.4、19.5 保持未勾选。
3. 正式升级后仍需由本人在工作站受控终端以无回显方式完成 r1 到同系列 r2 新修订的创建新版本、校验与发布、二次确认注销及旧版保留检查；未在正式站或测试中代替该流程。
4. 正式升级前应重新核对正式站只读基线、空余空间、无活动实例/操作、备份与回退条件，并按正式门禁安排维护窗口。
