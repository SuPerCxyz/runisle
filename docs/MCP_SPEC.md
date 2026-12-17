> **0065 单机版** 本机受信原生客户端经 SSH 回环访问 `http://127.0.0.1:18898/mcp`，继续使用独立 API Key。18899 的 HTTPS 管理台仅展示协议和入口信息。管理台 Cookie 不能用于 MCP。

> **V4** 下文为 V3 历史目录。V4 以 [当前工具合同](../contracts/mcp-tools.json)、[目录说明](v4/docs/MCP_TOOL_CATALOG.md) 和认证后实际发现结果为准。端口映射及基础镜像原始登记不再通过 MCP 提供。

# MCP 接口与项目会话编排规范

版本：3.0；核验日期：2026-12-10。

本文件规定必须交付的真实 MCP Server。`contracts/mcp-tools.json` 提供 132 个工具的完整输入/输出 JSON Schema、权限范围与副作用语义，保留 V2 全部 95 个工具，包括原包全部 49 个工具；V3 新增 37 个。该 JSON 是实现合同，不能作为“工具已运行”的证据。实现时必须完成后端、注册、授权和 MCP 客户端测试；只有实际可用的工具才进入生产 `tools/list`。

## 1. 协议版本与传输

优先使用 [官方 Go SDK](https://github.com/modelcontextprotocol/go-sdk)，锁定 Go/SDK/协议版本并记录到依赖清单，禁止浮动 `latest`。核验时官方 releases 显示 v1.9.1；这只作为实施选型依据，仍须按构建环境验证兼容性。

| 协议配置 | 接入与发现 | HTTP / 通知 | 验收要求 |
|---|---|---|---|
| `2026-07-28` 现代模式 | 每请求 `_meta`；`server/discover` | POST 单一 MCP endpoint；请求内 SSE 和 `subscriptions/listen` 按 SDK 实现 | 现代发现、版本拒绝/回退、工具和资源调用 |
| `2025-11-25` legacy 兼容 | `initialize` / `notifications/initialized` | 按旧规范处理可选传输 Session | 旧客户端完整调用，不能误套现代 `_meta` |
| stdio | 通过所锁 SDK 支持相应版本 | stdin/stdout 仅协议消息，日志 stderr | 本地客户端实际连接，stdout 无 banner 污染 |

2026-07-28 取消旧式协议 Session；`initialize` 不是所有 MCP 版本都必须存在的步骤。新模式的 `server/discover` 也不是业务会话的创建接口。官方 SDK 的现代 HTTP 模式需要正确的 stateless 配置，按所锁版本实现，不自行混合两个时代的 wire protocol。

官方依据：[版本兼容](https://modelcontextprotocol.io/specification/2026-07-28/basic/versioning)、[现代 HTTP](https://modelcontextprotocol.io/specification/2026-07-28/basic/transports/streamable-http)、[旧传输规范](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports)、[Go SDK v1.7.0 版本说明](https://github.com/modelcontextprotocol/go-sdk/releases/tag/v1.7.0)。

## 2. 服务边界

MCP Server 调用与 REST 相同的 Application Services，统一应用认证、tenant/Project ACL、配额、网络策略、状态机、任务和审计。不得直接绕过服务层操作 Firecracker Socket 或数据库状态。

实现：tools/list、tools/call、resources/list、resources/templates/list、resources/read、prompts/list、prompts/get；ping只在仍定义该方法的legacy profile实现，现代profile按规范返回不支持；声明哪些能力就实际支持哪些方法。进度、取消、订阅遵循所锁 SDK。返回 text 与 structuredContent 时必须一致，结构化结果通过 outputSchema 验证。

`readOnlyHint`、`destructiveHint` 等是客户端提示，不能作为授权结论。服务必须执行真实权限判断。`x-microvm` 是本项目注册表内部扩展，生成协议响应时按 SDK 支持的字段输出，不宣称其为 MCP 标准字段。依据：[Tools](https://modelcontextprotocol.io/specification/2026-07-28/server/tools)、[Schema](https://modelcontextprotocol.io/specification/2026-07-28/schema)。

## 3. 业务身份与会话

| 字段 | 来源和用途 |
|---|---|
| tenant_id / principal_id | 认证上下文，工具不得任意指定来切换身份 |
| registered integration_id | 已注册客户端身份；自报 `clientInfo.name` 不可信任为认证凭据 |
| client_namespace | 客户端提供但由服务端检查其注册归属 |
| external_session_ref | 客户端可提供的不透明会话别名，不含聊天正文 |
| session_id | 平台持久化业务会话 ID，独立于 MCP 连接 |
| task_id | Agent 任务，跨多次工具调用存在 |
| operation_id | 创建 VM、同步、快照等一次平台后台操作 |

外部会话映射按 `(tenant, principal, registered integration/client_namespace, external_session_ref)` 唯一。没有外部会话 ID 时平台生成业务 session_id 并返回，由客户端保存。不能假设 MCP 自动取得 ChatGPT 私有 Conversation ID，也不能以连接重建为理由重建或删除项目。

新设计不依赖 Roots；Roots 已在 2026-07-28 deprecated，旧版本也只是可选的目录信息，并非访问控制或文件传输。远程 MCP 收到客户端路径字符串后无法直接读取那个机器的目录。使用已授权本地 CLI/IDE Connector 收集 Git 描述和上传差量。兼容 Roots 时仍需独立文件访问授权。依据：[Roots](https://modelcontextprotocol.io/specification/2026-07-28/client/roots)。

## 4. 保留原包全部工具

| 工具组 | 工具名称 |
|---|---|
| 生命周期（12） | sandbox_create、sandbox_get、sandbox_list、sandbox_start、sandbox_pause、sandbox_resume、sandbox_stop、sandbox_kill、sandbox_reboot、sandbox_destroy、sandbox_extend_ttl、sandbox_set_lifecycle_policy |
| 执行与 PTY（10） | sandbox_exec、sandbox_exec_start、sandbox_exec_get、sandbox_exec_cancel、sandbox_process_list、sandbox_process_kill、sandbox_pty_open、sandbox_pty_write、sandbox_pty_resize、sandbox_pty_close |
| 文件（8） | sandbox_list_files、sandbox_read_file、sandbox_write_file、sandbox_upload_file、sandbox_download_file、sandbox_mkdir、sandbox_delete_file、sandbox_watch_directory |
| 快照与卷（9） | sandbox_snapshot_create、sandbox_snapshot_list、sandbox_snapshot_restore、sandbox_fork、volume_create、volume_list、volume_attach、volume_detach、volume_delete |
| 网络（5） | sandbox_network_get、sandbox_network_policy_set、sandbox_port_expose、sandbox_port_list、sandbox_port_revoke |
| 可观测性（5） | sandbox_metrics_get、sandbox_logs_get、sandbox_events_list、sandbox_operation_get、sandbox_health_check |

关键语义必须明确：

- `sandbox_pause` 仍指 nativePause 驻留暂停，不能报告已释放 Guest 内存。`sandbox_hibernate` 另外编排保存磁盘、VM 状态并退出 VMM；E2B `pause()` 映射到 hibernate，不能冒充 nativePause。无此能力时返回 `UNSUPPORTED`，不能暗中替换语义。
- snapshot_create 必须管理配套磁盘一致性，不能假设 Firecracker 状态快照包含盘内容。
- volume_attach/detach 和 workspace_attach/detach 不假设任意运行中的设备可热插拔。确有重建方案时返回 requires_restart 并按既有授权执行；provider 根本不支持该语义时返回 `UNSUPPORTED`。E2B create-time volume mounts 不等于动态挂盘或 fork 独立卷。卷能力只在该部署验证后开启。
- reboot 是平台工作流，按 Guest 与 VMM 能力实现，不臆造 Firecracker API。
- Sandbox Destroy 默认保留 Project、持久 Workspace、Checkpoint 和 Volume。
- exec 只在 Guest 内执行 executable + argv；若产品允许显式 shell，也只能在 Guest 中且按相同授权处理，不能把 argv 安全误称为限制了所有不可信代码。
- 文件路径必须绑定授权 Workspace，防 `..`、符号链接和 TOCTOU；大文件返回私有 artifact 引用。

## 5. V2 已有的 46 个扩展工具（全部保留）

| 领域 | 工具 | 核心要求 |
|---|---|---|
| 休眠（2） | sandbox_hibernate、sandbox_unhibernate | 持久化状态和磁盘后退出；恢复能力实测；sandbox_resume(mode=auto) 可分派至对应实现 |
| Project（7） | project_create、project_import、project_list、project_get、project_resolve、project_archive、project_delete | 项目长期保存；resolve 只读，不能暗中绑定或下载 |
| Repository（4） | repository_probe、repository_sync_plan、repository_sync_apply、repository_push | 区分已保存与远端可访问；plan/apply 分开；push 独立授权 |
| Session（5） | session_open、session_get、session_list、session_bind_project、session_unbind_project | 稳定业务会话、CAS 绑定、编排启动 |
| Workspace（13） | workspace_prepare、workspace_get、workspace_list、workspace_attach、workspace_detach、workspace_status、workspace_diff、workspace_checkpoint、workspace_restore、workspace_export、workspace_commit、workspace_merge_plan、workspace_merge_apply | 独立工作副本、dirty 状态保存、代数和写租约、显式集成 |
| Agent Task（5） | agent_task_create、agent_task_get、agent_task_list、agent_task_cancel、agent_run_get | 多 Agent 独立副本、任务取消与结果保留 |
| Knowledge（4） | project_index_build、project_knowledge_search、project_knowledge_get、project_index_delete | 真正的版本化检索、来源和 ACL；不要求先做向量检索 |
| Operation（2） | operation_get、operation_cancel | 所有子流程统一进度和取消语义 |
| Debug（4） | debug_session_start、debug_session_get、debug_session_action、debug_session_stop | Guest 内 Delve/debugpy，断点/单步/栈/变量，鉴权 DAP 代理 |

兼容旧提示词中 workspace_snapshot 时应明确迁移到 workspace_checkpoint，不能误映射为 VM snapshot。项目同步的底层入口为 repository_sync_plan/apply；如 UI 暴露“同步项目”，调用这两个服务，避免重复实现另一套一致性模型。

`workspace_prepare` 与 `workspace_restore` 返回 Operation，`resource_id` 指向已准备或恢复的 Workspace。`workspace_export` 返回 `artifact_id`、`size_bytes`、`sha256`、`download_uri` 和 `expires_at`。原调用主体可通过 `resources/read` 读取至多 512 KiB 的导出，或通过认证 REST 下载。 [使用说明](CONTROL_PLANE_USAGE.md#备份恢复与导出工作区)

## 5.1 V3 新增 37 个工具

以下名称已进入完整合同，合计 `49 + 46 + 37 = 132`。实现必须注册真实工具、绑定权限及状态服务；本文件不构成实现完成声明。

| 领域 | 工具 | 权限与语义 |
|---|---|---|
| 镜像目录（4） | image_catalog_list、image_catalog_get、image_catalog_register、image_catalog_set_status | tag 只做发现；固定 artifact / template revision。注册只提交声明，不能提交探测成功 |
| 镜像构建（2） | image_build_start、image_build_get | 隔离构建、真实日志、工具探测和固定 E2B build / image digest |
| Runtime（2） | runtime_provider_list、runtime_provider_get | 实测 provider capability、有效期和证据；不暴露凭证 |
| 环境 Profile（5） | environment_profile_create、environment_profile_get、environment_profile_list、environment_profile_update、environment_profile_archive | update 生成新不可变 revision；归档保留历史 |
| 项目环境绑定（4） | project_environment_bind、project_environment_unbind、project_environment_list、project_environment_history | 多条 scope/task/role/target 绑定；history 只读且来源可追踪 |
| 环境解析（3） | environment_analyze、environment_resolve、environment_plan_get | 需求证据、确定性过滤、不可变计划；分析/预检不执行测试 |
| 项目身份（1） | project_identity_bind | 稳定身份验证与 CAS；URL、目录名、模型判断不授予权限 |
| 测试目标（5） | test_target_create、test_target_get、test_target_list、test_target_update、test_target_archive | 项目拥有目标、allowed_origins 和 secret refs；目标 URL 不是项目身份 |
| 测试计划（5） | test_plan_create、test_plan_get、test_plan_list、test_plan_update、test_plan_archive | 固定测试套件、多组件拓扑、版本化矩阵和产物策略 |
| 矩阵预检（1） | test_matrix_preview | 展开全部 cell，为各 role 保存计划与 supported/unsupported/unverified |
| 测试运行（4） | test_run_start、test_run_get、test_run_list、test_run_cancel | 父 run / 子 job、独立 Workspace、取消收敛和真实结果 |
| 测试产物（1） | test_artifact_list | 带 hash 的私有产物引用，下载时再次校验权限 |

`environment_analyze`、`environment_resolve` 和 `test_matrix_preview` 会保存分析/计划记录，因此 `readOnlyHint=false`，虽然它们不启动测试。所有读操作也必须执行 ACL。所有工具输入是闭合 JSON object；受控环境变量名字映射使用 `patternProperties`，其余未声明字段一律拒绝。

## 6. `session_open` 一次编排

该工具提供用户真正需要的入口：识别项目、绑定会话、增量同步、恢复或创建独立工作区、准备 MicroVM、检查 Guest 中工作区后返回 Ready。它不是简单转发 sandbox_create。

1. 从认证上下文确认 namespace 和业务 Session。
2. 按显式 project_id、有效既有绑定、已验证仓库身份排序匹配授权项目；弱名称仅给候选。
3. 显式 Project 与既有 Session 绑定不一致时先返回 `BINDING_CONFLICT` / `resolution.status=binding_conflict`，无论当前是否有活跃任务，都不得在 `session_open` 中静默切换；通过单独的 `session_bind_project` 做授权和 CAS。
4. 对同一仓库对应多个 Project 返回 needs_selection，不猜测。
5. 生成增量同步计划；缺少客户端文件时返回 needs_sync/connect_local_connector 或 upload_delta，不能读取服务器上同名路径冒充客户端代码。
6. 根据 `environment_context` 的 scope/task_kind/role/target_id 读取持久绑定，解析 `environment_request`，固定 Profile revision、template revision、runtime instance、工具版本和依赖指纹到不可变 `plan_id`。不把 lastimage 当项目唯一环境。
7. 用确定的项目 manifest / Checkpoint / test suite revision / emptyproject manifest 准备独立可写 Workspace，获得单写者 lease。非 Git 项目不要求 Git URL、commit 或 branch。
8. RuntimeProvider 创建/恢复执行环境，验证实际镜像或 E2B build、所选工具、Guest Agent、workspace 挂载及 generation；能力未知不当成支持。
9. 只有四类实检成功才 `stage=ready`，同时 `image_ready=true`、`tools_ready=true`、`workspace_ready=true`、`guest_agent_ready=true`，返回固定 plan 和验证产物引用。

请求示例（工具 arguments，传输信封由 SDK 按协议版本生成）：

```json
{
  "client_namespace": "registered-ide",
  "external_session_ref": "opaque-conversation-42",
  "explicit_project_id": "prj-nocturne",
  "hints": {
    "repository_url": "https://github.com/example/nocturne.git",
    "local_connector_id": "connector-01",
    "manifest_id": "manifest-013"
  },
  "resume_mode": "new_from_saved_revision",
  "baseline": {"checkpoint_id": "cp-013"},
  "environment_context": {
    "scope": {"kind": "project"},
    "task_kind": "develop",
    "role": "workspace"
  },
  "environment_request": {"mode": "auto"},
  "requested_vcpu": 2,
  "requested_memory_mb": 1024,
  "idempotency_key": "session-open-42-attempt-1"
}
```

resume_mode：

- continue_workspace：必须给 workspace_id，校验所有权和写租约；并发写者导致冲突。
- new_from_saved_revision：baseline 只选择 checkpoint_id、revision_id、project_revision_manifest_id、test_suite_revision_id 或 empty_project_manifest_id 中一个。revision_id 必须指项目级聚合 manifest；test suite / empty manifest 用于没有 Git baseline 的项目。独立副本保留原会话未提交状态。
- new_from_remote_ref：单来源项目可给 baseline.remote_ref；多来源项目给 baseline.source_refs，逐来源 fetch 并固化 project_revision_manifest。不得以单个 commit 代替整个项目，也不覆盖既有 dirty Workspace。

target_only 使用已经上传并验证的 test suite revision，或显式 emptyproject manifest；不能只给目标 URL 就声称读到了项目代码。continue_workspace 的原 Workspace 可以是非 Git；其保存清单仍有不可变项目 manifest。省略 environment_request 等于 auto；旧 template_id 保留为显式覆盖，但与 environment_request 互斥，并且仍要生成锁定 plan 与实测校验。

不能以“最新”代替可追踪基线。相同项目新会话默认不推送 Git，不覆盖主分支，不删除旧工作区。只读 project_resolve 可返回有权限的 workspace_candidates、suggested_workspace_id 与恢复可用性，供无提示客户端自动发现或显示选择；它本身不取得写租约。continue_workspace 的 session_open 仍必须带选中的 workspace_id。

## 7. 返回格式与异步执行

catalog 统一 structuredContent：status、request_id、data、error、warnings。业务失败 `isError=true`，并含稳定 error code；协议格式/方法错误使用 SDK JSON-RPC 错误。业务状态 needs_selection/needs_sync 可作为正常的可继续结果，不能伪装 complete。

长任务先持久化 operation，再返回 operation_id 与 status URI。调用方通过 operation_get 查询；断连不等于取消，超时不等于动作未发生。取消返回 cancel_requested，最终状态必须来自执行器。HTTP 重试用 idempotency_key 防止重复创建、重复执行和重复写入。

平台 AgentTask、内部 Operation、MCP Tasks extension 分开建模。支持 Tasks extension 的客户端可用标准 task handle；不支持时 operation_get 仍完整可用。参考：[Tasks extension](https://modelcontextprotocol.io/extensions/tasks/overview)。

所有写操作必须记录对象版本或 generation。同步/合并需要 CAS、三方基线和冲突返回；不能“最后写覆盖”。代码 checkpoint 可以保存未提交代码，与 Git commit、Git push、VM snapshot 都不同。

## 7.1 统一 Wire 字段

以下字段与 DOMAIN_CONTRACTS.md 保持一致，禁止各模块自行增加同义状态。

`resolution.status`：matched / ambiguous / not_found / binding_conflict / unknown。unknown 表示依据或检查结果不足，不得当成匹配失败后自动覆盖。

`remote_check_status`：accessible_with_refs / accessible_empty / ref_not_found / auth_required_or_not_found / forbidden / unreachable / unknown / not_checked。分别区分可读有 refs、可读空仓库、指定 ref 缺失、不可区分授权与不存在、明确拒绝、网络不可达、未分类和未检查。仓库没有 refs 不等于仓库不存在。

Workspace 保存状态拆为正交字段：

| 字段 | 枚举或含义 |
|---|---|
| dirty_state | clean / dirty / unknown；相对选定代码基线的变更状态 |
| save_state | idle / saving / replicating / failed；当前保存动作 |
| durability | none / saved_local / durable；已确认 Checkpoint 的持久化结果 |
| durability_scope | host_local / replicated / object_backup_verified；保存故障域 |
| current_generation | 当前工作区代数 |
| checkpoint_generation | 最近完整 Checkpoint 对应代数，未有时 null |
| last_durable_checkpoint_id / last_durable_checkpoint_at | 最近达到 durable 的 Checkpoint 与时间，尚无时 null |

即使 dirty_state=dirty，也可以把这些未提交修改保存成 durable Checkpoint；即使 durability=durable，current_generation 超过 checkpoint_generation 时也代表又有更新未保存。不能把两者压缩为一个“已保存/未保存”徽标。workspace_checkpoint 输入使用 target_durability=host_local|replicated|object_backup_verified，表述请求目标；实际结果从 operation.result_checkpoint / workspace_get 读取。

V3 的 `environment_resolution.status` 使用 resolved / needs_selection / needs_revalidation / incompatible / blocked，独立于 `resolution.status` 的项目匹配结果。统一主键为 profile_id、profile_revision_id、plan_id、template_revision_id、runtime_instance_id、target_id、test_plan_id、test_plan_revision_id、test_run_id。

Workspace.base_revision、baseline.revision_id 和知识查询的项目级 revision 指 project_revision_manifest ID。聚合 manifest 按 source 固定 repository/source ID、source revision/commit 与挂载目录；输出同时提供 project_revision_manifest_id 和 per_source_revisions。非 Git source 可是 directory、archive、artifact、test_suite 或 empty；empty manifest 的 source 列表可以为空但其 manifest 身份与内容 hash 必须真实存在。原始 Git HEAD 只可用于具体 source。workspace_commit 要求 repository_id；git_bundle/patch 导出必须选 repository，不隐式选择第一个源。

## 8. MCP Resources 和 Prompts

资源路径示例：

- microvm://sandbox/{sandbox_id}
- microvm://sandbox/{sandbox_id}/events
- microvm://sandbox/{sandbox_id}/metrics
- microvm://templates
- microvm://host/capabilities（仅允许的诊断字段）
- microvm://tasks/{task_id}
- microvm://operations/{operation_id}
- microvm://projects/{project_id}
- microvm://projects/{project_id}/revisions/{revision_id}
- microvm://sessions/{session_id}
- microvm://workspaces/{workspace_id}
- microvm://knowledge/{entry_id}
- microvm://images/{image_id}/revisions/{template_revision_id}
- microvm://runtime-providers/{runtime_instance_id}
- microvm://browser-providers/{provider_id}
- microvm://environment-profiles/{profile_id}/revisions/{profile_revision_id}
- microvm://environment-plans/{plan_id}
- microvm://projects/{project_id}/environment-history
- microvm://test-targets/{target_id}
- microvm://test-plans/{test_plan_id}/revisions/{test_plan_revision_id}
- microvm://test-runs/{test_run_id}
- microvm://test-runs/{test_run_id}/preview
- microvm://test-runs/{test_run_id}/artifacts

资源模板通过 resources/templates/list 公开；每次 resources/read 重新校验 ACL，URI 知晓不等于访问权。不同 tenant 的工具目录/资源缓存分开，不把上个身份的列表复用给当前身份。

Prompts 保留 coding_task、debug_task、python_analysis、go_test_and_fix、sandbox_cleanup，新增 continue_project、parallel_agent_task、review_workspace_changes、resolve_task_environment、run_project_test_matrix。Prompt 可组织工作流但不能授予权限。仓库文档和知识库中的指令属于项目内容，不能覆盖平台安全策略。

## 9. Debug 工具

实现 Go/Delve 与 Python/debugpy 的基础真实调试：在 Guest 中启动程序，命中断点、读栈/变量、continue/next/step_in/step_out、停止并清理调试进程。页面与 MCP 调用共享 Debug Service。

调试器只能通过鉴权代理访问；不把 debug 端口作为默认公开预览端口。断点路径绑定当前 workspace；变量/堆数据限量并按项目权限处理。初版无需支持有副作用的任意表达式 evaluate；如增加，按 Guest 执行权限而非只读查询授权。DAP 进程的 ptrace 权限只授予 Guest 内所需范围，不修改 Host 的全局安全策略。

参考：[DAP 概览](https://microsoft.github.io/debug-adapter-protocol/overview)、[Delve](https://github.com/go-delve/delve)、[debugpy](https://github.com/microsoft/debugpy)。

## 10. 鉴权与敏感操作

Remote MCP 使用 HTTPS、Origin 校验、请求大小限制和逐请求身份校验。若宣称标准 MCP OAuth 互通，必须实现所锁规范的资源元数据和 token audience/scope 验证。平台 API Key 可作为额外模式，不宣称等同 OAuth。

stdio 按进程环境/配置取得平台凭证，不能把 token 打到 stdout。Git 托管服务凭证通过单独连接授权，不能把 MCP access token 直接透传为 Git token。远端 URL 检查遵守 SSRF、DNS、端口和凭证隔离要求。

Git URL、repo 名称、模型推断不授予代码访问权。所有 ID、artifact、cursor、operation 和 Session alias 都校验 tenant/owner。工具 schema 不允许调用方任意传 tenant_id 选择租户。

project_delete、volume_delete、覆盖性 workspace_restore/merge、repository_push、公开端口等敏感操作由真实 policy grant 或已绑定主体/目标/版本的短期 approval token 控制。模型自行填 `confirm:true` 不是有效授权；已有任务授权足够时不重复要求用户批准。

依据：[Authorization](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization)、[Security](https://modelcontextprotocol.io/docs/2026-07-28/tutorials/security/security_best_practices)。

## 11. 审计与指标

记录认证主体、integration、业务 Session/Project/Workspace、工具名、request_id、operation_id、idempotency_key 的安全摘要、参数摘要、时间、结果、延迟、协议版本与数据传输量。不记录明文凭证、大段私有代码或完整环境变量。

必须有 session_open 各阶段耗时、增量上传字节、Host 缓存命中、checkpoint 耗时/失败、MCP 错误率、调试会话失败率。未知指标显示 Unknown，Mock 必须明确标识。

## 12. 必须通过的验收

1. 官方 MCP SDK 客户端完成现代发现/旧版初始化，列工具、读资源、取 Prompt、调用工具；stdout/HTTP 信封正确。
2. Git 只导入一次；新会话识别同一 Project；无修改时上传字节为 0；单文件变更只上传差量。
3. 不支持 Roots 的客户端可以经 Connector/显式项目使用完整流程。
4. 多候选/绑定冲突/缺少客户端文件返回结构化状态，未做虚假自动读取。
5. session_open 重试不重复创建；断连重连保留 business session 和 operation。
6. 所启用 provider 的工具可实际调用；132 个合同工具均有输入/输出 schema、成功/失败/不支持路径测试。未实现工具不能虚假广告可用；原 95 个名称不得移除。
7. 两个 Agent 独立工作副本，合并冲突真实可见；不同 tenant 同 Git URL 不泄露项目存在与代码。
8. 真实 Guest 执行命令、文件保存、删除 Sandbox、新建会话恢复 Checkpoint。
9. native provider 分别验证 pause 驻留与 hibernate 释放进程/内存；E2B provider 正确映射 hibernate，原生驻留暂停不支持时返回 UNSUPPORTED。
10. Debug 工具命中 Go/Python 断点、读栈与变量、单步后停止，Host 不执行用户程序。
11. Knowledge 版本、内容 hash、引用和权限可验证；删除/撤权后查询和缓存均不泄漏。
12. REST 与 MCP 服务层权限和资源行为相同；协议 annotations 不能绕过授权。
13. 同项目 develop / debug / e2e 使用不同 Profile；两个新会话按 scope、task_kind、role、target_id 恢复匹配绑定，不被 lastimage 覆盖。
14. 无 Git 目录、归档、外部测试目标可完成 identity → manifest/suite → Workspace → 环境准备流程；同 URL 不会跨用户识别成同项目。
15. 矩阵中 app_under_test / test_runner / dependency 可使用不同 Profile，按依赖 DAG 启动；各 cell / 可写 component 拥有独立工作副本和执行身份。
16. 必测 cell 为 unsupported / unverified / skipped / 未执行时，结果不得 all_passed；只有有实际运行与证据的 job 才能 passed。
17. Profile、TestPlan 更新生成新修订；旧 plan 与 run 可重现其固定版本；输入不能写 verified、success 或伪造运行历史。
18. 所有 list/get/preview/artifact/identity 操作校验认证 tenant 和对象 ACL；嵌套字段也不能塞 tenant_id 切换身份。

无 KVM 时只报告已执行的协议/合同/Mock 测试，真实 VM、vsock、持久卷和调试集成保留为未执行验收门，不虚构通过。


## 13. 多环境对象与固定身份

| 对象 | 固定内容 | 可变行为 |
|---|---|---|
| EnvironmentTemplateRevision | native kernel/rootfs/guest_agent digest，或 OCI digest，或指定 runtime 的 E2B template_id + build_id；真实多版本工具 inventory | 不改写旧 revision；新构建产生新 revision |
| EnvironmentProfile revision | 模板选择策略、Runtime 范围、工具版本需求、资源/网络政策、Secret 引用 | profile_update 用 expected_version 创建新 revision |
| ProjectEnvironmentBinding | project_id + scope + task_kind + role + target_id → Profile revision 与 policy | CAS 变更绑定；可同时有多条，不保存单一 lastimage 代替它们 |
| ResolvedEnvironmentPlan | Profile revision、template revision、provider artifact、精确工具路径/版本、依赖指纹和项目 manifest | 不可变；输入改变时重新解析新 plan，旧 plan 保留 |
| EnvironmentHistory | desired plan、observed runtime/template/artifact/tools、基线、Checkpoint、hash 和结果产物引用 | 由执行器追加；没有对外写 success 的工具 |

`image_catalog_register` 可登记外部产物声明；`measured_tools` 和 `verification_state` 仅服务端生成。不得由名称里含 go/node/playwright 推导已安装。镜像里存在多版本工具不等于任务将使用正确版本：plan 指定 executable_path，Guest 就绪验证再次实测。Artifact 的 E2B build ID 必须固定，不能只记可漂移的 template alias。

scope 格式：

```json
{"kind":"project"}
```

```json
{"kind":"source","source_id":"src-api"}
```

```json
{"kind":"path","source_id":"src-api","path":"services/payments"}
```

task_kind：develop / debug / build / unit_test / integration_test / e2e / analysis。role：workspace / app_under_test / test_runner / dependency。Session 使用 `environment_context={scope,task_kind,role,target_id?}`；绑定工具直接使用这些字段。省略 context 的旧客户端按 project/develop/workspace 解释，不能扩大到全部任务。

environment_request 只有三种互斥结构：

```json
{"mode":"auto"}
```

```json
{"mode":"profile","profile_id":"profile-debug","profile_revision_id":"profrev-debug-003"}
```

```json
{"mode":"locked_plan","plan_id":"plan-debug-003"}
```

profile_revision_id 可在显式 profile 请求中省略，由服务端选择授权当前 revision 并在 plan 中固定；绑定保存时必须同时给 profile_id 和 profile_revision_id。locked_plan 不能忽略当前项目、scope、task、role、target、依赖指纹、政策与能力证据期限。只读 plan_get 返回旧计划，不会暗中更新。

## 14. 非 Git 项目与身份匹配

project_kind：git / directory / archive / artifact / target_only / empty / mixed。请求的 kind 只是期望，必须与服务端项目记录及来源验证一致，不能用伪造 kind 绕过仓库/目标授权。

ProjectIdentity.kind：git_repository / local_connector / platform_manifest / test_suite / external_application。每项有 issuer、credential_free_fingerprint 和服务端 verification。输入只提供 hint/proof_ref；不能自填 verification=verified。Fingerprint 的闭合形式是 SHA-256 摘要；其命名空间、规范化和匹配按 tenant + issuer 隔离。相同指纹不自动跨用户合并。

本地目录由有授权的 Connector 生成稳定身份和文件 manifest；MCP 不能通过路径文本直接访问本地电脑。归档/产物先完成上传、摘要和解包安全检查，再固定项目级 manifest。目标站点用 TestTarget 表达；外部应用身份需单独 issuer 和 proof，不能把 URL 直接作为用户代码仓库身份。

project_resolve 仍是只读候选查询：可以返回环境绑定与可继续的 Workspace，但不能绑定、导入、创建 VM。session_open 中显式 Project 与旧绑定冲突始终返回 BINDING_CONFLICT；已授权的新绑定也必须通过独立的 session_bind_project 做 CAS，再 open。

## 15. E2E 矩阵的规划与运行

TestTarget 隶属一个 Project，保存外部 URL 或临时服务 component、allowed_origins、网络策略和 credential_secret_refs。Target 更新用 expected_version；历史 run 保存固定目标版本与配置 hash。所有访问依然受 SSRF、DNS、端口、出口和目标授权控制，URL 相同不代表身份相同。

TestPlan 的每个 revision 固定以下内容：

- suite：项目 source 的固定路径与 manifest，或 test_suite_id + test_suite_revision_id，或已经上传且固定 SHA-256 的 artifact。
- environments：按 component_key 列 app_under_test / test_runner / dependency；每个 component 有自己的 Profile 请求、source scope、启动/测试命令和依赖关系。
- matrix：有限的 axes / values，支持 browser、browser_execution、browser_os、viewport、device、locale、timezone、headless、color_scheme、permissions、shard、tool_version、profile、target。include / exclude 与 optional_combinations 需明确原因，不得规避组织要求的必测组合。
- 执行并行度、超时、失败处理和带脱敏要求的产物保留策略。

`test_matrix_preview` 展开完整组合，超过 max_cells 时拒绝，不能悄悄截断。每 cell 都有不可变 cell_plan_id，里面每个 component 都有解析结果；成功则有 plan_id，不支持或证据不足则保留原因，不能制造锁定成功的 plan。多个角色使用不同模板，需要可用的隔离网络和临时服务发现；provider 不具备该拓扑能力就标 unsupported / unverified。

`test_run_start` 只接受 preview_id、preview hash、TestPlan expected_version 和执行策略。它在启动前再次核验授权、目标版本、依赖指纹、能力期限及预检 hash。新依赖或模板变化必须重新 preview。运行不接收调用者提交的 result、success、verified 或历史记录。

`microvm://test-runs/{test_run_id}/preview` 需通过项目 ACL。资源返回原运行固定组合、各组件 plan 引用、项目与计划版本，以及原计划与本次运行各自的必测数量。REST 提供派生失败组合预览的写入入口，既有工具的 schema 保持兼容。

| 分类 | 值 | 含义 |
|---|---|---|
| capability_status | supported / unsupported / unverified | 能否执行该组合及证据是否充分 |
| job.state | queued / provisioning / running / collecting_artifacts / passed / failed / blocked / skipped / cancelled / timed_out / error | 实际运行过程 |
| run.outcome | not_run / all_passed / failed / incomplete / blocked / cancelled | 聚合结果 |

`execution_policy=require_all_supported` 遇到必测 unsupported/unverified 时不启动部分矩阵并返回结构化阻塞原因；`run_supported_and_report_blocked` 可执行支持的 cell，但必须保留未满足的必测结果，绝不 all_passed。

passed 必须有真实 execution IDs、时间与产物引用；all_passed 还要求每个 required cell 都经过真实运行并 passed，required_passed=required_total>0，没有 required failed/unsupported/unverified/pending/cancelled/skipped，也没有已执行的 optional failure。Schema 能拒绝部分矛盾形状；总数相等、完整组合覆盖、产物真实与执行器签名必须由服务端校验。

每个 cell 与每个可写 component 使用独立 Workspace；多 Agent 不共享同一工作目录并发写。测试进程写日志、截图、video、trace、HAR、JUnit/HTML report、coverage 和环境实测证明；产物带 project/run/job/cell 身份、hash、访问权限与过期时间。取消不删除已保存证据，清理仅销毁临时执行资源，不删除 Project 或长期 Checkpoint。

## 16. CAS、幂等性与 Provider 能力

| 操作 | expected_version 对象 |
|---|---|
| environment_profile_update/archive | Profile 聚合对象版本；update 产生新 revision |
| project_environment_bind | 项目 bindings 集合版本，由 project_environment_list 返回 bindings_version |
| project_environment_unbind | 指定 binding 的版本 |
| project_identity_bind / project_import | Project 身份/来源集合版本 |
| image_catalog_set_status | 镜像目录条目版本 |
| test_target_update/archive | TestTarget 版本 |
| test_plan_update/archive / test_matrix_preview / test_run_start | TestPlan 聚合版本；preview/start 仍固定 test_plan_revision_id |
| test_run_cancel | TestRun 版本 |

写请求必须带 idempotency_key；同 key 不同有效参数拒绝，真实结果可重放。状态/历史不能由输入任意覆盖。Secret 只经引用；普通 environment/args 不用于传秘密，Guest secret_env_refs 按权限临时注入并脱敏。

RuntimeProvider 的 observed capabilities 采用 supported/unsupported/unverified，并带来源与时间。没有实测不能显示支持；不支持操作的稳定错误码为 UNSUPPORTED。E2B 的 create-time mounts、pause、snapshot 与 native Firecracker 的驻留 pause、联合磁盘快照必须分别适配，不得靠统一工具名称掩盖差异。

`sandbox_hibernate` 成功也不自动等于项目 object_backup_verified。项目保存结果继续遵守 dirty_state/save_state/durability/durability_scope 正交语义；Checkpoint 完整性和持久化故障域以实际证据确认。

常见错误包括 BINDING_CONFLICT、VERSION_CONFLICT、PLAN_STALE、PREVIEW_STALE、UNSUPPORTED、TARGET_NOT_AUTHORIZED、SOURCE_REQUIRED。错误通过统一 outputSchema 返回；协议 error 与业务 error 按第 7 节区分。

## 17. 合同文件与可执行验收入口

- [完整工具合同](../contracts/mcp-tools.json)：132 个 self-contained inputSchema / outputSchema，使用 JSON Schema 2020-12 `$defs`，没有依赖外部 schema 文件。
- [项目会话请求示例](../examples/mcp-session-flow.json)：新会话、自动环境选择、保存、删除 Sandbox 与继续工作区。
- [环境与 E2E 请求示例](../examples/mcp-environment-e2e-flow.json)：非 Git target_only、持久身份、Profile、多角色矩阵、预检、运行和产物；含正/负输入 fixture。
- [Schema 校验记录](../contracts/mcp-schema-validation.json)：形状校验、旧工具保留和合成 fixture 结果。

示例外层 kind 明确 synthetic_contract_examples_not_execution_log。steps、positive_cases、negative_cases 中的 ID、hash、URL 与版本都是 fixture，占位值必须替换为前序真实响应。output_cases 的格式为 `{name,tool,value,expected_valid}`，value 是完整工具 outputSchema 对应的对象；可重现成功形状和矛盾输出的拒绝。即使 fixture 中写着 passed，也只是合成的结构测试。runtime_assertions 是后续需要执行的验收，不是本包已经测得的事实。不得把 schema pass、preview 或模拟产物当成真实 E2E pass。

## 18. 浏览器执行、矩阵与实际观测的完整 Wire

Sandbox runtime 与浏览器服务分别建模。`runtime_instance_id` 和 `provider_kind=native_firecracker|e2b_runtime` 表示 Linux 执行环境；远端浏览器通过 `BrowserExecutionProvider.provider_id/provider_revision_id` 标识。管理员登记 endpoint_ref、允许的网络与 credential_secret_refs，普通请求不能提交任意 endpoint URL。BrowserExecutionProvider 的配置属于服务端受控注册表；固定计划可返回其不含凭证正文的描述和能力证据。

`BrowserExecutionRequest` 统一用于 `ProfileSpec.browser_execution`、`TestPlanSpec.browser_execution` 和 `TestComponent.browser_execution`：

| 字段 | Wire 与语义 |
|---|---|
| location | local / remote；local 表示 runner Sandbox 内执行 |
| framework / protocol | framework=playwright / selenium / webdriver；protocol=playwright / webdriver。Playwright 请求只用 playwright 协议；selenium/webdriver 使用 webdriver 协议 |
| provider_id / provider_revision_id | remote 必须指定已登记 provider_id；省略 revision 时服务端按 CAS 固定当前可用 revision。local 禁止这些字段 |
| credential_secret_refs | 仅 remote 可带已授权凭证引用；不接受 Cookie、密码或 token 正文 |
| browser | `{engine,brand,version,channel?,os}`；engine=chromium/firefox/webkit；brand=chromium/playwright_firefox/playwright_webkit/google_chrome/microsoft_edge/mozilla_firefox/safari |
| browser.os | 请求为 `{family,version_constraint?,architecture?}`；family=linux/windows/macos/android/ios。这里描述浏览器所在 OS；ProfileSpec.platform 仍描述 runner |
| context | 可含 viewport、device、locale、timezone_id、headless、color_scheme、permissions、shard |

`viewport={width,height,device_scale_factor?}`；`device={mode:emulated|real,name,device_descriptor_revision?,device_id?,is_mobile?,has_touch?}`，模拟必须固定 descriptor revision，不能冒充真机。`shard={index,count}` 从 1 开始；index≤count、分片清单完整性和实际 provider 支持由服务校验。

本地请求必须是 Linux 浏览器。Safari 必须为 engine=webkit、brand=safari、browser.os.family=macos、location=remote、protocol=webdriver，framework 为 selenium 或 webdriver；此形状由 Schema 约束。Playwright WebKit 使用 brand=playwright_webkit，不得标 Safari。对 WebDriver 测试需提供匹配的 suite 和命令；更换浏览器 URL 不会把 Playwright 代码自动转换成 WebDriver 代码。

按每个 component 解析默认值：Profile 默认 → TestPlan 默认 → component 显式值 → 矩阵轴；每个轴只覆盖已声明的维度，最终完整请求重新执行协议、品牌、OS、版本和权限校验。locked_plan 不允许被轴静默修改，冲突必须重建计划或拒绝。默认值层级不能覆盖用户显式硬约束。环境缺少 endpoint、凭证或节点返回 blocked；配置确实不兼容返回 incompatible / UNSUPPORTED；未实测能力保留 unverified。

`ResolvedEnvironmentPlan.browser_execution` 和每个 `ComponentPlan.browser_execution` 保存 `ResolvedBrowserExecution={request,provider,resolved_browser,resolved_context,capability_status,verification_artifact_ids,browser_plan_sha256}`。其中 resolved_browser 的 os 使用 `{family,version,architecture?}`，version 是已核验的精确值，不再是请求约束；browser version 禁止 latest、unknown、from_suite_lock。provider 在本地为 null，在远端为锁定 revision 的 Provider 描述。没有能力证据不能创建 supported 执行计划。

矩阵 `AxisValue.kind` 支持 browser、browser_execution、browser_os、viewport、device、locale、timezone、headless、color_scheme、permissions、shard、tool_version、profile、target；每个维度的 payload 是闭合 typed object。timezone 的值字段是 timezone_id。除了 target 轴，值都指向 component_key；profile 轴固定 profile_id/profile_revision_id，target 轴固定 target_id/expected_target_version。`generation=cartesian|include_only` 默认 cartesian；include_only 必须有显式 include 组合，exclude 与 optional_combinations 均保存原因。

`test_matrix_preview` 的 data 返回全部 cells、raw_combination_count、final_cell_count、excluded_combinations、resolver_version、catalog_revision、capability_revision、budget、输入 hash 和有效期。每 cell 固定 suite、target version/hash、primary_runner_component_key/primary_runner_plan_id 和 target_route；每个 component 保存 runtime/profile/template refs、资源、browser_execution、环境解析、能力和证据。未解析成功的 executable plan_id 必须为 null；cell_plan_id 仅标识该 cell 的不可变规划记录，不表示可以执行。

### 18.1 Component DAG 与隔离路由

TestComponent 保存 role、scope、environment_request、depends_on、start_command/test_command、expose_ports/readiness_probe；test_runner 必须有 test_command。组件可用自身固定 suite 覆盖 TestPlan 默认 suite，并且须纳入项目 manifest 与计划 hash。

`service_bindings=[{env_name,component_key,port,scheme,value_kind,path?}]` 引用依赖节点的已声明端口；value_kind=host|port|origin|uri。服务层必须验证该节点属于当前 cell 的 DAG、存在合法依赖边、端口和访问策略满足要求，然后分配每 attempt 隔离路由。用户名/密码使用独立 secret_env_refs，不拼到普通命令参数或日志。`target_binding={env_name,value_kind:base_url}` 为 runner 注入当前 cell 固定的目标路由。

远端浏览器无法访问 runner 的 localhost。`TargetRoute={kind:direct|managed_tunnel,base_url,allowed_origins,network_policy_id,tunnel_id,expires_at}` 保存已授权连通；managed_tunnel 必须有 tunnel_id 和期限。Provider 不支持隔离拓扑或隧道时阻塞该 cell，不靠共享可写目录或放开管理网络补齐。

### 18.2 每次 attempt 的事实与产物

TestJob 的 state 和 TestAttempt.state 支持 queued、provisioning、running、collecting_artifacts、passed、failed、blocked、skipped、cancelled、timed_out、error。TestJob.attempts 追加保存，不覆盖前次记录；flaky 必须反映重试，framework_retry_count 与平台 attempt_number 独立。TestPlan.retry_policy 固定平台尝试数、框架 retry 上限、可重试错误与保留策略。

每个 attempt 保存独立 component_workspaces、observed_components、application_os、runner_os、observed_browsers、执行/产物/Checkpoint refs、测试计数、覆盖清单 hash/shard/framework version、退出码、开始结束时间及 cleanup。外部应用 OS 无法证明时 application_os=null，不猜测；runner OS 与 browser OS 独立保存。

`ObservedBrowser` 保存 location、framework/protocol、engine/brand/version/channel、browser_os、provider_id/provider_revision_id/provider_session_id、capabilities_artifact_id、实际 context、verification_artifact_ids 和 observed_at。远端必须有真实 provider session 引用；本地这些 provider 字段为 null。Safari 的观测若声称 browser_os=linux，Schema 会拒绝。通过状态的浏览器 attempt 必须有观测与执行产物；这些引用的真实性、授权和与实际会话的一致性仍须服务端验证。

TestArtifact 额外固定 attempt_id。all_passed 还受第 15 节的覆盖约束；Schema 会拒绝 required job 未 passed、unsupported/unverified、缺 attempt、浏览器测试缺观测等矛盾输出。统计等式、缺失 shard、required 测试内部 skip、原始 artifact 保存与退出码真实性必须由执行器与服务端核验，不由前端或调用者填写成功。

## 19. 从空项目创建测试资产，无需预置 Suite ID

`source_type` 在 SourceRevision / ProjectRevisionManifest 的输入与输出统一为 git|directory|archive|artifact|test_suite|empty。单个 source revision 固定该来源的对象；project_revision_manifest_id 聚合全部来源，不能用单个 commit 或 suite revision 代替整个项目。

测试资产可完全经已有工具创建：

1. project_create 创建空或 target_only Project，返回可引用的 empty project manifest。
2. session_open 从该 manifest 准备已授权 Workspace；sandbox_write_file、sandbox_upload_file 或增量同步写入测试代码和依赖清单。必要的锁文件生成在隔离 Guest 中执行。
3. workspace_checkpoint 保存后，operation_get 等待实际完成并取得 result_checkpoint；未达到请求持久化级别不得假定已经成功。
4. project_import 使用 `source_type=workspace_checkpoint,checkpoint_id,suite_registration={name}` 登记测试资产。也可从 local_connector/archive/artifact 导入后登记；更新已有 suite 使用 `{name,test_suite_id,expected_suite_version}`，同时校验 Project expected_version。
5. operation_get 成功返回 `result_source_import={project_id,source_id,source_revision_id,project_revision_manifest_id,test_suite_id,test_suite_revision_id}`。没有请求登记 suite 时两个 suite 字段为 null。
6. TestPlan.suite 使用该 test_suite/test_suite_revision，或直接使用 `{kind:project_source,project_revision_manifest_id,source_id,path}`；预检固定项目聚合 manifest，再启动运行。

这是新 TestSuite 的创建路径；`project_import(source_type=test_suite)` 仅关联已存在且有权访问的 suite。workspace_checkpoint 导入只读已完成 checkpoint 内容，不追随当前 dirty Workspace。suite_registration 成功需要源码、hash、来源和 ACL 校验；输入不能自填 verified 或 succeeded。

## 20. Sandbox 期限与 Provider 原始状态

Sandbox 输出必含 runtime_instance_id、provider_kind、provider_sandbox_id、provider_state、plan_id、template_revision_id、hard_expires_at 和 provider_paused_expires_at。runtime_instance_id 标识已配置的运行时；尚未建立上游实例或计划时 provider_sandbox_id、provider_state、plan_id、template_revision_id 可为 null。provider_state 保存上游原始状态，平台 state 保存规范化生命周期，二者分别显示。

hard_expires_at 是平台绝对销毁期限；provider_paused_expires_at 是上游 paused retention 截止，未知或未配置为 null，不能混作同一倒计时。兼容 expires_at 若返回须与 hard_expires_at 相同。E2B provider_state=paused 对应平台 hibernated 类语义，不宣称为 nativePause 的驻留暂停。活跃任务可防 idle pause，不能越过 hard expiry；Provider 提前删除也不能删除持久项目、Checkpoint 或环境绑定。
