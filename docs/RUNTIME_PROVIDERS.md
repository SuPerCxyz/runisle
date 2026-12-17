# Runtime Provider：复用 E2B 与原生 Firecracker

版本：v3；核查：2026-12-10（Asia/Shanghai）。本文件是待实现契约，不代表接入、部署或实机测试已经完成。统一对象和字段见 [DOMAIN_CONTRACTS.md](DOMAIN_CONTRACTS.md)，测试环境见 [E2E_TESTING.md](E2E_TESTING.md)。

## 1. 默认路线与所有权

默认实现 **E2BProvider**：把固定版本的 E2B Runtime 作为独立服务，通过公开 API 及受支持的 envd 数据接口接入。自部署先使用官方 Embed 形成可验证的单机基线，再按实际需求建设多节点运行环境。**NativeFirecrackerProvider** 作为完整可选 Provider 实现交付，承载原自研 Go Host Agent + Go Guest Agent/Vsock 方案；“可选”指部署启用选择，不是删除原产品功能或只留接口占位。两者都必须有真实代码、部署资产和验证证据；缺硬件的实机验证须明确阻塞。

官方 runtime 仓库包含 API、每节点 orchestrator、Guest envd、client-proxy 和 template-manager，声明 Go/Apache-2.0。[R1] 默认采用服务边界是本项目的工程决策：内部 orchestrator 同时管理内存恢复、块设备、网络、缓存和元数据，不把它当作可随意拆出的稳定 Go SDK。

~~~mermaid
flowchart TB
    Product["产品 API / MCP / 任务编排"] --> Adapter["RuntimeProvider"]
    Adapter --> E2B["E2BProvider"]
    Adapter --> Native["NativeFirecrackerProvider"]
    E2B --> Runtime["独立 E2B Runtime"]
    Native --> Agents["自研 Host / Guest Agent"]
~~~

每个 Sandbox 在创建时固定 runtime_instance_id、provider_kind=e2b_runtime|native_firecracker、provider_sandbox_id、incarnation_id、ownership_generation。一个 incarnation 的 VMM、盘、TAP/netns、cgroup 和清理任务必须只有一个实际控制者。E2B 所属资源完全由其 orchestrator 管理；本项目 Native Host Agent 不得接管、改盘、改网络、发原生 pause 或按路径前缀清扫它们。切换 Provider 要先保存业务 checkpoint，再创建独立新实例；不是把正在运行的 VM ID 改一个字段。

### 无 KVM 的显式开发演练

仅在开发目录中，从源码根执行下列命令。无需配置平台、数据库或提供方密钥。

~~~bash
go run ./scripts/devmock/run --simulate
~~~

该程序独立使用 `runtime.Provider` 接口，模拟创建、收到不确定结果、按创建键重查、所有权确认和释放。结果必须显示 `provider_kind=mock_development` 和 `simulation_only=true`。它只接受合成模板 `mock:synthetic`，每个进程中的实例最多保留 32 个独立创建键，包含已释放的记录。进程退出后状态消失。不能用于负载测试。

模拟器不提供 Guest 执行、PTY、卷或工作区访问。探测状态为 `unverified`。生产注册只允许 E2B 或 Native，未配置 Provider 或校验失败时不会自动切换到开发演练。运行时、磁盘和 KVM 验收仍需真实环境。详见[开发用验证记录](../reports/devmock.md)。

## 2. 复用范围与本项目职责

| 层次 | E2BProvider 复用 | MicroVM Studio 负责 |
| --- | --- | --- |
| 生命周期 | E2B API 的 create/connect/pause/kill、timeout、snapshot 等已验证接口 | 统一状态、绝对期限、业务授权、幂等、对账和能力映射 |
| 节点与 VMM | orchestrator 管理 Firecracker、设备和执行资源 | Provider 实例健康、容量汇总与管理页面；不重复下发 VMM 动作 |
| 模板构建 | template-manager 从支持的镜像和步骤构建模板 | 多属性能力目录、构建请求、产物准入、固定 build、选择理由 |
| Guest 执行 | envd 的 exec、PTY、文件和可用数据接口 | 会话/任务上下文、Workspace 物化、取消、权限、业务 checkpoint |
| 服务入口 | client-proxy 和 Provider 的端口访问能力 | 用户鉴权、短期访问授权、TestTarget 路由、到期阻断 |
| 持久代码 | 可用文件接口及经过验证的 Volume 能力 | Project/Repository、聚合 revision、增量同步、独立写副本与合并 |
| 产品层 | 不假定 Provider 自带本项目语义 | 多 EnvProfile、TestPlan/E2E 矩阵、项目知识、MCP、UI、审计 |

E2B 的 team/project 是 Provider 的组织、权限与资源作用域，不能直接充当我们的“一个代码项目”。必须维护租户映射；凭证由服务端保存并限定作用域，浏览器与 MCP 调用者不能获得 Host 管理凭证。

## 3. 接口与 capabilities

RuntimeProvider 至少提供：实例/能力探测、模板构建与状态查询、Sandbox 创建/获取/列表、exec/PTY/files、端口访问授权、暂停语义查询、休眠/恢复、kill/delete、VM snapshot、指标/日志、到期设置与动作对账。接口不保证每个 Provider 实现全部能力；每个操作先检查能力。

统一 capability 取值为 **supported / unsupported / unverified**。unverified 表示尚无针对所选版本与部署的成功证据，不能自动降成 supported。Host 可达性的 UNKNOWN 是另一个字段。

每项能力记录版本范围、探测/测试时间、证据引用及限制，至少覆盖：

- resident_pause、hibernate_memory、hibernate_filesystem、snapshot、fork、timeout_shorten、absolute_deadline_enforcement。
- process_exec、pty、files、preview、metrics、logs、guest_readiness、artifact_export。
- persistent_volume、volume_readonly、volume_snapshot、volume_server_copy、volume_mount_at_create、volume_hot_attach。
- Linux/CPU 架构、GPU、浏览器运行方式、允许的资源范围、Snapshot 兼容条件。
- 数据持久化层级与“快照 API 返回成功”实际覆盖的持久化范围。

Resolver 对硬要求只选择 supported；找不到时返回 UNSUPPORTED_CAPABILITY 或带原因的 blocked。能力支持但缺 endpoint、凭证、配额或可达目标时仍可 blocked；“不支持”和“支持但目前无法运行”不可混为一谈。每个 ResolvedEnvironmentPlan 固定 plan_id、runtime_instance_id、profile_revision_id、template_revision_id、能力版本、Provider build 与所需资源，不接受任务执行中暗换 Provider。环境解析状态为 resolved|needs_selection|needs_revalidation|incompatible|blocked，与 capability 和执行状态分开。

EnvironmentProfile 由 profile_id 和不可变 profile_revision_id 标识。session_open.environment_request 使用 mode=auto|profile|locked_plan 并与旧 template_id 互斥；environment_context 另带 scope、task_kind、role 和可选 target_id。task_kind 为 develop|debug|build|unit_test|integration_test|e2e|analysis，role 为 workspace|app_under_test|test_runner|dependency；不能用语言名代替任务语义。外部浏览器节点属于单独 browser execution provider，不加入上述两种 runtime provider_kind。

## 4. API、envd 与网络契约

E2B 的控制面 API 管生命周期；Guest 执行通过 envd 的 REST/Connect RPC。Host 到 envd 使用 Sandbox slot IP；默认端口 49983。原自研 Vsock 握手不是 E2B 的对接协议。envd 的内部 init/freeze 等路径属于 orchestrator 控制面，不能由我们的应用绕过 Provider 调用。[R2][R3]

Adapter 通过选定版本的公开 API/schema 与认证访问 envd 数据接口。Go 可生成相应客户端；采用官方 TypeScript/Python SDK 的构建 Worker 也可独立运行。两种方式均须固定 SDK/API 版本，处理流式退出、取消、断线、限流和错误；不声称已有覆盖全部功能的官方 Go SDK。

Embed 的公开入口与内部管理端口分开：API/代理面向受信调用方，内部 orchestrator gRPC 5008 无认证，只允许节点内部访问。外层部署必须用独立管理网络/防火墙与鉴权网关隔离它，不能将它作为前端或 MCP 的 endpoint。[R4] Preview 默认收敛到我们的网关，过期后阻断请求，避免 Provider 自动唤醒越过业务期限。

请求超时不等于资源未创建。保存 operation_id、幂等键、Provider 请求/资源引用；不确定结果先查证再重试，不能因接口超时无条件新建第二个 writer。接收到 Provider 状态仍要映射 readiness、Workspace revision 校验与数据耐久证据，单一 running 不代表业务 ready。

## 5. 生命周期映射

| 本平台动作 | E2BProvider | NativeFirecrackerProvider |
| --- | --- | --- |
| pause_resident | 基线不假设公开接口支持，未验证则拒绝 | 原生 Paused；VMM 和内存驻留 |
| hibernate | E2B pause；记录 provider_state=paused、产品状态 HIBERNATED | 保存完整 VM snapshot 后退出 VMM |
| resume | 从 Provider 的 paused 状态恢复；重新校验业务 ready | resident resume 或 snapshot restore 按来源区分 |
| stop 保留代码 | 先业务 checkpoint，再执行可用受控停止路径；不假造 Stop API | Guest shutdown + 保留 Workspace |
| kill/delete | 调 Provider；不得承诺可拿回已销毁的原始底层盘 | 定位 incarnation 终止，原工作盘转恢复资产 |

E2B 的 pause 是保存运行态的 Provider 功能，不映射成本平台仍驻留内存的 PAUSED。运行态恢复还要区分 memory 与 filesystem-only：后者冷启动，不能说旧进程仍在。E2B paused retention 是闲置保留钟，恢复会停止、下次结束运行重新计时；它不是 hard_expires_at，且不会因 retention 清理运行中实例。[R5]

硬期限、活动租约与删除语义详见 [LIFECYCLE.md](LIFECYCLE.md)。Provider 没有可验证的“失联时严格硬停止”能力时要标为 unverified，记录执行偏差，不伪造硬实时保证。

## 6. 持久 Workspace 与 E2B Volume 限制

首个可靠路径必须是：Project 内容存储/Checkpoint → 增量物化到 Sandbox 本地工作目录 → 在本地运行 Git、依赖安装、编译与测试 → 导出修改与产物 → 校验后原子发布业务 checkpoint。继续会话可优先复用同一 Workspace；计算被回收时从已确认 checkpoint 恢复。缓存不承担唯一用户数据副本。

截至核查日，E2B Volumes 官方文档仍标为 private beta。[R6] 当前限制包括文件锁可能挂起、小文件元数据开销、同一 Guest 内用户间读写 permission bits 不强制、mount 只能创建时指定、不能通过 resume/connect/fork 增换 mount，且 API/SDK 没有 Volume snapshot、server-side copy、readonly mount。[R7] 因此：

1. 不把 Git 工作树、SQLite、包安装或编译工作目录直接放到这种远程卷上作为默认路径；本地执行后再保存成果。
2. Provider 的 VM snapshot/fork 不被解释为附加 Volume 的独立一致快照；业务 checkpoint 单独导出文件版本。
3. 多任务不能依赖 chmod 或文件锁隔离共享卷；每个并行 writer 使用独立 Workspace 与实际独立写存储。
4. 不将文件监听事件当作远程卷全量变化依据；用 manifest/hash 和明确 generation 核验。
5. 删除卷前由平台检查引用与挂载，先处理使用中的 Sandbox；不能直接透传危险的删除状态。

E2B runtime 架构另说明 Volume 内容 API 由 belt 服务承担。[R2] 自部署必须验证相应服务、路由、认证、后端与锁定版本的实际可用性；仓库出现 Volume 类型或 Embed 首页写“完整栈”均不能证明该部署已具备端到端 Volume 能力。Volume 被阻塞时继续交付本地执行 + 业务 checkpoint 路径。

## 7. Embed、版本与运维范围

官方 Embed 是单机部署包，可通过 Compose、Terraform 或 Kubernetes 运行；不能把多个独立 Embed 直接描述成带跨节点数据与一致性的集群。[R8] 初始部署必须记录：

- 选定 release/commit、部署配置校验值，API/orchestrator/envd/SDK、Firecracker、kernel 与模板 build 的兼容矩阵。
- KVM、CPU 架构、Host 内核页大小/cgroup/设备能力；隔离的管理入口和日志。
- 模板与业务 checkpoint 的存储位置、备份/恢复演练、机器故障后的真实耐久范围。
- Provider 的限额、恢复窗口和停止/回收 SLA；单机故障不宣称高可用。

官方建议固定 commit，而不是永远从 main 拉配置；envd、kernel、Firecracker 有自己的 pin。[R4] Native Provider 的版本责任另见 [FIRECRACKER_CAPABILITIES.md](FIRECRACKER_CAPABILITIES.md)。Host 管理页面区分只读资源展示、平台业务动作和管理员维护动作；普通用户不会触达原始 VMM/API socket。

## 8. 必须通过的 Provider 验收

- 从固定模板创建真实 Sandbox，验证 exec/退出码/PTY/文件/端口/日志；SDK/API 失败能归一化。
- E2B pause → HIBERNATED → resume，保留运行态或准确标明冷启动；UI 不显示仍驻留的 pause。
- Native 与 E2B 所有权互斥；清扫器不会处理另一 Provider 资源。
- 创建超时、删除超时、重复请求与控制面重启可对账，不无限生成实例。
- 硬期限前保存业务 checkpoint；保存失败仍执行有界计算回收，报告 Provider 实际可恢复范围。
- 私有 Volume 缺失或不可用时返回明确 capability，并证明本地工作目录的跨会话 checkpoint 恢复。
- 多租户凭证/Preview 隔离；内部 gRPC、Host 管理端口不可由业务用户访问。
- 独立 Linux E2E 三浏览器基线完成，浏览器与 Provider 证据互相引用。

## 官方来源

- [R1] [E2B Runtime README](https://github.com/e2b-dev/runtime/blob/main/README.md)
- [R2] [E2B Runtime Architecture](https://github.com/e2b-dev/runtime/blob/main/docs/ARCHITECTURE.md)
- [R3] [E2B envd schema](https://github.com/e2b-dev/E2B/blob/main/spec/envd/envd.yaml)
- [R4] [Embed Reference：端口、版本与部署约束](https://github.com/e2b-dev/runtime/blob/main/embed/docs/REFERENCE.md)
- [R5] [Sandbox persistence 与 paused retention](https://docs.e2b.dev/sandbox/persistence)
- [R6] [Volumes overview](https://docs.e2b.dev/volumes)
- [R7] [Volumes beta limitations](https://docs.e2b.dev/faq/volumes-beta-limitations)
- [R8] [E2B Embed README](https://github.com/e2b-dev/runtime/blob/main/embed/README.md)
- [Orchestrator dependencies](https://github.com/e2b-dev/runtime/blob/main/packages/orchestrator/go.mod)
- [Embed Compose requirements](https://github.com/e2b-dev/runtime/blob/main/embed/compose/README.md)
