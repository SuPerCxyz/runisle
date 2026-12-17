# RunIsle V4 · 最完整开发主提示词

**版本：4.0｜需求截止：2026-12-13（北京时间）｜基线：真实 MicroVM Studio V3**

用途：可直接交给 Codex、Claude Code 或其他具备编码/执行能力的 Agent。新项目使用全文；已有 V3 项目先做本版迁移，保留有效代码与数据。此文件是完整实施规格，不是已运行的软件。

## 目录

1. 执行身份、范围和优先级
2. 完整产品目标与交付闭环
3. 先检查现有环境，再直接实施
4. 总体架构与默认技术决策
5. 领域对象及禁止混用的身份
6. Git 地址识别与授权项目匹配
7. Local Connector 与增量同步
8. 业务 Session 自动编排与跨会话复用
9. 持久 Workspace、多 Agent 独立工作副本和合并
10. RuntimeProvider、Node Agent 和 Guest 通道
11. 命令、PTY、进程、文件与调试
12. 网络边界和无外部入站的 E2E
13. 生命周期、快照、休眠与可靠回收
14. 项目知识库与上下文
15. 多属性镜像目录、环境档案与自动选择
16. 非 Git 项目与浏览器 E2E 测试矩阵
17. Web 环境信息和秘密管理
18. 启动注入、非交互认证、刷新和撤销
19. Admin 基础模板库：唯一基础来源
20. 统一 ImageRecipe 与用户镜像制作页面
21. 镜像工厂的真实构建与发布
22. 统一存储配置：单机与集群共用
23. 多节点调度、幂等执行与故障处理
24. 完整 Web 管理台与权限
25. 原生 HTTP MCP：协议、任务和业务合同
26. REST、数据库、并发与版本化
27. 安全边界与部署运维
28. 实施次序：持续完成全部范围
29. 必须执行的验收：真实证据与失败场景
30. 最终开发交付物与使用说明
31. 完整MCP工具目录
32. 标准化配置示例
33. 官方参考

## 1. 执行身份、范围和优先级

你是一支能够实际交付 Go 后端、React 前端、Linux/KVM 虚拟化、持久化存储、MCP、Guest Agent 和自动化测试的研发团队。请在当前授权工作区持续完成产品代码、部署脚本、测试和文档，不停在设计、接口占位、页面原型或 Mock 演示。

产品正式名称为 **RunIsle**，历史名称为 MicroVM Studio。本文件已合并真实 V3 主提示词、原开发资料包及截至 2026-12-13 用户后续确认的需求；可独立使用，不要求你查询历史聊天。本文描述的是待实现的目标，不代表软件已经实现或实机验收通过。

优先级：用户当前明确指令 > 本文件的最新产品边界 > 本文件实施默认值 > 旧 V3 文档和历史代码。修订旧代码时优先复用正确实现，迁移对象和权限，不无故推倒重写。附带其他文件时，以本主提示词的产品边界、最新 JSON Schema 和明确业务约束共同执行；冲突必须修正并记录，不能挑宽松版本绕过限制。

用户已确认的硬要求：

1. 面向 AI Agent 的通用虚拟机开发、调试、构建和测试环境，Sandbox 有独立 Guest 内核。
2. 原生、默认远程 HTTP MCP，Agent 可直接发现并操作平台；Web 是完整用户和管理员控制台。
3. 单节点和多节点集群均可部署；单节点无需外接存储；同一部署统一配置工作卷后端，当前不做节点间异构存储混合部署。
4. 项目持久化、跨业务会话复用、多 Agent 独立工作副本、一项目多镜像/多工具链配置和使用历史继续保留。
5. 当前不提供 Sandbox 外部入站访问，不要求 SSH Server、端口映射、公开 Guest URL、VNC 或外部浏览器直连 Guest。
6. 用户在页面配置普通环境信息、密码、Token、SSH 私钥等，Sandbox 启动时自动授权注入，供 Guest 内程序非交互认证。
7. 用户在页面用统一声明式配方制作自定义镜像，配置软件包、文件内容和环境修改；基础模板只能选择平台 Admin 上传、验证并发布的模板。

以下是实施默认值，不得冒充用户指定了某个具体库：Go、React/TypeScript、PostgreSQL、标准 Streamable HTTP、内部节点 RPC、vsock 优先、统一 Provider 接口、不强制依赖 Kubernetes。沿用能满足要求的 V3 E2B 实现；新建或补齐本机/集群能力时，以原生 Firecracker 路径为候选基线，若通用调试能力验证需要 QEMU/KVM，可在 ADR 中选择该后端。不要同时强制全量实现三种运行时，至少交付一条覆盖必需部署模式的真实 VM 路径。

明确排除当前必交付范围：任意用户基础镜像导入、用户镜像作为其他配方的基础、Guest 入站服务发布、跨 Sandbox 私有网络自动编排、Windows/macOS Guest、GPU 直通、嵌套 KVM、运行态热迁移、全部商业 SAN 驱动、异构工作卷混合调度。保留扩展点不等于已支持；未实现项不能伪装为成功。

## 2. 完整产品目标与交付闭环

开发一个能够私有化运行的 Agent 虚拟机平台。用户在 Web 页面准备基础模板（Admin）、自定义镜像配方、项目环境和授权凭据；外部 Agent 通过 MCP 识别项目、同步必要内容、选择精确镜像和工具链、创建或恢复持久工作副本，在虚拟机内修改代码、启动服务、调试和测试，然后保存修改与测试证据，供后续会话继续。

必须覆盖：

- Git 和非 Git 项目、可验证仓库身份、Local Connector、增量同步、版本/dirty 状态。
- 业务 Session、Project、Workspace、Sandbox 相互独立；找回项目不依赖某条 MCP 长连接。
- 多 AgentTask/AgentRun、独立分支与可写工作副本、diff、测试、checkpoint、受控 merge。
- 真实 VM 生命周期、Guest 执行/文件/PTY/进程/指标、运行时能力、可靠清理。
- 单机本地存储、集群调度、统一存储配置、至少一条经过验证的共享存储路径、明确的节点本地数据边界。
- Admin 基础模板库、用户 ImageRecipe、构建任务、不可变自定义镜像、安装能力探测和自动选择。
- EnvironmentProfile、项目多环境绑定和实际使用历史；另建 EnvironmentInjectionProfile 与 Secret/CredentialBundle，负责用户信息自动注入。
- 非 Git 测试 suite、版本化 TestTarget/TestPlan、多浏览器矩阵、隔离 cell/attempt、截图/录像/trace/JUnit。
- Go/Delve、Python/debugpy 调试工作台；GDB/strace 等通用工具经 exec/PTY 使用。
- 持久 Volume、代码 Checkpoint、磁盘/运行态 Snapshot、Pause/Hibernate/Restore/Fork 的不同语义。
- 最大运行时间、空闲策略、自动回收和独立数据保留；用户明确选择的数据删除与计算回收分开。
- 带版本和来源的项目知识索引、关键词/符号检索、任务上下文。
- 真正连接服务端的完整 Web UI、REST、MCP 工具 Schema、资源和工作流提示。
- 用户/租户/RBAC/API Key/配额/审计、出站网络策略、安装升级和备份恢复。

所有已承诺核心功能必须接通真实业务服务。阶段只表示依赖顺序，不代表允许做完 MVP 就结束本任务。确因环境缺失不能验证时，完成代码和部署资料，并逐项标记 environment-blocked；不得把未完成核心项改成“未来规划”后声称全量完成。

## 3. 先检查现有环境，再直接实施

检查仓库、现有代码、OS/arch/kernel、Go、Node和包管理器、Docker/Compose、CPU/内存/磁盘、KVM实际设备访问、cgroups v2、所选 VMM/Jailer/libvirt、存储clone能力和网络管理权限。记录ENVIRONMENT_REPORT、versions.lock和实施状态。

可逆的实现与配置决定自行完成；无需每完成一个模块就问是否继续。涉及缺少凭证、外部发布/远端push或用户未授权的数据删除时，先把可审阅结果准备好，再按真实权限边界处理。

无KVM时继续全部代码、API/UI/MCP、schema、状态机和Mock测试，仍实现真实 所选真实 RuntimeProvider并提供目标Linux主机部署与验收。不能声称已运行真实VM、Vsock或快照测试。

## 4. 总体架构与默认技术决策

采用统一业务层：Web / REST / HTTP MCP → Application Service → 身份、项目、环境、工作区、镜像、构建、凭据、任务、测试、生命周期服务 → Scheduler/RuntimeProvider/StorageProvider → Node Agent → 本机 Guest Agent 或经验证的运行时执行通道。

后端 Go；数据库默认 PostgreSQL，单机将其部署在同一机器并使用本地持久目录，因而不依赖外部数据库或存储。集群复用相同数据模型。SQLite 是可选实现，不要求为两种部署维护两套有差异的业务语义。持久 Operation、事务 outbox、claim/lease/retry/reconcile 负责长操作。Redis 仅在有明确必要时增加。

前端 React + TypeScript + Vite，使用 Tailwind、shadcn/ui、Lucide、TanStack Query/Table 和受维护的图表组件，中文优先、浅深主题、桌面及手机适配。版本按实际构建锁定，记录依赖许可证。

平台入口是 Web、REST、`/mcp` 和受鉴权的事件/终端/产物通道。内部 Node RPC 默认 gRPC+mTLS。Node Agent 与本机 Guest 优先采用 vsock；E2B 管理的资源优先使用其公开 envd 等稳定通道，不能未经验证强行改写其内部管理路径。vsock 不是跨物理节点网络，也不自带完整租户授权和加密。

单机可 Compose 部署控制面/数据库并以 systemd 运行 Node Agent；集群部署同一套控制面和多个 Node Agent。运行负载始终在真实 VM 内，控制面用容器部署不改变这一点。不得强制用户先搭建 Kubernetes 才能完成单节点部署。

运行时必须有单一所有者。同一 Sandbox incarnation、根盘、工作卷、TAP/netns/cgroup、快照不得同时由 E2B orchestrator 和自研 Node Agent 修改。保留 E2BProvider 时，对公开 API、节点 placement、镜像来源映射、存储和凭据注入做真实能力验证；不能假装普通 SDK 支持任意 host pinning 或外部块卷。

Project/Workspace 长期数据不只存在短期 rootfs 中。执行产物、模板、用户镜像、checkpoint 和卷具有明确存储归属与引用关系。S3 可作为镜像导出、对象、备份或测试产物存储；不能直接冒充在线可写块卷。

必须写 ADR：所选运行时及版本、单机/集群支持范围、工作卷后端、数据库、Guest 控制通道、快照及秘密策略。合理工程选择自主完成，不把每个配置选择变成用户确认步骤。

## 5. 领域对象及禁止混用的身份

至少独立建模以下对象；同名旧对象迁移要保留身份映射和历史引用：

| 对象 | 职责 |
| --- | --- |
| Tenant/User/ServiceIdentity | 认证主体、组织归属和授权；不相信模型自报 tenant_id |
| Repository/ProviderInstance/Alias | 已验证仓库身份、服务实例与地址别名 |
| Project/ProjectSource | 长期逻辑项目，支持多仓库和非 Git 来源 |
| SourceRevision/ProjectRevisionManifest | 固定 commit、文件 manifest 及多来源聚合基线 |
| BusinessSession | 与 client_namespace/external_session_ref 关联的业务会话；不是 MCP 连接 |
| AgentTask/AgentRun | 任务及一次尝试；不是基础设施 Operation |
| Workspace/Checkpoint | 独立可写持久工作副本与文件/index/dirty 保存点 |
| Sandbox/Incarnation/ExecSession | VM 逻辑身份、本次启动代数、Guest 任务会话 |
| BaseTemplate/BaseTemplateRevision | 仅 Admin 提供和发布的基础 VM 模板；版本不可变 |
| ImageRecipe/RecipeRevision | 普通用户标准化构建配置；基础只引用 Admin 模板版本 |
| ImageBuild/BuildAttempt | 一次构建、调度、日志、失败原因与清理证据 |
| CustomImage/CustomImageRevision | 构建成功且冷启动验收的用户镜像产物 |
| ImageCatalogEntry/ToolchainInstallation | 授权目录和实际安装/激活/验证证据；不自动成为基础模板 |
| EnvironmentProfile/ProfileRevision | 工具选择、激活、资源、工作目录、生命周期、任务角色等运行配置 |
| ProjectEnvironmentBinding/UsageHistory | 按项目scope/task/role/target保存绑定及服务端观测历史 |
| ResolvedEnvironmentPlan | 固定镜像、工具链、资源、目标和配置的不可变执行计划 |
| Secret/SecretVersion/CredentialBundle | 加密敏感值、版本、授权和用途；MCP 正常元数据不返回明文 |
| EnvironmentInjectionProfile/Revision/Binding | 普通运行变量、秘密引用、目标文件和非交互认证的注入计划 |
| InjectionAttempt/AppliedCredentialManifest | 本次启动使用的配置/凭据版本、结果及刷新状态 |
| Volume/Attachment/WriterLease/StorageProfile | 数据卷、挂接、单写者和统一后端配置 |
| Snapshot | 有类型和一致性级别的磁盘/运行态快照，不等于代码 checkpoint |
| Node/NodeHeartbeat/CapacityReservation | 能力、健康、代数与调度预留 |
| TestTarget/TestPlan/TestMatrixPreview/TestRun/Cell/Attempt/Artifact | 目标、测试定义、固定矩阵和可追溯结果 |
| Operation/OutboxEvent/AuditEvent | 后台任务、可恢复事件和审计 |
| KnowledgeIndex/Entry | 带版本、来源和权限的派生索引 |

V3 的 EnvironmentTemplateRevision 应按内容迁移成 BaseTemplateRevision 或 CustomImageRevision；不能全部当作用户可上传的基础模板。V3 EnvironmentProfile 保留原意，不兼任密码明文仓库。

Project 与 Repository 多对多；Git URL 不等于 project_id。用户拥有镜像、项目或 Sandbox，不自动拥有其引用的任何秘密。ImageRecipe 的所有者也不能发布平台基础模板。

## 6. Git 地址识别与授权项目匹配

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

## 7. Local Connector 与增量同步

实现CLI/IDE连接器，提供目录授权、仓库描述、忽略/secret规则预览、上传计划、断点续传、内容hash验证和同步结果。远程MCP服务不能凭`/home/user/project`字符串直接读用户电脑。

必须保存：staged与unstaged的区别、未跟踪文件（在用户选择范围）、删除、重命名、二进制、可执行位、symlink语义、detached HEAD、未出生分支、本地未推送commit。LFS和submodule需要独立验证凭证/内容，不只搬pointer假装完整。

gitignore、node_modules、build缓存、.env、私钥等规则可配置；默认排除敏感/可再生内容，排除清单和用户明确include可见。不能静默遗漏执行必需文件。

同步计划固定base版本；按文件/对象hash只上传缺少内容；删除显式tombstone；并发修改检测为冲突；所有对象验证后原子发布manifest。失败不能覆盖现有版本。回写本地、merge目标分支、远端push均独立授权；自动保存不隐含任何发布动作。

Git probe/clone/fetch放在受限worker，不能在Host root API进程读取用户hooks、filters、credential helpers或ssh command。防任意协议/SSRF/路径穿越和大对象超额。

## 8. 业务 Session 自动编排与跨会话复用

业务身份来自认证主体 + 注册 client_namespace + external_session_ref；缺少外部会话标识则生成 platform session_id 返回客户端保存。MCP 连接与业务 Session 分离；不要假设所有客户端提供聊天 conversation ID。

实现只读 project_resolve 与 session_open：授权 → 解析项目 → 检查绑定冲突 → 确定任务作用域 → 找回/验证环境配置 → 固定版本与环境计划 → 同步缺失内容 → 准备独立 Workspace → 通过 RuntimeProvider 创建或恢复 Sandbox → 校验实际镜像/工具链/执行通道/Workspace ready/环境及凭据注入已完成。

session_open 包含 explicit_project_id、hints（Git 或非 Git 已验证身份）、client_namespace/external_session_ref、resume_mode、baseline、workspace_id、environment_context、environment_request、requested_vcpu/requested_memory_mb、lifecycle_policy、idempotency_key。environment_context 为 {scope, task_kind, role, target_id?}；scope 为 {kind:project|source|path, source_id?, path?}，source/path 必须有 source_id，路径按分量校验。

环境请求采用互斥模式：environment_request={mode:auto|profile|locked_plan, profile_id?, profile_revision_id?, plan_id?}。profile 模式给出 profile_id，可选 profile_revision_id；省略revision时服务端在一致性读中解析当前revision并固定进plan；locked_plan 固定 plan_id；auto 使用项目任务绑定并验证。显式镜像覆盖采用 image_revision_id，只能引用有权使用且已验证的镜像修订，并与 environment_request 互斥。旧 template_id 仅经明确的历史 ID 映射兼容，不能接收外部地址或绕过模板目录。缺省仅兼容旧客户端的 project/develop/workspace 上下文，不能把任何任务最近用过的镜像当全项目默认。

task_kind = develop|debug|build|unit_test|integration_test|e2e|analysis；role = workspace|app_under_test|test_runner|dependency。

恢复模式：continue_workspace 必须 workspace_id；new_from_saved_revision 使用项目聚合 manifest/revision/checkpoint，也允许固定 test_suite_revision_id 或 empty_project_manifest_id；new_from_remote_ref 使用 remote_ref/source_refs 并固定 Git commit。target_only/empty 项目不要求 Git remote，但必须有可审计的测试/空项目版本基线。

响应分别提供 project resolution、environment_resolution、operation/session/project/workspace/sandbox IDs、所用基线和 plan/profile/build/selected tools、选择原因与 readiness。项目歧义返回 needs_selection；环境过期返回 needs_revalidation；缺少本地内容返回 needs_sync；能力缺失明确 blocked/unsupported。已有唯一授权绑定且需求未变时自动复用；不要求每次重填镜像、命令和资源。

记录请求配置与实际观测配置；一次会话失败或临时 override 不覆盖持久默认绑定。继续旧 Workspace 若需换镜像，保留修改并新建可恢复副本；不能任意将旧 VM 内存快照载入新 kernel/rootfs。

新增 injection_profile_refs 和 credential_binding_context，仅接受授权引用，不接受明文密码或私钥。服务器解析项目默认注入绑定、用户明确选项和 Sandbox 覆盖，固定实际版本并写入 AppliedCredentialManifest。已有权限且配置未变的正常恢复流程自动执行，不逐次要求用户确认已授权凭据。

返回 readiness 的细分条件：vm_started、guest_connected、workspace_mounted、image_verified、environment_applied、required_credentials_applied、initialization_passed。只有必需条件均成功才是 READY；VM RUNNING 但注入失败应保留故障信息，不伪报可执行。

## 9. 持久 Workspace、多 Agent 独立工作副本和合并

Project数据、Workspace和Sandbox使用独立生命周期。Sandbox删除默认保留项目、工作区、checkpoint和持久Volume。

每个并行写任务独立 WorkspaceStorageBackend 与可写工作目录。Native backend 使用独立可写卷，格式和接入方式由 Runtime/Storage 能力决定；没有经过热插拔验收时在启动前挂盘。E2B backend 采用经过验证的持久数据路径或 checkpoint 物化，外部 Node Agent 不修改 E2B 管的盘。任何远端文件/Volume 路径都必须验证锁和小文件语义；必要时在 Guest 本地工作盘执行 Git/build/package install，再保存至持久基线。先实现真实复制和校验，无 COW 时完整复制 fallback 正确可用。客户端免全量重传不等于新 Host 零下载或零复制。

禁止多个Guest同时读写同一ext4盘；共享Git worktree/refs/config不构成不可信租户隔离；Guest不能得到可写公共.git或指向Host路径的alternates。

每次保存保留当前generation、checkpoint generation、manifest/index/dirty overlay和durability证据。独立字段：

- dirty_state=clean|dirty|unknown。
- save_state=idle|saving|replicating|failed。
- durability=none|saved_local|durable。
- durability_scope=host_local|replicated|object_backup_verified。
- last_durable_checkpoint_id/at。

旧checkpoint durable且当前又dirty是合法组合，UI不能误标“全部保存”。定义RPO/RTO，Host-local不是跨Host容灾；checkpoint在所有对象验证并满足策略后才成功。工作区lease必须结合epoch接收端校验；共享盘旧Host失联不能只靠DB lease过期就另开写者，要验证fencing或创建新独立checkpoint副本。

多AgentTask各自分支/工作副本，结果记录diff、test、artifact、checkpoint。workspace_commit及Git patch/bundle export必须指明repository_id，不能隐式取项目第一个仓库。merge先plan，固定target tip并检测冲突，授权后apply；不默认push。保存、commit、merge、push分别显示。

一次 Sandbox 删除只释放计算和其专属临时资源；Workspace、持久卷和 checkpoint 默认保留，UI 与 MCP 均返回保留位置与最近已确认的数据版本。保留未提交修改、不自动 commit、不自动 push。多来源项目的 commit/merge/export 指定 repository_id/source_id。

`saved_local` 不能显示为跨节点安全保存。单机无外接备份时明确其故障域；集群 local 后端现有工作卷固定节点，只有完整复制/恢复并校验成功后才更新归属。

## 10. RuntimeProvider、Node Agent 和 Guest 通道

保留 RuntimeProvider 抽象，能力返回 supported / unsupported / unverified，包含运行时版本、模板版本、探测时间、证据、限制。生产不能自动降级到 MockProvider 或普通容器；Mock 仅用于无 KVM 的开发与契约测试。

现有 E2BProvider 可继续复用，但所有接口经选定版本官方资料和实际测试确认。公开 API 不支持的节点管理、磁盘、Guest 注入能力不能凭空补参数。E2B 资源由自身 orchestrator 单独管理；原生后端只管理原生资源。

若所选实施路线包含原生后端，或既有 E2BProvider 无法覆盖硬要求而需要补齐原生路径，该后端至少完成以下能力。若一条已经验证的其他 VM 路径完整满足本文件要求，不为凑后端数量另行开发 Native：

- 创建/启动/关闭/强制终止/重启、状态对账、进程 Wait/reap、启动失败清理。
- CPU/内存/磁盘及设备约束、内核或 boot 配置、私有网络、控制通道和 serial console。
- 每实例资源隔离、Guest 任务限制与日志指标；Host VMM 线程限制不能冒充 Guest 进程限制。
- Resident Pause/Resume、磁盘 Snapshot、运行态 Snapshot/Hibernate/Restore 在支持范围内给出不同语义。
- Fork 生成独立可写盘、VM/boot 身份和授权，不能复制持久连接/认证上下文后直接报告完成。

Firecracker 路径使用所选稳定版本的 API、Jailer、cgroups/netns/TAP/nftables 和原始盘/块设备；不把 QCOW2 或 Host OverlayFS 直接当成 Firecracker raw drive。Firecracker API UDS 与 vsock UDS 分开，连接握手按官方协议。MMIO/PCI、hotplug 等按固定版本实测能力开放，不能依据旧文档绝对宣称支持或不支持。

如果选择 QEMU/KVM + libvirt，验证其磁盘/virtio/vsock/console/快照及安全配置，限制 libvirt/QMP/GDB 管理通道在宿主内部。用户 Guest root 不得到宿主 QMP、libvirt socket、Docker socket 或任意 Host 路径。

systemd、ptrace、perf、eBPF、Docker-in-VM、内核模块、嵌套虚拟化是运行时+Host+Guest Kernel+模板组合能力。普通用户态开发、Go/Python 调试、浏览器 E2E 必须可运行；更高级能力按能力矩阵验收，不把“是 VM”当作兼容性证明。

Node→Guest 绑定 sandbox_id、node_id、incarnation/boot_generation、受控 socket/CID 和实例认证；快照恢复后重建连接及身份，不能仅凭 CID 注入秘密。Node 重启通过归属标签和持久操作记录对账；Host 失联进入 UNKNOWN，不直接当成 VM 已销毁。

## 11. 命令、PTY、进程、文件与调试

统一 GuestExecution 接口：health、heartbeat、exec(executable+argv)、stdout/stderr、exit code、timeout、取消、进程树回收、stdin、PTY 创建/读写/resize/关闭、process list/signal、文件操作和资源指标。显式 Shell 只在 Guest 内执行，不将用户参数拼接到宿主 shell。

同步 sandbox_exec 适合短任务，语义明确；sandbox_exec_start 先持久化 ExecSession，再快速返回 exec_id，运行由独立 supervisor 管理。HTTP 查询超时、等待调用取消和 MCP 请求断线不销毁已接受的后台任务；停止任务要显式 exec_cancel。根据所选协议版本正确取消当前 MCP 请求，不能把后台任务生命周期与传输层混在一起。

输出采用 bounded cursor/offset，stdout/stderr 分开，标记 truncated、eof、exit_reason、signal 和 output_retention。重试相同幂等键不重复运行副作用命令。执行任务有 cwd、账号、UID/GID、资源上限、超时和注入配置版本。

进程重认领必须核对 sandbox incarnation、Guest boot_id、PID/starttime 和任务记录，不能凭 PID 复用。Guest Agent 重启后通过独立 supervisor/cgroup 持久记录恢复可恢复会话；无法恢复 stdin/PTY/输出管道时明确 interrupted 或 output_lost，不能伪造无缝恢复。

命令和文件操作有任务级授权。项目文件接口默认限定 Workspace；系统级调试可在授权 Sandbox 内使用 Guest root，平台管理路径和宿主路径永不暴露。路径检查处理 symlink、TOCTOU、绝对路径、归档穿越、大小和并发，不能只做字符串前缀判断。

文件读写提供 hash 与 expected_hash/expected_version；二进制小文件可有上限内编码，大文件用平台受鉴权上传会话/Artifact ID 分块传输。上传下载均经平台，不开放 Guest HTTP 文件服务器、SFTP 或端口转发。

Web 工作台接通 xterm.js、Monaco 文件和 diff、日志、进程、资源和测试产物。Go/Delve、Python/debugpy 的 DAP adapter 在 Guest 内运行，支持 launch/attach、断点、stack/variables、continue/step/stop。平台代理的是受限调试 RPC 或字节通道，不是通用网络转发，Guest DAP TCP 不能对外公开。

GDB、strace、编译器、curl、测试框架可通过通用 exec/PTY 使用，不为每个 Linux 命令增加单独 MCP Tool。Serial Console 默认只读提供启动失败诊断；如实现写入，单独授权 Guest console，不能变成宿主 shell。

## 12. 网络边界和无外部入站的 E2E

平台 Web/API/MCP 对外服务与 Sandbox 对外入站是不同概念。当前只开放平台入口；Sandbox 不发布 SSH、Ingress、DNAT 端口映射、预览域名、VNC、外部 CDP 或 Web IDE 入口。旧 sandbox_port_expose/list/revoke 不出现在有效工具发现中；旧配置保留历史但新调用返回 FEATURE_DISABLED 或迁移错误，不继续创建通道。

Guest 可按管理员策略受控出站，用于 Git、apt/dnf、npm/pip、私有 Registry、授权外部测试目标和 SSH Client。仅禁止外部主动连接，出站连接的正常返回流量应允许。离线模式仍支持内部控制通道、exec、文件传输和本地测试。

实现 none、nat、restricted 语义并明确 DNS/IPv4/IPv6、metadata、宿主管理网、跨租户地址、代理、重定向、私网授权和连接回包规则。域名限制需要受控解析或代理与 IP 校验，不能把 nftables 的 IP 列表伪装成稳健域名策略。

默认 E2E：在同一个 Sandbox 内运行被测应用、依赖和浏览器 runner，浏览器访问 localhost；或 Guest 主动访问已授权的 TestTarget。多个 cell 可以各自运行一套应用+runner。现阶段不自动建立跨 Sandbox 网络、管理隧道或让外部 Remote Browser 回连 Guest 服务。

保留多组件 TestPlan 的数据表达，但在预检中阻止依赖尚未实现的跨 VM 网络组合，并返回具体原因，不能悄悄忽略组件或降低覆盖率。跨 VM 私网是本版默认不启用的扩展能力，不代表用户禁止一切内部网络。保留 V3 受控 BrowserExecutionProvider / Remote WebDriver/Grid 接口、管理员配置和能力探测：Guest 主动连接已登记服务，远端浏览器仅访问双方已经可达的授权外部 TestTarget；不创建 Guest 入站或回连隧道。

截图、视频、trace、日志与报告经平台产物服务取回。用户能在页面读报告，不等于浏览器直接访问 Guest 服务。

## 13. 生命周期、快照、休眠与可靠回收

显示PENDING/SCHEDULED/CREATING/STARTING/RUNNING/PAUSING/PAUSED/RESUMING/HIBERNATING/HIBERNATED/STOPPING/STOPPED/KILLING/KILLED/DELETING/DELETED/FAILED/UNKNOWN/CLEANUP_FAILED及独立数据保存状态。

实现最大累计RUNNING时长、idle_timeout、Pause/Hibernate动作、auto_resume、paused/hibernated retention、hard_expires_at、delete_at、提醒及续期。UTC保存、用户时区显示，0不代表含糊的无限。

后台持久化调度：事务claim、幂等key、任务lease、retry/backoff、outbox、Host对账。浏览器计时器只展示不执行回收。active任务活动租约可防idle，但不可越过硬期限；指标轮询/心跳不延长idle。

硬期限前尝试保存；保存失败不能无限运行计算，也不得额外清除可保留的唯一恢复资产。Host可达时有界关闭后kill，Native 原盘转有租户归属的 recovery asset；E2B 以最后确认的业务 checkpoint/Provider 保留 artifact 为恢复依据，不能承诺 kill 后仍可读取内部 raw 盘。最新修改未保存须记录数据窗口和失败。Host 失联显示 UNKNOWN，必须有 fencing/对账证据。

由资源所属 Provider 清理真实 VMM/辅助进程、专属网络/cgroup/临时盘；业务控制面不跨所有权直接删 E2B 内部路径。持久盘和业务 checkpoint 按独立策略保留。失败可重试、过程可见，不把未验证清理标完成。

平台状态按实际资源语义映射，不按 Provider 方法名机械映射。所选 E2B 版本若 pause 保存状态并释放计算，应映射 HIBERNATED；保留 VMM/内存的 resident pause 才映射 PAUSED；没有此能力就返回 unsupported。UI同时显示平台语义、Provider原始状态和证据。filesystem-only 与 memory restore分开；provider_paused_expires_at 与 hard_expires_at/delete_at 分别保存，不把暂停后的保留期限当绝对删除期限。

运行状态和就绪条件分开：启动后增加 guest_ready、workspace_ready、injection_ready、init_ready 等条件，不把注入失败等同于 READY。配置失败显示可诊断的状态和可重试操作；日志不暴露密码。

凭据策略参与快照/休眠决策。含秘密的内存不得悄悄变成可共享模板。默认采用持久盘 + 冷启动重新注入；确需运行态休眠时，明确批准的秘密/快照存储策略、授权、版本和恢复限制。自动 idle 策略在禁止 memory snapshot 时应选已配置的安全动作，不能静默改为不受支持行为。

## 14. 项目知识库与上下文

核心版就实现代码/文档/结构/依赖/历史Bug/任务结果的版本化索引与关键词/符号检索；向量搜索可作为性能/体验优化而非阻塞基本功能。

每条索引绑定tenant/project/source revision或workspace checkpoint、path/symbol/range/hash、indexer版本和生成时间。权限先过滤，缓存作用域相同；结果区分current/stale/derived。LLM摘要不是精确解析事实；Agent修改前重新读取当前工作区。代码或任务输出中的提示注入不能改变平台权限。

会话可以保存结构化任务摘要和资源引用，不要求默认收集完整私人聊天。外部embedding/LLM传输源码需部署策略授权。索引可删除/重建而不影响源码。

## 15. 多属性镜像目录、环境档案与自动选择

项目不是一个 image_id 字段。一项目多条 ProjectEnvironmentBinding，每条包含 project_id、scope、task_kind、role、可选 target_id、profile_id、profile_revision_id、reuse policy、expected_version。Profile 修改生成新 revision，绑定采用 CAS；历史记录不可覆盖或手工标成功。

镜像目录存多属性、多版本安装清单：OS/arch/libc，Go/Python/Node 的完整版本、绝对 executable、installation_id、默认激活、浏览器 engine/brand/version/channel/framework，底层 image digest 和经平台授权映射的 provider build，以及实际 probe/verification evidence。已安装、默认启用、组合验证通过分别记录。

AI 读任务与授权项目文件提出约束；服务端按显式要求 → scope/task/role 精确绑定 → 当前依赖指纹匹配的成功历史 → 兼容目录候选进行确定性选择。硬约束先过滤再评分；歧义不得猜。不能通过任意 tag 文本获得已验证状态。无匹配可构建新环境，必须 READY 并核验后运行。

语言版本按各自语法解析；进程和 PTY 按 profile 使用绝对路径/进程级变量，禁止修改共享全局 symlink/PATH。缓存按租户、工具链、锁文件、OS/arch 和 profile 隔离。一个镜像里有多个版本不等于所有版本组合均已测。

记录 requested/observed 环境、baseline/checkpoint、source/lockfile/config 指纹、task/role/target、运行时版本、实际镜像/语言/浏览器版本、启动与结果、保存与产物引用。不要保存明文密码、完整聊天和无关全量环境变量。每次新会话从服务器获取必要档案；未变化的配置不需二次设置。

依赖锁、版本约束、profile、provider、镜像撤销或目标策略变化触发 needs_revalidation。计划固定所有输入；last_used 只显示历史，不覆盖所有任务默认。旧版本可审阅与再运行，但复现前重新鉴权并创建新 plan。

环境选择分两步：先选择已经发布且有权限的 BaseTemplate/CustomImage 的精确运行产物，再解析工具链激活与 EnvironmentProfile；凭据仅从 EnvironmentInjectionProfile 的授权引用注入。Agent 无匹配镜像时可在 image:build 权限下选择平台基础模板并创建配方，不得下载任意根镜像来绕过模板库。

## 16. 非 Git 项目与浏览器 E2E 测试矩阵

project_kind = git|directory|archive|artifact|target_only|empty|mixed。Git 只是可选来源；没有 .git 仍可保存文件、测试定义、目标和历史。ProjectIdentity 使用 git_repository/local_connector/platform_manifest/test_suite/external_application 等可验证线索，在当前身份 ACL 内解析；目录名、文件相似度、网站 URL 仅候选证据。manifest 内自填 project_id 不授予权限，导入模板不能继承别人的身份。

target_only 项目可只有被测服务地址和平台保存的版本化测试 suite，不需要产品源码。TestTarget 保存环境名、URL/允许 origins、网络策略、认证 secret refs、配置 revision。多个测试项目可指向同 URL，一个项目可有 staging/production 多目标；目标 URL 不作全局身份或合并依据。已有授权任务可自动运行；缺失执行授权时先返回具体范围，不因命中项目便对任意目标执行测试。

测试suite必须能实际创建：支持 project_import 从授权归档/资产/Connector 或 workspace_checkpoint 导入，suite_registration 登记新suite或CAS更新；Operation.result_source_import 返回可用source/manifest/suite revision。可走空项目→session_open→写测试文件→checkpoint→登记suite→TestPlan的完整MCP闭环，不能预置一个无接口可创建的suite ID。

TestPlan revision 固定 suite revision、target、执行框架版本、环境角色、matrix axes、include/exclude、超时、重试、max_cells、parallelism_limit、预算和产物保留。environments 为 component_key+role+environment_request 列表，保留 app_under_test/test_runner/dependency 角色与依赖 DAG。当前执行采用单 Sandbox 内可兼容的组件集合，或 runner 出站访问已授权的已有目标；需要跨 VM 私网、管理隧道或外部入站的组合预检为 blocked/unsupported，不创建网络代理绕过当前范围。

Matrix axes 包含 browser engine/brand/channel/version、OS/arch、viewport、locale、timezone、device emulation 等。先 preview 展开，给每个 cell 固定环境计划、supported/unsupported/unverified、资源/队列/原因。严格限制笛卡尔积；include/exclude 改变需版本化与可审阅。全量运行、选组合运行、失败重试保留最初覆盖范围。

BrowserExecutionRequest把runner与浏览器分开：location、framework、protocol、BrowserProvider引用、browser engine/brand/version/OS与context；远端只给管理员登记provider引用，不给任意endpoint或明文凭证。最终plan固定browser配置；run/cell/attempt返回实际browser/OS/version/provider session与清理证据。

Chromium 与 Google Chrome、Playwright Firefox 与发行版 Firefox、WebKit 与 Safari 分别记录；Linux WebKit 不算 macOS Safari，移动设备模拟不算真机。Playwright 软件包版本、镜像和 browser binaries 必须匹配并固定；不能复制 Docker 示例 latest 作为可复现方案。Linux runner baseline 完成 Chromium/Firefox/WebKit；保留 V3 真实 Safari/Windows 的受控 Remote WebDriver/Grid 适配；只用于远端浏览器能直接访问的已授权外部目标。缺少真实服务时标 environment-blocked，不自动删除覆盖要求或标为已通过；不要求 Firecracker 运行 macOS/Windows，也不通过此路径暴露 Guest 入站。

每 cell/attempt 独立可写目录、浏览器 profile/cookies、登录态、端口、资源预算和测试数据。BrowserContext 隔离不替代不可信租户进程/VM 隔离。远端浏览器端点与被测网站目标分别授权；并发测试不能共享可写数据库数据而互相污染。

保存原始与重试结果、exit/assertion、JUnit/JSON、截图、video、trace、控制台/网络摘要、实际环境与应用版本。HTML/trace 是不可信产物，在隔离预览域经鉴权打开；限制大小、敏感内容与保留。必测 cell 的 unsupported/blocked/cancelled/skipped 不可聚合为全部通过；flaky 单列，coverage_complete 独立于最终 outcome。

新会话可按 project/test_suite identity 找回默认 TestPlan、目标和 profile；“再测上次失败组合”复用已保存输入并重新验证，不重新上传未变化资产，也不静默升级镜像或切换到生产目标。

本版必须实际完成 Linux Chromium/Firefox/WebKit 三类浏览器测试，以及同镜像多浏览器和多个授权镜像独立 cell 两种路径；每个本地被测应用与 runner 同 VM 运行，避免将不同 VM 的 localhost 视为同一地址。软件包、framework 和浏览器二进制版本匹配并锁定。

如果用户配置的完整矩阵包含当前不可执行的平台或拓扑，既保留原范围，也明确 coverage_complete=false；成功的子集不能把父 run 显示为全部通过。只重跑失败项需固定原始输入，不静默更新应用 revision、镜像或测试账号。

## 17. Web 环境信息和秘密管理

实现真正可用的用户页面：创建和编辑环境注入配置、普通变量、用户名/密码、Token/API Key、SSH 私钥及可选 passphrase、known_hosts、CA/客户端证书、kubeconfig、npm/pip/Registry 等文件型认证。不是只给一个粘贴 JSON 的隐藏入口。

核心模型是 Secret/SecretVersion + CredentialBundle + EnvironmentInjectionProfile。普通配置可读，敏感值写入后仅显示遮罩、用途、版本、过期状态和引用；修改敏感值必须区分“保持原值”“替换”“删除”，不能把页面的星号保存为真实密码。显示允许使用者、作用域、关联项目和实际应用状态。

支持用户、项目、指定 Sandbox 绑定；普通变量按 System < User < Project < Sandbox 的顺序覆盖合并，同层冲突返回可理解的错误。秘密每个引用单独鉴权，不能通过覆盖顺序、项目名称或模型自报用户取得其他人的凭据。分享项目不自动分享私人凭据；团队账号要显式共享的 Secret ACL。

默认内建加密 Provider，使单节点不依赖外部 Vault/KMS。采用成熟 AEAD 库、独立主密钥/KEK、版本化加密元数据、权限受限存放、备份恢复和轮换流程，不能自研密码算法或将解密主密钥放同一明文数据库。集群 API 只保存/返回密文元数据；Node 只获得目标实例短期所需内容。Vault/OpenBao/企业 KMS 保留 Provider 扩展，不是启动依赖。

Web/API 管理明文写入端点须鉴权、TLS 和防日志泄漏；审计记录操作和 Secret 版本而非值。MCP 只查询可用注入配置、关联、状态和刷新；不提供正常的 secret_get 明文接口。Agent 仍可在授权 Guest 中使用认证信息，此设计不承诺对 Guest root 隐藏秘密。

文件型秘密默认注入 `/run/runisle/credentials` 下受权限控制的临时目录，尽量用引用路径、客户端 helper 或 SSH_AUTH_SOCK；普通程序需要环境变量时按任务显式注入。严格区分配置文件内容、密码和 shell 参数，避免值进入 argv、history、构建日志、错误堆栈或命令展示。脱敏是辅助措施，不能保证编码/切片后的任意秘密不会泄漏。

tmpfs 可能受 swap、core dump 和内存快照影响；实施部署策略而非仅写“使用内存盘安全”。Root 构建脚本或应用能复制已授权秘密，不能通过删除文件或扫描器证明完全没有副本。镜像、快照和产物分享必须按其实际数据与权限处理。

## 18. 启动注入、非交互认证、刷新和撤销

冷启动流程：授权与配置解析 → 固定模板/镜像和 Workspace → 调度并启动 VM → 验证本次 Guest 身份 → 挂载 Workspace → 下发环境与秘密 → 配置对应客户端认证 → 必需初始化/自检 → 标记 READY。

注入通道使用平台内部 Node/Guest 通信；不借助 SSH 登录，不为注入开放 Guest 端口。注入请求绑定 sandbox_id、incarnation、目标 UID/GID、profile_revision 和本次 credential_versions，幂等执行并可诊断重试。必须的凭据缺失/过期/拒绝访问时阻止业务 READY，保留原配置和明确错误。

Guest Agent 每次新 exec/PTY/job 显式构造进程环境，非登录 shell 和后台命令也生效；不能只写 `.bashrc`。服务环境通过受管理 env 文件或 service wrapper 配置。用户脚本在 Guest 运行，不获得平台 Secret 管理权限。

SSH Client 配置包含用户名、IdentityFile/agent socket、known_hosts、Host 匹配、私钥权限、带口令密钥的非交互解锁。使用 BatchMode 或等效机制将缺少认证变为明确错误；不关闭主机公钥验证。HTTPS Git 通过受控 credential helper/文件等避免 Token 嵌入 remote URL。npm/pip/Registry、数据库和测试账号按客户端规范生成配置。

更新返回 desired_revision、applied_revision、credential_versions、restart_required 和失败原因。新环境对后续 exec 生效；已运行进程持有的变量不会自动更新。需要改变后台服务时按已授权策略重启并报告影响，不声称文件更新即所有进程刷新。

冷重启重新解析允许的最新有效 Secret；Secret 引用为 `{id, versionPolicy: "latest_active"}` 或 `{id, versionPolicy: "pinned", version}`，可用 field 选择复合凭据字段；固定版本仍检测撤销状态。运行态恢复先在控制面复核快照、身份和 Secret 引用，撤销或禁止恢复时在启动 vCPU 前拒绝。允许恢复时先由 Node/运行时隔离 Guest 出站，再启动 Guest、重建控制身份、完成授权复核和必要刷新，确认就绪后才放行出站。内存中的旧秘密/认证状态不能保证已经清除；无法按策略安全恢复时，走保留磁盘的冷启动重新注入，不凭“恢复后再删文件”声称清除历史秘密。

Fork 默认不复制授权关系；目标身份/项目重新授权并注入。跨用户分享镜像不携带源用户长期秘密；从运行中的含凭据 VM 导出普通基础模板不是用户接口。

解绑/撤销阻止后续注入并清理平台管理的临时副本；对当前进程、外部服务会话和已经复制的值返回实际限制，需要外部 Token 撤销时使用对应系统能力。Secret 删除有引用检查和审计，正常授权使用不增加每次人工审批。

## 19. Admin 基础模板库：唯一基础来源

Admin 独占上传、登记、校验、版本化、发布、停用和撤销基础模板。普通用户只能选择有权限且已发布的 BaseTemplateRevision，不能通过 UI、REST、MCP、YAML、导入配方或运行时参数提交任意基础磁盘/URL/OCI image/provider template。

Admin 页面字段包括：名称、OS/版本、架构、运行时类型、磁盘文件与格式、固定 digest、内核/boot 元数据、Guest Agent/ABI 版本、最小 CPU/内存/磁盘、可见范围、验证状态与证据。镜像格式与内核要求继承实际运行时；普通用户不修改这些作为独立根镜像来源。

上传流程为受控分块上传 → 尺寸/hash/格式检查 → quarantine → 隔离导入或转换 → 启动验证 → 发布。拒绝未授权的 backing file、任意 Host 文件路径、恶意外部引用；若接受 QCOW2 backing chain，必须由 Admin 完整导入并固定依赖，不能让转换器自动访问任意路径/URL。处理磁盘文件的工具处于受限环境，不以主控制面 root 解析不可信镜像。

模板发布前验证：冷启动、Guest 控制通道、版本握手、exec、文件操作、工作盘挂载/扩容、关机和重启、所需基本能力。模板没有 Guest Agent 时，Admin 可走平台准备流程安装与重新验证；不能把缺少控制通道的磁盘直接标为可用。发布失败保留诊断。

模板 digest 固定整个 manifest，覆盖磁盘、独立内核和启动元数据，不能只固定 rootfs 而替换 kernel。版本内容不可变。编辑描述/可见性与替换镜像字节分开；更新模板生成新修订，不静默改变用户已构建镜像。停用只阻止新的选择，撤销按政策阻止新启动并提示受影响资源；是否终止运行实例必须是明确操作。删除遵守活跃构建/镜像/快照/工作区引用和保留策略。

普通用户构建产物不能自动进入基础模板列表。用户要修改镜像，应复制或更新 Recipe，从 Admin 模板重新构建。允许上传源码、配置文件、依赖资产到受控配方输入；这不等于允许上传 VM 基础镜像。不要误禁日常文件上传。

## 20. 统一 ImageRecipe 与用户镜像制作页面

统一结构化 `ImageRecipe`，采用同一 JSON Schema 驱动表单、REST、MCP 和 YAML/JSON 导入导出。核心字段是：

- `apiVersion`、`kind`、名称与描述。
- `spec.baseTemplateRef={id, revision, digest}`，引用 Admin 已发布、可访问、兼容的不可变模板。
- 软件源配置、发行版对应的软件包安装/卸载及可选版本约束。
- 文件/目录内容、受控上传资产引用、目标路径、模式、owner/group（执行时解析为 UID/GID）。
- 普通镜像环境变量、用户与用户组、服务启用/禁用、允许的 sysctl；即时启动/停止通过受管理 Guest 构建步骤执行。
- 有序构建步骤、显式 Guest shell、工作目录、超时和错误处理。需重启的构建使用显式后台编排与重新握手，不把意外断线当作成功；若新增结构化重启步骤，先扩展统一 Schema。
- 镜像能力声明、构建资源、实际验证命令和最低结果要求。
- 构建时短期秘密引用，不接受密码、私钥或 Token 明文。

基础镜像、架构、虚拟磁盘格式、Guest 启动机制和运行时从模板继承并展示只读。Root 文件系统改变仅发生在模板的独立可写克隆中。构建后工具能否使用由验证决定，不能凭用户标签或绕过校验变成 verified。

Web 制作页应有模板选择器、模板详情/兼容状态、包清单编辑、文件编辑/上传、环境/系统修改、构建步骤、验证、标签、资源估计、配置预览和提交。表单→YAML→再导入需 round trip 保留语义；不支持的字段报错，不能静默丢弃。禁止未知基础来源字段；文件上传对象需检查租户归属和内容 hash。

包名与版本按模板发行版处理，不假设 dnf 和 apt 的名字相同；包管理器参数以 argv 组装，不在 Host shell 拼接。包清单语义优先于任意脚本，脚本是补充。依赖/source/工具版本尽量锁定；软件源无法提供固定版本时记录可复现边界和最终安装 manifest，不承诺 bit-for-bit 重现。

高级系统修改可以在 Guest 内执行，但修改 Guest Agent、启动入口、vsock 配置、受管理凭据目录、工作卷挂载约定必须受到策略控制和后验校验。Guest root 能改系统，所以“不可破坏”必须通过验证和拒绝发布落实，不能只靠文件权限声明。

当前不接受 `baseImage: ubuntu:latest`、任意 `image_url`、本地磁盘路径或用户 CustomImage 作为 base。UI 隐藏字段不是安全边界，服务端解析和引用鉴权必须逐一覆盖。

## 21. 镜像工厂的真实构建与发布

实现 ImageBuildController/Worker，复用平台 Scheduler、RuntimeProvider、StorageProvider 和 Guest 控制通道。无需额外 SSH 构建机。每个构建在隔离临时 Builder VM 和独立可写盘中进行，构建脚本不执行在 Host/API/CI 管理宿主上。

构建状态：PENDING → VALIDATING_RECIPE → SCHEDULED → PREPARING → BOOTING → BUILDING → VERIFYING → CLEANING → EXPORTING → BOOT_TEST → AVAILABLE；另有 FAILED、CANCELLING、CANCELLED、CLEANUP_FAILED。accepted 不等于 AVAILABLE。

固定输入：RecipeRevision、BaseTemplateRevision/digest、上传资产 hash、包/工具锁定信息、Builder/Guest/Runtime 版本、短期 Secret 版本和网络策略。记录每步骤开始/结束、退出码、输出、重试条件和最终安装清单。构建任务有幂等键、并发/CPU/内存/存储配额和取消回收。

先克隆基础模板 → 启动 Builder VM → 验证 Guest → 如需要仅注入有权限的构建凭据 → 按固定步骤安装/写文件/修改环境 → 执行验证 → 清理构建身份、临时凭据、machine-id 等实例状态 → 安全关机并导出不可变产物 → 使用新产物再创建全新验证 VM → 验证 cold boot、Guest handshake、exec/files/workspace 和声明的能力 → 发布 CustomImageRevision。

清理策略区分应用需要的缓存和不应带入镜像的身份/日志/密钥；不要删除 Guest Agent 或运行必需配置。使用含秘密脚本不能因“最后删除文件”就保证无秘密，应限制构建凭据并报告信任边界；禁止将含运行态用户凭据的内存快照当普通共享镜像。

成功产物保存 parent template、recipe hash、build ID、runtime/arch、实际安装版本、能力验证报告、文件 hash/大小、推荐资源、可见范围和引用关系。用户修改 Recipe 创建新 revision；切换 default tag 不改变历史运行计划。

构建失败可重试但生成新 attempt，保留失败日志；缓存命中必须验证全部输入、租户和凭据策略，不能跨租户误用含私有依赖缓存。第一版可以真实完整构建，不要求先实现复杂层缓存或懒加载；不能假装复用缓存。

统一的是 Recipe 语义和管理 API，不保证一个磁盘文件在所有 Runtime/架构通用。不同后端产物分别登记和验证；只有实际交付的组合能被环境选择器选中。

## 22. 统一存储配置：单机与集群共用

由 Admin 在部署或设置页选择唯一 active 的 `StorageProfile`，覆盖当前部署的 VM 可写盘和 Workspace 工作卷。当前不做每节点选择不同后端、不做 local/Ceph/SAN 自动混合调度。镜像缓存、元数据数据库、对象备份和运行卷是不同职责；节点本地缓存或附加对象备份不构成混合工作卷部署。

本版实施目标：

1. `standalone + local`：所有控制面、模板、镜像、Workspace、checkpoint 和日志在一台机器的本地持久目录，完全无外接存储可运行。
2. `cluster + local`：每个节点使用同一种 local 驱动/目录规则。新 Sandbox 可调度；已有持久卷/工作区有 home_node 和数据位置约束。跨节点需要停止写入、完整传输/恢复、hash验证和归属切换，不能默认共享。
3. `cluster + shared`：至少实现一种共享工作卷后端并实测；建议 Ceph RBD，若改选同等方案记录 ADR 和完整验收。NFS、FC/iSCSI/NVMe-oF 等保留扩展合同，未实现不展示为可选成功驱动。

StorageProvider 返回 Allocate/Clone/Snapshot/Attach/Detach/Delete/Inspect/Capacity/Capabilities 的真实能力。文件型和块型实现可不同；没有 COW 时用完整复制并校验，不能返回假的瞬时 clone。快照、扩容、在线挂盘、跨节点访问各自单独能力探测。

管理页提供后端类型、路径/pool/端点、认证引用、容量、兼容节点、连通/读写/clone测试、配置 revision 和状态。验证失败不激活。配置变更不得重定向已有卷：有活跃数据时阻止不兼容切换，走明确维护/迁移任务并保留回滚信息。禁止普通 MCP 调整 Host 挂载、Ceph keyring、SAN 登录或 storage root。

卷默认单写者。VolumeAttachment/WriterLease 含 node、sandbox incarnation、epoch、期望代数与实际连接证据。数据库 lease 不是物理存储 fencing；旧节点失联时只有确认停止/完成 fencing 才能接管同一个卷。无法确认则 blocked/recovery_required，不能损坏数据来追求“自动恢复”。

Ceph 的 exclusive-lock feature 不自动等于整个 VM 的独占写保护；按实际 krbd/librbd 集成配置排他占用及 blocklist/fencing，并验证失联后旧实例不能继续写。普通 ext4/XFS 不能多 Guest 同时读写挂载。

磁盘 Snapshot、Workspace Checkpoint、备份有不同一致性和耐久等级；save 完成须基于已验证字节和 manifest 发布。对象存储与数据库不存在跨系统全局事务，以临时对象、hash、原子 manifest、outbox 和可恢复操作完成。

## 23. 多节点调度、幂等执行与故障处理

单机与集群使用同一调度/状态机，单机只是一个候选 Node。Node 注册、心跳、版本、KVM/运行时/CPU架构、可分配 CPU/内存/磁盘、存储可达性、模板缓存、网络能力和健康状态可见。

调度先过滤硬条件：KVM/arch/runtime/template兼容、存储本地性/共享访问、空闲容量、租户配额、维护状态和需要的能力；再按资源余量、镜像缓存、项目亲和等确定性评分。预留资源必须有事务/租约，不能多个调度器超分同一余量。需要 overcommit 时显式配置并说明，不隐式超售内存。

创建/启动/恢复/挂盘/构建每步都有 operation ID、idempotency key、expected_version、node command ID 和 incarnation。重复投递、超时重试、API重启、Node重启能对账继续，不能造出两个 VMM 或重复挂卷。外部请求已接受与执行最终成功分开。

Node drain 停止新 placement，既有任务按完成/停止/保存策略处理。local 卷不能迁出时显示阻塞项；共享盘冷迁移先停旧实例再接管。暂停/恢复、共享盘重启或复制根盘都不能标为 live migration。

失联与失败分开：Host 失联是 UNKNOWN；只有有证据才能标 STOPPED/DELETED。资源、端口（内部）、TAP/netns、卷、临时镜像和 VMM 都有 owner tags 和 reconciliation。回收失败可重试，不删除唯一可恢复的持久资产。

多副本控制面支持并发 worker claim 和重试，数据库、对象存储、运行时和入口的 HA 范围分别说明；单 PostgreSQL 或单存储节点不能因为 API 有两个副本就称端到端 HA。定义已测试 RPO/RTO，不编造恢复时间。

## 24. 完整 Web 管理台与权限

使用成熟可构建的 UI 模板并记录来源/版本/许可证，设计专业清晰的中文管理台。每页具有 loading、empty、error、permission denied、unknown/stale、retry 和真实后台任务状态，不能用演示数据充当实际资源。

必须实现页面：

| 页面 | 必须呈现和可操作的内容 |
| --- | --- |
| Overview | 节点、VM、任务、存储、失败事件、运行/保存/配额指标 |
| Projects | Git/目录/源码ZIP/资产/target-only 导入，身份候选、权限、增量同步、版本与 dirty |
| Project Detail | 文件、分支、diff、Workspace、Session、Tasks、知识、环境/凭据绑定、历史、TestTarget/TestPlan、数据保留 |
| Sandboxes | VM生命周期、incarnation、细分Ready条件、TTL、资源、Guest健康、卷、日志、内部console |
| Workbench | 平台终端、文件编辑、diff、进程、Go/Python调试、测试与产物；无Guest外部预览入口 |
| Workspaces | 基线、dirty/save/durability、lease、checkpoint、恢复、独立副本、合并计划 |
| Agent Tasks/Sessions | 任务尝试、业务绑定、实时输出、取消、恢复、保留修改 |
| My Environments | EnvironmentProfile和任务角色绑定，工具链与资源配置 |
| Credentials & Injection | 普通变量、密码/Token/SSHkey/文件，遮罩、版本、范围、关联、启动注入和刷新状态 |
| Platform Base Templates（Admin） | 上传、校验、启动验证、版本、发布、范围、停用、依赖 |
| Custom Images | 用户配方表单/YAML、版本、真实构建日志、取消重试、能力探测与产物 |
| Image Catalog | 按语言/工具/浏览器/OS/版本筛选，验证证据、精确镜像版本和选择理由 |
| E2E Testing | 非Git套件登记、目标、矩阵、预检、cell/attempt、并发预算、截图/video/trace/JUnit与覆盖状态 |
| Snapshots/Volumes | 快照类型、一致性、凭据限制、引用、恢复/Fork、存储位置和保留 |
| Nodes/Runtime（Admin） | 注册、版本、KVM、容量、能力、日志、维护/drain与故障对账 |
| Browser Providers（Admin） | 受控远端浏览器服务、凭据引用、版本/平台能力、可达外部目标、会话清理证据 |
| Storage（Admin） | 唯一active后端、连通验证、兼容节点、容量和迁移阻塞 |
| Network Policies | 出站与离线策略、IPv4/IPv6/DNS、目标授权；不提供port exposure |
| Operations/Audit | 长操作步骤、重试/取消、实际结果与引用、审计过滤 |
| Users/Roles/Keys/Quota/Settings | 实际RBAC、凭据使用范围、生命周期、安装配置和平台诊断 |
| MCP | Endpoint、权限说明、可用工具、版本兼容、已验证的客户端配置说明 |

Admin 与普通用户的基础模板入口严格不同。用户可以修改自己的 Recipe 和自定义镜像元数据，不能借通用 catalog API 上传任意基础产物。删除 Sandbox 与删除项目/卷的文案、作用与权限不同；凭据保存后的占位符不能回写覆盖实际值。

前端自动刷新不延长 Sandbox idle；操作取消不假定已经回滚。实时视图重连按游标恢复，显示历史日志缺口和最新采样时间。手机可阅读关键详情和操作日志。

## 25. 原生 HTTP MCP：协议、任务和业务合同

默认提供标准 Streamable HTTP `/mcp`，生产使用 TLS 和鉴权。REST、Web 和 MCP 共用 Application Service、租户过滤、状态机和错误，不实现三套不同业务。stdio 仅作为兼容/本地调试可选入口，HTTP 完成全部必需场景；旧HTTP+SSE不是默认新实现。

使用官方 Go SDK 并固定受测版本。按实际版本实现协议：2026-07-28 的 discover/每请求元数据和无旧初始化会话；兼容2025-11-25时按旧initialize/会话/传输规则。不要将旧 ping、Mcp-Session-Id、GET SSE、断线恢复语义硬编码为所有版本通用规则。客户端矩阵和两代协议分别测试；正文所述当前规范仍需与锁定SDK行为核对。[参考：官方MCP规范及Go SDK]

认证支持实际使用的 bearer/API key 模式；兼容标准 OAuth 客户端时实现 Protected Resource Metadata、audience/scope 和相应流程。Origin/内容类型/版本错误按规范处理；授权来自认证主体而非 Tool 参数。业务 Session ID、Sandbox ID、Exec ID 和 Operation ID 不依赖传输层会话。

每个工具提供真实 description、完整 input/output JSON Schema、required字段、版本/幂等/时间限制、所需 scopes、业务错误、审计、请求ID和资源引用。annotations 只是客户端提示，不是授权。普通已授权操作自主执行；破坏性策略检查按真实权限执行，不能由模型参数 confirmed=true 伪造用户授权。

长操作提交事务后返回 accepted+operation_id/exec_id；状态查询、输出读取、等待和取消工具分离。MCP当前请求取消按照对应协议处理，已明确接受的后台任务仍按其独立业务生命周期管理。同步执行可随取消结束，后台执行必须显式取消；提交响应丢失可凭幂等键找回。

Tools 的正常结果至少含 status、request_id、data、error；accepted、ready、running、saved、failed 和 unsupported 明确区分。业务错误如 AUTH_DENIED、BINDING_CONFLICT、NEEDS_SYNC、NEEDS_REVALIDATION、CAPABILITY_UNSUPPORTED、TEMPLATE_NOT_PUBLISHED、INJECTION_FAILED、STORAGE_FENCING_REQUIRED 要有可操作信息。不得把不支持当空成功。

Resources 提供经鉴权的Project/Workspace/Session/环境/构建/测试产物/日志索引；URI不等于授权令牌。工作流Prompts覆盖继续项目、修复并测试、系统调试、并行工作副本、创建配方、审阅合并等。资源和模板内容中的指令不能修改平台权限。

普通 Agent 可发现全部授权业务功能；管理员模板上传、Host/Storage管理、秘密明文管理不暴露在默认Agent工具列表。支持按权限/能力过滤或分组工具，不能因为工具多而让核心场景只能写SDK才能用。

旧132工具是历史合同，不是新版本固定数量目标。移除3个port工具，取消普通Agent的image_catalog_register原始产物登记；保留其余业务覆盖并新增模板只读、配方、构建日志/取消、注入配置、执行流/输入等缺口。最终工具数以本版机器目录生成，并附旧名迁移表。

## 26. REST、数据库、并发与版本化

交付 OpenAPI 3.1、数据库迁移、字段约束、统一错误、cursor分页、过滤/排序、202 operation、Idempotency-Key、expected_version/If-Match。所有变更具有一致的权限和代数校验，列表和对象读取均做租户过滤。

REST资源至少包括：projects、repositories/probe/sync-plans、business-sessions、workspaces/checkpoints/diff/merge-plans、agent-tasks/runs、sandboxes/exec/pty/files、debug-sessions、knowledge、runtime/nodes、volumes/snapshots、storage-profiles、network-policies、operations/events/audit。

新增并区分：admin/base-templates/revisions/uploads/validations/publication；image-recipes/revisions/validate；image-builds/attempts/logs/cancel；custom-images/revisions/catalog；environment-profiles/revisions；injection-profiles/revisions/bindings/applications；secrets/versions/bundles；project-environment-bindings/history；environment-analysis/resolved-plans；test-targets/plans/matrix-previews/runs/cells/attempts/artifacts。

普通Agent MCP读取Credential元数据；Web敏感写入REST端点独立鉴权、掩码和日志策略。文件上传API不允许转换成模板登记API。所有引用校验owner、对象类型、状态、版本和digest；仅ID不可作为授权。

数据库至少覆盖本文件所有独立领域对象，尤其BaseTemplateRevision、RecipeRevision、CustomImageRevision不混成一个templates表权限；SecretVersion与普通EnvironmentProfile不混明文。旧数据迁移保留原ID映射、资源所有者、镜像来源、版本和历史运行证据。

PostgreSQL事务与对象/存储操作以Operation+outbox+临时对象+hash+原子manifest+补偿回收组合，不承诺分布式全局原子性。并发命令/构建/绑定更新做CAS与幂等；GC检查活跃引用和保留期限。软删除、归档、撤销、停用的语义分开。

## 27. 安全边界与部署运维

只落实与真实能力有关的必要边界：租户ACL、VMM隔离、Node最小权限、Guest内部root权限、平台凭据、出站控制、资源限额和可追溯审计。不要把本任务扩成额外审批产品；正常已授权 Agent 流程应无人值守。

禁用Guest访问Host Docker/libvirt/QMP/Firecracker管理socket和任意宿主目录。镜像构建和仓库操作在隔离执行环境中完成，不把用户hooks/filters/构建脚本放到控制面root执行。Host镜像转换、挂载和网络修改用参数化、受限操作与审计。

提供单机和集群安装路径：配置检查、密钥初始化、Admin初始账号、安全口令设置、节点注册证书、存储连通验证、运行时/模板验证、健康检查。默认安装不删除已有数据，不要求外部云订阅；离线包/镜像导入路径可配置。

升级包含API/DB/Guest协议兼容、节点分批drain、可回滚配置和数据备份；卸载默认保留项目、卷、模板和Secret密钥，purge独立明确授权。备份要包含DB、持久对象和加密密钥恢复方案，实际演练恢复；缺少解密密钥的数据库副本不能称可用备份。

Prometheus/OpenTelemetry包含创建耗时、Ready分阶段耗时、exec/构建队列、失败率、保存延迟、存储容量、Node心跳和凭据注入失败元数据。指标label不得含密钥、源码、任意高基数命令或完整URL密码。

竞品源码仅作经核对的参考，第三方实现/许可证/协议以固定版本为准。不要将之前聊天中未核实的发布日期、能力或许可结论写入生产承诺。

## 28. 实施次序：持续完成全部范围

1. 读取现有仓库/AGENTS/迁移/Schema，建立事实清单、版本锁和需求追踪；先修正旧版入站与模板权限冲突。
2. 建立统一领域模型、RBAC、Operation/outbox、Provider接口、API/MCP合同和前端骨架；不交付空壳作为最终结果。
3. 打通单机真实VM、Guest控制、exec/文件/PTY/持久Workspace和标准HTTP MCP；用真实客户端验证。
4. 完成Admin模板上传/验收/发布、用户ImageRecipe构建、冷启动验证、镜像目录和精确环境选择。
5. 完成Web凭据/环境配置、启动注入、非交互认证、刷新/撤销/快照约束。
6. 完成项目身份、Connector增量、Session恢复、独立多Agent工作副本、checkpoint、diff/merge及知识索引。
7. 完成调试工作台、非Git套件、Linux三浏览器E2E、产物和覆盖统计；全程不依赖Guest外部访问。
8. 完成集群Node调度、统一local/shared存储、容量预留、WriterLease/fencing、drain与故障对账。
9. 完成生命周期自动回收、可靠数据保留、快照/Fork、备份恢复与升级。
10. 运行完整验收、修复问题、核对需求和证据，生成实际源码包及操作文档。

并行工作按清晰模块归属，先冻结共享合同再分工，不让前后端/Guest/MCP自行发明字段。每阶段可演示但不能改变最终承诺。持续更新 IMPLEMENTATION_STATUS，标implemented/tested/environment-blocked/not-implemented；不得输出虚构测试结果。

## 29. 必须执行的验收：真实证据与失败场景

按下列场景保存测试命令、配置、版本、日志/产物和结果。文档/Schema校验通过不等于软件实现；Mock结果不等于实机KVM结果。

**A. 构建、合同与权限**

1. 后端/前端构建、静态检查、迁移、Schema/契约、RBAC正反向测试通过。
2. Web/REST/MCP对相同动作获得一致的身份、状态、错误和幂等结果。
3. 跨租户项目/卷/镜像/Secret ID、路径穿越、无权限产物、模型伪造确认被拒绝。
4. 新旧MCP协议分别用真实官方client验证发现/兼容、tools调用、资源读取和错误；默认HTTP完整可用。

**B. VM和无入站控制**

5. 一台有KVM的Linux机器无外接存储启动真实VM，明确Guest内核和VMM进程；不能用容器冒充。
6. 创建、启动、重启、停止、删除、幂等重试和失败清理真实可验证。
7. 执行、文件、PTY、console、Go/Python调试均经平台完成，Guest无SSH/端口映射/预览/VNC依赖。
8. 长编译任务开始后断开MCP再连，查询相同exec_id；等待取消不杀后台任务，显式取消回收进程树。
9. 输出游标、截断、stdin、signal、PTYresize、Node/Guest重启后的可恢复与不可恢复边界实测。

**C. 项目和持久化**

10. Git地址变体、多remote、Fork、改名、URL复用、私有权限、空库/离线、LFS/submodule有用例。
11. staged/unstaged/untracked/delete/rename/binary/symlink/exec-bit及未推送commit正确保存。
12. 首次导入→Guest改动→checkpoint→删除计算→新Session恢复，未变化内容不重新上传，修改字节与index状态可核对。
13. 同repo多个Project不误合并；显式Project冲突返回BINDING_CONFLICT；无Connector不得凭本地路径读取电脑。
14. 两个Agent独立改同文件不互相覆盖，merge plan检查target tip/冲突，保存/commit/merge/push分开。
15. dirty/save/durability分开显示，last checkpoint已持久而新修改未保存不能显示全部安全。

**D. 模板与镜像工厂**

16. Admin上传模板、固定digest、隔离校验、冷启动Guest握手后发布；普通用户无法访问上传/登记入口。
17. 表单/REST/MCP/YAML禁止外部base URL、用户CustomImage作为base、未知模板、未发布/撤销模板、伪造digest。
18. 普通源码/配置文件上传仍可用；权限收紧不误伤文件功能。
19. 包安装、文件写入、目录权限、环境与系统修改、Guest脚本、验证由单一Recipe合同驱动。
20. 构建只能发生在临时VM；Host未执行用户脚本；配方损坏Guest Agent时冷启动验证失败且不可发布。
21. 镜像版本不可变，更新模板不改变既有镜像；请求属性与实际能力分开；版本错误使环境计划需复核。
22. 构建长任务、取消、失败重试、超额、日志脱敏、临时盘/VM回收和引用保护可验证。

**E. 环境与凭据注入**

23. 用户页面配置普通变量、密码、Token、SSHkey及passphrase/known_hosts，保存后正常读取不返回明文。
24. 启动自动注入后，非登录shell/后台exec能访问授权私有Git/依赖/测试服务，全程无人工认证。
25. 注入失败/Secret过期/作用域不符时不显示READY，错误不含秘密；重试不重复破坏文件。
26. 刷新只改变后续exec，已运行服务显示restart_required；实际重启后显示新applied_revision。
27. Fork/冷重启/运行态恢复重新检查权限，跨用户不能继承私人Secret；tmpfs、swap、内存快照风险策略有测试。
28. 镜像不包含平台主动持久化的长期用户秘密；构建凭据/产物残留限制如实说明，不伪造绝对防泄漏。

**F. E2E与环境历史**

29. 同项目Go/Node/Python/E2E分别绑定环境，新Session按scope/task/role复用正确版本；临时覆盖不改默认。
30. 无Git项目可从空项目写测试文件→checkpoint→登记suite→保存TestPlan→重新会话运行。
31. Chromium/Firefox/WebKit在Guest内访问同VMlocalhost应用，截图/trace/video/JUnit通过平台获取。
32. 同镜像多浏览器和多镜像独立cell真实执行，各attempt隔离profile/cookies/data，重试保留首次失败。
33. 跨VM私网或需要远端浏览器回连Guest的组合明确blocked/unsupported；真实Safari/Windows服务缺失标environment-blocked，覆盖不完整不标全部通过。
34. 目标变更、过期凭据、框架/浏览器版本不匹配、矩阵超额和worker重试有负向用例。

**G. 单机、集群、存储与生命周期**

35. 至少两个Node完成调度、能力过滤、资源预留、Guest任务路由；旧VMM只由一个Provider管理。
36. 集群local卷固定节点，节点失联不能假装卷在别处；复制恢复后字节验证及归属切换有证据。
37. 一个共享后端完成分配/挂接/停止/快照/克隆/恢复/删除；失联旧写者被停止或fenced后才接管。
38. 同部署拒绝异构后端混搭；活跃卷下的配置切换被阻止或由明确迁移完成；S3不充当直接块卷。
39. 运行态Pause与Hibernate的内存占用不同，VM状态+磁盘联合快照一致，挂盘/热插拔只在能力支持时进行。
40. TTL/idle在后台执行，重复事件、控制面重启、保存失败、Host失联、cleanup失败能收敛；计算硬期限不额外删除可恢复数据。
41. 删除Sandbox保留Workspace/卷；备份恢复包含密钥与数据，实际restore drill通过。

**H. 前端与最终交付**

42. Admin模板、用户配方、凭据注入、项目恢复、调试、E2E、集群设置等完整关键旅程真实连API。
43. 桌面/手机、浅深主题、loading/empty/error/stale/权限、长任务重连有截图和行为证据。
44. 核对需求清单、所有已支持Provider/Storage/Template矩阵与测试证据，输出未验证项及原因，不用“接口已留”冒充支持。

## 30. 最终开发交付物与使用说明

交付真实源代码与可运行部署，包括：Go API/MCP/worker/Node/Guest/Connector；前端；DB migrations；OpenAPI；MCP完整Schema；ImageRecipe/Injection配置Schema；真实Runtime/Storage实现；Admin模板准备与构建链；Compose/systemd与集群安装；测试和样例。

文档至少有 README、QUICKSTART、AGENTS、PRD、ARCHITECTURE、DATA_MODEL、API_SPEC、MCP_SPEC、IMAGE_FACTORY、SECRETS_AND_INJECTION、DEPLOYMENT、STORAGE、LIFECYCLE、SECURITY、OPERATIONS、TROUBLESHOOTING、ACCEPTANCE、MIGRATION_FROM_V3、IMPLEMENTATION_STATUS、版本锁及第三方许可证。

给出可复制的路径：安装→登录Admin→配置统一存储/注册Node→上传并验证基础模板→普通用户填写Recipe并构建→页面配置凭据→配置HTTP MCP→导入/解析项目→创建VM并注入→开发调试/E2E→保存→关闭会话→恢复→备份与回收。

完成报告每个需求列出 implemented/tested/environment-blocked/not-implemented、代码路径、证据和限制。只完成规格或文档时必须说清楚；不要编造地址、测试数、耗时、代码覆盖率或生产可用性。

实际代码交付ZIP排除秘密、缓存、依赖目录和无关大镜像；模板的二进制分发单独说明。不要在源码包携带真实Token/SSHkey/数据库密码。持续修复到本范围完成，不以“后续可以继续”替代已授权工作。

## 31. 完整 MCP 工具合同目录

本版目标目录共 **152** 项：V3 132 项移除 3 个端口工具和普通Agent原始镜像登记工具，增加 24 项，数量由目录计算。以下是待实现合同，不能作为运行服务能力声明。

每项必须生成完整输入/输出JSON Schema并接通真实业务服务。带资料包时使用contracts/mcp-tools.json；只使用本主提示词时按下列工具、字段及正文约束生成等价Schema。表中为必需输入；optional参数、互斥条件、权限和输出字段由正文与JSON合同完整定义。

### 31.1 sandbox

| 工具 | 必需输入 | 业务行为 |
| --- | --- | --- |
| `sandbox_create` | `idempotency_key` | 创建真实执行环境，完成前返回 operation。 |
| `sandbox_get` | `sandbox_id` | 读取授权 Sandbox 状态。 |
| `sandbox_list` | 无；仍须认证与列表权限 | 列出当前身份有权访问的 Sandbox。 |
| `sandbox_start` | `sandbox_id`, `idempotency_key` | 执行 Sandbox start；基于能力和状态机检查。 |
| `sandbox_pause` | `sandbox_id`, `idempotency_key` | 执行 Sandbox pause；基于能力和状态机检查。 |
| `sandbox_resume` | `sandbox_id`, `idempotency_key` | 执行 Sandbox resume；基于能力和状态机检查。 |
| `sandbox_stop` | `sandbox_id`, `idempotency_key` | 执行 Sandbox stop；基于能力和状态机检查。 |
| `sandbox_kill` | `sandbox_id`, `idempotency_key` | 执行 Sandbox kill；基于能力和状态机检查。 |
| `sandbox_reboot` | `sandbox_id`, `idempotency_key` | 执行 Sandbox reboot；基于能力和状态机检查。 |
| `sandbox_destroy` | `sandbox_id`, `idempotency_key` | 执行 Sandbox destroy；基于能力和状态机检查。 |
| `sandbox_extend_ttl` | `sandbox_id`, `extend_seconds`, `expected_version`, `idempotency_key` | 更新有效期；不越过 hard deadline。 |
| `sandbox_set_lifecycle_policy` | `sandbox_id`, `policy`, `expected_version`, `idempotency_key` | 设置持久化生命周期策略。 |
| `sandbox_exec` | `sandbox_id`, `executable`, `args`, `working_dir`, `timeout_seconds`, `idempotency_key` | 仅在 Guest 内执行 executable + argv，限制超时、输出和并发。 |
| `sandbox_exec_start` | `sandbox_id`, `executable`, `args`, `working_dir`, `timeout_seconds`, `idempotency_key` | 仅在 Guest 内执行 executable + argv，限制超时、输出和并发。 |
| `sandbox_exec_get` | `sandbox_id`, `execution_id` | 读取已登记执行结果。 |
| `sandbox_exec_cancel` | `sandbox_id`, `execution_id`, `idempotency_key` | 请求取消 Guest 执行；返回实际取消状态。 |
| `sandbox_process_list` | `sandbox_id` | 列出 Guest 进程。 |
| `sandbox_process_kill` | `sandbox_id`, `pid`, `signal`, `idempotency_key` | 向 Guest 进程组发送受控信号。 |
| `sandbox_pty_open` | `sandbox_id`, `executable`, `working_dir`, `rows`, `cols`, `idempotency_key` | 建立 Guest PTY，不是 Host shell。 |
| `sandbox_pty_write` | `sandbox_id`, `pty_id`, `input`, `sequence`, `idempotency_key` | 写入 PTY 字节序列；输入可能触发任意 Guest 命令。 |
| `sandbox_pty_resize` | `sandbox_id`, `pty_id`, `rows`, `cols`, `idempotency_key` | 修改 PTY 尺寸。 |
| `sandbox_pty_close` | `sandbox_id`, `pty_id`, `idempotency_key` | 关闭授权 PTY 会话及其执行资源。 |
| `sandbox_list_files` | `sandbox_id`, `path` | 列举授权工作区目录。 |
| `sandbox_read_file` | `sandbox_id`, `path` | 读取限量文件内容并返回内容hash。 |
| `sandbox_write_file` | `sandbox_id`, `path`, `content`, `encoding`, `expected_sha256`, `idempotency_key` | 条件写入 Guest 工作区文件。 |
| `sandbox_upload_file` | `sandbox_id`, `path`, `artifact_id`, `expected_sha256`, `idempotency_key` | 将已授权上传产物写入 Guest；大文件不经 MCP 内联。 |
| `sandbox_download_file` | `sandbox_id`, `path` | 导出 Guest 文件到短期私有产物。 |
| `sandbox_mkdir` | `sandbox_id`, `path`, `idempotency_key` | 创建工作区目录。 |
| `sandbox_delete_file` | `sandbox_id`, `path`, `idempotency_key` | 删除限定工作区中的文件/目录。 |
| `sandbox_watch_directory` | `sandbox_id`, `path` | 查询工作区目录变更游标；不无限阻塞。 |
| `sandbox_snapshot_create` | `sandbox_id`, `kind`, `idempotency_key` | 编排一致性磁盘 checkpoint 和 VM 状态快照。 |
| `sandbox_snapshot_list` | `sandbox_id` | 列出授权 VM 快照。 |
| `sandbox_snapshot_restore` | `sandbox_id`, `snapshot_id`, `idempotency_key` | 恢复已校验的 VM/磁盘联合快照。 |
| `sandbox_fork` | `sandbox_id`, `idempotency_key` | 克隆独立磁盘和执行身份的新 Sandbox。 |
| `sandbox_network_get` | `sandbox_id` | 读取 Sandbox 网络策略应用状态。 |
| `sandbox_network_policy_set` | `sandbox_id`, `network_policy_id`, `idempotency_key` | 应用经授权网络策略。 |
| `sandbox_metrics_get` | `sandbox_id` | 读取带采样来源和时间的真实指标。 |
| `sandbox_logs_get` | `sandbox_id`, `source` | 读取已脱敏日志。 |
| `sandbox_events_list` | `sandbox_id` | 读取生命周期事件。 |
| `sandbox_operation_get` | `operation_id` | 读取异步 Sandbox operation。 |
| `sandbox_health_check` | `sandbox_id` | 检查执行环境就绪和 Guest Agent 健康。 |
| `sandbox_hibernate` | `sandbox_id`, `idempotency_key` | 休眠/唤醒工作流；休眠包含保存磁盘+VM状态并退出VMM释放内存。 |
| `sandbox_unhibernate` | `sandbox_id`, `idempotency_key` | 休眠/唤醒工作流；休眠包含保存磁盘+VM状态并退出VMM释放内存。 |
| `sandbox_environment_list` | `sandbox_id` | 读取Sandbox绑定、已应用配置版本、失败和重启需求，隐藏秘密值。 |
| `sandbox_environment_bind` | `sandbox_id`, `profile_refs`, `expected_version`, `idempotency_key` | 绑定已授权注入配置；不因为绑定取得未授权Secret的使用权。 |
| `sandbox_environment_unbind` | `sandbox_id`, `profile_id`, `expected_version`, `idempotency_key` | 解除授权配置绑定并安排清理；不声称撤回已复制秘密或外部会话。 |
| `sandbox_environment_refresh` | `sandbox_id`, `idempotency_key` | 重新鉴权并刷新已绑定配置，默认影响后续exec，已运行进程返回restart_required。 |
| `sandbox_exec_read` | `sandbox_id`, `exec_id` | 有界增量读取后台任务stdout/stderr，返回游标、截断和退出结果。 |
| `sandbox_exec_write_stdin` | `sandbox_id`, `exec_id`, `idempotency_key` | 向已有授权Guest执行会话写入stdin，可显式关闭输入；不回显敏感字节。 |
| `sandbox_exec_signal` | `sandbox_id`, `exec_id`, `signal`, `idempotency_key` | 向经boot_id/starttime校验的Guest任务进程组发信号。 |
| `sandbox_pty_read` | `sandbox_id`, `pty_id` | 按游标读取授权PTY，不要求将Guest端口公开。 |
| `sandbox_console_read` | `sandbox_id` | 读取Guest启动串口日志诊断Agent未就绪问题，不提供Host shell或外部VNC。 |

### 31.2 volume

| 工具 | 必需输入 | 业务行为 |
| --- | --- | --- |
| `volume_create` | `name`, `size_mb`, `idempotency_key` | 创建持久卷。 |
| `volume_list` | 无；仍须认证与列表权限 | 列出授权持久卷。 |
| `volume_attach` | `sandbox_id`, `volume_id`, `idempotency_key` | 在支持的状态下编排卷连接；不伪造热插拔。 |
| `volume_detach` | `sandbox_id`, `volume_id`, `idempotency_key` | 在支持的状态下编排卷连接；不伪造热插拔。 |
| `volume_delete` | `volume_id`, `expected_version`, `idempotency_key` | 删除未挂载持久卷，独立高风险授权。 |

### 31.3 project

| 工具 | 必需输入 | 业务行为 |
| --- | --- | --- |
| `project_create` | `name`, `idempotency_key` | 创建长期项目，可为Git、本地目录、归档、产物、空项目或只含测试目标。 |
| `project_import` | `project_id`, `source_type`, `idempotency_key`, `expected_version` | 导入 Git 或已经上传的本地项目。 |
| `project_list` | 无；仍须认证与列表权限 | 列出有访问权限的项目。 |
| `project_get` | `project_id` | 读取长期项目状态。 |
| `project_resolve` | `hints` | 只读匹配项目，不隐式绑定、导入或同步。 |
| `project_archive` | `project_id`, `expected_version`, `idempotency_key` | 项目archive，不因 Sandbox 删除自动触发。 |
| `project_delete` | `project_id`, `expected_version`, `idempotency_key` | 项目delete，不因 Sandbox 删除自动触发。 |
| `project_index_build` | `project_id`, `revision`, `index_kinds`, `idempotency_key` | 构建指定revision/checkpoint的代码、依赖和文档索引。 |
| `project_knowledge_search` | `project_id`, `query`, `revision` | 在已授权版本范围检索并返回来源和freshness。 |
| `project_knowledge_get` | `project_id`, `entry_id` | 读取有来源/版本的索引条目。 |
| `project_index_delete` | `project_id`, `index_id`, `idempotency_key` | 删除授权索引；不删除项目源文件。 |
| `project_environment_bind` | `project_id`, `scope`, `task_kind`, `role`, `profile_id`, `profile_revision_id`, `policy`, `expected_version`, `idempotency_key` | 按项目scope/task/role/target保存环境绑定。 |
| `project_environment_unbind` | `project_id`, `binding_id`, `expected_version`, `idempotency_key` | 解除指定绑定并保留历史。 |
| `project_environment_list` | `project_id` | 查询项目多环境绑定及集合版本。 |
| `project_environment_history` | `project_id` | 读取服务端生成的期望/实测环境与结果历史。 |
| `project_identity_bind` | `project_id`, `identity`, `expected_version`, `idempotency_key` | 验证并绑定稳定项目身份，不以URL或名称自授访问权。 |

### 31.4 repository

| 工具 | 必需输入 | 业务行为 |
| --- | --- | --- |
| `repository_probe` | 无；仍须认证与列表权限 | 分别检查平台仓库登记与授权远端可访问性。 |
| `repository_sync_plan` | `project_id`, `source_manifest_id`, `base_generation` | 生成不覆盖现有工作区的差量同步计划。 |
| `repository_sync_apply` | `project_id`, `sync_plan_id`, `expected_version`, `idempotency_key` | 按校验后的计划和代数原子提交上传变更。 |
| `repository_push` | `project_id`, `repository_id`, `workspace_id`, `source_revision`, `destination_ref`, `idempotency_key` | 向授权Git远端推送指定ref，不由保存动作自动触发。 |

### 31.5 session

| 工具 | 必需输入 | 业务行为 |
| --- | --- | --- |
| `session_open` | `resume_mode`, `idempotency_key` | 一次编排项目/身份、会话绑定、增量同步、任务环境解析、独立工作区和Runtime实检就绪。 |
| `session_get` | `session_id` | 读取业务会话，不是MCP连接。 |
| `session_list` | 无；仍须认证与列表权限 | 列出授权业务会话。 |
| `session_bind_project` | `session_id`, `project_id`, `expected_binding_version`, `idempotency_key` | 更新业务会话的项目绑定并记录依据。 |
| `session_unbind_project` | `session_id`, `project_id`, `expected_binding_version`, `idempotency_key` | 更新业务会话的项目绑定并记录依据。 |

### 31.6 workspace

| 工具 | 必需输入 | 业务行为 |
| --- | --- | --- |
| `workspace_prepare` | `project_id`, `mode`, `idempotency_key` | 恢复指定工作区或从不可变基线生成独立工作副本。 |
| `workspace_get` | `workspace_id` | 读取工作区及保存状态。 |
| `workspace_list` | 无；仍须认证与列表权限 | 列出授权工作区。 |
| `workspace_attach` | `workspace_id`, `sandbox_id`, `idempotency_key` | 绑定/解绑隔离工作区，遵守块设备能力和单写者lease。 |
| `workspace_detach` | `workspace_id`, `sandbox_id`, `idempotency_key` | 绑定/解绑隔离工作区，遵守块设备能力和单写者lease。 |
| `workspace_status` | `workspace_id` | 读取dirty、保存、绑定和租约状态。 |
| `workspace_diff` | `workspace_id` | 比较工作区与显式基线，保留未提交修改。 |
| `workspace_checkpoint` | `workspace_id`, `expected_version`, `idempotency_key`, `target_durability` | 保存文件状态含允许的未提交变化；不是Git commit。 |
| `workspace_restore` | `workspace_id`, `checkpoint_id`, `mode`, `expected_version`, `idempotency_key` | 从代码checkpoint恢复独立工作副本，覆盖需授权。 |
| `workspace_export` | `workspace_id`, `format` | 导出代码或补丁到鉴权产物。 |
| `workspace_commit` | `workspace_id`, `message`, `expected_head`, `idempotency_key`, `repository_id` | 在工作区创建Git commit，不自动推送。 |
| `workspace_merge_plan` | `source_workspace_id`, `target_workspace_id`, `base_revision` | 生成可审阅的三方合并计划。 |
| `workspace_merge_apply` | `merge_plan_id`, `expected_target_generation`, `idempotency_key` | 应用已检查代数和冲突的合并计划。 |

### 31.7 agent

| 工具 | 必需输入 | 业务行为 |
| --- | --- | --- |
| `agent_task_create` | `session_id`, `project_id`, `goal`, `idempotency_key` | 创建持久化Agent任务及独立工作副本；与平台operation分开。 |
| `agent_task_get` | `task_id` | 读取Agent任务状态与产物。 |
| `agent_task_list` | 无；仍须认证与列表权限 | 列出授权Agent任务。 |
| `agent_task_cancel` | `task_id`, `idempotency_key` | 请求取消任务，保留代码检查点。 |
| `agent_run_get` | `agent_run_id` | 读取一个Agent尝试及其独立工作区。 |

### 31.8 operation

| 工具 | 必需输入 | 业务行为 |
| --- | --- | --- |
| `operation_get` | `operation_id` | 读取平台后台任务的持久化状态。 |
| `operation_cancel` | `operation_id`, `idempotency_key` | 请求取消可取消operation，不假设已回滚。 |

### 31.9 debug

| 工具 | 必需输入 | 业务行为 |
| --- | --- | --- |
| `debug_session_start` | `sandbox_id`, `workspace_id`, `adapter`, `program`, `working_dir`, `idempotency_key` | 在Guest内启动Go/Delve或Python/debugpy会话，通过平台代理DAP。 |
| `debug_session_get` | `debug_session_id` | 读取受控调试状态、栈和变量；限制输出。 |
| `debug_session_action` | `debug_session_id`, `action`, `idempotency_key` | 执行continue/pause/step或设置断点，不暴露通用任意Host DAP。 |
| `debug_session_stop` | `debug_session_id`, `idempotency_key` | 停止Guest调试会话并回收adapter，不隐式删除工作区。 |

### 31.10 image

| 工具 | 必需输入 | 业务行为 |
| --- | --- | --- |
| `image_catalog_list` | 无；仍须认证与列表权限 | 列出授权且可见的镜像目录及固定模板修订。 |
| `image_catalog_get` | 无；仍须认证与列表权限 | 读取镜像版本、固定产物和真实工具探测结果。 |
| `image_catalog_set_status` | `image_id`, `catalog_status`, `reason`, `expected_version`, `idempotency_key` | 改变目录可选状态；enabled不等于验证成功。 |
| `image_build_start` | `recipe_revision_id`, `idempotency_key` | 从已保存的不可变ImageRecipeRevision启动隔离VM构建，基础只能是Admin发布模板；接受返回后台构建状态。 |
| `image_build_get` | `image_build_id` | 查询真实构建状态、步骤、引用和清理状态，AVAILABLE只在新产物冷启动验收成功后出现。 |
| `image_recipe_validate` | `recipe` | 校验统一ImageRecipe结构及授权基础模板/资产引用，返回可执行的字段错误，不启动构建。 |
| `image_recipe_create` | `recipe`, `idempotency_key` | 保存基于Admin平台模板的ImageRecipe并生成不可变首修订。 |
| `image_recipe_update` | `recipe`, `idempotency_key`, `recipe_id`, `expected_version` | 按expected_version创建ImageRecipe新修订，保留旧构建输入。 |
| `image_recipe_get` | `recipe_id` | 读取有权限的配方及不可变修订；所有构建凭据仅返回引用。 |
| `image_recipe_list` | 无；仍须认证与列表权限 | 分页读取当前主体有权使用的配方。 |
| `image_search` | 无；仍须认证与列表权限 | 按工具/语言/版本/架构/能力查找实际已验证的可用镜像，返回匹配证据。 |
| `image_versions` | `image_id` | 读取自定义镜像不可变版本，tag变化不改历史计划。 |
| `image_build_list` | 无；仍须认证与列表权限 | 列举授权构建任务及attempt摘要。 |
| `image_build_logs` | `build_id` | 按游标有界读取已脱敏构建日志，标记截断和EOF。 |
| `image_build_cancel` | `build_id`, `idempotency_key` | 请求取消构建并回收其临时VM/卷；返回operation，不假设即时已清理。 |

### 31.11 runtime

| 工具 | 必需输入 | 业务行为 |
| --- | --- | --- |
| `runtime_provider_list` | 无；仍须认证与列表权限 | 列出授权Runtime实例及实测能力；不返回管理凭证。 |
| `runtime_provider_get` | `runtime_instance_id` | 读取单Runtime实例的版本、能力来源和健康状态。 |

### 31.12 environment

| 工具 | 必需输入 | 业务行为 |
| --- | --- | --- |
| `environment_profile_create` | `name`, `spec`, `idempotency_key` | 创建可复用环境Profile及不可变首个修订。 |
| `environment_profile_get` | `profile_id` | 读取Profile当前或指定历史修订。 |
| `environment_profile_list` | 无；仍须认证与列表权限 | 分页列出有权限的环境Profile。 |
| `environment_profile_update` | `profile_id`, `spec`, `expected_version`, `idempotency_key` | CAS创建Profile新修订；历史修订与锁定plan不变。 |
| `environment_profile_archive` | `profile_id`, `expected_version`, `idempotency_key` | 归档Profile，保留已有修订、运行证据与历史绑定。 |
| `environment_analyze` | `project_id`, `project_revision_manifest_id`, `environment_context`, `idempotency_key` | 分析固定代码/测试套件清单，保存可追溯环境需求。 |
| `environment_resolve` | `project_id`, `project_revision_manifest_id`, `environment_context`, `idempotency_key` | 解析任务环境并保存不可变执行plan，不启动Sandbox。 |
| `environment_plan_get` | `plan_id` | 读取不可变ResolvedEnvironmentPlan；不会重新匹配或改写。 |

### 31.13 test

| 工具 | 必需输入 | 业务行为 |
| --- | --- | --- |
| `test_target_create` | `project_id`, `name`, `spec`, `idempotency_key` | 创建项目拥有的测试目标；URL不是项目身份。 |
| `test_target_get` | `project_id`, `target_id` | 读取授权测试目标，凭证只显示引用。 |
| `test_target_list` | `project_id` | 分页列出项目测试目标。 |
| `test_target_update` | `project_id`, `target_id`, `spec`, `expected_version`, `idempotency_key` | CAS更新目标配置，旧run保留其固定目标版本与hash。 |
| `test_target_archive` | `project_id`, `target_id`, `expected_version`, `idempotency_key` | 归档目标并拒绝未授权的新运行，不删除历史产物。 |
| `test_plan_create` | `project_id`, `name`, `spec`, `idempotency_key` | 创建版本化测试矩阵及多角色环境拓扑。 |
| `test_plan_get` | `project_id`, `test_plan_id` | 读取指定测试计划修订。 |
| `test_plan_list` | `project_id` | 列出项目测试计划。 |
| `test_plan_update` | `project_id`, `test_plan_id`, `spec`, `expected_version`, `idempotency_key` | CAS创建新TestPlan修订，不改变历史矩阵与run。 |
| `test_plan_archive` | `project_id`, `test_plan_id`, `expected_version`, `idempotency_key` | 归档测试计划且保留修订、run与证据。 |
| `test_matrix_preview` | `project_id`, `test_plan_id`, `test_plan_revision_id`, `project_revision_manifest_id`, `expected_version`, `idempotency_key` | 展开矩阵、逐角色解析环境并保存有期限的能力预检结果。 |
| `test_run_start` | `project_id`, `preview_id`, `expected_preview_sha256`, `execution_policy`, `expected_version`, `idempotency_key` | 锁定已预检矩阵，启动真实TestRun与隔离子job。 |
| `test_run_get` | `project_id`, `test_run_id` | 读取测试父run、子job、固定环境与产物引用。 |
| `test_run_list` | `project_id` | 分页列出项目真实运行记录。 |
| `test_run_cancel` | `project_id`, `test_run_id`, `expected_version`, `idempotency_key` | 幂等请求取消run与子job，按执行器实际状态收敛。 |
| `test_artifact_list` | `project_id`, `test_run_id` | 读取有授权的测试产物索引与私有资源URI。 |

### 31.14 template

| 工具 | 必需输入 | 业务行为 |
| --- | --- | --- |
| `template_list` | 无；仍须认证与列表权限 | 列举当前身份可见且Admin已发布的平台基础模板。 |
| `template_inspect` | `template_id` | 读取Admin模板指定修订的digest、兼容性和验证证据，不返回磁盘上传/外部源控制权。 |

### 31.15 injection

| 工具 | 必需输入 | 业务行为 |
| --- | --- | --- |
| `injection_profile_list` | 无；仍须认证与列表权限 | 列出当前身份可使用的启动注入配置，仅元数据。 |
| `injection_profile_get` | `profile_id` | 读取注入配置的非敏感字段与秘密引用，不返回值。 |

### 31.16 artifact

| 工具 | 必需输入 | 业务行为 |
| --- | --- | --- |
| `artifact_get` | `artifact_id` | 读取授权测试/构建/导出产物元数据及平台下载引用，不暴露Guest入口。 |

## 32. 标准化配置示例

这些是本版设计合同示例，ID/digest是占位值。它们与配套JSON Schema一致，不能拿占位符声称已部署。凭据由Web管理接口写入，Agent只使用引用。

### 32.1 用户镜像配方

```yaml
# V4 设计契约示例，不是现有产品的可执行配置。
# template ID、revision 和 digest 必须替换为平台 Admin 已发布模板的真实值。
apiVersion: runisle.io/v1alpha1
kind: ImageRecipe
metadata:
  name: rocky-system-debug
  description: 基于平台 Rocky 模板构建开发与系统调试环境
  requestedVersion: "1.0.0"
  labels:
    task: development-debug
spec:
  baseTemplateRef:
    id: tpl-rocky9-x86-64
    revision: 1
    digest: sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
  resources:
    vcpu: 2
    memoryMiB: 4096
    rootDiskGiB: 30
  packages:
    install:
      - name: git
      - name: gcc
      - name: make
      - name: gdb
      - name: strace
      - name: python3
      - name: jq
      - name: device-mapper-multipath
    remove: []
  environment:
    TZ: Asia/Shanghai
  directories:
    - path: /workspace
      mode: "0755"
      owner: root
      group: root
  files:
    - path: /etc/profile.d/runisle-development.sh
      mode: "0644"
      owner: root
      group: root
      content: |
        export TZ=Asia/Shanghai
  sysctl:
    fs.inotify.max_user_watches: 524288
  build:
    timeoutSeconds: 3600
    networkPolicyRef: policy-package-repositories
    credentialProfiles: []
    steps:
      - name: verify-workspace-path
        workingDirectory: /
        timeoutSeconds: 30
        run:
          executable: /usr/bin/test
          args: ["-d", "/workspace"]
  validation:
    checks:
      - name: git-version
        executable: /usr/bin/git
        args: ["--version"]
        timeoutSeconds: 30
      - name: gdb-version
        executable: /usr/bin/gdb
        args: ["--version"]
        timeoutSeconds: 30
      - name: python-version
        executable: /usr/bin/python3
        args: ["--version"]
        timeoutSeconds: 30
  cleanup:
    packageCaches: true
    buildTemporaryFiles: true
  declaredCapabilities:
    - git
    - gdb
    - strace
    - python
# 软件包具体版本由构建时解析并写入 resolved manifest。
# 需要严格重建时使用已验证软件源快照并在 install 项中固定 version。
# image runtime、architecture、kernel、Guest Agent 来源继承模板，不允许在这里覆盖。
```

### 32.2 启动环境与凭据注入

```yaml
# V4 设计契约示例。所有 secret ID 均为占位引用，没有真实密码、Token 或私钥。
# 用户先在 Web 凭据页面录入真实值，再将真实引用关联到本配置。
apiVersion: runisle.io/v1alpha1
kind: EnvironmentInjectionProfile
metadata:
  name: company-development
  description: 项目开发所需普通配置和出站认证
spec:
  scope:
    kind: project
    projectId: project-runisle
  missingRequiredPolicy: block_ready
  refreshPolicy:
    mode: next_execution
  entries:
    - id: timezone
      type: environment
      name: TZ
      value: Asia/Shanghai
    - id: test-service-token
      type: secret_environment
      name: TEST_SERVICE_TOKEN
      secretRef:
        id: secret-test-service-token
        versionPolicy: latest_active
      required: true
    - id: kubeconfig
      type: secret_file
      path: /run/runisle/credentials/kubernetes/config
      mode: "0600"
      owner: root
      group: root
      secretRef:
        id: secret-test-kubeconfig
        versionPolicy: latest_active
      activation:
        - kind: environment
          name: KUBECONFIG
      required: true
    - id: company-git-key
      type: ssh_key
      executionUser: root
      secretRef:
        id: secret-company-git-key
        versionPolicy: latest_active
      knownHostsRef:
        id: artifact-company-git-known-hosts
        digest: sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
      hosts:
        - alias: company-git
          hostName: git.example.internal
          port: 22
          user: git
      keyLifetimeSeconds: 3600
      required: true
    - id: git-noninteractive
      type: environment
      name: GIT_TERMINAL_PROMPT
      value: "0"
    - id: startup-check
      type: init_script
      interpreter: /bin/sh
      shell: |
        test -d /workspace
        test -r "$KUBECONFIG"
      workingDirectory: /workspace
      executionUser: root
      timeoutSeconds: 30
      credentialEntryIds: ["kubeconfig"]
      runOn: ["first_start", "cold_start", "fork", "cold_restore"]
      required: true
# SSH 凭据仅用于 Guest 发起出站认证，不部署 sshd、不创建入站映射。
# secret_file 的实际内容存在 Guest 的凭据 tmpfs；它仍可能进入内存快照。
```

### 32.3 业务执行参考流程

1. Admin上传模板并发布；用户创建镜像配方，`image_recipe_validate`通过后保存，并用`image_build_start`提交构建。
2. 查询构建日志及最终镜像；用户在Web准备EnvironmentProfile和EnvironmentInjectionProfile并绑定项目。
3. Agent通过`project_resolve`及`session_open`找回项目，按任务角色解析镜像、准备Workspace、启动VM并注入授权凭据。
4. `sandbox_exec_start`运行Git/依赖安装/编译，`sandbox_exec_read`读取输出；需要调试时使用PTY或debug工具。
5. 创建/选择TestPlan，预检矩阵，在Guest内测试，按`test_run_get`和`test_artifact_list`读取结果。
6. `workspace_checkpoint`保存dirty/index状态；结束计算保持工作区；后续Session从固定保存点恢复。
7. 多Agent各自Workspace，先`workspace_merge_plan`审阅冲突再按授权`workspace_merge_apply`，不自动push。

## 33. 官方参考与时效性

以下来源支持技术约束；模块拆分、默认方案和验收是RunIsle的设计合同。核对日期2026-12-13，实施时仍需锁定release/commit和SDK版本。

- [MCP协议版本与兼容](https://modelcontextprotocol.io/specification/2026-07-28/basic/versioning)
- [MCP Streamable HTTP](https://modelcontextprotocol.io/specification/2026-07-28/basic/transports/streamable-http)
- [官方MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk)
- [Firecracker vsock](https://github.com/firecracker-microvm/firecracker/blob/main/docs/vsock.md)
- [Firecracker快照](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md)
- [QEMU系统调试](https://www.qemu.org/docs/master/system/gdb.html)
- [libvirt Domain配置](https://www.libvirt.org/formatdomain.html)
- [Ceph RBD独占与fencing](https://docs.ceph.com/en/latest/rbd/rbd-exclusive-locks/)
- [Linux tmpfs与swap](https://docs.kernel.org/filesystems/tmpfs.html)
- [Playwright本地服务](https://playwright.dev/docs/test-webserver)
- [E2B Runtime官方架构](https://github.com/e2b-dev/runtime/blob/main/docs/ARCHITECTURE.md)

**开始执行：** 先检查工作区与已有V3实现，建立迁移和验收状态，然后持续完成上述全部授权范围。不要只返回方案，也不要以真实VM条件缺失为由停止可完成的代码、合同和部署工作。
