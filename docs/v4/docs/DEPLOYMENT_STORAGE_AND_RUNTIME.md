# RunIsle V4：部署、存储与运行时开发合同

版本：V4。需求截止与技术资料核对日期：2026-12-13（北京时间）。

本文是给开发 Agent 执行的合同。用户已确认的目标是：面向 AI Agent 的通用虚拟机开发、调试、测试环境；支持单节点与集群；默认 HTTP MCP；Guest 不向外部开放访问；持久项目、多 Agent 独立工作副本、凭据自动注入和受控模板镜像制作。本文补足实现边界，不宣称软件已经完成或验证。

## 1. 不可改变的部署边界

1. 单节点必须可以使用一台具备 KVM 能力的 Linux 主机和本地磁盘完成部署，不要求外接存储、不强制 Kubernetes。
2. 集群必须真实支持至少两个 Worker 注册、资源上报、调度、任务执行、状态对账与持久化。单机 Compose 文件不能充当集群实现证据。
3. 同一部署中，VM/Workspace 运行卷统一使用一个已启用的存储配置；本期不实现按节点混用不同运行卷后端的异构存储调度。
4. 镜像归档、备份、日志和测试产物可以使用独立对象存储。这些用途与运行卷分开建模，不属于前款禁止的异构运行卷混部。
5. 用户和外部 AI Agent 访问平台 Web、REST、HTTP MCP；Guest 不提供 SSH Server、外部端口映射、Ingress、VNC、远程桌面或直接公网访问入口。
6. Guest 可以按照授权策略发起出站连接，访问 Git、软件源、私有仓库和测试目标。用户 SSH 私钥用于这些出站认证，不表示需要启用 Guest 入站 SSH。
7. 运行时、数据库和存储选型不能删除 V3 已有的项目识别、增量同步、环境绑定、测试矩阵、知识库、持久工作区等业务能力。

## 2. 必须交付的部署组合

| 组合 | 必须实现的行为 | 数据局限和恢复要求 |
| --- | --- | --- |
| `single-local` | 一台 Linux 主机承载控制面、数据库、Worker 和真实 VM；本地模板、工作卷、产物均可使用 | 本地保存不能标为跨节点容灾；提供可验证的导出与备份恢复 |
| `cluster-local` | 多 Worker、统一 local 后端配置、新工作负载按资源调度、已存在卷按所属节点约束 | 持久卷固定到所属节点；无备份/复制时节点损坏不能自动跨节点恢复 |
| `cluster-shared` | 多 Worker、至少一种真实共享运行卷后端、单写者控制、经验证的冷接管/恢复流程 | 只有具备数据可达性、运行时兼容性和旧写者隔离证据时才允许接管 |

共享后端默认建议选择 Ceph RBD，但这是实现默认建议，不是用户已指定的唯一存储产品。实施开始时以 ADR 固定选择；若选择其他后端，必须等价完成本文件的能力与失败路径验收。NFS、FC/iSCSI/NVMe-oF SAN 等可先定义扩展接口和能力状态，不能仅创建空驱动后声称支持。

三种组合的 API、MCP 工具、身份模型、状态机和 ImageRecipe 语义保持一致。通过配置与能力差异决定支持哪些操作，不维护三套独立产品逻辑。

## 3. 延续 V3 架构，避免无依据推倒重建

### 3.1 控制面与数据库

- 保留 Go + PostgreSQL、持久 Operation Worker、事务 outbox 和资源对账的 V3 基线。
- 单节点可以在本机 Compose 中运行 PostgreSQL；“不要求外接存储”不意味着必须改成 SQLite。
- SQLite 仅为可选独立实现，若实际采用，必须补齐迁移、事务并发、恢复和向 PostgreSQL 迁移的验证；不得用它替换已有 PostgreSQL 实现后减少功能。
- Redis 不是默认必需依赖；确有用途再引入并记录故障行为。
- 控制面多副本依赖幂等任务、租约与并发控制，不能仅扩大容器副本数。
- PostgreSQL 高可用是单独的部署能力。只有数据库实例和备份恢复得到验证，才可声明端到端控制面 HA。

### 3.2 RuntimeProvider 决策

保留 V3 已有的 `RuntimeProvider` 和 `E2BProvider` 适配工作。先检查仓库实际实现，再决定需要补充 Native Firecracker 或 QEMU/KVM；不要求为满足命名而同时完整实现三个后端。

必须生成运行时 ADR，至少回答：

1. 当前已有哪条真实链路，哪些仅为 Mock 或接口。
2. 哪个 Provider 作为本次可验收默认实现，以及对应固定 release/commit。
3. Admin 上传的平台基础模板如何转换或登记到该 Provider；如果该 Provider 无法消费上传模板，不得假装完成本需求。
4. 如何同时覆盖单节点、本地盘集群与选定共享存储集群；节点调度和卷连接的控制权属于谁。
5. exec、PTY、文件、环境注入、快照、冷启动、Fork、进程回收的实际支持情况。
6. 若从既有 Provider 迁移，怎样保留业务 checkpoint、工作区和环境版本，不承诺跨 Provider 恢复原内存快照。

默认路线优先复用已完成的代码。若 E2BProvider 不能满足某个硬要求，应保留兼容层，并交付能够满足要求的 Native 路线或等效适配；不得以“上游不支持”为由把用户硬要求改成已完成。

## 4. 资源所有权必须单一

一个 Sandbox incarnation 的 VMM 进程、磁盘、TAP/netns、cgroup、快照和执行通道只有一个负责者。

| 资源所属路线 | 管理责任 |
| --- | --- |
| E2BProvider | 使用所选版本公开 API 和经过验证的 admin adapter；VM、内部盘、网络和辅助进程由 E2B Runtime 管理 |
| Native Firecracker | Node Agent 管理 VMM/Jailer、内核、RAW 块设备、vsock、网络及生命周期 |
| Native QEMU/KVM | 选用 libvirt 或明确实现的 QMP/进程管理路径；不能同时让 libvirt 与自研进程管理器争用同一 VM |
| MockProvider | 只用于开发和契约测试，必须显式配置，界面和报告明确标记 |

不得让外部 Node Agent直接删除 E2B Runtime 的内部文件、杀其 VM 进程或改写其工作盘。不能假设 E2B 公共创建 API 支持任意 `node_id` 或 host affinity；调度与存储能力必须依据当前版本真实接口验证。公开租户凭证不等同于运行时管理员凭证。[S8]

## 5. 能力发现与版本固定

每个 Provider、Node、BaseTemplateRevision 和 StorageProfile 都要提供与实际版本关联的能力记录。至少包含：

- `status`: `supported | unsupported | unverified`。
- `observed_at`、`provider_version`、`kernel_version`、架构和模板 digest。
- `evidence_ref`、限制条件、支持的状态和失败原因。
- 是否需要停机、是否包含内存、磁盘是否已持久化、是否允许跨节点。

能力项至少覆盖冷启动、shutdown、reboot、exec、PTY、二进制文件、Guest 环境注入、独立工作卷、磁盘快照、运行态快照、Fork、卷扩容、卷热插拔、系统调试和无业务网络控制。

systemd、ptrace、perf、eBPF、Guest 内 Docker、浏览器 E2E 等由 Guest 内核、模板、运行时及宿主条件共同决定。不能用一个 `supports_debug=true` 替代实际验收。

Firecracker、QEMU 和 libvirt 的能力会随版本变化；禁止把“某运行时永远不支持某种设备/热插拔”等旧结论写进逻辑。对所锁定版本探测，未验证能力返回 `unverified` 并阻止依赖该能力的任务。[S7][S9][S10]

## 6. 平台统一存储配置

Admin 页面统一配置并启用 StorageProfile。普通用户只选择有权限的资源规格和用途，不逐台填写存储地址。

### 6.1 配置职责

| 配置区域 | 需要保存的内容 |
| --- | --- |
| 元数据 | profile ID、版本、后端类型、启用状态、作用部署、描述 |
| 运行卷 | local 根路径或共享池/命名空间、容量与预留、克隆策略、加密引用、连接参数 |
| 凭据 | secret references，不向前端回显管理员存储密钥 |
| 能力 | provision、attach、snapshot、clone、expand、delete、export/import、single-writer 的实测状态 |
| 健康与验证 | 每个 Worker 的可达性、权限、工具版本、探测时间和失败原因 |
| 回收策略 | 快照和克隆依赖、宽限期、删除保护、残留资源对账 |

配置语义是“一个部署、一个 active VM/Workspace 运行卷 profile”。可保存多个未启用草稿；切换 active profile 必须显式迁移，不允许默默把已有卷解释成另一后端。

允许单独配置镜像/快照归档、备份和测试产物的对象仓库。S3 原生是对象存储；若要用作在线 VM 块设备，必须有额外且真实实现的数据面，不能直接把 S3 URL 传给 VMM 当工作盘。[S13]

### 6.2 local 模式

- 节点使用统一结构的根目录，由平台生成资源路径；用户输入不可直接成为宿主路径。
- 卷元数据保存 `node_id`、相对资源路径、容量、格式、generation、校验信息和归属。
- 同一路径字符串在两个节点上不代表同一份数据。
- `cluster-local` 调度必须过滤无法访问已有卷的节点；新卷可调度后创建，旧卷优先回原节点。
- 无 COW 能力时允许真实完整复制，必须正确验证；不能返回伪造的毫秒克隆结果。
- 本地镜像缓存可以按 digest 下载/复制；镜像缓存就绪不代表工作卷已迁移。

### 6.3 shared 模式

- 所有合格节点验证同一运行卷后端的连通性、身份和能力。
- Ceph RBD 可通过受验证的 librbd 或映射块设备供相应 Provider 使用；QEMU 与 Firecracker 的接入方法可不同，但上层卷对象一致。
- 映射、挂载、快照、克隆、扩容、卸载和删除必须有幂等与对账逻辑。
- 共享卷不是多写 ext4 卷；每个并行 Agent 必须使用独立可写工作副本。
- NFS 等文件后端与 SAN 块后端需要各自实现 flush、锁、快照和故障语义，不能只替换路径字符串。
- Ceph 的 `exclusive-lock` feature 默认可在客户端间自动交接。不能仅启用该 feature 就宣称已实现严格 VM 单写者；排他持有与 fencing 必须有测试证据。[S12]

### 6.4 配置启用与修改

1. Admin 保存草稿版本，服务端完成 schema、secret ref 和权限检查。
2. 向全部目标 Worker 分派非破坏性连通性探测；需要读写测试时仅使用平台生成的临时测试资源。
3. 展示各节点结果、容量和能力；不把一台节点成功聚合为全群成功。
4. 激活新配置使用 `expected_version` 或等效 CAS，记录配置 revision。
5. 已有卷继续固定原始 profile revision。配置迁移、凭据轮换、卷迁移分别编排。
6. 运行中存在不兼容资源时，返回明确阻塞项，不进行隐式全量迁移。

## 7. 对象与数据路径分开

至少独立建模以下数据，不用一个“存储目录”混合表达：

| 对象 | 生命周期与一致性 |
| --- | --- |
| BaseTemplateRevision / CustomImageRevision | 不可变镜像产物，固定 digest 与依赖，受 Admin 发布和用户构建权限控制 |
| VM root disk | 运行时系统盘；其是否可重建与持久化策略显式记录 |
| Workspace volume | Agent 的独立可写工作副本，不随 Sandbox 默认删除 |
| Checkpoint | 项目/工作区文件与允许的未提交状态，不等同于 Git commit 或 VM 内存快照 |
| VM snapshot bundle | 内存/设备状态与配套磁盘 checkpoint 的联合 manifest，记录兼容条件 |
| Artifact / Backup | 报告、截图、录像、trace、导出和恢复资产，独立授权与保留 |

平台保存 `dirty_state`、`save_state`、`durability`、`durability_scope` 和最后已验证 checkpoint。V3 字段语义继续保留。`saved_local` 不是跨节点 `durable`，旧 checkpoint durable 也不表示后续修改已保存。

## 8. Controller、幂等、epoch 与状态机

### 8.1 持久 Operation

每个耗时操作必须先登记 Operation，固定请求参数、版本和幂等键，再由持久 Worker 执行。控制面请求线程不能承担全部 VM 启动、镜像构建或快照任务。

- 幂等范围至少包含租户/主体、操作类型、目标和幂等键。
- 同键同参数返回同结果；同键不同参数返回冲突。
- Operation Worker 通过事务 claim 和有期限租约竞争任务，重试前检查实际状态。
- 事件经 outbox 发布，订阅断线不丢失业务事实。
- Node Agent 定期 reconcile 数据库期望与本地实际资源；数据库状态不能替代真实 VMM、卷和 Guest 检查。

### 8.2 incarnation 与控制权

Sandbox 永久 ID 与本次运行 incarnation 分开。所有变更请求携带或解析当前 `generation/epoch`；Node Agent 拒绝旧 epoch 的启动、停止、挂盘、凭据注入和清理请求。

每次冷启动、恢复或 Fork 使用新的运行身份。旧 Guest 的心跳或旧连接不能把新实例标为 READY。清理操作必须匹配实际资源标签，不能仅凭复用过的 PID 删除进程。

### 8.3 生命周期语义

- `Pause`：仅当 Provider 支持 resident pause 时保留 VMM/内存；不隐含释放计算。
- `Hibernate`：保存受支持的运行状态与一致磁盘后退出或释放运行资源；不得将只有文件 checkpoint 的冷恢复包装成进程级续跑。
- `Stop`：有界 Guest shutdown；保留按策略应保留的数据。
- `Kill`：强制结束运行计算；准确记录可能未保存的数据窗口。
- `Delete`：删除 Sandbox 资源对象与属于它的临时资源；默认不删除 Project、独立 Workspace 和持久卷。
- `UNKNOWN`：无法确认运行状态，例如节点失联。不得直接写成 `STOPPED` 或 `DELETED`。
- `CLEANUP_FAILED`：计算停止与资源回收不是同一成功状态。

在现有状态机中增加独立 readiness conditions：Guest 通道、Workspace、镜像/工具验证、环境配置注入与初始化。只有必需条件全部完成才允许业务执行。避免为每个组合制造无法维护的巨型状态枚举。

## 9. 节点调度与 Drain

调度至少过滤：节点注册/心跳、可调度状态、架构、KVM、运行时、模板可达性、active storage profile、已有卷位置、资源可用量、配额及必要能力。

资源预留必须与 Operation 原子关联，防止并发调度超卖；失败、取消和租约失效后通过对账回收。镜像构建与普通 Sandbox 分开并发额度，避免构建抢占全部工作资源。

Drain 要逐个资源返回结果：

- 新任务停止调度到目标节点。
- 本地持久卷没有可用迁移/恢复路径时返回 `blocked`，保留卷和实例，不假称排空成功。
- 有共享卷时，先停止并确认旧实例及写者释放，再按能力冷启动到目标节点。
- 有已验证 checkpoint 时，可以创建新独立工作副本恢复；明确其基线和 RPO，不称为原实例无损迁移。
- 运行任务、构建任务、不可取消操作的 drain 策略分别显示。

## 10. 单写者与故障接管

数据库 lease/epoch 只能阻止配合协议的控制请求，不能单独阻止失联节点上的旧进程继续写共享卷。实现以下顺序：

1. 将失联节点及关联资源标为 UNKNOWN，暂停新启动和不安全写入切换。
2. 通过运行时确认、节点隔离、存储隔离或受支持的 fencing 获取旧写者已失效的证据。
3. 保存 fencing 类型、对象、时间、结果和关联 operation；失败或不确定则保持阻塞。
4. 获取新的卷排他占用，更新 epoch，创建目标 incarnation。
5. Guest、工作卷和凭据条件就绪后才标记可运行。

Ceph 的 blocklist 属于存储 fencing 的一种手段，但权限、传播与旧客户端重新连接行为须按所选版本验证。[S12]

不具备 fencing 的部署可以提供人工确认后的恢复流程和独立副本恢复，但不能宣称自动安全故障接管。不能因为节点心跳超时就强行删除旧锁、将同一 ext4 工作盘交给第二台运行 VM。

## 11. 通信与网络

### 11.1 对外与内部边界

- 对用户开放平台 HTTPS Web/REST/MCP；单机本地开发可仅绑定 loopback。
- 节点注册、心跳和执行 RPC 位于管理通道，使用认证和 mTLS；不把 Guest 的业务端口代理到用户网络。
- 原生路线中 Node Agent 通过 vsock 与本机 Guest 通信；集群节点之间不使用 vsock 路由。
- Firecracker 的 vsock 是宿主 AF_UNIX 与 Guest AF_VSOCK 的适配；不能把它与 Firecracker 管理 API UDS 混为一个 socket。[S6]
- CID/socket 路径不是完整身份认证。关联 sandbox、node 与 boot generation，按实例验证后才注入凭据。
- E2BProvider 可复用经验证的 envd 通道，不因接口命名强制注入第二个 Guest Agent 或破坏其资源所有权。

### 11.2 出站与 E2E

支持显式离线模式和受策略控制的出站模式。出站认证凭据由环境模块注入。禁入站不禁止连接响应包；不能用阻断全部返回流量的规则实现“禁止外部主动连接”。

默认 E2E 将被测应用、测试运行器和浏览器放在同一 Guest 内，通过 localhost 完成；测试报告由平台通道导出。Playwright 的本地 Web server 机制符合这一执行方式。[S14]

跨 Sandbox 私有服务网络不是本次新确认的必需能力。V3 多角色测试拓扑在不具备内部网络时，必须选择经验证的同 VM 多组件执行或明确返回 unsupported/blocked，不能静默开放端口补足。外部 TestTarget 是 Guest 主动访问的授权目标。

保留 V3 的受控 BrowserExecutionProvider / Remote WebDriver/Grid 接口、Admin 管理页面、凭据引用、能力探测与运行结果记录。Guest 主动出站连接已登记的浏览器服务，远端浏览器只访问双方已经可达的已授权外部 TestTarget；不得为此创建外部回连 Guest 的端口或隧道。需要远端浏览器访问 Guest localhost 的组合返回 blocked/unsupported，改用同 Guest 浏览器。缺少真实 Safari/Windows 浏览器服务或凭据时标记 environment-blocked，保留原覆盖范围；不要求运行 Windows/macOS Guest，不把未验证组合标记通过。

## 12. 默认 HTTP MCP 与任务生命周期

沿用 V3 对 MCP 新旧版本的正确区分。固定 SDK 与协议版本，在 `/mcp` 提供标准 Streamable HTTP。2026-07-28 模式无 initialize 握手和协议级 Session；旧客户端兼容路径遵循其对应版本。不得把业务 Session 与协议会话混用。[S1][S2][S3]

长操作采用短请求提交、持久业务任务 ID、增量查询和显式取消。已被接受的后台任务可脱离提交请求继续；取消 `wait/get` 只结束等待。提交结果不明使用幂等键恢复。新版请求流关闭对应请求取消，因此不能将长任务直接绑在一个无边界 SSE 请求上后又承诺任何断线都不影响。[S2]

Tasks 扩展可作为兼容层，但必须协商能力；不支持扩展的客户端仍能使用业务 `operation_get`/exec 查询工具。[S4]

## 13. 凭据、环境更新与快照交互

这里只规定基础设施配合要求；完整 SecretProfile/EnvironmentProfile 合同由对应文档定义。

- 每次启动、恢复和 Fork 检查当前授权；必需凭据未就绪不得标 READY。
- 注入文件只写入目标 Guest，默认临时目录和严格权限。tmpfs 可能进入 swap，内存快照也可能包含秘密；部署检查要记录 swap、core dump 和快照策略。[S5][S7]
- 普通冷停止保留工作卷，下一次启动重新注入最新授权凭据。含凭据的运行态快照必须遵循明确政策，不能简单删除文件后声明历史内存已清理。
- 运行态恢复先在控制面复核快照、当前身份和 Secret 引用；已撤销或按策略禁止恢复的快照，在恢复 vCPU 前拒绝。允许恢复时，Node/运行时必须先落实 Guest 出站隔离，再启动 vCPU、重建控制身份、完成必要授权与凭据刷新，确认恢复就绪后才放行出站。不得等 Guest Agent 启动后才补设隔离。无法安全处理旧进程凭据状态时拒绝运行态恢复，改用保留磁盘的冷启动与重新注入；恢复后删文件不能证明旧秘密已从内存清除。
- 环境刷新作用于后续 exec；已运行进程不会因更新数据库或 `/etc/environment` 自动获得新值。需要服务重启时明确返回 `restart_required` 和实际应用 revision。[S11]
- Fork 不复制授权；新目标重新解析 secret references。不同租户之间不能共享含原用户秘密的运行态快照。
- 既有 Guest root 能读取授权注入的秘密，这是功能边界。平台不提供明文 secret_get，并不意味着 Guest 中秘密对 Agent 不可读。

## 14. 镜像、快照与迁移边界

平台模板、用户构建镜像和 VM snapshot 分开。模板发布只有 Admin；普通用户 ImageRecipe 只能引用已发布模板 revision。磁盘格式、内核和启动参数由平台模板/Provider 合同控制。

RAW、QCOW2 和内存快照不是通用互换格式。Firecracker 对其实际接受的块设备和启动方式验证，QEMU 路线对机器类型、固件与磁盘格式验证；不能通过修改扩展名完成转换。[S7][S9][S10]

运行态快照必须保存联合 manifest，至少固定运行时版本、架构/CPU 条件、内核、模板 digest、磁盘 checkpoint、内存/设备文件、generation 和校验值。Firecracker 不替平台管理所有磁盘与快照资产，其恢复可能断开 vsock 和网络连接。[S7]

冷恢复、文件 checkpoint 恢复、磁盘快照恢复、运行态恢复和 live migration 在 UI、API、测试报告中分别命名。当前完整交付不以 live migration 作为默认前提；如果实现，只在实际测试的兼容矩阵内声明支持。

## 15. 安装、升级、备份和恢复交付

开发 Agent 必须实际提交：

1. 单机 Compose/配置示例、Node Agent systemd 单元和权限最小化说明。
2. 多节点安装与注册流程，节点加入/排空/移除的可执行命令或管理页面。
3. 本地/选定共享后端的 Admin 配置页面、预检和应用状态。
4. 安装前只读检查：OS/arch、CPU、KVM 可访问性、cgroups、磁盘容量、节点通信、工具版本与 Provider 依赖。
5. 数据库 migration、配置 revision 和版本锁；升级前备份与失败恢复步骤。
6. 分别备份元数据、模板/镜像、工作区 checkpoint、Secrets 加密数据与密钥引用；备份文件本身不能代替恢复验证。
7. 卸载默认保留持久用户数据；彻底删除是独立显式操作。
8. 运维 runbook：节点失联、卷映射失败、注入失败、Guest Agent 失联、构建失败、残留资源和备份恢复。

不能在未运行环境中填入虚构成功日志。无 KVM、无共享存储或无对应凭据时继续实现代码与契约测试，交付目标环境运行脚本，将实测状态记为 `environment-blocked`。

## 16. 必须执行的验收矩阵

| ID | 场景 | 通过条件 |
| --- | --- | --- |
| DSR-01 | single-local 从空主机安装 | 无外接存储、无 Kubernetes，真实 VM 经 HTTP MCP 执行命令和文件操作 |
| DSR-02 | 单机持久化 | 删除/重建 Sandbox 后可恢复已确认 checkpoint，保留 dirty/durability 真实语义 |
| DSR-03 | cluster-local 两 Worker | 新任务按资源调度；已有 local 卷保持节点亲和；另一节点不能误读同路径 |
| DSR-04 | cluster-shared 两 Worker | 创建/挂载/写入/停机/换节点冷恢复/校验完整链路真实通过 |
| DSR-05 | 重复启动与超时重试 | 同幂等键仅一个 incarnation、一个有效写者，不多分配持久卷 |
| DSR-06 | 失联与无 fencing | 状态 UNKNOWN，拒绝不安全同卷接管，已有数据未被删除 |
| DSR-07 | 有证据 fencing 后恢复 | 旧写者失效、epoch 更新、新写者启动和数据校验均有证据 |
| DSR-08 | Drain 本地卷阻塞 | 清楚列出不可迁资源和原因，不假称节点已排空 |
| DSR-09 | 控制面/Worker 重启 | 已接受任务可对账，未完成清理可重试，执行状态不虚构完成 |
| DSR-10 | Guest 无业务网络 | 内部控制通道仍能 health、exec、文件操作；不要求 sshd |
| DSR-11 | Guest E2E 与受控远端浏览器 | 同 Guest 应用与浏览器经 localhost 完成；受控远端浏览器仅访问已授权且可达的外部目标，报告回传且不创建 Guest 入站；缺真实平台服务记录 environment-blocked |
| DSR-12 | 凭据更新与新进程 | 新 exec 使用新 revision；旧进程和需重启服务的状态明确 |
| DSR-13 | 快照恢复通道与凭据复核 | 已撤销快照在恢复 vCPU 前拒绝；允许恢复前先阻断出站，重建执行连接并校验 generation/工作卷/凭据，通过后放行；不复用失效连接或以删文件代替旧秘密处理 |
| DSR-14 | 配置切换冲突 | active storage profile 的不兼容修改被阻止，已有卷归属可追溯 |
| DSR-15 | 安全资源回收 | 只清理自己管理的资源；无越权跨 Provider 删除；保留独立用户数据 |
| DSR-16 | 备份恢复 | 恢复元数据与至少一个真实工作区，校验版本、归属及必要 secret refs |

测试记录包含构建版本、部署模式、节点与 Provider 版本、存储配置 revision、前置条件、操作 ID、观测结果和产物引用。Mock 通过不计入真实 VM/共享存储通过率。验收缺口使用 `not-implemented` 或 `environment-blocked`，不得改写成支持。

## 17. 技术资料与合同解释

文中 [S1]—[S14] 对应同目录 `TECHNICAL_REFERENCES.md`。官方文档支持协议和运行时事实；本文件中的模块拆分、状态字段、验收编号和默认后端建议属于 RunIsle 设计决定。实施时在固定 release/commit 上复核，并将实际版本写入版本锁。
