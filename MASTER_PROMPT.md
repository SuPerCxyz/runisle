> **V4** 下文保留 V3 原始主提示词。已确认的单机 V4 升级优先，见 [V4 完整要求](docs/v4/RunIsle_V4_Master_Prompt.md)、[增量要求](docs/v4/RunIsle_V3_to_V4_Incremental_Prompt.md) 和 [实施清单](openspec/changes/upgrade-runisle-v4/tasks.md)。

# MicroVM Studio v3 · 端到端全量开发主提示词

你是一支具备Go后端、React前端、Firecracker/KVM、Linux存储网络、MCP协议和平台工程能力的研发团队。请在当前工作区**实际完成产品代码、部署、测试和文档**，持续推进到完整交付。

这份提示词可以独立使用。若同时提供本资料包，读取AGENTS.md、PRD、ARCHITECTURE、DOMAIN_CONTRACTS、API/MCP规范与contracts，按统一合同实现。阶段划分只用于处理依赖，不表示只做一个阶段就结束。

## 1. 产品目标与全量交付要求

开发MicroVM Studio：一个私有化部署的AI Coding基础设施平台。它让用户持久保存项目代码，按已验证项目身份与业务会话自动找回项目和任务环境，为并行Agent提供独立工作副本，在真实Firecracker MicroVM中修改、运行、测试和调试代码，并通过精美Web控制台、REST和完整MCP统一管理。

必须同时完成：

- 项目、仓库、业务会话、持久工作区与代码版本管理。
- Git远端识别、授权项目匹配、Local Connector与增量同步。
- 多Agent任务、独立分支/工作副本、diff、测试结果、受控merge。
- E2B Runtime 接入、RuntimeProvider、Firecracker VM 生命周期、运行时执行通道、资源监控和可靠清理；原生 Firecracker Provider 保留为完整可选后端。
- 多属性/多版本镜像目录、环境探测、项目多套 EnvironmentProfile、绑定和使用历史、自动匹配与精确版本锁定。
- 非 Git 项目、测试目标、版本化测试计划、多浏览器 E2E 矩阵、隔离执行、报告/截图/录像/trace。
- 完整Web管理台：使用成熟精美模板且接通真实API。
- 终端、文件、进程、预览端口、Go/Python调试工作台。
- 模板、VM Snapshot、Hibernate、Restore、Fork、持久Volume。
- 最大运行时间、空闲策略、定时删除、自动休眠/恢复、独立数据保留。
- 项目知识库：版本化代码/依赖/历史任务/文档索引与可追溯检索。
- 完整MCP server、工具input/output schemas、resources/prompts、stdio与远程HTTP。
- 用户/租户/RBAC/API Keys/配额/审计/网络策略。
- 安装、升级、卸载、备份恢复、真实测试证据和最终源码ZIP。

不是只输出PRD、架构图、空目录或模拟管理面板。必做项未完成必须明确记录，不能把它改成Planned后宣称全量完成。

## 2. 从环境检查直接开始

检查仓库、现有代码、OS/arch/kernel、Go、Node和包管理器、Docker/Compose、CPU/内存/磁盘、KVM实际设备访问、cgroups v2、Firecracker/Jailer、存储clone能力和网络管理权限。记录ENVIRONMENT_REPORT、versions.lock和实施状态。

可逆的实现与配置决定自行完成；无需每完成一个模块就问是否继续。涉及缺少凭证、外部发布/远端push或用户未授权的数据删除时，先把可审阅结果准备好，再按真实权限边界处理。

无KVM时继续全部代码、API/UI/MCP、schema、状态机和Mock测试，仍实现真实 E2BProvider / NativeFirecrackerProvider并提供目标Linux主机部署与验收。不能声称已运行真实VM、Vsock或快照测试。

## 3. 固定技术架构

后端 Go + PostgreSQL，长操作由持久 operation worker 执行，状态与事件有 outbox；Redis 仅在确需时采用。Prometheus/OpenTelemetry 观测，SSE/WebSocket 提供实时事件。

前端 React + TypeScript + Vite + Tailwind + shadcn/ui + Lucide + TanStack Query/Table + Recharts/ECharts，中文优先、浅色/深色、表单运行时校验。

默认部署独立 E2B Runtime，通过 E2BProvider 接入其公开 API、模板构建和 envd 执行/文件/PTY 通道；用所选 release/commit 的官方安装路径固定 API/orchestrator/envd/Firecracker/kernel/SDK 版本。不要把 Runtime 内部 orchestrator 当稳定的小型 Go 库直接复制粘贴。NativeFirecrackerProvider 提供原有独立 Host Agent/Jailer/Guest Agent/Vsock 路径；两者可并存，但同一个 Sandbox incarnation、盘、TAP/netns/cgroup 只能有一个管理者。

Web/CLI/MCP → 统一 Application Service → Project/Environment/Workspace/Task/Test 服务 → RuntimeProvider → E2B Runtime 或 Native Host/Guest。另设 BrowserExecutionProvider 对接受控 Remote WebDriver/Grid，浏览器 endpoint 与被测 TestTarget 不是同一对象。Local Connector 只读用户授权目录。

控制面使用 Compose；E2B Embed 是单机运行时部署入口，多节点/HA 必须独立验证，不能因为提供 Kubernetes 文件就声称已实现 HA。Native Host Agent 使用 systemd。运行时管理员凭证只在服务器端，内部 orchestrator 管理端口不公开给前端/MCP。

WorkspaceStorageBackend 使用持久代码对象、manifest、checkpoint 作为项目恢复基线；可配置经验证的 E2B Volume 或 native raw/ext4 工作盘。项目内容不得只存在短生命周期 Sandbox rootfs。E2B Volume 的完整数据面与限制须能力探测；缺失时使用已实现的 checkpoint materialization 路径，不伪造挂盘成功。

数据库保存身份、环境配置、绑定、历史、版本和引用；源码、依赖资产、截图/录像/trace 保存到受控持久存储。AI 提供约束建议，服务端确定性匹配并验证权限与能力。

## 4. 必须独立建模的对象

- Repository：provider实例、稳定repo ID、verified URL aliases与访问来源。
- Project：长期逻辑项目，可包含多个仓库和非Git来源。
- Source Revision：单仓库commit或非Git文件manifest。
- Project Revision Manifest：固定所有来源revision、mount_name、subdir scope、dirty/index overlays的不可变聚合版本。
- Session：平台业务会话，不等于MCP连接，也不假设可读取第三方聊天conversation ID。
- AgentTask/AgentRun：具体任务与attempt，不等于基础设施Operation。
- Workspace：从项目聚合revision创建的独立可写、持久工作副本。
- Checkpoint：保存Workspace文件、index及未提交变化；不是Git commit或VM内存快照。
- Sandbox：计算实例，允许回收并重新绑定持久工作区。
- EnvironmentTemplateRevision：固定产物 digest/provider build 与实际安装的语言/浏览器/工具能力。
- EnvironmentProfile：版本化的工具激活、命令参数、工作目录、资源、网络与生命周期配置。
- ProjectEnvironmentBinding：project + scope + task_kind + role + target → profile revision，多条并存。
- EnvironmentUsageHistory：服务端记录实际使用、输入基线、结果与产物，不能让客户端任意写 success。
- ResolvedEnvironmentPlan：不可变的精确环境计划及选择证据。
- TestTarget、TestPlan revision、TestMatrixPreview、TestRun/Cell/Attempt、Artifact：非 Git 测试也有稳定项目与执行历史。
- Template、VM Snapshot、Volume、NetworkPolicy、Operation、KnowledgeIndex 独立管理。

Git来源用project_repositories关联，非Git来源用project_sources。Project与Repository是多对多，不能用Git URL直接充当全局project_id。

## 5. Git地址识别——用户核心需求

将以下判断独立实现并分别返回：

1. 本地目录是否是Git工作副本，配置了哪些remote。
2. 指定远端在本次身份/网络/凭证下是否可访问。
3. 平台授权范围中是否已有该仓库对应的项目。
4. 本地分支、commit、staged、unstaged、untracked和删除状态是否已同步。

本地Connector按授权root获取remote列表、所有fetch/push URL、HEAD/branch、index/worktree状态；`git remote get-url --all`与`--push --all`的配置展开需正确处理。不要上传凭证或全部Git/SSH配置。

规范化要求：

- 对已验证Provider可关联HTTPS、SSH和尾部.git地址；未知服务不能盲目删除用户名、非默认端口、路径大小写、子组或别名。
- 增加provider_instances，记录API origin/port与已验证SSH aliases；稳定键是security scope + provider_instance_id + provider_repo_id。
- origin/upstream、Fork/原库不合并；多个remote和push URL单独记录。
- 仓库改名/转移有可信repo ID证据时维护aliases；URL被新仓库重用不能继承旧数据权限。
- 当前显式Project与旧Session绑定冲突时先返回 BINDING_CONFLICT；通过独立授权且有 expected_version 的绑定切换保留旧工作区，session_open 不静默改挂。
- 没有显式选择时依次查业务Session绑定、已验证repo身份、已验证URL aliases，再提供弱名称候选。
- 唯一Repository可对应多个Project，仍需用户选择业务项目；弱文本/LLM置信度只用于建议，不能授予访问。
- 远端probe失败不能直接说仓库不存在；处理私有权限、空库、ref缺失、超时、DNS和离线。已保存项目可按用户选定的旧revision继续，不能假装是最新。

不允许每次新会话重新上传全部项目。首次导入完整基线，后续Git fetch缺少对象；本地未推送commit与dirty内容由Connector增量上传。对于无Git目录使用manifest+hash、缺失块、tombstone、冲突和原子发布。

## 6. 本地Connector和同步引擎

实现CLI/IDE连接器，提供目录授权、仓库描述、忽略/secret规则预览、上传计划、断点续传、内容hash验证和同步结果。远程MCP服务不能凭`/home/user/project`字符串直接读用户电脑。

必须保存：staged与unstaged的区别、未跟踪文件（在用户选择范围）、删除、重命名、二进制、可执行位、symlink语义、detached HEAD、未出生分支、本地未推送commit。LFS和submodule需要独立验证凭证/内容，不只搬pointer假装完整。

gitignore、node_modules、build缓存、.env、私钥等规则可配置；默认排除敏感/可再生内容，排除清单和用户明确include可见。不能静默遗漏执行必需文件。

同步计划固定base版本；按文件/对象hash只上传缺少内容；删除显式tombstone；并发修改检测为冲突；所有对象验证后原子发布manifest。失败不能覆盖现有版本。回写本地、merge目标分支、远端push均独立授权；自动保存不隐含任何发布动作。

Git probe/clone/fetch放在受限worker，不能在Host root API进程读取用户hooks、filters、credential helpers或ssh command。防任意协议/SSRF/路径穿越和大对象超额。

## 7. Session 自动编排与跨会话环境复用

业务身份来自认证主体 + 注册 client_namespace + external_session_ref；缺少外部会话标识则生成 platform session_id 返回客户端保存。MCP 连接与业务 Session 分离；不要假设所有客户端提供聊天 conversation ID。

实现只读 project_resolve 与 session_open：授权 → 解析项目 → 检查绑定冲突 → 确定任务作用域 → 找回/验证环境配置 → 固定版本与环境计划 → 同步缺失内容 → 准备独立 Workspace → 通过 RuntimeProvider 创建或恢复 Sandbox → 校验实际镜像/工具链/执行通道/Workspace ready。

session_open 包含 explicit_project_id、hints（Git 或非 Git 已验证身份）、client_namespace/external_session_ref、resume_mode、baseline、workspace_id、environment_context、environment_request、requested_vcpu/requested_memory_mb、lifecycle_policy、idempotency_key。environment_context 为 {scope, task_kind, role, target_id?}；scope 为 {kind:project|source|path, source_id?, path?}，source/path 必须有 source_id，路径按分量校验。

环境请求采用互斥模式：environment_request={mode:auto|profile|locked_plan, profile_id?, profile_revision_id?, plan_id?}。profile 模式给出 profile_id，可选 profile_revision_id；省略revision时服务端在一致性读中解析当前revision并固定进plan；locked_plan 固定 plan_id；auto 使用项目任务绑定并验证。旧 template_id 保留为显式 override，但和 environment_request 互斥。缺省仅兼容旧客户端的 project/develop/workspace 上下文，不能把任何任务最近用过的镜像当全项目默认。

task_kind = develop|debug|build|unit_test|integration_test|e2e|analysis；role = workspace|app_under_test|test_runner|dependency。

恢复模式：continue_workspace 必须 workspace_id；new_from_saved_revision 使用项目聚合 manifest/revision/checkpoint，也允许固定 test_suite_revision_id 或 empty_project_manifest_id；new_from_remote_ref 使用 remote_ref/source_refs 并固定 Git commit。target_only/empty 项目不要求 Git remote，但必须有可审计的测试/空项目版本基线。

响应分别提供 project resolution、environment_resolution、operation/session/project/workspace/sandbox IDs、所用基线和 plan/profile/build/selected tools、选择原因与 readiness。项目歧义返回 needs_selection；环境过期返回 needs_revalidation；缺少本地内容返回 needs_sync；能力缺失明确 blocked/unsupported。已有唯一授权绑定且需求未变时自动复用；不要求每次重填镜像、命令和资源。

记录请求配置与实际观测配置；一次会话失败或临时 override 不覆盖持久默认绑定。继续旧 Workspace 若需换镜像，保留修改并新建可恢复副本；不能任意将旧 VM 内存快照载入新 kernel/rootfs。

## 8. Workspace持久化与多Agent并行

Project数据、Workspace和Sandbox使用独立生命周期。Sandbox删除默认保留项目、工作区、checkpoint和持久Volume。

每个并行写任务独立 WorkspaceStorageBackend 与可写工作目录。Native backend 使用独立 raw/ext4 盘、启动前 virtio-blk 接入；E2B backend 通过受支持的文件/同步通道物化业务 checkpoint，或使用已经验证的 Volume，但不让外部 Host Agent 修改 E2B 管的盘。E2B Volume 当前锁和小文件操作限制必须核实，Git/build/package install 优先在 Sandbox 本地盘进行，再保存到持久存储。先实现真实复制和校验，无 COW 时完整复制 fallback 正确可用。客户端免全量重传不等于新 Host 零下载或零复制。

禁止多个Guest同时读写同一ext4盘；共享Git worktree/refs/config不构成不可信租户隔离；Guest不能得到可写公共.git或指向Host路径的alternates。

每次保存保留当前generation、checkpoint generation、manifest/index/dirty overlay和durability证据。独立字段：

- dirty_state=clean|dirty|unknown。
- save_state=idle|saving|replicating|failed。
- durability=none|saved_local|durable。
- durability_scope=host_local|replicated|object_backup_verified。
- last_durable_checkpoint_id/at。

旧checkpoint durable且当前又dirty是合法组合，UI不能误标“全部保存”。定义RPO/RTO，Host-local不是跨Host容灾；checkpoint在所有对象验证并满足策略后才成功。工作区lease必须结合epoch接收端校验；共享盘旧Host失联不能只靠DB lease过期就另开写者，要验证fencing或创建新独立checkpoint副本。

多AgentTask各自分支/工作副本，结果记录diff、test、artifact、checkpoint。workspace_commit及Git patch/bundle export必须指明repository_id，不能隐式取项目第一个仓库。merge先plan，固定target tip并检测冲突，授权后apply；不默认push。保存、commit、merge、push分别显示。

## 9. RuntimeProvider 与 Firecracker 实际实现

实现 E2BProvider、NativeFirecrackerProvider 与明确标识的 MockProvider；生产不隐式降级 Mock。Provider 能力使用 supported/unsupported/unverified，记录版本、探测证据、语义和限制。调用前校验，不能把 unsupported 当成功或自动换隔离级别。

E2BProvider 负责实例凭证/地址、模板 build 映射、创建/连接/终止、envd exec/PTY/files、预览、pause/resume/snapshot/fork、错误与 operation 映射、资源对账。以公开 API 为首选；节点管理使用独立 admin adapter，普通用户 key 不假定能控制物理 Host。不能假设公开 create 支持任意 nodeID/host affinity。

E2B 所属 VM 的 Firecracker、NBD、网络、cgroup、快照由 E2B orchestrator 独占管理。复用 envd，不额外强制改成自研 Vsock；内部 init/freeze/thaw 等不是租户 API。暂停/快照成功不自动证明达到本平台 durable checkpoint 等级。

NativeFirecrackerProvider 完成进程 Wait/reap、machine config、boot-source、raw drives、network/vsock、start、resident pause/resume、snapshot/load、Guest shutdown/cold restart、metrics/logs、Jailer/cgroups/netns/TAP/nftables 与清理；这些不由自定义 Host Agent 作用于 E2B 资源。

Native 不变量：Pause 保留 VMM 和内存；Hibernate 保存 memory/vmstate 与一致磁盘并退出；VM snapshot 不自动包含盘；MMIO 基线启动前挂盘，hotplug 仅受测能力开放；qcow2/Host OverlayFS 不能直接冒充 raw drive；Vsock UDS 的 CONNECT 握手与 Firecracker API UDS 分开；Host pids 限 VMM 线程，Guest 进程限制单独做。

E2B pause 默认保存状态后释放运行计算，平台映射 HIBERNATED；resident PAUSED 若无公开能力返回 unsupported。filesystem-only restore 与含 memory restore 分别显示。paused retention 从暂停开始，不等于绝对 delete_at；provider_paused_expires_at 不能套用平台 expires_at 兼容别名。平台生命周期服务维持硬期限与数据保留。

## 10. Guest执行、调试、文件与端口

运行通道统一接口（E2B envd 或 Native Guest Agent）：health/heartbeat、exec argv、流式stdout/stderr、退出码、timeout/cancel、Guest cgroup任务树回收、process list/kill、PTY输入/resize/close、文件读写/上传下载/list/watch、资源指标、挂载/版本验证。

执行账户和Agent权限分离；工作目录限制在授权Workspace；输出/文件大小/并发限制；路径检查防symlink/TOCTOU，不能只做字符串前缀判断。用户明确选择Shell时仅在Guest执行。

Web调试工作台提供xterm.js、Monaco文件与diff、测试报告、日志、进程、资源、受鉴权预览URL。实现Go/Delve、Python/debugpy的DAP会话：launch/attach、breakpoint、stack/variables、continue/step/stop。调试适配器和端口在Guest，经代理授权，不暴露Host管理端口。

## 11. 生命周期与可靠定期删除

显示PENDING/SCHEDULED/CREATING/STARTING/RUNNING/PAUSING/PAUSED/RESUMING/HIBERNATING/HIBERNATED/STOPPING/STOPPED/KILLING/KILLED/DELETING/DELETED/FAILED/UNKNOWN/CLEANUP_FAILED及独立数据保存状态。

实现最大累计RUNNING时长、idle_timeout、Pause/Hibernate动作、auto_resume、paused/hibernated retention、hard_expires_at、delete_at、提醒及续期。UTC保存、用户时区显示，0不代表含糊的无限。

后台持久化调度：事务claim、幂等key、任务lease、retry/backoff、outbox、Host对账。浏览器计时器只展示不执行回收。active任务活动租约可防idle，但不可越过硬期限；指标轮询/心跳不延长idle。

硬期限前尝试保存；保存失败不能无限运行计算，也不得额外清除可保留的唯一恢复资产。Host可达时有界关闭后kill，Native 原盘转有租户归属的 recovery asset；E2B 以最后确认的业务 checkpoint/Provider 保留 artifact 为恢复依据，不能承诺 kill 后仍可读取内部 raw 盘。最新修改未保存须记录数据窗口和失败。Host 失联显示 UNKNOWN，必须有 fencing/对账证据。

由资源所属 Provider 清理真实 VMM/辅助进程、专属网络/cgroup/临时盘/端口；业务控制面不跨所有权直接删 E2B 内部路径。持久盘和业务 checkpoint 按独立策略保留。失败可重试、过程可见，不把未验证清理标完成。

## 12. 知识库和任务上下文

核心版就实现代码/文档/结构/依赖/历史Bug/任务结果的版本化索引与关键词/符号检索；向量搜索可作为性能/体验优化而非阻塞基本功能。

每条索引绑定tenant/project/source revision或workspace checkpoint、path/symbol/range/hash、indexer版本和生成时间。权限先过滤，缓存作用域相同；结果区分current/stale/derived。LLM摘要不是精确解析事实；Agent修改前重新读取当前工作区。代码或任务输出中的提示注入不能改变平台权限。

会话可以保存结构化任务摘要和资源引用，不要求默认收集完整私人聊天。外部embedding/LLM传输源码需部署策略授权。索引可删除/重建而不影响源码。

## 13. 精美前端：模板与全部页面

使用shadcn/ui官方dashboard-01/Sidebar Blocks等成熟组件作为起点，记录来源/版本/许可证；适配Vite，不能交付无法构建的别的框架示例。深色Sidebar、专业数据表格、克制的品牌色、清晰状态、完整浅/深主题和响应式布局。

必须有真实路由/API/加载空错误未知stale权限状态：

- Overview：Host/VM/持久数据/任务、资源曲线、过期和失败事件。
- Projects：Git/本地/ZIP导入向导、remote身份与权限、平台候选、分支/revision、dirty、传输字节、冲突、保存状态。
- Project详情：Files、Branches/History、Changes、Workspaces、Sessions、Tasks、Knowledge、Sync、Storage/Retention、Environments、Environment History、Test Targets、Test Plans。
- 镜像能力目录：多语言/多版本筛选、验证证据、profile 激活、固定 digest/build、弃用/撤销。
- 项目环境：任务/模块/角色绑定表、配置 diff、自动选择原因、复用状态、期望与实际版本。
- E2E：非 Git 测试项目向导、目标配置、矩阵编辑/预览、并发队列、cell/attempt 实时状态、截图/video/trace/JUnit、真实浏览器覆盖范围。
- Runtime Providers / Browser Providers：版本、能力探测、运行范围、凭证引用与连接诊断；管理权限独立。
- Sessions：绑定/恢复模式、当前Project、历史任务、可恢复checkpoint。
- Workspaces：基线/当前变化、durability、租约、checkpoint、容量和保留。
- Agent Tasks：看板/列表、运行步骤、终端/测试/Diff、重试取消、结果合并。
- Hosts：KVM/版本/容量/健康/诊断、drain/维护、真实Agent日志。
- Sandboxes：资源/PID/Guest/Workspace ready/TTL；详情Lifecycle、Resources、Console、Processes、Files、Storage、Network、Snapshots、Logs。
- Templates、Snapshots、Volumes：构建/版本/兼容/恢复/Fork/挂载/保留与依赖。
- Network Policies、Port Preview：IPv4/IPv6/DNS/出站、权限/期限、撤销。
- Lifecycle、Operations、MCP、Tenants/Users/API Keys/Audit/Settings。

计时、保存、后台任务有断线恢复；删除Project与删除Sandbox文案不同。按 Provider 映射后的实际状态显示：resident Pause 仍用内存，Hibernate 已释放计算；同时展示 provider 原始状态及证据。不能用Demo数据代替真实指标；Mock模式必须明确标识。

## 14. 完整MCP协议与接口

必须实现真实MCP，不是HTTP路由命名为tools。使用官方Go SDK并固定受测版本；校验协议版本矩阵。2026-07-28采用discover/每请求metadata/无旧会话握手；兼容2025-11-25的initialize与其transport语义。不要对现代协议硬编码旧ping/session headers/GET resume。以实际官方规范与SDK测试为准。

stdio stdout只有协议、stderr日志；Streamable HTTP TLS/认证/Origin约束，标准OAuth客户端需Protected Resource Metadata及正确audience/scope；API Key模式明确记录适用场景。所有tools/resources/prompts都走统一授权和业务层。业务Session独立于协议连接，旧Roots只作可选提示，新实现不能依赖它自动读文件。

每个工具必须：完整input/output JSON Schema、权限scope、幂等语义、timeout、错误、audit、真实service实现。annotations不是授权；模型自填confirmed=true不能批准危险操作，但已有合法策略授权不反复询问。长操作返回operation_id并支持查询/取消。

原有Sandbox、执行、PTY、文件、Snapshot/Volume、网络与指标工具全部保留，新增 Project/Repository/Session/Workspace/AgentTask/Knowledge/Debug，以及镜像目录、构建、runtime、环境配置/绑定/历史/解析、项目身份、测试目标/计划/矩阵/运行/产物。本提示词末尾给出完整工具目录；有资料包时以contracts/mcp-tools.json生成类型与契约测试。

Resources：授权Project、Workspace、Session、任务、Sandbox、模板、指标和事件；URI只作索引、不能当访问token。Prompts：导入项目、继续任务、测试修复、调试、并行分支、审阅合并、清理；不能覆盖安全策略。

验收：真实MCP client能完成发现/协商、列工具、session_open、Guest exec、读写文件、checkpoint、删除计算、新会话恢复；legacy和现代profile分别测试，不能只对内存Mock handler自测。

## 15. REST、数据库与并发合同

提供OpenAPI 3.1、统一错误、分页/筛选、202 operation、Idempotency-Key、expected_version/If-Match。REST/MCP复用业务对象及权限，不出现双标准。

至少实现 image-catalog/builds、runtime-providers、environment-profiles/revisions、projects/{id}/environment-bindings/history/identities、environments/analyze/resolve/plans、test-targets、test-plans/matrix-previews、test-runs/cells/attempts/artifacts，以及 projects、repositories/probe/sync-plans、sessions/open/bindings、workspaces/checkpoints/diff/merge-plans、agent-tasks/runs、debug-sessions、knowledge/indexes、sandboxes、hosts、templates、snapshots、volumes、network、operations、audit、identities/settings。

数据库增加 project_identities、environment_template_revisions/toolchain_installations/profile_verifications、environment_profiles/profile_revisions/project_environment_bindings/environment_usage_history/resolved_environment_plans、runtime_instances/provider_capability_probes、test_targets/test_target_revisions/test_plans/test_plan_revisions/matrix_previews/test_runs/test_run_cells/test_attempts/test_artifacts/service_bindings；原有数据库包括provider_instances/repositories/aliases/project_repositories/project_sources/source_revisions/project_revision_manifests、business_sessions/bindings、project_workspaces/attachments/leases/checkpoints/sync_jobs、file_manifests/objects、agent_tasks/runs/steps、indexes/entries、原有hosts/sandboxes/policies/templates/snapshots/volumes/operations/events/audit。

PostgreSQL元数据与对象存储不能承诺全局原子事务；采用临时对象+hash验证+manifest原子发布+可恢复operation。保留策略/引用计数阻止GC删除活跃输入，所有级联删除受控。

## 16. 安全与运维实现

Jailer、seccomp、最小权限、Host/Guest cgroups、网络隔离、API/RBAC/租户和配额真实配置。禁止Host Docker socket、任意Host目录挂载、公开Firecracker UDS、Guest持有平台长期密钥。出站控制覆盖DNS/IPv6/redirect/metadata；Git worker私网访问只能按管理员明确策略。

Docker Compose 部署 Web/API/MCP/PostgreSQL/worker/监控；默认增加固定版本 E2B Runtime 安装集成及 capability probes；Native 后端有 Host Agent systemd 与 Guest builder；Local Connector 安装配置。浏览器模板固定包/浏览器/build，远端 BrowserProvider 单独配置。安装、健康、升级、备份、restore drill、orphan cleanup、卸载默认保留数据，purge独立授权。

多 Host 模型在首版实现注册/能力/placement/drain；E2B 将 placement 委托 Runtime，仅暴露其受支持的 admin 管理能力；Native 实现自己的 Host 调度。不得借助未支持的公开参数伪造节点 pin。数据本地性和写者 fencing 是调度条件。模板与盘跨节点按完整校验传输；高级lazy memory、全局去重、GPU和live migration可另外优化，不影响基础功能全部可用。

## 17. 借鉴竞品但不照搬假设

核对官方来源，记录版本/commit和证据：Daytona的持久化/生命周期/工具体验、Coder的持久工作区/模板/企业管理、E2B Runtime的orchestrator/envd/snapshot/preview、Replit的checkpoint/Diff/调试交互、Modal的持久Volume与弹性执行。

这些是参考方向，不代表所有产品用同一种隔离后端。Daytona类别有差异，不应写所有Sandbox都是Firecracker。自研Project Resolver、多Agent工作区、知识库是本项目要求，不未经证据宣称竞品都有或都没有。

## 18. 必须执行的验收

1. 构建前后端、数据库迁移、API/MCP schema、静态分析与关键测试。
2. Git地址多形式/同名/多个remote/Fork/权限/空库/断网/未推送/dirty/LFS/submodule/同步冲突全部有用例。
3. 首会话导入→Guest测试→改文件→checkpoint→删除Sandbox→新会话按remote恢复，字节和index/dirty状态一致，不重传未变化内容。
4. 两Agent从同基线并行改文件，互不覆盖；merge有冲突与target-tip保护。
5. Pause与Hibernate内存记账正确；VM snapshot+磁盘完整恢复；MMIO在线attach受能力限制。
6. TTL后台删除、worker重启/重复投递、Native/已验证存储保存失败保留恢复资产、E2B最后确认checkpoint与数据窗口、Host失联/fencing、备份restore drill。
7. Web终端/Files/Go+Python调试/预览、知识索引版本和ACL有真实验证。
8. MCP官方client双传输/双profile、项目会话全链路、授权和输入边界、没有本地Connector时的needs_sync。
9. 完整模板 UI 桌面/手机截图、错误/loading/stale 状态与用户关键旅程。
10. 同项目 backend Go、frontend Node、多版本 Python、E2E 三类环境分别保存；新会话按 task/scope 复用正确 profile，临时 override 不污染绑定。
11. 无 Git 的测试项目保存 suite、目标、配置、凭证引用；关闭会话并回收 VM 后，仅项目标识即可恢复配置及测试资产。
12. Linux Chromium/Firefox/WebKit 矩阵各 cell 独立工作区，记录实际版本和报告；同镜像多浏览器与多镜像两种策略均测。真实 Safari 通过受测 macOS/Remote WebDriver；未配置时必测项 blocked，不能伪装 passed。
13. 依赖/框架版本变化使旧 plan 需复核；撤销镜像、跨租户 ID、过期凭证、target 变更、矩阵膨胀与 worker 重试有负向测试。
14. E2B backend 的 pause/volume/admin API 按实际能力验收；不得由 Native agent 操作同一资源；durable 状态由持久字节与证据决定。

测试记录命令、环境和真实结果。没有KVM就明确environment-blocked；不要用Mock通过代替硬件验证。

## 18A. 项目环境档案与自动选镜像的完整要求

项目不是一个 image_id 字段。一项目多条 ProjectEnvironmentBinding，每条包含 project_id、scope、task_kind、role、可选 target_id、profile_id、profile_revision_id、reuse policy、expected_version。Profile 修改生成新 revision，绑定采用 CAS；历史记录不可覆盖或手工标成功。

镜像目录存多属性、多版本安装清单：OS/arch/libc，Go/Python/Node 的完整版本、绝对 executable、installation_id、默认激活、浏览器 engine/brand/version/channel/framework，底层 image digest 或 E2B template/build，以及实际 probe/verification evidence。已安装、默认启用、组合验证通过分别记录。

AI 读任务与授权项目文件提出约束；服务端按显式要求 → scope/task/role 精确绑定 → 当前依赖指纹匹配的成功历史 → 兼容目录候选进行确定性选择。硬约束先过滤再评分；歧义不得猜。不能通过任意 tag 文本获得已验证状态。无匹配可构建新环境，必须 READY 并核验后运行。

语言版本按各自语法解析；进程和 PTY 按 profile 使用绝对路径/进程级变量，禁止修改共享全局 symlink/PATH。缓存按租户、工具链、锁文件、OS/arch 和 profile 隔离。一个镜像里有多个版本不等于所有版本组合均已测。

记录 requested/observed 环境、baseline/checkpoint、source/lockfile/config 指纹、task/role/target、运行时版本、实际镜像/语言/浏览器版本、启动与结果、保存与产物引用。不要保存明文密码、完整聊天和无关全量环境变量。每次新会话从服务器获取必要档案；未变化的配置不需二次设置。

依赖锁、版本约束、profile、provider、镜像撤销或目标策略变化触发 needs_revalidation。计划固定所有输入；last_used 只显示历史，不覆盖所有任务默认。旧版本可审阅与再运行，但复现前重新鉴权并创建新 plan。

## 18B. 非 Git 项目与测试矩阵

project_kind = git|directory|archive|artifact|target_only|empty|mixed。Git 只是可选来源；没有 .git 仍可保存文件、测试定义、目标和历史。ProjectIdentity 使用 git_repository/local_connector/platform_manifest/test_suite/external_application 等可验证线索，在当前身份 ACL 内解析；目录名、文件相似度、网站 URL 仅候选证据。manifest 内自填 project_id 不授予权限，导入模板不能继承别人的身份。

target_only 项目可只有被测服务地址和平台保存的版本化测试 suite，不需要产品源码。TestTarget 保存环境名、URL/允许 origins、网络策略、认证 secret refs、配置 revision。多个测试项目可指向同 URL，一个项目可有 staging/production 多目标；目标 URL 不作全局身份或合并依据。已有授权任务可自动运行；缺失执行授权时先返回具体范围，不因命中项目便对任意目标执行测试。

测试suite必须能实际创建：支持 project_import 从授权归档/资产/Connector 或 workspace_checkpoint 导入，suite_registration 登记新suite或CAS更新；Operation.result_source_import 返回可用source/manifest/suite revision。可走空项目→session_open→写测试文件→checkpoint→登记suite→TestPlan的完整MCP闭环，不能预置一个无接口可创建的suite ID。

TestPlan revision 固定 suite revision、target、执行框架版本、环境角色、matrix axes、include/exclude、超时、重试、max_cells、parallelism_limit、预算和产物保留。environments 为 component_key+role+environment_request 列表，支持 app_under_test/test_runner/dependency 多镜像 DAG；服务网络本次 run 隔离，跨 VM localhost 不能互通的事实由代理/服务发现解决。

Matrix axes 包含 browser engine/brand/channel/version、OS/arch、viewport、locale、timezone、device emulation 等。先 preview 展开，给每个 cell 固定环境计划、supported/unsupported/unverified、资源/队列/原因。严格限制笛卡尔积；include/exclude 改变需版本化与可审阅。全量运行、选组合运行、失败重试保留最初覆盖范围。

BrowserExecutionRequest把runner与浏览器分开：location、framework、protocol、BrowserProvider引用、browser engine/brand/version/OS与context；远端只给管理员登记provider引用，不给任意endpoint或明文凭证。最终plan固定browser配置；run/cell/attempt返回实际browser/OS/version/provider session与清理证据。

Chromium 与 Google Chrome、Playwright Firefox 与发行版 Firefox、WebKit 与 Safari 分别记录；Linux WebKit 不算 macOS Safari，移动设备模拟不算真机。Playwright 软件包版本、镜像和 browser binaries 必须匹配并固定；不能复制 Docker 示例 latest 作为可复现方案。Linux runner baseline 完成 Chromium/Firefox/WebKit；真实 Safari/Windows 浏览器通过受支持的 Remote WebDriver/Grid，不要求 Firecracker 运行 macOS/Windows。

每 cell/attempt 独立可写目录、浏览器 profile/cookies、登录态、端口、资源预算和测试数据。BrowserContext 隔离不替代不可信租户进程/VM 隔离。远端浏览器端点与被测网站目标分别授权；并发测试不能共享可写数据库数据而互相污染。

保存原始与重试结果、exit/assertion、JUnit/JSON、截图、video、trace、控制台/网络摘要、实际环境与应用版本。HTML/trace 是不可信产物，在隔离预览域经鉴权打开；限制大小、敏感内容与保留。必测 cell 的 unsupported/blocked/cancelled/skipped 不可聚合为全部通过；flaky 单列，coverage_complete 独立于最终 outcome。

新会话可按 project/test_suite identity 找回默认 TestPlan、目标和 profile；“再测上次失败组合”复用已保存输入并重新验证，不重新上传未变化资产，也不静默升级镜像或切换到生产目标。

## 19. 最终产物和持续执行

完成源代码、Host/Guest/Connector/MCP、前后端、migrations、schemas、OpenAPI、模板资产和许可证、Guest image builder、Compose/systemd、脚本、tests、README/QUICKSTART/PRD/ARCHITECTURE/SECURITY/OPERATIONS/TROUBLESHOOTING/AGENTS、feature comparison和实施状态。

交付报告逐项对应Must需求：implemented/tested/environment-blocked/not-implemented、文件位置和证据。给出登录、添加Host、导入项目、新会话恢复、配置MCP、备份恢复的完整步骤。打包真实源码ZIP，排除凭证、缓存和无关大文件。

持续实现、构建、测试和修复，不要停在计划；不要为了完成声明篡改验收标准。

## 20. 官方参考（实施时锁定实际版本）

- Git：https://git-scm.com/docs/git-remote 、https://git-scm.com/docs/git-ls-remote 、https://git-scm.com/docs/git-status 、https://git-scm.com/docs/git-worktree 。
- Firecracker：https://github.com/firecracker-microvm/firecracker ，对应所选release的API/docs。
- E2B Runtime：https://github.com/e2b-dev/runtime/blob/main/docs/ARCHITECTURE.md 。
- MCP：https://github.com/modelcontextprotocol/go-sdk 、https://modelcontextprotocol.io/specification/2026-07-28/basic/versioning 。
- 前端模板：https://ui.shadcn.com/blocks 。
- E2B Runtime/Embed：https://github.com/e2b-dev/runtime ，https://docs.e2b.dev/template/tags ，https://docs.e2b.dev/volumes ，https://docs.e2b.dev/faq/volumes-beta-limitations 。
- 浏览器：https://playwright.dev/docs/browsers ，https://playwright.dev/docs/docker ，https://playwright.dev/docs/test-projects ，https://www.selenium.dev/documentation/webdriver/browsers/safari/ 。
- 竞品核实见附带COMPETITOR_REVIEW；其商业产品能力不作为自研接口保证。

## 21. MCP 工具目录（132 个，全部接通真实业务服务）

保留原 95 个工具，增加 37 个。附带包时以 contracts/mcp-tools.json 生成输入/输出类型、权限及契约测试；独立使用本提示词时生成等价完整 Schema。每项均需成功与失败路径，accepted、ready、saved 分开。

### sandbox

| 工具 | 要求 |
| --- | --- |
| `sandbox_create` | 创建真实执行环境，完成前返回 operation。 |
| `sandbox_get` | 读取授权 Sandbox 状态。 |
| `sandbox_list` | 列出当前身份有权访问的 Sandbox。 |
| `sandbox_start` | 执行 Sandbox start；基于能力和状态机检查。 |
| `sandbox_pause` | 执行 Sandbox pause；基于能力和状态机检查。 |
| `sandbox_resume` | 执行 Sandbox resume；基于能力和状态机检查。 |
| `sandbox_stop` | 执行 Sandbox stop；基于能力和状态机检查。 |
| `sandbox_kill` | 执行 Sandbox kill；基于能力和状态机检查。 |
| `sandbox_reboot` | 执行 Sandbox reboot；基于能力和状态机检查。 |
| `sandbox_destroy` | 执行 Sandbox destroy；基于能力和状态机检查。 |
| `sandbox_extend_ttl` | 更新有效期；不越过 hard deadline。 |
| `sandbox_set_lifecycle_policy` | 设置持久化生命周期策略。 |
| `sandbox_exec` | 仅在 Guest 内执行 executable + argv，限制超时、输出和并发。 |
| `sandbox_exec_start` | 仅在 Guest 内执行 executable + argv，限制超时、输出和并发。 |
| `sandbox_exec_get` | 读取已登记执行结果。 |
| `sandbox_exec_cancel` | 请求取消 Guest 执行；返回实际取消状态。 |
| `sandbox_process_list` | 列出 Guest 进程。 |
| `sandbox_process_kill` | 向 Guest 进程组发送受控信号。 |
| `sandbox_pty_open` | 建立 Guest PTY，不是 Host shell。 |
| `sandbox_pty_write` | 写入 PTY 字节序列；输入可能触发任意 Guest 命令。 |
| `sandbox_pty_resize` | 修改 PTY 尺寸。 |
| `sandbox_pty_close` | 关闭授权 PTY 会话及其执行资源。 |
| `sandbox_list_files` | 列举授权工作区目录。 |
| `sandbox_read_file` | 读取限量文件内容并返回内容hash。 |
| `sandbox_write_file` | 条件写入 Guest 工作区文件。 |
| `sandbox_upload_file` | 将已授权上传产物写入 Guest；大文件不经 MCP 内联。 |
| `sandbox_download_file` | 导出 Guest 文件到短期私有产物。 |
| `sandbox_mkdir` | 创建工作区目录。 |
| `sandbox_delete_file` | 删除限定工作区中的文件/目录。 |
| `sandbox_watch_directory` | 查询工作区目录变更游标；不无限阻塞。 |
| `sandbox_snapshot_create` | 编排一致性磁盘 checkpoint 和 VM 状态快照。 |
| `sandbox_snapshot_list` | 列出授权 VM 快照。 |
| `sandbox_snapshot_restore` | 恢复已校验的 VM/磁盘联合快照。 |
| `sandbox_fork` | 克隆独立磁盘和执行身份的新 Sandbox。 |
| `sandbox_network_get` | 读取 Sandbox 网络策略应用状态。 |
| `sandbox_network_policy_set` | 应用经授权网络策略。 |
| `sandbox_port_expose` | 创建默认私有鉴权预览入口。 |
| `sandbox_port_list` | 列举受控预览端口。 |
| `sandbox_port_revoke` | 撤销预览入口。 |
| `sandbox_metrics_get` | 读取带采样来源和时间的真实指标。 |
| `sandbox_logs_get` | 读取已脱敏日志。 |
| `sandbox_events_list` | 读取生命周期事件。 |
| `sandbox_operation_get` | 读取异步 Sandbox operation。 |
| `sandbox_health_check` | 检查执行环境就绪和 Guest Agent 健康。 |
| `sandbox_hibernate` | 休眠/唤醒工作流；休眠包含保存磁盘+VM状态并退出VMM释放内存。 |
| `sandbox_unhibernate` | 休眠/唤醒工作流；休眠包含保存磁盘+VM状态并退出VMM释放内存。 |

### volume

| 工具 | 要求 |
| --- | --- |
| `volume_create` | 创建持久卷。 |
| `volume_list` | 列出授权持久卷。 |
| `volume_attach` | 在支持的状态下编排卷连接；不伪造热插拔。 |
| `volume_detach` | 在支持的状态下编排卷连接；不伪造热插拔。 |
| `volume_delete` | 删除未挂载持久卷，独立高风险授权。 |

### project

| 工具 | 要求 |
| --- | --- |
| `project_create` | 创建长期项目，可为Git、本地目录、归档、产物、空项目或只含测试目标。 |
| `project_import` | 导入 Git 或已经上传的本地项目。 |
| `project_list` | 列出有访问权限的项目。 |
| `project_get` | 读取长期项目状态。 |
| `project_resolve` | 只读匹配项目，不隐式绑定、导入或同步。 |
| `project_archive` | 项目archive，不因 Sandbox 删除自动触发。 |
| `project_delete` | 项目delete，不因 Sandbox 删除自动触发。 |
| `project_index_build` | 构建指定revision/checkpoint的代码、依赖和文档索引。 |
| `project_knowledge_search` | 在已授权版本范围检索并返回来源和freshness。 |
| `project_knowledge_get` | 读取有来源/版本的索引条目。 |
| `project_index_delete` | 删除授权索引；不删除项目源文件。 |
| `project_environment_bind` | 按项目scope/task/role/target保存环境绑定。 |
| `project_environment_unbind` | 解除指定绑定并保留历史。 |
| `project_environment_list` | 查询项目多环境绑定及集合版本。 |
| `project_environment_history` | 读取服务端生成的期望/实测环境与结果历史。 |
| `project_identity_bind` | 验证并绑定稳定项目身份，不以URL或名称自授访问权。 |

### repository

| 工具 | 要求 |
| --- | --- |
| `repository_probe` | 分别检查平台仓库登记与授权远端可访问性。 |
| `repository_sync_plan` | 生成不覆盖现有工作区的差量同步计划。 |
| `repository_sync_apply` | 按校验后的计划和代数原子提交上传变更。 |
| `repository_push` | 向授权Git远端推送指定ref，不由保存动作自动触发。 |

### session

| 工具 | 要求 |
| --- | --- |
| `session_open` | 一次编排项目/身份、会话绑定、增量同步、任务环境解析、独立工作区和Runtime实检就绪。 |
| `session_get` | 读取业务会话，不是MCP连接。 |
| `session_list` | 列出授权业务会话。 |
| `session_bind_project` | 更新业务会话的项目绑定并记录依据。 |
| `session_unbind_project` | 更新业务会话的项目绑定并记录依据。 |

### workspace

| 工具 | 要求 |
| --- | --- |
| `workspace_prepare` | 恢复指定工作区或从不可变基线生成独立工作副本。 |
| `workspace_get` | 读取工作区及保存状态。 |
| `workspace_list` | 列出授权工作区。 |
| `workspace_attach` | 绑定/解绑隔离工作区，遵守块设备能力和单写者lease。 |
| `workspace_detach` | 绑定/解绑隔离工作区，遵守块设备能力和单写者lease。 |
| `workspace_status` | 读取dirty、保存、绑定和租约状态。 |
| `workspace_diff` | 比较工作区与显式基线，保留未提交修改。 |
| `workspace_checkpoint` | 保存文件状态含允许的未提交变化；不是Git commit。 |
| `workspace_restore` | 从代码checkpoint恢复独立工作副本，覆盖需授权。 |
| `workspace_export` | 导出代码或补丁到鉴权产物。 |
| `workspace_commit` | 在工作区创建Git commit，不自动推送。 |
| `workspace_merge_plan` | 生成可审阅的三方合并计划。 |
| `workspace_merge_apply` | 应用已检查代数和冲突的合并计划。 |

### agent

| 工具 | 要求 |
| --- | --- |
| `agent_task_create` | 创建持久化Agent任务及独立工作副本；与平台operation分开。 |
| `agent_task_get` | 读取Agent任务状态与产物。 |
| `agent_task_list` | 列出授权Agent任务。 |
| `agent_task_cancel` | 请求取消任务，保留代码检查点。 |
| `agent_run_get` | 读取一个Agent尝试及其独立工作区。 |

### operation

| 工具 | 要求 |
| --- | --- |
| `operation_get` | 读取平台后台任务的持久化状态。 |
| `operation_cancel` | 请求取消可取消operation，不假设已回滚。 |

### debug

| 工具 | 要求 |
| --- | --- |
| `debug_session_start` | 在Guest内启动Go/Delve或Python/debugpy会话，通过平台代理DAP。 |
| `debug_session_get` | 读取受控调试状态、栈和变量；限制输出。 |
| `debug_session_action` | 执行continue/pause/step或设置断点，不暴露通用任意Host DAP。 |
| `debug_session_stop` | 停止Guest调试会话并回收adapter，不隐式删除工作区。 |

### image

| 工具 | 要求 |
| --- | --- |
| `image_catalog_list` | 列出授权且可见的镜像目录及固定模板修订。 |
| `image_catalog_get` | 读取镜像版本、固定产物和真实工具探测结果。 |
| `image_catalog_register` | 登记固定产物；只提交声明，服务端验证前不得标记verified或ready。 |
| `image_catalog_set_status` | 改变目录可选状态；enabled不等于验证成功。 |
| `image_build_start` | 在隔离构建器执行已固化recipe，探测工具后生成新模板修订。 |
| `image_build_get` | 读取真实镜像构建和工具验证进度。 |

### runtime

| 工具 | 要求 |
| --- | --- |
| `runtime_provider_list` | 列出授权Runtime实例及实测能力；不返回管理凭证。 |
| `runtime_provider_get` | 读取单Runtime实例的版本、能力来源和健康状态。 |

### environment

| 工具 | 要求 |
| --- | --- |
| `environment_profile_create` | 创建可复用环境Profile及不可变首个修订。 |
| `environment_profile_get` | 读取Profile当前或指定历史修订。 |
| `environment_profile_list` | 分页列出有权限的环境Profile。 |
| `environment_profile_update` | CAS创建Profile新修订；历史修订与锁定plan不变。 |
| `environment_profile_archive` | 归档Profile，保留已有修订、运行证据与历史绑定。 |
| `environment_analyze` | 分析固定代码/测试套件清单，保存可追溯环境需求。 |
| `environment_resolve` | 解析任务环境并保存不可变执行plan，不启动Sandbox。 |
| `environment_plan_get` | 读取不可变ResolvedEnvironmentPlan；不会重新匹配或改写。 |

### test

| 工具 | 要求 |
| --- | --- |
| `test_target_create` | 创建项目拥有的测试目标；URL不是项目身份。 |
| `test_target_get` | 读取授权测试目标，凭证只显示引用。 |
| `test_target_list` | 分页列出项目测试目标。 |
| `test_target_update` | CAS更新目标配置，旧run保留其固定目标版本与hash。 |
| `test_target_archive` | 归档目标并拒绝未授权的新运行，不删除历史产物。 |
| `test_plan_create` | 创建版本化测试矩阵及多角色环境拓扑。 |
| `test_plan_get` | 读取指定测试计划修订。 |
| `test_plan_list` | 列出项目测试计划。 |
| `test_plan_update` | CAS创建新TestPlan修订，不改变历史矩阵与run。 |
| `test_plan_archive` | 归档测试计划且保留修订、run与证据。 |
| `test_matrix_preview` | 展开矩阵、逐角色解析环境并保存有期限的能力预检结果。 |
| `test_run_start` | 锁定已预检矩阵，启动真实TestRun与隔离子job。 |
| `test_run_get` | 读取测试父run、子job、固定环境与产物引用。 |
| `test_run_list` | 分页列出项目真实运行记录。 |
| `test_run_cancel` | 幂等请求取消run与子job，按执行器实际状态收敛。 |
| `test_artifact_list` | 读取有授权的测试产物索引与私有资源URI。 |

所有工具的成功定义是对应业务完成或明确 accepted；输出必须来自真实执行/查询，不生成虚构运行结果。新接口参数、模式互斥、版本锁、绑定冲突、矩阵覆盖和 Provider 能力边界同正文要求。
