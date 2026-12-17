## 0065 管理台登录接口

所有下表请求都从受信 HTTPS 代理进入，前缀为 `/api/v1`。需要 `X-RunIsle-Console: 1`，写请求需要与代理配置完全一致的 Origin。Cookie 请求须带该会话的 `X-CSRF-Token`，初次读取 session 可省略。API Key 和 Cookie 不能混用。密码只经 JSON 请求体提交。

| 方法与相对路径 | 请求 | 200 响应 |
| --- | --- | --- |
| POST /auth/login | username、password | 主体、登录名、must_change_password、expires_at、csrf_token 和会话 Cookie |
| GET /auth/session | 会话 Cookie | 同一会话的主体、登录名、改密状态、到期时间和 CSRF 证明 |
| POST /auth/password | current_password、new_password | changed 为 true，所有旧网页会话失效 |
| POST /auth/logout | 空请求体 | logged_out 为 true，当前会话撤销 |
| PUT /users/{id}/password | If-Match 带成员版本，正文含 username、temporary_password、expected_password_version（未启用为 0） | 更新后成员，含独立 password_version |

重置允许本租户管理员通过同一 HTTPS 代理使用 Bearer 鉴权，此时不传 Cookie 和 CSRF。首次改密前仅允许 session、password 和 logout。无效登录返回 401 UNAUTHORIZED，失效会话返回 401 AUTH_REQUIRED，权限或来源拒绝为 403，版本冲突和名称冲突为 409，限速为 429 LOGIN_RATE_LIMITED。密码操作不写入通用幂等回执。

显式携带控制台标记的调用仅限 OpenAPI 标记 `x-console-resource` 的资源操作和登录接口。响应按需省略项目身份、Git 工作状态、清单、导入结果和错误正文，检查点证据只含 ID、代次和持久化范围。管理台获取操作详情时额外返回 can_cancel 和 can_retry，按当前版本、操作类别和权限显示对应入口。开发命令或测试托管任务两者均为 false，变更请求仍由服务端加锁复核。MCP 目录仅保留入口与协议版本。普通 REST 和原生 MCP 客户端继续使用独立 API Key，保持原请求和响应。

# REST API 与统一业务服务契约 v3

Base path：`/api/v1`。认证主体来自服务端；URL和body中的tenant_id不能代替授权。Web、CLI和MCP共用同一Application Service，不由各入口重复实现状态机。

## 1. 通用约定

- JSON、RFC3339 UTC时间、opaque ID、cursor分页；前端按用户时区展示。
- 长操作202返回`operation_id`，最终结果通过`GET /operations/{id}`或授权事件流获得。返回accepted不能标记ready或saved。
- 写操作使用`Idempotency-Key`，按主体+operation type限定作用域；请求摘要不一致返回409。
- 更新使用ETag/If-Match或expected_version；同步/merge使用明确base revision/checkpoint和fencing epoch。
- 统一错误：`code,message,request_id,retryable,details`。只返回经脱敏的技术细节，不泄漏Host路径、密钥、其他项目或未经授权的候选。
- 404只表示此接口对调用者不可用/不可见；不能据此断言远端Git仓库绝对不存在。
- 敏感外部写操作要求现有项目策略授权或绑定操作摘要、主体和过期时间的授权凭证；`confirmed:true`本身不构成授权。
- 所有列表与stream先过滤ACL；webhook签名、防重放、回调地址SSRF检查。

## 2. 仓库发现、识别与导入

| 方法与路径 | 作用 |
| --- | --- |
| POST /repositories/discover | 接收已授权Connector生成的sanitized descriptor，归一化身份；不读取客户端任意路径 |
| POST /repositories/probe | 按凭证scope探测远端refs/访问；受限worker执行 |
| GET /repositories/{id} | 查看已授权身份、URL aliases及验证状态 |
| POST /repositories/{id}/sync-plans | 计算git对象/本地overlay/manifest差异 |
| GET /sync-plans/{id} | 需上传对象、预计字节、删除、冲突、固定基线 |
| POST /sync-plans/{id}/apply | 校验版本/租约后执行增量同步 |
| POST /repositories/{id}/push-plans | 明确生成远端push计划，不执行 |
| POST /repositories/{id}/push-grants | 管理员审阅完整计划后，按工作副本版本签发一次性请求授权 |
| DELETE /projects/{id}/repositories/{repository}/push-grants/{grant} | 撤销尚未使用的批准 |
| POST /repositories/{id}/pushes | 在已授权策略下执行限定refs的推送，检查expected old tip |
| GET /repositories/{id}/pushes/{operation} | 读取受保护的推送状态和原计划 |
| GET /workspaces/{id}/repositories/{repository}/push-status | 当前密钥的待消费批准、失效标记和用户最近的推送，优先显示待核验项 |
| POST /repositories/{id}/pushes/{operation}/reconcile | [只读核验原目标](REPOSITORY_PUSH.md)，核实相同远端提交后解除未确认状态 |
| POST /uploads | 开始断点续传，返回受限对象上传能力 |
| PUT /uploads/{id}/chunks/{index} | 上传限定大小、hash验证的内容块 |
| POST /uploads/{id}/complete | 检查全量manifest并原子提交 |

探测结果分为`accessible_with_refs`、`accessible_empty`、`ref_not_found`、`auth_required_or_not_found`、`forbidden`、`unreachable`、`unknown`、`not_checked`。provider明确证据可以细分；通用Git错误不能武断解释。平台匹配结果另用`matched/ambiguous/not_found/binding_conflict/unknown`。

### 安全的本地描述示例

```json
{
  "client_namespace": "registered-cli",
  "root_handle": "approved-root-opaque-id",
  "repositories": [{
    "remote_name": "origin",
    "fetch_urls": ["git@github.com:example/nocturne.git"],
    "push_urls": ["git@github.com:example/nocturne.git"],
    "branch": "feature/disk-fix",
    "head_oid": "illustrative-opaque-object-id",
    "dirty_summary": {"staged": 1, "unstaged": 2, "untracked": 1},
    "manifest_id": "manifest-request-01"
  }]
}
```

示例ID不是有效Git SHA；真实实现按repository object format校验完整OID，不固定假设所有仓库只有SHA-1。不传本地absolute path、嵌在URL里的token或全部git config。

## 3. 项目与业务会话

| 方法与路径 | 作用 |
| --- | --- |
| POST /projects | 创建长期项目 |
| POST /projects/import | Git或manifest首次导入，返回operation |
| GET /projects、GET /projects/{id} | 授权项目检索和详情 |
| POST /projects/resolve | 只解析候选、依据和冲突；不因字符串匹配自动授予权限 |
| POST /projects/{id}/archive | 归档 |
| GET /projects/{id}/deletion | 管理员预览引用、保留期、操作摘要和回收状态 |
| PUT /projects/{id}/retention | 变更已归档项目的保留天数，使用版本条件 |
| POST /projects/{id}/deletion-grants | 按预览摘要授予当前管理员和凭据一次性操作权限 |
| DELETE /projects/{id}/deletion-grants/{grant} | 撤销尚未消费的授权 |
| DELETE /projects/{id} | 按[保留与删除流程](PROJECT_RETENTION.md)消费服务端授权，返回异步操作 |
| POST /projects/{id}/restore | 取消删除回到已归档，或把已归档恢复为可用状态 |
| GET /projects/{id}/repositories | 多仓库关系 |
| POST /projects/{id}/repositories | 添加有权限来源及工作目录映射 |
| GET /projects/{id}/revisions | 不可变版本 |
| POST /projects/{id}/sync | 显式来源同步，不修改活跃工作盘 |
| POST /sessions/open | 统一解析、绑定、同步、准备Workspace、启动Sandbox |
| GET /sessions、GET /sessions/{id} | 会话列表及绑定/任务/保存情况 |
| POST /sessions/{id}/project-bindings | 新增或受控切换项目关联 |
| DELETE /sessions/{id}/project-bindings/{binding_id} | 解绑但不隐含删除项目或工作区 |
| POST /sessions/{id}/close | 会话结束，按策略checkpoint/保留计算或回收 |

### session_open 请求与结果

参数至少包括client_namespace、external_session_ref（可选，缺失则返回平台session_id由客户端保存）、explicit_project_id（可选）、hints、resume_mode、baseline、workspace_policy、environment_context/environment_request（或互斥的旧 template_id）、resource_profile、lifecycle_policy、idempotency_key语义。

`resume_mode`：

- `continue_workspace`：请求必须带workspace_id；客户端先用project_resolve/workspace_list选择授权工作区，唯一且已绑定时可自动带入，多个含修改副本则返回选择列表。
- `new_from_saved_revision`：从平台已保存的项目聚合manifest/revision/checkpoint/test_suite_revision/empty_project_manifest创建独立副本；非Git无需remote，字段形状见MCP同源契约。
- `new_from_remote_ref`：单来源remote_ref或多来源source_refs逐个授权fetch并固定source commit，生成项目聚合manifest再创建副本；不会清除上次会话修改。

同步来源可为remote、existing_checkpoint、client_manifest。没有客户端上传能力时返回`needs_sync`和可执行说明，不能声称已读用户电脑。

结果含`resolution`、`session_id`、`project_ids`、`workspace_ids`、`sandbox_id`、`operation_id`、`selected_revision`、`selected_checkpoint`、`sync_summary`、`durability`、`readiness`。歧义/冲突返回`needs_selection`或`binding_conflict`且不创建VM；quota/capability限制返回明确可操作错误。

## 4. 工作区和代码结果

| 方法与路径 | 作用 |
| --- | --- |
| POST /workspaces | 从固定项目 revision 创建独立副本 |
| POST /workspaces/prepare | 继续特定工作区，或从项目 revision / checkpoint 创建副本；可固定环境计划 |
| GET /workspaces、GET /workspaces/{id} | 列表及状态/保存信息 |
| POST /workspaces/{id}/attachments | 预挂载或受测hotplug；检查单写者 |
| DELETE /workspaces/{id}/attachments/{id} | 安全卸载/关机后脱离 |
| GET /workspaces/{id}/status | dirty、基线、lease、last checkpoint、durability |
| GET /workspaces/{id}/diff | 固定版本之间文件和Git diff，分页/大小限制 |
| POST /workspaces/{id}/checkpoints | 保存所有允许的修改，等待持久化确认 |
| GET /workspaces/{id}/checkpoints | 按 generation 和时间列出已保存版本，支持 `limit` 与 `cursor` |
| POST /workspaces/{id}/restore | 默认恢复成新工作副本；覆盖需保护已有修改 |
| POST /workspaces/{id}/exports | 准备 tar、ZIP、Git patch 或 Git bundle，返回私有产物 |
| GET /workspaces/{id}/exports/{artifact} | 经原调用主体认证后下载限时产物并校验摘要 |
| POST /workspaces/{id}/commits | 仅平台工作分支commit，保留author来源记录 |
| POST /workspaces/{id}/merge-plans | 基于target tip生成冲突/变更计划 |
| POST /workspaces/{id}/merges | 校验plan及target tip后应用，不自动远端push |
| PATCH /workspaces/{id}/retention | 独立保留策略 |

异步Checkpoint最终结果必须有`checkpoint_id,workspace_version,manifest_digest,durability,durability_scope,last_durable_checkpoint_at`；202仅返回operation引用。成功保存不等于远端仓库已更新。排除文件列表和原因对用户可见。

现有 REST checkpoint 端点接收 `target_durability`、可选 `include_untracked` 和 `writer`。默认包含允许的新文件。未挂载 Guest 的工作区返回 `201` 和 checkpoint；Guest 持有写入租约时返回 `202`，通过 `GET /api/v1/operations/{id}` 或 MCP `operation_get` 取得 `result_checkpoint`。结果包含保存的 workspace、项目来源、generation 和持久化等级。当前工作区版本在工作区详情返回，tar 导出的 `X-Workspace-Manifest-Digest` 返回归档所对应的 manifest 摘要。Native 和安装当前 helper 的 E2B 支持 `host_local`。可配置密钥策略与排除列表在后续验收中跟踪。 [测试报告](../reports/guest-workspace-checkpoint.md)

REST `/workspaces/prepare` 请求体与 MCP `workspace_prepare` 的业务字段相同，幂等键放在 `Idempotency-Key`。响应 Operation 的 `resource_id` 是工作区 ID。`expected_version` 或 `If-Match` 固定相应项目或源工作区版本。`POST /workspaces/{id}/restore` 接受 `mode=new_workspace|replace_current` 与 `If-Match`，返回可查询的 Operation。原有 `checkpoint_id + name` 请求继续返回新工作区。

导出支持 `format`、可选 `checkpoint_id` 或 `project_revision_manifest_id`，Git bundle 与 patch 需 `repository_id`。Git patch 的 checkpoint 是变化后状态，revision 是比较基线。既有 `format=tar` 加 `checkpoint_id` 的调用直接返回归档。私有下载返回 `Content-Length`、`Content-Digest` 和附件文件名，包含原工作区的固定来源。 [工作区使用说明](CONTROL_PLANE_USAGE.md#备份恢复与导出工作区)

## 5. Agent 任务、测试与调试

| 方法与路径 | 作用 |
| --- | --- |
| POST /agent-tasks | 创建具体任务，绑定session/project/固定基线/独立Workspace |
| GET /agent-tasks、GET /agent-tasks/{id} | 状态/步骤/结果/保存情况 |
| POST /agent-tasks/{id}/cancel | 取消Guest任务作用域并按策略保存 |
| POST /agent-tasks/{id}/retry | 新attempt固定输入，不静默覆盖原输出 |
| GET /agent-runs/{id} | 执行步骤、工具事件、耗时、测试和artifact |
| POST /sandboxes/{id}/debug-sessions | 在Guest启动经批准的DAP适配器 |
| GET /debug-sessions/{id} | 调试目标、breakpoint、当前状态 |
| POST /debug-sessions/{id}/actions | attach/launch/continue/step/breakpoint/evaluate等按策略转发 |
| DELETE /debug-sessions/{id} | 关闭、回收调试进程和代理 |
| GET /sandboxes/{id}/test-runs | 测试输出/摘要；原始日志仍可查看 |

`AgentTask`是业务任务，`Operation`是平台异步动作；不可用同一个state字段表示两者。

## 6. 知识库

使用 `/api/v1/projects/{id}/knowledge` 作为前缀。通过 `POST /indexes` 构建或按原范围重建，`GET /indexes` 查阅可见索引，`DELETE /indexes/{index}` 删除指定索引，`GET /search?revision=...&query=...` 检索固定修订，`GET /entries/{entry}` 获取授权范围内的来源引用。旧版索引和过期引用的处理详见[项目知识检索](WORKSPACE_MERGE_AND_KNOWLEDGE_USAGE.md)。

请求限定revision/checkpoint、工作区可见性、内容类型；结果返回文件、范围/符号、版本、索引时间、current/stale和摘要出处。当前变更优先真实文件或重新解析；不默认把所有用户的代码发送到外部embedding/LLM服务。

## 7. Sandbox 与原有管理接口（全部保留）

- CRUD：POST/GET `/sandboxes`，GET/DELETE `/sandboxes/{id}`。
- 以 `GET /sandboxes?session_id=<id>` 或 MCP `sandbox_list` 的 `session_id` 查看会话启动的 Sandbox，包括已终止记录。可与项目、状态和分页条件同时使用。会话必须属于调用者，Sandbox 仍按项目及工作区权限过滤。
- 生命周期：POST `/sandboxes/{id}/{start,pause,resume,hibernate,unhibernate,stop,kill,reboot,snapshot,restore,fork}`。
- 策略：PATCH `/sandboxes/{id}/lifecycle-policy`，使用 `Idempotency-Key` 和 `If-Match`。管理员可提交 `policy.delete_at` 的 UTC 时间或用 `null` 清除。项目可写的调用者可设置 `warning_before_seconds`，范围 0 到 86,400 秒。创建请求亦可通过 `lifecycle_policy` 保存初始设置。
- 生命周期策略接受 `max_runtime_seconds`、`idle_timeout_seconds` 和 `idle_action`。启用时限使用 1 至 315,360,000 的整数秒，`null` 关闭相应时限。通过 `supported_idle_actions` 检查当前实例支持的动作。`delete` 需管理员权限。
- `GET /sandboxes/{id}/readiness` 提供 `runtime_budget`、当前 `delete_at`、提醒提前量及已发送时间。`hard_expiry.reason` 区分硬期限、定时删除、累计时长耗尽和空闲动作，使用其中的 `operation_id` 核验结果。
- 已持久化的 Sandbox 生命周期事件可通过 `GET /sandboxes/{id}/events` 或 MCP `sandbox_events_list` 查看。按 `next_cursor` 翻页，事件中的操作 ID 受现有操作权限约束。
- 执行：POST `/sandboxes/{id}/exec`，GET `/executions/{id}`，POST `/executions/{id}/cancel`。
- Guest进程：GET `/sandboxes/{id}/processes`，POST `/sandboxes/{id}/processes/{pid}/kill`。
- 文件：list/read/write/upload/download/delete/mkdir/watch；所有路径相对于授权Workspace。
- PTY：创建、按游标读取、输入、调整大小和关闭。 [终端使用](GUEST_TERMINAL.md)
- Host：register/list/detail/probe/metrics/drain/enable/maintenance/restart-agent，管理权限独立。
- 模板：templates、versions、builds、publish、build logs。
- 快照：snapshots、restore/fork/delete、兼容性与依赖图。
- Volume：CRUD、扩容、attachments、retention；运行中挂载依赖实际能力。
- 网络：network-policies、sandbox port-mappings、preview授权/revoke。
- 管理：lifecycle-policies、operations/tasks、audit-logs、tenants/users/roles/API keys/settings。

自动生成OpenAPI 3.1和类型化客户端，给每项写测试。上面的路径族是规范要求，不能只提供一个空路由。

## 8. 实时状态与错误

SSE/WebSocket推送状态、任务、日志、指标；可重连并从event cursor恢复；Web UI数据流与MCP协议流分开。

应用错误至少包括：`NEEDS_SELECTION`、`BINDING_CONFLICT`、`NEEDS_SYNC`、`REVISION_MISSING`、`WORKSPACE_BUSY`、`STALE_VERSION`、`MERGE_CONFLICT`、`UNSUPPORTED_CAPABILITY`、`PERSISTENCE_FAILED`、`REMOTE_UNAVAILABLE`、`QUOTA_EXCEEDED`、`AUTH_REQUIRED`、`FORBIDDEN`、`TIMEOUT`。不得通过一个500吞掉可恢复情况。

## 9. 契约权威与兼容字段

详见 [DOMAIN_CONTRACTS.md](DOMAIN_CONTRACTS.md)，MCP的JSON契约在contracts/mcp-tools.json。HTTP的状态码/封装与MCP不同，业务字段和授权语义保持一致。session_open字段形状以MCP工具schema为同源代码生成依据，REST以HTTP Idempotency-Key承载同一幂等语义。Project revision ID指聚合manifest；Git commit OID属于某source。

`hard_expires_at`是硬计算期限的规范字段，旧`expires_at`仅为明确文档化的兼容别名；不同值同时提交返回INVALID_ARGUMENT。UI仍可显示“过期时间”。`requested_vcpu/requested_memory_mb`用于session_open请求，最终Sandbox资源字段仍是vcpu/memory_mb。`resource_profile`是预设名称解析的UI功能，不作为未声明的MCP参数。

## 10. 项目身份、镜像目录与环境接口

REST 仍使用 /api/v1；下列接口复用 MCP JSON 的领域对象，异步操作返回 202。输入 version/idempotency 在对应 HTTP header 和受测生成模型间一致映射。

| 方法与路径 | 对应行为 |
| --- | --- |
| POST /projects/{id}/identities | 验证并绑定身份；客户端 identity 只是待验证请求 |
| GET /image-catalog、GET /image-catalog/{template_revision_id} | 多值属性、版本、验证和 provider 构建查询 |
| POST /image-catalog | 授权注册产物与声明，未探测不能 READY |
| PATCH /image-catalog/{id}/status | 弃用/撤销，保留历史引用 |
| POST /image-builds、GET /image-builds/{id} | 隔离构建、日志与版本化产物 |
| GET /runtime-providers、GET /runtime-providers/{id} | 实例、受测能力；管理敏感信息只给管理员 |
| POST/GET /environment-profiles、GET /environment-profiles/{id} | 创建/列举/读取环境配置 |
| PATCH /environment-profiles/{id} | CAS 更新并创建新 revision，不修改历史版本 |
| POST /environment-profiles/{id}/archive | 禁止新绑定，保护已有历史 |
| GET/POST /projects/{id}/environment-bindings | 查询或更新 scope/task/role/target 的多条绑定 |
| DELETE /projects/{id}/environment-bindings/{binding_id} | 解除指定绑定，不影响其他角色 |
| GET /projects/{id}/environment-history | 脱敏、分页、按任务/版本筛选真实使用历史 |
| POST /environments/analyze | 固定输入的静态解析与可选AI约束建议，不创建VM |
| POST /environments/resolve | 能力过滤、选择解释、生成固定 plan 或返回复核/选择 |
| GET /environments/plans/{plan_id} | 固定环境计划、验证、有效期和状态 |

scope、task_kind、role 与 environment_request 按 DOMAIN_CONTRACTS。profile 模式使用 profile_id，可选 profile_revision_id；省略时解析当前revision并立即固定到plan；自动选择要有任务上下文，旧客户端仅缺省 project/develop/workspace。服务器拒绝 caller tenant_id 覆盖、任意 success历史注入、同时传旧 template_id 与新 environment_request。

## 11. TestTarget、TestPlan 与矩阵

| 方法与路径 | 对应行为 |
| --- | --- |
| POST/GET /test-targets、GET /test-targets/{id} | 项目内目标和认证引用；目标URL不作项目身份 |
| PATCH /test-targets/{id}、POST /test-targets/{id}/archive | CAS新revision/归档；现有plan需重新验证 |
| POST/GET /test-plans、GET /test-plans/{id} | 套件、目标、角色/DAG与矩阵配置 |
| PATCH /test-plans/{id}、POST /test-plans/{id}/archive | 版本化修改/归档，不改变已执行输入 |
| GET /tenants/{id}/matrix-quota | 管理员读取当前租户的单次矩阵运行预算和独立版本 |
| PATCH /tenants/{id}/matrix-quota | 管理员以 If-Match 和 Idempotency-Key 调整该预算，未传的额度保留原值 |
| POST /test-plans/{id}/matrix-previews | 展开并固定组合/每组件plan、支持度、额度和覆盖摘要 |
| POST /test-runs | 校验 preview ID/hash/有效期及执行策略后受控 fan-out |
| GET /test-runs、GET /test-runs/{id} | 父任务、cell/attempt状态、结果与coverage_complete |
| GET /test-runs/{id}/preview | 读取该运行已有的固定预览和原始、所选必测总数 |
| POST /test-runs/{id}/retry-previews | 用当前 TestRun 版本和幂等键锁定可执行的失败组合，生成有期限的新预览 |
| POST /test-runs/{id}/cancel | 取消子执行及远端浏览器session，保留结果和保存状态 |
| GET /test-runs/{id}/artifacts | 按cell/attempt/type过滤，返回授权短期链接/资源引用 |
| GET /browser-providers、GET /browser-providers/{id} | 管理员读取本租户授权项目的登记与探测摘要 |
| POST /browser-providers/{id}/probe | 使用幂等键和已登记的连接打开浏览器会话，核验实际版本与清理结果 |

矩阵预算子资源返回 `max_cells`（1–24）、`parallelism_limit`（1–4）、`max_platform_attempts`（1–2）、`timeout_seconds`（1–86400）和 `version`。PATCH 至少提供一项预算，响应和 GET 均返回当前版本的 ETag。调整保留独立的 `tenant.matrix_quota` 审计记录，现有 `GET/PATCH /tenants/{id}` 的契约和版本均不变。详细规则见[矩阵运行预算](E2E_TESTING.md#租户矩阵预算)。

失败重试从可审阅的原 preview/输入派生新 run/attempt；不得隐藏原失败或擅自缩减required覆盖。MCP test_run_start 使用明确 preview_id/expected_preview_sha256/execution_policy，不能输入任意口头“同上”绕过计划锁。

REST 生成失败组合预览时提交原 TestRun 的最新 `If-Match` 与 `Idempotency-Key`，请求体为空。返回 `preview`、`derived_from_run_id`、`original_required_total` 和 `selected_required_total`。用新预览的 ID、摘要和 TestPlan 版本启动。原运行保持可查，新运行按原始必测规模判断是否达到全部通过。

UI和MCP展示 environment_resolution/capability 与运行结果，未配置 macOS 浏览器的必测 Safari cell 是 blocked，不是成功或隐式 WebKit 替换。Suite 可以是独立非Git source；被测源码不必存在于平台。

新增错误与HTTP映射：ENVIRONMENT_CONFLICT/STALE_VERSION→409；ENVIRONMENT_REVALIDATION_REQUIRED/PLAN_EXPIRED→409；MATRIX_TOO_LARGE→422；TARGET_NOT_AUTHORIZED→403或按隐藏存在策略404；UNSUPPORTED_CAPABILITY/FRAMEWORK_BROWSER_MISMATCH→422。批量preview将逐cell原因放入结果而非吞成单个500。

## 12. 无 Git 测试资产的可创建闭环

project_import 允许已上传archive/artifact/local_connector，或workspace_checkpoint来源，附suite_registration登记测试套件。新建suite只传名称；更新需test_suite_id与expected_suite_version。导入成功的Operation.result_source_import返回source_id、source_revision_id、project_revision_manifest_id、test_suite_id/test_suite_revision_id，禁止用猜测的suite ID继续。

示例链路：创建empty项目 → 创建并绑定已验证空manifest → session_open → 写入测试文件 → workspace_checkpoint → project_import(source_type=workspace_checkpoint,checkpoint_id,suite_registration) → 查询operation结果 → 创建TestTarget/TestPlan → matrix_preview → test_run_start。已有上传资产可直接走import省去运行VM；两条路径都需真实实现。

BrowserExecutionRequest与TestPlanComponent的结构复用MCP schema；BrowserProvider管理员配置接口与被测target分开。HTTP下载/文件上传用于大测试资产，MCP传artifact/reference，不在工具文本内重复全量源码。

## 本地存储和模板

新增[卷、附件、备份和删除审批](LOCAL_VOLUMES.md#接口)以及[固定镜像构建、查询和发布](IMAGE_BUILDS.md)。以交付包内同版 OpenAPI 及相应部署能力为准。
