# RunIsle V4 领域与状态模型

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

## Session编排合同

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

## 持久化与单写者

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

## REST与并发合同

交付 OpenAPI 3.1、数据库迁移、字段约束、统一错误、cursor分页、过滤/排序、202 operation、Idempotency-Key、expected_version/If-Match。所有变更具有一致的权限和代数校验，列表和对象读取均做租户过滤。

REST资源至少包括：projects、repositories/probe/sync-plans、business-sessions、workspaces/checkpoints/diff/merge-plans、agent-tasks/runs、sandboxes/exec/pty/files、debug-sessions、knowledge、runtime/nodes、volumes/snapshots、storage-profiles、network-policies、operations/events/audit。

新增并区分：admin/base-templates/revisions/uploads/validations/publication；image-recipes/revisions/validate；image-builds/attempts/logs/cancel；custom-images/revisions/catalog；environment-profiles/revisions；injection-profiles/revisions/bindings/applications；secrets/versions/bundles；project-environment-bindings/history；environment-analysis/resolved-plans；test-targets/plans/matrix-previews/runs/cells/attempts/artifacts。

普通Agent MCP读取Credential元数据；Web敏感写入REST端点独立鉴权、掩码和日志策略。文件上传API不允许转换成模板登记API。所有引用校验owner、对象类型、状态、版本和digest；仅ID不可作为授权。

数据库至少覆盖本文件所有独立领域对象，尤其BaseTemplateRevision、RecipeRevision、CustomImageRevision不混成一个templates表权限；SecretVersion与普通EnvironmentProfile不混明文。旧数据迁移保留原ID映射、资源所有者、镜像来源、版本和历史运行证据。

PostgreSQL事务与对象/存储操作以Operation+outbox+临时对象+hash+原子manifest+补偿回收组合，不承诺分布式全局原子性。并发命令/构建/绑定更新做CAS与幂等；GC检查活跃引用和保留期限。软删除、归档、撤销、停用的语义分开。
