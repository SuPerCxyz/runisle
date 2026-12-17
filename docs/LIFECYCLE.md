# 生命周期、项目保留和可靠到期回收

版本：v3；核查：2026-12-10（Asia/Shanghai）。这是实现契约。所有状态必须由统一业务状态机推进，REST、Web、MCP、调度器和 Provider adapter 使用同一规则。wire 字段以 [DOMAIN_CONTRACTS.md](DOMAIN_CONTRACTS.md) 为准。原生硬件语义见 [FIRECRACKER_CAPABILITIES.md](FIRECRACKER_CAPABILITIES.md)，默认 E2B 与 Native 所有权见 [RUNTIME_PROVIDERS.md](RUNTIME_PROVIDERS.md)。不把文档状态当作已实现或已经实机验证。

## 1. 资源有各自生命周期

| 对象 | 保存什么 | Sandbox 到期后的默认行为 |
|---|---|---|
| Project | 来源、成员、项目策略、版本引用 | 保留，独立归档/删除流程 |
| Workspace | 当前工作副本、未提交修改、durable revision | 保留并解除计算绑定；Native 未保存盘转恢复资产，E2B 按已确认 checkpoint/Provider 资产恢复 |
| Session | 项目绑定、上下文引用、活动信息 | 保留，不能等同 MCP HTTP session |
| Agent Task | 指令、分支、执行状态、测试、checkpoint | 可完成、失败、取消、待恢复；与 VM 状态分离 |
| Sandbox | 临时 CPU、内存、网络和 VMM | 依策略暂停、休眠、停止或回收 |
| Persistent Volume | 用户独立保存的数据盘 | 默认解绑后保留 |
| Workspace Checkpoint | 代码与工作副本保存；引用项目各 source 的聚合 revision manifest | 独立保留期限和引用计数 |
| VM Snapshot | memory、vmstate、各盘 revision，由 `VMCheckpointManifest` 组织 | 独立保留期限；引用必要 Workspace Checkpoint |
| EnvironmentProfile revision | 不可变环境需求与策略，profile_id 关联多个版本 | 保留；不因 Sandbox 删除而改变项目默认配置 |
| TestPlan / TestTarget | 测试计划版本、目标稳定身份与配置引用 | 保留；URL 变化不改写旧运行目标 |
| TestRun / cell / attempt | 矩阵、固定环境、每次执行和产物引用 | 独立保留；计算失败不抹掉重试/报告 |

删除 Sandbox 不级联删除 Project、Workspace、持久 Volume 或已发布 checkpoint。Project 删除是另一个需授权的资源操作；先检查活跃任务、引用和保留/恢复政策。

## 2. 状态模型

采用独立字段，避免用一个字符串表示所有事实：

- `desired_state`：用户或策略希望达到的计算状态。
- `observed_state`：对应 Provider 可证实的计算状态；Native 来自 Host Agent，E2B 来自其 API/事件/对账。
- `provider_state`：保留 Provider 原始状态；不能把 E2B paused 直接当本平台驻留内存 PAUSED。
- `operation_state`：当前任务 queued/running/retrying/failed/completed。
- `dirty_state`：clean/dirty/unknown，表示当前 Workspace 是否偏离记录基线。
- `save_state`：idle/saving/replicating/failed，表示当前保存流程。
- `durability`：none/saved_local/durable，表示已完成 checkpoint 的耐久等级。
- `durability_scope`：host_local/replicated/object_backup_verified，说明证据覆盖范围。
- 并列保存 `current_generation`、`checkpoint_generation`、`last_checkpoint_id`、`last_durable_checkpoint_id/at`。旧 checkpoint 已 durable 不表示当前新修改已保存；后台回执不得用单一 saved 状态覆盖后来产生的 dirty。恢复待处理由 recovery asset / operation 记录，不引入含糊的数据状态混合字段。
- `host_reachability`：online/offline/unknown。
- runtime_instance_id、provider_kind、provider_sandbox_id：固定资源所属运行时，Provider 能力使用 supported/unsupported/unverified。
- `generation`、`incarnation_id`、`fencing_token`：配置与执行所有权标识。

可公开的计算状态：
`PENDING`、`SCHEDULED`、`CREATING`、`STARTING`、`RUNNING`、`PAUSING`、`PAUSED`、`RESUMING`、`HIBERNATING`、`HIBERNATED`、`STOPPING`、`STOPPED`、`KILLING`、`KILLED`、`DELETING`、`DELETED`、`FAILED`、`UNKNOWN`、`CLEANUP_FAILED`。

`EXPIRING` 可作为期限事件或操作原因，不应让前端误以为已经停止运行。API 请求 202 只表示任务已持久接收。

```mermaid
stateDiagram-v2
    [*] --> PENDING
    PENDING --> SCHEDULED
    SCHEDULED --> CREATING
    CREATING --> STARTING
    STARTING --> RUNNING
    RUNNING --> PAUSING
    PAUSING --> PAUSED
    PAUSED --> RESUMING
    RESUMING --> RUNNING
    RUNNING --> HIBERNATING
    PAUSED --> HIBERNATING
    HIBERNATING --> HIBERNATED
    HIBERNATED --> STARTING
    RUNNING --> STOPPING
    PAUSED --> STOPPING
    STOPPING --> STOPPED
    STOPPED --> STARTING
    RUNNING --> KILLING
    KILLING --> KILLED
    KILLED --> STARTING
    STOPPED --> DELETING
    HIBERNATED --> DELETING
    KILLED --> DELETING
    DELETING --> DELETED
    DELETING --> CLEANUP_FAILED
    CLEANUP_FAILED --> DELETING
```

图表示统一计算模型，省略错误与失联支路；代码必须有按 Provider 限定的允许转换表与前置条件。E2BProvider 不自动获得原生 resident pause 路径。`UNKNOWN` 表示无法确认真实状态，禁止猜成 STOPPED 并自动给同一个可写工作盘创建第二个 VM。

## 3. 操作语义与完成条件

下面列出 Native Provider 可直接验证的物理完成条件；E2BProvider 使用 3.1 的 API 映射及其真实证据范围。

| 操作 | 完成条件 | 数据效果 |
|---|---|---|
| Pause | 原生 VMM 已暂停、业务执行冻结 | 内存仍驻留，不宣称释放 RAM；盘不丢失 |
| Resume | 同进程恢复、Guest Agent 再就绪 | 刷新活动会话，必要时重连 |
| Hibernate | 完整 VM Snapshot 及所引用盘版本已持久提交；VMM 已退出 | 保存运行态和盘版本；释放该 VMM 的计算占用 |
| Start from hibernation | 新 VMM 加载兼容 VM Snapshot，Agent ready | 新 incarnation，凭证和连接重新绑定 |
| Graceful Stop | 停止接收新命令，Guest 受控关机，VMM 退出 | 保留 workspace；运行进程内存不保存 |
| Kill | 指定 incarnation 的进程树已终止 | 不保证 crash 前最后写入；原盘保留待检查 |
| Delete | 计算与临时依赖清理验证完成 | 保留持久资产；失败项有清理任务 |
| Workspace Checkpoint | 原子提交 manifest/引用并达到请求的 target_durability；否则返回未达成及失败 | 不必须终止 VM；恢复范围、generation 与真实耐久明确 |

表中 VMM 进程的具体动作适用于 Native Provider。Native Host 不能只凭一个可能复用的 PID 删除；应核对 incarnation、启动标识、cgroup membership，条件允许使用 pidfd。停止后重新启动通常创建新的 Firecracker 进程，不复用已关机 VMM 的假想“重启”接口。

### 3.1 E2BProvider 映射

- E2B pause → HIBERNATING/HIBERNATED；不是原生 vCPU 暂停且 RAM 驻留的 PAUSED。provider_state 仍可显示 paused。
- E2B connect/resume → RESUMING/RUNNING，再验证 envd、Workspace revision 与依赖 readiness。memory 恢复和 filesystem-only 冷启动必须分别记录。
- E2B stop/kill/delete 仅调用锁定版本提供的真实接口；“停止并保留工作区”先保存业务 checkpoint，不假设有独立原生 Stop 或可取回的 raw盘。
- E2B snapshot/pause 的返回值与跨机器 durable 不是同一保证；按 API/部署的实际持久化证据记录。业务 checkpoint 独立。
- Native Host Agent 不对 E2B VM 发原生 pause、kill PID、修改 NBD盘或清理网络。平台业务租约不能替代其 orchestrator 的物理资源所有权。

## 4. 时间策略：单位、活动和优先级

全部时间存 UTC；UI 以用户时区显示绝对时刻及剩余时间。各参数明确单位，不使用含糊的“TTL=0”：用 `null`/disabled 表示关闭，正值表示期限，立即删除必须是显式动作。

| 参数 | 契约 |
|---|---|
| `max_runtime_seconds` | 计算 RUNNING 各区间的累计时长；暂停/休眠不计入，重启不得清零；另有单次运行限制时使用不同字段 |
| `idle_timeout_seconds` | 距可信活动超过阈值触发 idle action |
| `paused_retention_seconds` | 本平台 Native 驻留 PAUSED 的保留上限；仍消耗内存，不与 E2B paused retention 混用 |
| `hibernated_retention_seconds` | VM Snapshot 保留和恢复窗口；不代替 Project/Workspace Checkpoint 保留策略 |
| `hard_expires_at` | 明确不可越过的硬计算期限；不受 idle/activity 续租自动延长 |
| `delete_at` | 指定 Sandbox 的硬回收时刻；数据资产的保留按独立政策 |
| `warning_before_seconds` | 只生成提醒事件，不影响实际到期 |
| `grace_period_seconds` | 硬期限前预留保存/关闭时间，不能到期后无限延长 |

旧 `expires_at` 仅作为兼容输入别名映射到 `hard_expires_at`；新 API、数据库主字段和 UI 使用规范名。同时传两者且不一致必须报错，不能选择其中一个静默覆盖。

E2B paused retention 是另一个时钟：从一次运行结束起算，恢复后停止计时，下一次结束重新开始；运行中不被这种 retention 删除。其 raw API 的 expiresAt/SDK pausedExpiresAt 存入 provider_paused_expires_at，不走上面本平台旧字段的兼容映射。[E1] 修改 retention 也可能重启保留计时，不能借它实现不可延长的 hard_expires_at。

Adapter 创建、connect、setTimeout 时把请求时长限制到平台剩余预算，并在我们的 preview/MCP/exec入口检查硬期限。某些 Provider connect 会延长运行期限，不能无条件透传默认 timeout。[E1] Provider 自动恢复/直连旁路必须受配置或网关限制；未证明节点断联时还能严格停止的部署，将 absolute_deadline_enforcement 标 unverified并记录超时偏差。

默认优先级：显式 Kill/Delete 或硬期限 > 最大累计运行时间 > 暂停/休眠保留到期 > 空闲动作。到期后请求自动恢复必须失败为 `EXPIRED`，除非授权者先成功延长尚未开始不可逆回收的期限。

可信活动包括交互终端输入、实际用户文件编辑、已接受的 exec、正在执行且持有有效活动租约的 Agent Task/TestRun cell。E2E 的应用、runner、依赖 component 由统一运行租约维持必要活动。指标采集、Host 心跳、列表刷新和日志订阅不重置 idle。长任务可更新 bounded activity lease，但不能越过 max runtime 或硬期限。坏死任务必须因租约过期而失去“活跃”资格。

### 累计运行与空闲操作

迁移 `0032` 从历史 `sandbox.observed` 事件恢复可证实的运行区间。相同状态的重复观测不另起区间。缺少历史可信活动时，从迁移时刻开始空闲计时。对于已开始且无法确认停止的区间，控制面继续累计，直到收到暂停、休眠或结束证据。保存到 PostgreSQL 的区间及其已结算时长会随服务重启保留。

创建和策略更新接受 `max_runtime_seconds`、`idle_timeout_seconds` 和 `idle_action`。两种秒数均为 1 至 315,360,000 的整数，可以用 `null` 关闭。启用空闲超时须选择动作。支持的动作由实际 Provider 配置和 Workspace 附件决定。管理员权限控制删除动作。详情从 `GET /api/v1/sandboxes/{id}/readiness` 读取 `runtime_budget`，包括已计秒数、剩余运行区间的截止时刻和最近可信活动。修改策略不重置已累计时长。运行中的 E2B 沙箱变更累计预算时提交可查询的 Provider 操作，观察所属实例的实际截止时间。显式放宽或清除预算最多恢复到平台硬期限，读取和活动续租无权放宽该时钟。 [固定版 E2B timeout](https://github.com/e2b-dev/runtime/blob/08b89af151af03fd58f215de5f776412a35684e8/packages/api/internal/handlers/sandbox_timeout.go)

新开始一个已确认运行区间、收到成功 Guest 文件写入、收到非空 PTY 输入确认及接受执行时，更新持久活动时间。空闲动作应等待当前执行以及当前 TestRun cell/attempt 的有效租约。已失效租约、上一次测试尝试、读文件、健康查询和页面轮询都不更新活动。到期扫描与活动写入对同一 Sandbox 加锁，从数据库决定胜者。

Native `pause` 保持原 VMM 驻留，`hibernate` 沿用完整快照的能力限制。E2B `pause` 和 `hibernate` 都要求已确认完整内存休眠。启用 Native `GracefulStop` 的 Host 可请求 Guest Agent 关闭工作并同步盘，等待 VMM 自身退出，然后保留可恢复的 Workspace 盘。平台无法核实关闭时保留 UNKNOWN 并重试。`delete` 走既有资源回收路径。预算耗尽与空闲动作分别以 `hard_expiry.reason=max_runtime_seconds` 和 `hard_expiry.reason=idle_timeout_seconds` 返回可查询回执。无法确认的提供方操作保留未证实状态。

### 从控制台或客户端执行启停和延长运行预算

沙箱详情根据 `GET /api/v1/sandboxes/{id}/readiness` 的 `supported_power_actions` 显示当前操作。用户需要项目写权限，操作绑定会话时还需对应的会话所有权。关闭活动终端和调试会话，等执行、写操作结束。所有 POST 使用唯一 `Idempotency-Key`。重放时沿用原键、原输入和原版本。REST 的 `If-Match` 为用双引号包裹的沙箱版本，MCP 对应 `expected_version`。

| 操作 | 沙箱路径后的 POST 路径 | MCP 工具 | 预期结果 |
| --- | --- | --- | --- |
| 延长运行预算 | `/extend-ttl` | `sandbox_extend_ttl` | 提交 `{"extend_seconds":40}`，必须提供当前版本。为正在运行的有限预算增加 40 秒。HTTP 200 返回已保存版本。 |
| 停止沙箱 | `/stop` | `sandbox_stop` | 运行中的 Guest 先保存工作副本，核验计算退出后进入 `STOPPED` 并释放写租约。 |
| 启动沙箱 | `/start` | `sandbox_start` | 已确认 `STOPPED` 或 `KILLED` 的沙箱重新验证原构建、计划、工作副本与期限，分配新实例。 |
| 重启沙箱 | `/reboot` | `sandbox_reboot` | 先核验停止和检查点，再重新分配并核对新 Guest、工具和工作副本就绪。 |

启停返回 HTTP 202。通过操作详情查看进度与 `result_checkpoint`，确认沙箱状态和新的 `incarnation_id`。启停建议提供版本。启动请求用空对象。停止、重启可提交 `{"save_workspace":true}` 来要求存在可保存的工作副本。挂载工作副本时无论是否设置此参数都会保存，失败则不下发关机。新文件受检查点路径规则限制。内存、临时目录、空目录及未纳入检查点的字节不承诺恢复。强制终止后的重新启动只使用上次已发布的检查点。工作副本已被修改或另有写入者时，重新选择环境和当前工作副本。恢复内存请使用休眠及从休眠恢复。

启用 Native `GracefulStop` 的 Host 由 Guest Agent 同步并关机，检查 VMM 的退出回执。未挂载工作副本时重新启动使用空白临时盘。E2B 需要支持检查点的模板和已挂载的工作副本，收到终止确认、核实原团队归属及上游实例不存在后才进入停止状态。冷启动使用原构建及已验证的计算规格，重新应用休眠保留设置。失联、回收未查实或授权失效时，检查操作和所属 Host，不得以另一实例覆盖仍不确定的 Guest。已派发的启停操作不允许取消。

延长运行预算不会重置累计时长、最近活动或空闲计时，不允许超过硬期限或定时删除。无有限运行预算时先编辑运行策略。运行中的 E2B 会异步同步上游时限，通过事件中的操作 ID 及 `provider_end_at` 核对回执。若已过期或上游所剩时间不足以安全同步，返回错误。 [验收记录](../reports/sandbox-power.md)

## 5. 保存失败不能让计算资源无限存活

在硬期限前启动 checkpoint。到期时：

1. 关闭新 exec/预览唤醒和续约入口；已经原子批准的延期以最新 generation 为准。
2. Workspace Checkpoint 或所需 VM Snapshot 成功则使用对应已验证 artifact。保存失败记录 `save_state=failed`，保留最近成功的 `durability`/checkpoint 引用；当前修改已知时保持 `dirty_state=dirty`，状态不可确认时为 unknown，并记录 current/checkpoint generation。创建 recovery asset/operation，不能把旧的 durable 解释为全部新数据已保存。
3. Native Host 可达时执行有界 graceful stop/kill；E2BProvider 可达时调用相应限时停止/kill并查证。不得因不断保存失败保持无限运行，也不能绕过 Provider 抢杀其 VMM。
4. Native 把尚未保存的原 workspace/data disk 转入隔离 recovery asset，保留 ACL、来源和待恢复任务，不作为临时盘递归删除。E2B 只能保留已确认的业务 checkpoint、已导出内容、可用 Provider snapshot/Volume；不能承诺 kill 后还能取得不可见的原盘。未保存的最新改动可能无法恢复，必须在数据结果中明确标注。
5. 按 Provider 责任清理计算/访问。Native 检查实际进程与网络；E2B 由 API 状态/事件对账，不直接操作其 socket/cgroup。完成所有权与数据保留记录后才标 DELETED；未确认保持 UNKNOWN/CLEANUP_FAILED。
6. 后续只在隔离恢复环境检查 Native recovery盘或从已确认 checkpoint 物化代码。E2B 原始盘不可见时不编造本地恢复路径。

这里保证的是在选定运行时可达或其已验证本地 deadline 机制可执行时回收计算；网络分区时不能伪称已 kill。必须显示 UNKNOWN 并等待 Provider/Host 对账证据。E2BProvider 必须周期性保存业务 checkpoint 以限制未保存窗口，不能把保留一个 Sandbox 当作唯一持久方案。

### 定时删除与提醒

在控制台「运行管理」打开「生命周期」。列表按当前账户的项目权限分页。点击沙箱所在行的「查看策略」可读到硬期限、运行预算、空闲、提醒、定时删除和休眠保留时刻。选择「管理此沙箱」进入详情修改策略。回收后可从总览打开该次操作，查看实际结果。

管理员可在沙箱详情设置或取消 `delete_at`。REST 与 MCP 使用同一个策略更新入口，提交时检查当前版本。期限到达后，Guest 入口停止接收新执行、终端和恢复请求。PostgreSQL 调度器核对原运行实例和 incarnation，再执行资源回收。定时删除到期时也会处理已终止或已休眠的沙箱。已确认停止计算的沙箱可直接更新删除记录，已休眠的 E2B 快照由原 Provider 处理。

项目和 Workspace 检查点保持各自的保留策略。回收记录中的 `reason=delete_at` 和 operation ID 关联实际结果。E2B 暂停保留与硬期限仍有独立时钟。定时删除在控制面及其运行实例连接可用时执行，失联时在回联后核验。

提醒会作为 `sandbox.expiration_warning` 写入已授权的事件流。对于同一个 Sandbox incarnation 和待到期时间只发送一次，使用沙箱详情查看最近提醒。设为 0 可停用提醒。

### 硬期限回收记录

独立的到期 worker 从 PostgreSQL 领取 `sandbox.expire`。它核对运行时归属、Sandbox incarnation、ownership generation 和已持久化的硬期限。Guest 操作的执行上下文受同一硬期限约束。重新启动 worker 后可继续领取原任务，任务取消入口拒绝撤销硬期限回收。管理员可在「操作」中重试已失败且可重试的回收，重试沿用原派发证据。

`GET /api/v1/sandboxes/{id}/readiness` 的 `hard_expiry` 记录回收操作、核验状态、最后一个已确认的业务 checkpoint、其代次和时间，以及是否可能有尚未保存的数据。Native 的 `native_recovery` 附加私有恢复盘的标识、大小和原附件归属。运维人员可在所属 Host 的受控环境用该标识定位磁盘，并移入独立恢复环境核查。业务 Workspace 仍按已确认 checkpoint 恢复。强制停机前未写到盘上的 Guest 数据可能丢失。 [Native 运维](NATIVE_RUNTIME.md)

E2B 已确认暂停时继续使用已配置的快照保留期限。到期回收对已归属且仍可见的运行资源发出一次 DELETE，随后用已记录的 204 回执、同一团队的认证和按创建标记过滤的库存做对账。锁定版 API 的详情和清单在终止进行中也可能隐藏该实例。自然到期、失回执或断联缺少终止证据时，控制面保持 `UNKNOWN`，保留原写租约和最后确认的 checkpoint。客户端可由该 checkpoint 创建独立恢复副本。 [固定版详情实现](https://github.com/e2b-dev/runtime/blob/08b89af151af03fd58f215de5f776412a35684e8/packages/api/internal/handlers/sandbox_get.go) · [固定版终止实现](https://github.com/e2b-dev/runtime/blob/08b89af151af03fd58f215de5f776412a35684e8/packages/api/internal/handlers/sandbox_kill.go)

## 6. Scheduler、事务与 fencing

实现 PostgreSQL 持久任务、期限索引、批量扫描、行锁/租约和有限重试。事务中检查版本、当前状态、截止时间，创建唯一动作记录；幂等键至少覆盖 tenant + resource + generation + action + deadline。

状态变更与事件用 outbox 或等效事务提交，避免“状态完成但事件丢失”。每次 Native Host 操作带 monotonic fencing token 和 expected incarnation；E2B adapter 使用 Provider 支持的幂等/资源身份与查证机制，不虚构远端 API 接受 fencing 参数。两者都在平台侧拒绝旧 worker 回执覆盖新 generation。

租约不是实际存储隔离。防止双写必须结合可验证的旧 VM 停止、存储 fencing 或等效排他写机制；网络分区时仅 DB lease 失效不足以在另一 Host 打开同盘读写。旧 Host 恢复后先接收最新 token、拒绝过期任务、对账，再恢复调度。

Native Host 本地持久保存已确认的 hard deadline 和 token，可有 watchdog 在控制面失联时执行既定停止策略。E2BProvider 依赖其真实 timeout/生命周期能力；不得另起 Native watchdog 争夺其资源。不能收到了延期请求但未持久确认就延长期限。控制面恢复后合并真实事件，任何不可确认的动作保留 UNKNOWN。

## 7. 与 Agent Task、Session、Workspace 的协调

- 一次 AI Session 可以包含多个 Task；Task 重试不创建无穷多独立 writer。
- 默认每 Task 独立 Workspace 分支和独立写副本；Session 绑定稳定 Project/Workspace ID。
- 删除计算时把 Task 标记 cancelled/failed/recoverable，保存已产生的日志、测试与 revision 引用。
- 移交给下个会话时选择已确认 revision 或明确的 recovery asset，不默认覆盖项目 main。
- 执行过程不允许两个 Task 轮流写相同工作副本却没有排他锁；checkpoint 与 merge 也须检查 workspace version。
- `workspace_commit` 是内部保存/提交；`remote push` 是独立的发布动作，按用户已有授权及策略执行。
- TestRun 的每 cell/attempt 固定测试与代码 revision、component plan_id、profile_revision_id/template_revision_id；重试追加历史，不覆盖旧产物。必测 cell 被阻塞不能把整个计划标 passed。
- 新会话恢复 Project 的默认 profile/TestPlan/target 引用；继续历史运行锁定原 revision，不因 URL 或可变 tag 更新而偷换环境。

## 8. 清理验证

每一步记录 Pending/Success/Skipped/Failed、资源 ID、attempt、错误和证据。下表是 Native 的物理清理步骤；E2BProvider 把对应责任交给独立 Runtime，通过其接口确认，不亲自碰 Provider 内部资源：

1. 撤销新访问、停止自动恢复并关闭 Guest 会话。
2. 终止匹配 incarnation 的 Firecracker/辅助进程并 wait/reap。
3. 撤销 preview/端口/出口凭证。
4. 清理该 Sandbox 专属 nftables 规则、TAP、netns。
5. 删除空的专属 cgroup，不操作其他任务父层。
6. 清理本地 API/Vsock socket 与无引用的临时文件。
7. 解绑并保留 Project Workspace/Persistent Volume/recovery asset；完成引用计数更新。
8. 删除可安全回收的临时 rootfs/COW artifact。
9. 对账实际进程、设备和数据引用；完成事件发布。

失败不能吞掉；允许重试但不能重用其他 Sandbox 的路径。Host orphan sweep 先确认所有权和最新任务，再清理，不按名称前缀盲删用户数据。

TestRun 另须关闭远端 browser session、停止每个有所有权的应用/依赖进程、撤销 target 访问授权、校验上传的 report/trace/video 与全部 attempt 引用。外部服务返回取消不等于资源已释放；不可达时保留 browser_cleanup_pending 并有限重试。清理失败不能删除已有失败诊断证据。

## 9. UI 与可观测性

列表显示计算状态、provider_state、runtime_instance_id、Guest Agent readiness、Host/Provider reachability、dirty_state/save_state/durability/durability_scope、current_generation/checkpoint_generation、当前 Task/TestRun、已计运行时间、绝对 deadline、倒计时、保留策略。Unknown/stale 展示最后上报时刻。E2B idle retention 与平台硬期限分栏。

详情时间轴记录 requested、authorized、claimed、host_started、guest_ready、checkpoint_durable、vmm_exited、cleanup_verified 等事实；每项带 request/operation/task ID 和来源。暂停与休眠用不同按钮和说明；未验证的功能禁用并给 capability 原因。

## 10. 必须验收的故障场景

- 短 TTL 到期真实杀进程并回收临时网络；项目内容仍可在新 VM 恢复。
- 活跃测试续租防止 idle pause，但不延长硬期限；心跳与 UI 刷新不影响 idle。
- 两个 worker 同时领取同一到期任务，只有当前 token 生效。
- 删除与 TTL 延期同时发生，有明确事务顺序和 conflict 响应。
- Native checkpoint 失败后硬期限仍执行计算停止，原盘转 recovery asset 而非丢弃；E2B 的恢复边界按后述专门场景验证。
- Host 断联进入 UNKNOWN，另一节点不能在无 fencing 情况下读写挂载同盘。
- Scheduler/Host Agent 重启，恢复期限与未完成清理任务。
- Pause 仍计入驻留内存；Hibernate 退出进程后再从完整 VM Snapshot 恢复。
- 旧 checkpoint 已 durable 后继续修改，UI/MCP 同时显示旧版本耐久与新 dirty，保存回执不清除新 generation。
- 多仓库 Project 的恢复固定所有 source revision/mount/overlay，不能只还原一个 commit。
- Sandbox 删除不删除 Project；项目删除检查引用和显式策略。
- E2B pause 映射 HIBERNATED；resident pause 未验证时拒绝，不伪装为相同操作。
- E2B paused retention 被恢复/更改时不延长平台 hard_expires_at；Provider expiresAt 不污染规范 deadline。
- E2B kill 前业务 checkpoint 失败，明确最后可恢复 generation 与可能丢失窗口，不假报已保留内部 raw盘。
- TestRun 的活跃 cell 防 idle，硬期限仍取消；三个 Linux 浏览器各自清理、报告与重试历史仍在。
- 一个 Provider 的清扫、到期和本地 watchdog 不会修改另一个 Provider 的 VM/盘/网络。

## 一手语义依据

- [Firecracker Pause 与 Snapshot](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md)
- [Firecracker snapshot 兼容性](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/versioning.md)
- [Linux cgroup v2](https://docs.kernel.org/admin-guide/cgroup-v2.html)
- [E1] [E2B persistence、retention 与 connect timeout](https://docs.e2b.dev/sandbox/persistence)
- [E2B Runtime 架构](https://github.com/e2b-dev/runtime/blob/main/docs/ARCHITECTURE.md)

调度、fencing、retention 和产品状态为本项目设计要求，不声称是 Firecracker 原生提供的完整功能。

### 工作区自动保存与恢复窗口

迁移 `0049` 后，启用了工作区导出能力的运行时可以在回收前保存。沙箱详情的「设置期限与提醒」中可选择「回收前尝试保存工作副本」。接口 `lifecycle_policy.checkpoint_before_delete` 默认开启，影响 Native 和 E2B 的最后一次尝试。更改已有策略仍要求最新版本号。

- worker 按约一秒轮询，在距最早有效截止点 15 秒内尝试收集。截止点包括硬期限、定时删除、累计运行预算、Provider 运行截止和空闲停止或删除。忙碌、缺少写租约、无权限、外部服务故障或剩余时间过短都可能导致未能保存。到期将优先回收计算。暂时无法查证时保持原来的待核实状态。
- E2B 运行中的工作区另有周期保存。默认 300 秒，启动 API 与 worker 前在进程环境中一致设置 `RUNISLE_CHECKPOINT_INTERVAL_SECONDS` 可以调整到 30–86400 秒。重新启动两者后读取沙箱 readiness 的 `checkpoint_interval_seconds`。关闭回收前保存不会关闭 E2B 周期保存。不要把周期当作可保证的数据丢失上限。
- 保存遵循当前写租约、原启动操作身份及其凭据和项目授权。原凭据失效后不会改用最近操作沙箱的其他密钥。无变化时复用已发布检查点，不新增代次、检查点或空闲活动。仍会产生一次检查操作及审计。手动保存若与自动保存冲突，等待该操作结束，重新读取工作区版本后再试。

回收后打开沙箱详情，记录最后确认的检查点、生成时间、代次、未确认时段起点和停机确认时间。窗口以开始收集的时刻为下界。没有收集回执时从最后检查点估计，缺证据时只显示未知。最后一笔修改的代次无法从已经保存的代次反推。即使 `save_state=idle`，收集到实际停机之间的修改也可能未保存。

若保存失败，先核对工作区详情的失败原因和 `last_checkpoint_id`。可使用 `workspace_get` 和 `workspace_status` 查看状态与恢复提示。后者会对本地恢复点做有界校验。选择工作区中的最后检查点，执行校验并导出，再恢复到独立工作区核对文件。警告中的 `SAVE_FAILED_RETAINED` 表示 Native 还保有隔离盘。记录沙箱、操作、Host、恢复盘资产和原写入代次，保持原盘隔离，按[单机存储说明](PROJECT_WORKSPACES.md)核实可读版本。在恢复环境核对原盘前勿重用它或用空白盘替换。遇到 `RECOVERY_REQUIRED` 或 E2B 已终止，只能使用实际存在且校验通过的恢复点。详见[自动保存测试](../reports/automatic-checkpoint.md)。
