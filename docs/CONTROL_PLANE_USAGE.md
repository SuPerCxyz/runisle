> **V4 单机试用请先读 [0061 操作和部署条件](V4_TRIAL.md)。** 以下旧部署记录中的映射端口、预览域、Guest 入站与多机操作不适用于本期。升级前请关闭独立预览组件、移除旧配置并备份。

# 控制面和 E2B Sandbox

控制面从 `RUNISLE_DATABASE_URL_FILE` 或 `RUNISLE_DATABASE_URL` 连接 PostgreSQL，从 `RUNISLE_OBJECT_DIR` 读取项目对象目录。通过 Compose 配置状态目录和初始管理员，参见 [部署手册](DEPLOYMENT.md)。直接运行二进制时，可先执行 `./runisle migrate`，再执行 `./runisle init-admin tenant-id "Tenant name" "Admin name"`。初始化命令返回管理员令牌，请保存在受控凭据存储。执行 `./runisle serve` 启动控制面与 worker，默认监听 `127.0.0.1:8080`。需要同源控制台时，将 `RUNISLE_WEB_ROOT` 指向已构建的前端目录。

## 连接已部署的 E2B Embed

以下配置只由服务端读取，独立 worker 与 API 进程使用同一份配置。Runtime revision、Embed 和 envd 版本见 [版本锁](../versions.lock.json)。

| 变量 | 值 |
| --- | --- |
| `RUNISLE_E2B_API_ORIGIN` | 受信网络上的 Embed API origin |
| `RUNISLE_E2B_PROXY_ORIGIN` | 私有 Embed client proxy origin，采用上游支持的 IP、localhost 或 sandbox 共享主机名 |
| `RUNISLE_E2B_API_KEY_FILE` | 服务 UID 所有的 `0600` 团队 API key 普通文件，最大 4096 字节 |
| `RUNISLE_E2B_GUEST_USER` | 镜像中可访问执行目录的非 root 用户 |
| `RUNISLE_E2B_TENANT` | 绑定该实例的 RunIsle 租户 ID |
| `RUNISLE_E2B_TEAM_ID` | E2B team UUID。服务启动时校验团队凭据范围 |
| `RUNISLE_E2B_INSTANCE` | 该 Runtime 的稳定平台实例 ID |
| `RUNISLE_E2B_TEMPLATE_REVISION` | 该不可变模板的平台 revision ID |
| `RUNISLE_E2B_BUILD_REF` | `namespace/template:<build UUID>` |
| `RUNISLE_E2B_BUILD_MARKER_SHA256` | 镜像内 `/opt/runisle/share/build` 的 SHA-256 |
| `RUNISLE_E2B_WORKSPACE_HELPER_SHA256` | 启用 Workspace 物化与 Guest 文件时填写 `/opt/runisle/bin/runisle-workspace` 的 SHA-256 |

使用 `build-template` 构建模板。制品及父目录由 root 拥有，关闭非 root 写入。启动时检查文件类型、所有者、目录权限与摘要。早期 `/usr/local/share/runisle-build` 仅在同样通过权限核验时可用。测试命令的工作目录为 `/workspace` 或其中的目录。运行中的 Sandbox 保留创建时的实例、构建和团队归属。升级早期运行时记录时先用原凭据启动一次，完成团队归属迁移，再轮换同一团队的 API key。[模板构建步骤](DEPLOYMENT.md)

在可访问 API 的服务节点，用 `python3 scripts/e2b-embed.py probe "$RUNISLE_E2B_API_ORIGIN" "$RUNISLE_E2B_TEAM_ID" "$RUNISLE_E2B_API_KEY_FILE"` 检查团队凭据。探测接受 HTTPS 或回环 HTTP，执行团队指标读取。容器部署时 API 和 client proxy origin 必须能从 API、worker 容器访问，远端代理应使用 TLS。将上表配置导出到部署进程，运行 `bash scripts/control-plane.sh up STATE_DIR`，部署脚本会给两个服务挂载同一凭证。团队探测通过后仍需执行下述真实 Sandbox 生命周期测试。

## API 验证路径

1. 使用 Bearer 令牌创建项目，保存返回的项目 ID。
2. 向 `POST /api/v1/sandboxes` 提交 `project_id` 及已配置的 `template_id`。为每个写操作发送 `Idempotency-Key`。收到 202 后查询 Location 指定的 Operation。创建时关闭 E2B 自动暂停和自动恢复，按平台剩余硬期限向上游申请时间。
3. 使用 Sandbox ID 查询 `/api/v1/sandboxes/{id}` 与 `/api/v1/sandboxes/{id}/readiness`。构建校验要求 Provider 运行、envd 健康、非 root 命令成功及制品标记一致。能力列表继续显示 `unverified`，直到有固定部署的验收证据。
4. 向 `POST /api/v1/sandboxes/{id}/exec` 提交 `executable`、`args`、`working_dir` 和 `timeout_seconds`。Operation 的 `resource_id` 是执行 ID。查询 `GET /api/v1/executions/{id}` 获取退出码和有界输出。断线后使用原进程标记查询，输出丢失时可见 `output_truncated`。
5. 由租户管理员通过 `POST /api/v1/sandboxes/{id}/kill` 或 `DELETE /api/v1/sandboxes/{id}` 结束运行。操作成功会保存 E2B 的 204 回执，此时 Sandbox 为 `KILLING`。调用 `POST /api/v1/sandboxes/{id}/reconcile`，等待对账操作结束。同一 Provider 确认资源已不存在，且仍能验证服务凭据所属团队时，状态收敛为 `KILLED` 或 `DELETED`，释放该实例的工作区写入租约。实例仍可见时保留 `KILLING`，上游失联或授权异常时保留 `UNKNOWN`。已保存的项目、工作区和 checkpoint 继续可用。
6. 通过 `POST /api/v1/sandboxes/{id}/pause` 或 `/hibernate` 保存 E2B 内存状态。以操作结果和 Sandbox 上的 `HIBERNATED`、`provider_state=paused`、`provider_pause_mode=full` 确认。`POST /api/v1/sandboxes/{id}/unhibernate` 或 `/resume` 在原硬期限和 Provider 保留期限内恢复，确认新 `incarnation_id`、Guest 就绪和保留的 Workspace 租约。
7. 通过 `PATCH /api/v1/sandboxes/{id}/lifecycle-policy` 提交 `{"policy":{"hard_expires_at":"<RFC3339>","paused_retention_seconds":3600}}`，同时发送 `If-Match` 和 `Idempotency-Key`。可缩短平台硬期限，或更新 E2B 的暂停保留秒数。API 会立即持久化平台硬期限，上游调用由 worker 完成。查看 readiness 中的 `provider_end_at` 和 `provider_paused_retention_seconds` 核验实际状态。`paused_retention_seconds` 支持 `null` 清除，保留到期时间在暂停后显示为 `provider_paused_expires_at`。

运行 `bash scripts/test-control-plane.sh` 验证真实 PostgreSQL、HTTP、租户授权、幂等重放和受控 E2B 协议夹具。实机验收可复用单独部署的 Embed 和固定模板配置。 [实机用例与结果](../reports/e2b-runtime.md)

## MCP 客户端接入

`runisle serve` 在同一监听地址提供 `/mcp`。将客户端的 Streamable HTTP endpoint 设为 `http://127.0.0.1:8080/mcp`，并从凭据存储设置 `Authorization: Bearer <API key>`。远程访问使用 HTTPS 反向代理。请求携带 `Origin` 时，通过服务端 `RUNISLE_MCP_ALLOWED_ORIGINS` 配置允许的精确 origin，以逗号分隔。开启外部 worker 时，服务与 worker 使用相同的数据库、对象存储和 Runtime 配置。

本地 stdio 客户端的启动命令为 `runisle mcp-stdio`。使用客户端的环境配置传入 `RUNISLE_MCP_API_KEY_FILE`、`RUNISLE_DATABASE_URL_FILE` 和 `RUNISLE_OBJECT_DIR`。两个密钥文件各自可用去掉 `_FILE` 的原环境变量替代。需要运行 Sandbox 时还需上节的 E2B 配置。stdout 传输协议，stderr 记录日志。已有常驻 worker 时可给 stdio 进程设置 `RUNISLE_EXTERNAL_WORKER=1`。

| 协议版本 | 建立连接 | HTTP 模式 |
| --- | --- | --- |
| `2026-07-28` | `server/discover` | 逐请求元数据，stateless POST |
| `2025-11-25` | `initialize` → `notifications/initialized` | stateless POST，客户端关闭独立 SSE 监听 |

对 `microvm://projects/{project_id}` 等可读的 JSON 资源，现代版本通过 `subscriptions/listen` 订阅。客户端应等候 `notifications/subscriptions/acknowledged`，收到 `notifications/resources/updated` 后再调用 `resources/read`，关闭监听时取消对应请求。旧版 stdio 使用 `resources/subscribe` 和 `resources/unsubscribe`。旧版 HTTP 未提供通知流，请通过 `resources/read` 重查。单个产物和导出文件不接受订阅，可订阅所属产物列表或工作区。

每个服务进程最多接受 256 份资源订阅，同一租户的单个用户最多 16 份。每秒按最新权限检查资源内容，通知只包含资源地址和关联元数据。授权失效或资源无法确认时停止监听。断开后需要重新订阅并读取一次当前状态，通知不重放历史事件。

客户端通过 `tools/list` 发现当前凭据和 Runtime 配置可用的工具。Native 按 Host 能力公开驻留操作和完整快照。E2B 提供 `sandbox_pause`、`sandbox_hibernate`、`sandbox_resume`、`sandbox_unhibernate` 和 `sandbox_set_lifecycle_policy`，有固定 Workspace helper 时还提供 `sandbox_read_file` 和 `sandbox_write_file`。[MCP 合同](../contracts/mcp-tools.json)

- 使用 `project_create` 创建项目。重复提交同一 `idempotency_key` 和相同的业务参数会得到原项目 ID，HTTP 与 stdio 共用 PostgreSQL 保存的执行结果。
- 使用 `workspace_get`、`workspace_status`、`workspace_list` 和 `workspace_diff` 查看授权的工作区。用 `workspace_checkpoint` 保存检查点，`workspace_prepare` 继续工作，`workspace_restore` 恢复，`workspace_export` 导出。单机 checkpoint 显示为 `saved_local`。 [备份、恢复与导出工作区](#备份恢复与导出工作区)
- 对已配置 E2B 的租户，`sandbox_create` 接受固定 `template_id`，通过 `sandbox_operation_get` 查询进度。确认 `sandbox_get` 的 `guest_agent_ready` 为真后，可向 `sandbox_exec_start` 提交 Guest executable、argv、`working_dir: "."` 和超时。使用 `sandbox_exec_get` 查询持久化结果。当前 MCP 支持在 Guest 的 `/workspace` 根目录执行，关联持久化工作区需完成 Guest 物化。
- 通过 `resources/list` 查看当前可读的项目，通过 `resources/templates/list` 发现 Project、Revision、Workspace、Session、Operation 和 Sandbox 资源模板。通过 `review_workspace_changes` 获取指定工作区的审阅提示。

工作区工具会返回固定项目 revision 的全部来源。每个 revision 最多 64 个来源，达到上限后仍可同步已有来源。对早期超限的 revision，可通过已授权的 REST revision 查询原始清单。

MCP 业务错误包含分类错误码与 `request_id`。运行 `bash scripts/test-control-plane.sh` 可复现双协议与双传输测试。详细覆盖见 [MCP 测试报告](../reports/mcp.md)。

## 项目身份

在项目详情的「项目身份」中，打开「绑定身份」选择平台清单、已登记测试套件或已核验 Git 仓库。平台清单默认使用当前项目修订。测试套件的稳定 ID 与修订 ID 可从发布套件的操作详情取得；Git 使用已核验的服务实例、稳定仓库 ID 和本项目的仓库引用。控制台从这些值计算指纹，并提交当前项目版本。展开「查看身份证明」可读回已登记的证明引用和指纹。撤销时选择对应的身份行。

从 `project_get` 或 `GET /api/v1/projects/{id}` 读取当前项目版本和 `identities`。使用 `project_identity_bind` 提交新证明及项目 `expected_version`。REST 使用 `POST /api/v1/projects/{id}/identities`，请求体为 `{"identity":{...}}`，并发送当前项目的 `If-Match` 和 `Idempotency-Key`。

| 身份类型 | `issuer` | `proof_ref` | `credential_free_fingerprint` 的 SHA-256 输入 |
| --- | --- | --- | --- |
| `platform_manifest` | `runisle` | 平台发布的项目 revision ID | 项目 revision ID |
| `test_suite` | `runisle` | 平台登记的测试套件 revision ID | 该套件的稳定 ID |
| `git_repository` | 已核验的 provider instance ID | 同项目内的已核验仓库 ID | `provider_instance_id:provider_repo_id` |

指纹使用 `sha256:` 前缀和 64 位小写十六进制。服务从当前租户、同项目的登记记录重新计算指纹。`project_resolve` 的 `hints.identity_hints` 使用登记结果中的身份类型、issuer、指纹和 proof ref。撤销使用 `DELETE /api/v1/projects/{id}/identities/{identity_id}` 及当前项目版本。可为同项目提交新登记证明并建立新身份。项目 ACL 适用于登记、解析和撤销。Connector 与外部应用的独立 issuer 接入仍待配置实现。

## 业务 Session

在控制台选择「会话」，或从项目详情打开「查看项目会话」。选择现有工作副本、保存版本或 Git 引用。会话详情显示已绑定项目和可访问的副本。继续到其他项目前先显式更新绑定。解绑和关闭后仍可从「工作副本」打开原副本。

1. 通过 `project_resolve` 或 `POST /api/v1/projects/resolve` 提交 `hints`。显式 ID、经 ACL 验证的绑定和已登记平台 manifest 可用于解析。同名项目仅作为候选。
2. 需要按客户端会话自动查找时，先通过 `POST /api/v1/session-clients` 注册 `{"client_namespace":"my-ide"}`。之后在 `session_open` 或 `POST /api/v1/sessions/open` 携带该 namespace 和不透明的 `external_session_ref`。不携带 external ref 时，客户端保存返回的 `session_id`。REST 写请求通过 `Idempotency-Key` header 传入键。
3. `new_from_saved_revision` 选择固定项目 revision 或 checkpoint。相同键重放返回原副本，新键创建独立副本。继续原副本时提交 `resume_mode: "continue_workspace"`、`session_id` 和 `workspace_id`。后续实际修改工作区仍需通过工作区的写租约和 fencing。
4. 项目绑定冲突时，使用 `session_bind_project` 或 `POST /api/v1/sessions/{id}/project-bindings` 提交 `project_id` 和当前 `expected_binding_version`。REST 可通过同一路径的 GET 查询绑定 ID，DELETE 在 `If-Match` 中提交绑定集合版本。关闭会话使用 `POST /api/v1/sessions/{id}/close` 及 Session 自身的 `If-Match`。切换、解绑和关闭后，原项目和工作区依原 ACL 保留。
5. 基线缺失时，`needs_sync` 提供 `sync_plan_id`。通过 `GET /api/v1/sessions/{id}/sync-plans/{plan}` 查询授权项目和所需输入。发布已验证来源后，使用固定的新 revision 和新幂等键重新打开。当前项目未登记 Git 来源时，remote-ref 模式返回 `SOURCE_REQUIRED`。

固定环境就绪后，`session_open` 在同一事务中登记 Sandbox、持久操作以及工作区独占租约。初始阶段为 `starting_sandbox`，MCP 顶层状态为 `accepted`。使用 `operation_id` 查询进度，或以相同业务参数和幂等键重新请求以读取原操作的实时就绪状态。只有 Worker 已验证镜像、工具、Guest 与已物化的工作区时才会返回 `ready`。工作区仍由本会话的 Sandbox 占用时，使用新键继续同一副本也可重用当前运行。更换运行配置或其他会话占用该工作区时会返回 `WORKSPACE_BUSY`。 [业务 Session 测试报告](../reports/sessions.md)

环境计划可由授权的自动选择、已有项目绑定、Profile 或固定模板产生。可把符合当前固定来源、任务和依赖指纹的项目级 `locked_plan` 固定到工作区本次 generation。显式请求的 CPU 和内存必须符合 Profile 或锁定计划的配置。会话创建运行实例时可填写 `lifecycle_policy.hard_expires_at`。同一操作重试或取消经实际操作接口处理；终止计算后使用新键恢复存续的业务 Workspace。关闭或解绑会话保留既有 Sandbox 的独立生命周期和已保存的工作区。

多个镜像都满足当前约束时，自动解析优先选用同一项目、作用域、任务、角色、目标和依赖指纹下最近一次实测就绪的环境。该记录须与当前镜像探测、已选工具及生效的绑定和 Profile revision 一致。缺少符合条件的记录或同一时刻有并列记录时，API 返回 `needs_selection`。临时指定镜像或 Profile 后可在项目历史中查阅该次使用记录。项目绑定由显式保存动作维护。私有工作区的历史仅可用于同一成员的私有工作区。

当前任务匹配的绑定全部指向已归档 Profile 时，自动解析返回 `blocked`。管理员可保存新的有效绑定，或解绑后重新解析。归档前的使用历史仍可按项目权限查阅。

首次用 `locked_plan` 选择既有自动计划时，服务重新核对来源、权限、工具和探测证据，为本次选择保存新的不可变计划，`selection_origin` 为 `locked_plan`。原计划与固定镜像可继续按各自 ID 查询。后续使用已锁定且条件相同的计划可沿用其 ID。显式锁定运行的结果保留在历史中，自动解析使用合格的自动选择或有效绑定记录。

管理台在“业务会话”选择已授权项目、恢复方式和基线后开启会话。“恢复状态”显示沙箱、后台操作和镜像、Guest Agent、工作副本与工具链的实际就绪状态。就绪后打开沙箱的“读取文件”，可以用当前摘要作写入条件编辑完整的小型 UTF-8 文件。从会话进入工作副本后，使用“保存检查点”将 Guest 当前允许的文件状态保存到持久存储，等保存操作成功再关闭计算。E2B 终止受理后可用“核验运行状态”取得所属 Provider 的清理结果。 [业务检查点](PROJECT_WORKSPACES.md) · [管理台验收](../reports/sessions.md)

## 本地 Connector

使用本地 Connector 预览已授权目录、上传缺失的内容块并发布固定项目版本。返回的版本可用于开启 Session。Git 工作树的脱敏预览及本地离线恢复步骤见 [Connector 使用文档](CONNECTOR_USAGE.md)。

## 镜像目录与固定环境计划

管理员可在「镜像目录 → 登记镜像」录入已有制品。OCI 填镜像引用和 `sha256:` 摘要，Native 填根盘、内核、Guest Agent 摘要及 Firecracker 版本，E2B 填模板 ID、构建 UUID 和运行实例 ID。选择系统与架构，需要时补充发行版、运行库、标签和声明能力。保存后进入修订详情，可逐项核对登记值。新登记的修订显示「未验证」。管理员可在详情禁用目录项，重新启用需要当前有效的 Guest 探测证据。

1. 在服务端配置固定 Runtime 实例和构建。E2B 使用 `namespace/template:build UUID`。Native 目录条目还需 `RUNISLE_NATIVE_GUEST_AGENT_SHA256`，填入构建时的 64 位十六进制摘要，并使用包含 digest 握手的新版 Guest Agent。模板目录保留声明，经过探测后才允许进入锁定计划。
2. 用固定 `template_id` 建立一个普通 Sandbox。探测 E2B 时省略 `vcpu` 和 `memory_mb`，以记录该固定 build 的默认规格。Guest 就绪后，管理员以空对象 `{}` 请求 `POST /api/v1/sandboxes/{id}/image-probe`。等待 Operation；通过 `GET /api/v1/image-catalog/{template_revision_id}` 查看观测及证据 ID。证据可在 `GET /api/v1/environments/evidence/{id}` 读取，调用者须有权访问原探测项目。早期只记录平台与工具的 E2B 镜像需要重新探测后方可生成固定计划。
3. 使用 `POST /api/v1/environment-profiles` 创建 Profile。更新提交 `If-Match` 以生成新 revision。通过 `GET /api/v1/projects/{id}/environment-bindings` 获取集合版本，绑定时提交对应 `If-Match` 并选定 Profile revision，解绑使用单条版本。作用域路径取自所选项目来源的固定目录。
4. 向 `/api/v1/environments/analyze` 和 `/api/v1/environments/resolve` 提交固定 project manifest ID 和 environment_context。用 `GET /api/v1/environments/plans/{id}` 查询锁定计划，传 `plan_id` 至 `sandbox_create` 启动。观察 `GET /api/v1/sandboxes/{id}/readiness` 中的镜像、Guest、工具与工作区字段，使用计划列出的绝对工具路径。
5. Profile 工作目录可用 `.` 选择 Guest 工作区根目录。Native 可执行固定同一 Workspace 的计划。E2B 固定计划使用探测确认的默认 CPU 和内存，显式要求的规格与默认值冲突时会在环境解析阶段显示不兼容。当前运行路径无法兑现的浏览器、Secret、网络、磁盘和包安装限制会阻止生成计划。镜像证据过期、变更或撤销后需要重新解析。

对应 MCP 工具包括 `image_catalog_*`、`environment_profile_*`、`project_environment_*`、`environment_analyze`、`environment_resolve` 和 `environment_plan_get`。[环境测试报告](../reports/environments.md)

## 从 Workspace 启动 Sandbox

向 `POST /api/v1/sandboxes` 或 `sandbox_create` 传 `workspace_ids: [workspace_id]` 和固定模板。使用 `plan_id` 时，计划必须固定同一 Workspace 和 generation，也可由服务从计划取出 Workspace。新建时基于当前已校验的文件版本固定 checkpoint。已经有写租约时返回 `WORKSPACE_BUSY`，应先完成原写入并释放租约。

控制面为该 Sandbox 分配写租约，按实际 Guest 归档回执、incarnation、generation 和 lease epoch 发布 `workspace_ready`。等待创建 Operation 成功并核对 `/api/v1/sandboxes/{id}/readiness`，再执行命令。E2B 需要先配置对应镜像的 helper 摘要。E2B 与 Native 均可经相对 `/workspace` 的路径读写 Guest 文件，更新已有文件时提供旧文件 SHA-256。确认停止或终止后系统释放对应写租约，已固定的 checkpoint 继续保存。Guest 归档导出和发布新业务 checkpoint 是独立步骤。 [Native 实机测试](../reports/native-runtime.md) · [E2B 实机测试](../reports/e2b-runtime.md)

## 备份、恢复与导出工作区

工作副本详情默认选中最近的检查点。打开「保存历史」可以按代数和时间翻页，选择较早的检查点。页面会显示所选代数及持久化范围。「从检查点恢复」在确认框显示具体 ID，提交后打开新工作副本。「导出检查点」下载所选保存点的 ZIP 或 TAR。源工作副本继续持有当前文件和最新检查点。

侧栏「快照与检查点」按保存类型和资源列出授权记录。选择沙箱可查 VM 快照状态与大小，选择工作副本可查代码检查点的代数、时间和持久化状态。可从记录区打开对应沙箱或工作副本执行恢复，也可转到镜像模板目录查构建制品。

管理台的工作副本详情可通过「导出检查点」下载最近保存的 ZIP 或 TAR。对话框显示固定的检查点 ID，文件名使用同一 ID。

测试项目可用「发布测试套件」把检查点文件发布为项目来源。操作详情显示固定项目版本、套件和套件修订。进入「测试计划」可从该项目版本选择新来源。

1. 调用 `workspace_prepare` 继续 `resume_specific`，或以 `fork_project_revision` / `fork_checkpoint` 创建独立副本。如果提供 `session_id`，会话须已绑定目标项目。提供 `plan_id` 或环境选择后，`workspace_get` 返回固定计划。继续同一 Workspace 时可以沿用该计划。普通文件发生变更并保存后，正在运行的 Guest 可沿用实测镜像及工具，派生到新 generation。Session 仍可读取历史计划。依赖指纹、授权或证据变化时重新解析环境。
2. 调用 `workspace_restore` 传 `workspace_id`、`checkpoint_id`、`expected_version`、幂等键及 `mode: "new_workspace"` 创建可独立写入的恢复副本。`replace_current` 需要租户管理员或项目所有者权限。现有写者仍在线或所属 Guest 状态未确认时返回 `WORKSPACE_BUSY`。替换前保留当前未保存 generation，使用 `GET /api/v1/workspaces/{id}/checkpoints` 查找备份点。
3. `workspace_export` 的 `tar` 和 `zip` 默认读取最近发布的 checkpoint，也可填写 `project_revision_manifest_id` 选择固定项目版本。新建且未修改的工作区可直接导出基线。归档保留二进制、执行位和符号链接。导出过滤默认秘密路径与版本控制元数据。
4. `git_bundle` 需要指定 `repository_id`，包含固定来源已保存的 Git 提交历史。`patch` 比较指定 Git 来源的已发布工作树与工作区 checkpoint，保持二进制及可执行位语义。可以在与基线一致的工作树上先执行 `git apply --check workspace.patch`。通过 `git bundle verify workspace.bundle` 检验包后，可从包 fetch。
5. 产物在签发后 15 分钟内对发起人开放，下载时重查项目及工作区权限并重新校验大小和 SHA-256。小文件以 `resources/read` 读取 `download_uri`。大文件使用同一主体的 Bearer 凭据请求 `GET /api/v1/workspaces/{id}/exports/{artifact_id}`。

[验收证据](../reports/workspace-tools.md)
