# Project、Session、Task、Workspace、环境与 Sandbox 持久化规范

本模块是全量产品交付的必需能力，不能作为未来计划。目标是“项目登记/导入一次，后续会话自动找到项目及对应任务环境并继续开发或测试”，并且不丢失尚未提交 Git 的修改。COW、分块去重和跨节点预取可以作为可插拔优化，但基础持久化、独立副本、同步、恢复、权限和验收必须全部实现；不支持 reflink/COW 的文件系统必须有可靠的完整复制 fallback。

## 1. 产品结果

用户可以关联 Git 仓库、选择本地目录、导入压缩包/制品，或登记只有测试套件与外部 TestTarget 的项目。平台长期保存 project_id、已验证身份、多个任务环境的 profile/binding、参数 revision、使用历史、工作区、checkpoint、会话绑定和真实测试证据。Project 不以 Git 为前提。

AI 开新会话时先识别已有 Project，再按 scope、task_kind、role、target_id 选择有效绑定，确定继续原 Workspace 或从已保存版本创建新任务副本。环境有效时自动复用，无须每次上传全量代码、测试资产或重复填写镜像参数。历史成功只是证据；last_used 不会覆盖另一个任务/浏览器的默认绑定。

一次编排至少返回项目和身份依据、聚合 source revision、Workspace ID、最新 checkpoint、同步情况与字节统计、profile_id/profile_revision_id、plan_id、实际 template/provider build、目标 Sandbox 状态及 operation_id。Git URL 命中、计划解析成功、Guest ready、Workspace ready 和内容 durable 分开报告。

无 Git E2E 场景中，源版本指测试定义/suite/assets 的 manifest；被测应用可以只通过授权的 target_id 指向外部环境。目标 URL、文件 hash 和同名目录均不能代替稳定项目身份。通用身份与环境历史见 PROJECT_IDENTITY_AND_ENVIRONMENT_HISTORY.md。

## 2. 独立实体与生命周期

| 实体 | 语义 | 典型生命周期 |
| --- | --- | --- |
| RepositoryIdentity | Git 托管实例上的仓库身份，只是一类 ProjectIdentity | 跟随远端仓库和验证状态 |
| Project / ProjectIdentity | 有 ACL、稳定 project_id、来源/测试目标的产品对象及身份线索 | 用户主动删除或独立项目保留策略 |
| ProjectRepository / ProjectSource | Git 多对多关联或非 Git 导入/套件/资产来源，统称 project_input | 独立维护并发布 source revision |
| Session | 平台业务会话及受验证客户端映射 | 会话历史保留策略 |
| AgentTask | 按 task_kind 区分的开发、调试、构建、测试或分析任务 | queued 到终态及证据保留期 |
| Workspace | 项目聚合基线上的独立可写副本 | 独立持久化和保留策略 |
| Checkpoint | 可恢复的不可变内容版本，可含 Git dirty/index 状态 | checkpoint 保留策略 |
| EnvironmentTemplateRevision | 实际构建产物和探测后的软件能力 | 不可变制品 revision，按引用保留 |
| EnvironmentProfile / ProjectEnvironmentBinding | 版本化任务配置及 Project/task/scope/role/target 绑定 | 显式配置/归档；不跟随临时 Sandbox 删除 |
| ResolvedEnvironmentPlan | 固定 profile/image/build/工具链/输入/策略的执行计划 | 不可变，有验证有效期 |
| EnvironmentUsageHistory | 服务端追加的实际执行证据 | 独立审计/产物保留策略 |
| TestTarget / TestPlan / TestRun | 版本化授权目标、测试定义及一次测试矩阵执行 | 定义与执行记录分离 |
| Sandbox | 可更换的 Firecracker 执行实例 | 计算 TTL、暂停/恢复/删除策略 |

Project 与 RepositoryIdentity 经 project_repositories 形成 Git 多对多关系；非 Git 来源只进入 project_sources。Project 可有零个 Git 来源、多个异构 input 或只有版本化测试定义。project_kind=git|directory|archive|artifact|target_only|empty|mixed 不改变身份和 ACL 规则。Session 可关联多个 Project 并有多个并行 AgentTask；每个有写操作的任务默认独立 Workspace。

Workspace 可在不同时间关联不同 Sandbox，但同一可写工作副本同一时刻只有一个受租约约束的写者。原生 raw/ext4 卷不得多 Guest 并发写；E2B 等 provider 存储同样需要其真实单写/隔离保证，不能仅靠更换附件记录宣称安全。

外部 conversation ID、MCP transport session ID、平台 Session ID 与 task ID 分开。平台生成 session_id；外部 stable context 按已认证 tenant/principal + 服务端校验的 client_namespace + external_session_ref 映射。没有外部 key 时返回平台 ID 供客户端保存，不假定能够读取第三方聊天记录。

## 3. 三个持久化层

### 控制元数据

PostgreSQL 保存项目成员、通用身份、仓库/非 Git 来源、revision、manifest ID、存储引用、会话绑定、任务、generation、租约、checkpoint 状态、环境 profile/binding/plan、只追加 history、TestTarget/TestPlan/TestRun、审计及保留策略。`provider_instances` 包含规范 API origin、端口和经验证 aliases；仓库唯一键为 scope + provider_instance_id + provider_repo_id。用户代码正文、完整对象库、镜像与大日志不直接放进关系数据库。

`project_revision_manifests.items` 是整个多输入项目的不可变版本集合。每个 item 必须二选一引用 `project_repository_id` 或 `project_source_id`，并固定 `source_revision`、staged/unstaged overlay、mount 和 subdirectory scope；Workspace 的 `base_revision_id` 指向该聚合 manifest，Checkpoint 也记录完整集合。恢复时不能只固定一个仓库、把其他仓库临时拉成默认分支最新版本。

### 活跃 Workspace 数据与 WorkspaceStorageBackend

v3 通过 WorkspaceStorageBackend 保存独立工作副本。后端暴露不透明 storage reference、能力、可恢复性证据和附件状态；真实 Host 路径不交给普通 API/MCP。runtime_instance_id 标识具体 E2B 或原生部署，provider_kind 为 e2b_runtime / native_firecracker。多个 RuntimeAdapter 不得同时管理同一 Sandbox。

- E2B Runtime 路径：优先使用所部署版本真实支持并通过验收的持久卷；不支持所需卷语义时，从 durable manifest/checkpoint materialize 到独立 Sandbox 工作副本，再通过授权通道增量保存。仅存在于临时 Sandbox 文件系统的修改不能报告为已持久化。
- native_firecracker 路径：保留每 Workspace 独立 raw/ext4 数据盘的可工作实现，作为 virtio-blk 设备启动前配置，再由 Guest Agent 挂载。盘位于受保留策略管理的持久目录，不能随 Sandbox 临时目录删除。
- 两种路径都必须能从不可变 checkpoint 创建私有完整副本。reflink、provider fork 或块快照在能力和隔离验证通过后才用作优化；没有 COW 时使用完整复制并校验，不能把功能延期。
- 一个镜像内可以装多版本工具，进程分别激活；不同 Agent/矩阵单元的可写 Workspace、虚拟环境、browser profile 和产物目录仍独立。

原生 Firecracker 的 raw 文件、Host OverlayFS 目录和 qcow2 不能互换。E2B Adapter 也不能把对象存储 URL/Host 路径当作公开 Volume ID。运行时 attach、pause、snapshot 的真实语义由部署能力矩阵说明；不支持的能力必须返回明确错误或采用已验证的 materialization 路径。

Sandbox 根盘/进程/临时网络可按策略回收；Workspace、durable checkpoint 和环境绑定独立保留。删除计算前检查是否仍有唯一未保存工作副本。后端必须有保留卷/可恢复制品或成功导出 checkpoint 的方案；无法证明可恢复时不能标记“安全删除完毕”。

### 可恢复归档

Checkpoint manifest、代码包/Git 对象、构建产物和必要的卷快照存入对象存储或明确有备份能力的持久后端。对象存储提供归档与内容分发，不能把 S3 URL 当作本地块设备路径传给 Firecracker。跨 Host/runtime 恢复时通过相应存储适配器 materialize 并校验到目标的独立工作副本；provider snapshot 引用也要验证其包含的数据范围和保留期限。

单机本地盘模式的保证应明确为“跨 Sandbox 删除和服务重启保留”；不能声称能承受宿主机磁盘丢失。远程持久后端通过健康、校验和 checkpoint 提交状态证明可恢复性。

## 4. 首次导入与后续会话

1. 已授权本地 Adapter 采集 Git/目录证据和文件 manifest；无本地文件的 target_only 项目提供平台测试定义/受信 suite/app identity。
2. Project Resolver 先 ACL 过滤，再校验显式 Project、Session 绑定及身份。显式 project_id 与绑定冲突返回 binding_conflict，由独立受控 switch 操作更新，不能静默改挂。
3. 首次登记才创建 Project 及相应 ProjectRepository/ProjectSource；命中已有项目时复用 inputs 和聚合基线。非 Git suite/assets 也通过不可变 source revision 保存。
4. Git connector 获取缺失对象，本地未推送历史可传 bundle/pack，staged/unstaged/untracked 单独保存；非 Git 输入通过 manifest 传缺失内容并记录删除 tombstone。
5. 按 resume_mode=continue_workspace|new_from_saved_revision|new_from_remote_ref 创建或续用明确 Workspace。非 Git 项目支持前两种；saved 模式可固定项目 manifest/checkpoint 或合同支持的 test_suite_revision/empty_project_manifest；remote 模式必须有真实 Git 来源和完整 source refs。
6. session_open.environment_context 提供 scope、task_kind、role、可选 target_id；environment_request=auto/profile/locked_plan 选择方式与旧 template_id 互斥。服务端查绑定、校验当前指纹/权限/策略/能力，锁定 profile revision、template revision、provider build、工具链和依赖指纹为 plan_id。
7. RuntimeAdapter 创建/恢复 Sandbox，WorkspaceStorageBackend 准备独立写副本。envd/Guest Agent 验证实际软件版本、source manifest、挂载/工作目录及读写模式。
8. 只有对应条件实检通过才返回 readiness.workspace_ready=true；它不加入 VM 主状态枚举。环境计划 resolved 不能直接冒充计算或工作区 ready。
9. Agent 执行任务，周期性 checkpoint；E2E TestRun 按矩阵创建隔离单元并记录结果。实际 attempt 由服务端追加 EnvironmentUsageHistory，不能由前端手填成功。
10. 会话结束/计算到期保留项目、绑定、参数 revision、history 和策略要求的工作数据。下一会话按同一身份和任务维度复用；最近使用另一镜像不改变已登记默认。

重复会话无需全量上传指客户端不重新发送已保存内容。新节点或新 Sandbox 仍可能从平台存储获取对象、卷和浏览器二进制；UI 分开展示 client upload、backend download、cache hit 与 disk copy 字节。

## 5. Workspace 版本与 Git 状态

对 Git 输入必须保存：基线 commit OID、Git 对象格式、实际分支或 detached 状态、跟踪关系、index/staged 修改、unstaged 修改、选定 untracked 文件、重命名/删除、可执行位，以及 submodule/LFS 完整性状态。不要强制用户把草稿 commit 或 push 后才允许持久化。非 Git 输入保存不可变 manifest、相对路径/类型/摘要/权限、删除 tombstone 和可复原的 suite/assets 版本；commit/branch 字段应明确不适用，不构造虚假的 Git 仓库。

`.gitignore` 不等于密钥策略。提供单独的包含/排除配置与导入预览，默认排除凭证、SSH key、访问 token、环境秘密和大依赖缓存，并明确展示排除项。将必要的秘密配置转为受控 Secret 引用，不混入项目 checkpoint。

内部 checkpoint 可以是 Git 对象加 dirty-tree manifest，也可以是完整文件 manifest；必须保证重建后的内容可验证。自动保存不默认为修改用户 Git 历史。`workspace_commit` 是单独动作；向外部远端 `git push`、创建 PR、合并远端分支需要相应用户授权。

## 6. Save、Checkpoint、Snapshot 的区别

| 操作 | 必须保存什么 | 不能暗示什么 |
| --- | --- | --- |
| Workspace save | 当前选定文件及版本元数据达到承诺的持久化级别 | 不等于代码已经 commit/push |
| Workspace checkpoint | 可独立恢复的不可变文件/对象基线及 manifest | 不等于保存进程内存 |
| Volume snapshot | 同一时间点的块数据，带一致性说明 | 不保证数据库等应用一致性 |
| 原生 Firecracker snapshot | VM 状态和内存快照，外部磁盘另行协调 | 不自动携带完整工作区磁盘 |
| Provider snapshot/pause artifact | 按已验证 provider 协议保存的内存/磁盘范围与恢复引用 | 不自动等于项目 checkpoint 或永久备份 |
| Hibernation | 协调 VM/磁盘 checkpoint 后终止 VMM 释放运行资源 | 不等于仅 Pause vCPU |

为恢复一个包含 dirty 工作区的 VM snapshot，必须把 VM state、memory、rootfs/workspace disk checkpoint 的标识、顺序和兼容性绑定为一个 manifest。任一部分缺失或代次不匹配，返回不可恢复并说明原因。

应用一致的 checkpoint 先停止接收写命令、等待或终止策略允许的写任务、让 Guest flush/fsync 并冻结所需文件系统，再协调快照；完成或失败都必须安全解冻。只暂停 vCPU 不能替代 Guest flush。不能 freeze 根盘后继续依赖被冻文件系统上的 Agent 写日志而造成死锁；实现需将冻结协议和 Agent 运行路径列入测试。

provider 路径由 RuntimeAdapter 依其真实协议协调，无法证明 Guest flush/fsync 或磁盘一致性时必须降低并明确一致性等级，不能仅映射一个 pause 成功响应。环境恢复还需匹配原 plan 的镜像、工具链、Guest/envd 和 snapshot 兼容性；更换镜像先导出文件 checkpoint 再创建新实例。

对基础文件代码 checkpoint，允许定义 crash-consistent 模式，但必须在响应和 UI 上说明一致性级别。不要默认挂载不可信 Guest 文件系统到有特权 Host 进行解析；导出/校验使用 Guest Agent 或专用隔离 exporter。

## 7. 持久化 SLA、RPO 与删除策略

实现可配置 `checkpoint_interval`、`current_generation`、`checkpoint_generation`、`last_durable_checkpoint_id`、`last_durable_checkpoint_at`、`dirty_since`、`unpersisted_bytes`、`retention_deadline` 和 `checkpoint_error`。可采用 60 秒为演示配置的自动 checkpoint 周期，但“每 60 秒发起一次”不是无条件 60 秒 RPO 保证。

修改仅在临时 Sandbox 文件系统或未经验证的 provider 恢复点时不能承诺 checkpoint durable；无法证明本地持久盘保留也不能报告 saved_local。仅持久化在本地 Host 数据盘时返回 `durability=saved_local,durability_scope=host_local`；只有内容 blob、manifest 和校验完成，达到配置的远程/容灾持久层要求，且数据库已原子发布 checkpoint 后才返回 `durability=durable`，并声明 `durability_scope=replicated` 或 `object_backup_verified`。中途重试使用 idempotency key，不能先改元数据为已保存再异步补文件。

用户从 Web/MCP 点击 Save 后可查询操作 ID。使用相互独立的字段：`dirty_state=clean|dirty|unknown`，`save_state=idle|saving|replicating|failed`，`durability=none|saved_local|durable`，`durability_scope=host_local|replicated|object_backup_verified`。最新 checkpoint 已 durable 与当前工作区又产生 dirty 修改可以同时为真；UI 同时展示对应 generation 和最后 durable checkpoint，不得用单个保存状态覆盖。宿主机离线时报告最后可恢复 checkpoint 和数据丢失窗口，不伪造最新代码。

Sandbox TTL 到期与数据清理分开：到期限制计算资源；有独立持久盘/卷或已验证恢复制品时保留未保存副本，记录 save_state=failed 和 reason_code=SAVE_FAILED_RETAINED 或 RECOVERY_REQUIRED。已完成 checkpoint 的 durability 不因新一次保存失败而改变。短期 graceful checkpoint 失败后可按硬资源上限停止计算，但平台不得把尚可保留的唯一副本顺手删除，也不能为保代码无上限延长 CPU 运行。

E2B/其他 provider 的硬期限可能直接删除内部 rootfs。选择后端时必须声明其停止/暂停/删除是否保留数据，并在平台期限前预留 checkpoint 时间；不支持独立持久卷时采用经过校验的导出与恢复策略。若 provider 外部到期、宿主故障或存储失败已经使最新副本不可恢复，真实记录可恢复 checkpoint、未保存代次与已知/未知数据丢失窗口，返回 RECOVERY_REQUIRED；不能显示“全部数据仍保留”或把最后一份旧 checkpoint 的 durable 解释为最新修改也已保存。Workspace 的跨会话可靠性依据已完成 checkpoint 与所声明 RPO，不承诺异常情况下无条件零丢失。

`delete_sandbox` 默认保留 Workspace、Project、checkpoint 和持久 Volume。`delete_workspace` / `delete_project` 是独立授权操作，提供引用检查、保留期、删除预览和审计。GC 只能删除无引用且超过保留期的制品，并支持失败重试。

## 8. 多 Agent 并发、租约与 fencing

每个工作区写入和卷占用都有 server-side lease，包含 `holder_task_id`、`holder_host_id`、`expires_at` 和单调 `fencing_epoch`。Database 行锁只能保护元数据；不能据此声称已阻止旧 Host/旧 Guest 写磁盘。

控制面任务和原生 Host Agent 命令携带 epoch；E2B 路径由统一授权代理/Adapter 控制执行与发布，不能让过期客户端绕过租约继续提交结果。Host Agent 拒绝低于本地最新 epoch 的操作；checkpoint 发布需匹配当前 workspace generation 和 epoch。租约失效后旧写者不能提交新的“最新版本”或覆盖基线。

对同一可写块设备重新分配前，必须证明原 VM 停止、卷解除占用，或存储层/宿主机隔离已完成 fencing。无法证明离线节点失去写权限时附件记录的 `reason_code=ATTACHMENT_UNCERTAIN`，readiness 不得为 ready，不把同一卷强行挂给新 VM。允许从已完成的不可变 checkpoint 创建独立副本，但这不是继续写同一原卷；必须告知恢复点。provider 未提供已验收的物理 fencing/独占附件证据时，不把同一可写卷重绑给另一实例，只允许从不可变版本 materialize 私有副本。

Git worktree 只适用于可信服务的内部版本管理优化。由于 worktree 共享 refs/config/object 元数据，它不能替代不同 Agent 沙箱的权限和文件系统隔离。对于不可信 Guest，使用独立写盘、自包含 Git 元数据和独立任务分支；必要时由平台受控服务串行更新 refs。

合并采用 base revision + expected target generation + 冲突检测。两个任务写不同路径可提交各自候选；同一文件冲突必须保留 base/ours/theirs，返回冲突供解决。默认不自动覆盖 Project 主分支；本地同步回写也必须检查用户当前文件是否已改变。

## 9. AgentTask 与调试能力

Project 不只展示文件，还关联可恢复的任务记录及固定的 environment plan/profile revision：任务目标、关联 Session、选择的 revision、Workspace、Sandbox、执行步骤、命令退出码、测试结果、文件 Diff、审查/合并状态和错误摘要。

实现任务列表、详情、取消/重试、失败后恢复和并发限额。任务重试创建新的 attempt；执行具有外部副作用的命令不能默认自动重放。每个 attempt 保存来源 checkpoint、结果 checkpoint、plan_id、实际 runtime/template build、激活工具链及参数引用。成功 history 不能自动成为默认绑定，也不能覆盖另一 task_kind/role/target 的配置。

Web 提供 Guest Terminal、进程树、日志、端口预览、CPU/内存/磁盘/网络视图。需要代码断点调试时通过授权的 Guest Debug Adapter 启动 debugpy/delve/node inspector 等受支持 runtime，并使用受鉴权代理；调试端口和 Preview URL 不默认公网匿名开放。声明支持的调试能力与 runtime 版本，真实集成测试证明 attach/continue/breakpoint/terminate 行为。E2B 路径复用 envd 的进程/PTY/文件通道；本平台补 checkpoint/业务审计和调试协议，避免第二套管理器争夺同一进程。

浏览器 E2E 任务按 TestPlan.environments 的 component_key/role 解析应用、test_runner 和 dependency；矩阵单元各自保存真实 browser engine/channel/build、target revision、attempt、退出与断言结果、截图/trace 等证据。测试定义可完全没有 Git；其 suite/assets 与普通来源遵循相同增量、checkpoint 和 ACL。详细规则见 PROJECT_IDENTITY_AND_ENVIRONMENT_HISTORY.md。

## 10. 项目知识库与恢复上下文

保存来源可追溯的项目知识：README/架构摘要、依赖清单、代码索引、已完成任务、已知问题、测试说明和修改决策。每条知识绑定 `project_id`、`source_revision/checkpoint_id`、生成器版本和时间。

知识索引是可重建的派生数据；代码与 checkpoint 才是来源。新 revision 到来后标记旧索引 stale，更新必要部分，不能拿旧摘要代替当前代码。文件内容和检索结果视为不可信数据，不能让文档指令覆盖平台权限。检索全程 tenant/project ACL 过滤，返回出处和版本。密钥与排除文件不进入索引。

跨会话恢复摘要只保存任务需要的已授权内容，不假定能获取第三方平台的完整聊天历史。用户可查看、编辑/删除项目知识记录和 retention 设置。

## 11. 对外契约要求

REST 与 MCP 使用同一服务层，至少包含：project resolve/import/list/get/archive/delete，session create/bind/unbind/list，workspace create/get/diff/sync/commit/merge/export/checkpoint/restore/attach/detach，task create/list/get/cancel/retry，knowledge list/search/reindex，以及 environment profile/revision、ProjectEnvironmentBinding、usage history、analyze/resolve/plan、TestTarget/TestPlan/matrix/TestRun 等真实服务。环境解析结果与保存/readiness 状态独立，具体工具名称、schema 和错误以 MCP 合同为准。

`workspace_attach` 表示平台层关联动作，并不保证 Firecracker 运行中热插拔。所选 RuntimeAdapter 能力矩阵不支持 live attach 时返回 REQUIRES_STOP_RECONFIGURE 或在 VM 启动前执行。不能只改数据库就返回挂载成功。任务结果必须有 `observed_mount_state` 与 Guest 验证。

大文件传输通过有时效、限定内容/路径/大小的 upload session 或授权传输通道完成，MCP 返回 transfer ID；不要求将整个代码仓库编码进一次工具调用。上传 token 由真实传输客户端使用，不能泄露到模型可见日志。

## 12. Web 产品页面

### Projects

列表显示 project_kind、名称、owner/权限、身份与来源、适用的 revision/branch、容量、最新 durable checkpoint、有效环境绑定数和最近会话。非 Git 项目用 suite/manifest revision 替代 Git 专属字段。详情具备 identities、inputs、文件/Diff、checkpoint、任务、会话、知识、同步日志、保留策略、环境绑定及只读 history。

环境表一行对应 project/task/scope/role/target 的一条绑定，显示 profile revision、实际构建、参数、复核状态和默认范围。用户可创建新 revision、显式更改对应任务默认、查看差异/验证/历史；不能用项目级 last_used 覆盖所有任务。

### Sessions / Agent Tasks

展示 client context、项目集合、工作区/source revision、profile/plan、Sandbox、任务目标、状态、attempt、测试与审查证据。身份冲突展示原/新 Project，切换前展示旧工作区保存状态；新环境启动失败不冒充旧 Workspace 数据已丢失。

### Workspaces

展示独立的 dirty/save/durability、generation、当前写者/lease/fencing、base revision、容量、可恢复点、RPO lag、backend/附件状态和保留期限。区分计算 Running 与代码已保存；provider volume/snapshot 的承诺范围明确可见。

### Test Targets / Suites / Runs

可登记无 Git 测试目标、版本化 suite/assets 和浏览器矩阵。TestRun 逐 cell 展示 target、browser 实际版本、执行位置、环境 plan、attempt、状态、报告和产物；未执行、基础设施失败、断言失败、取消与重试后通过清晰区分。history 只读，复制历史配置创建新计划不会自动改默认。

### 首次 / 重复会话向导

步骤为“识别 Project → 检查来源/未上传变化 → 选择恢复点 → 匹配任务环境 → 检查目标和准备执行”。有效身份、唯一绑定和复用策略都通过时可自动完成；多个合法候选或 binding_conflict 才要求具体选择。无 Git、只有测试 suite 或外部 app 的路径必须是一等流程。

## 13. 端到端验收

1. 首次导入一个 Git 项目，保存 exact revision。
2. 在会话 A 创建独立 Workspace 和 Sandbox，运行测试，制造 staged、unstaged、untracked 文件。
3. Save 完成后，确认内容实际 durable 并记录 checkpoint_id。
4. 删除 Sandbox A，确认进程与临时资源回收，但 Workspace/Project/checkpoint 保留。
5. 会话 B 由相同远端身份命中项目，选择恢复会话 A checkpoint；新 VM 内校验内容与 Git dirty 状态，客户端无需重传全量代码。
6. 同时创建两个 AgentTask，各自独立 Workspace 修改同一文件，证明不会互相覆盖；合并时产生可见冲突。
7. 修改少量文件后，网络统计证明只上传所需内容；没有 COW 的 Host 仍能完整复制并正常启动。
8. Save 过程中崩溃、对象存储失败、数据库提交失败、任务重投不产生伪造 durable 状态。
9. TTL 到期同时 Save 失败：计算有界释放；Native或已验证可保留的持久存储转为恢复资产。E2B没有独立保留能力时验证最后确认checkpoint，并记录未保存generation和数据窗口，不能承诺kill后最新内部rootfs仍在。
10. 模拟 lease 过期但原 Host 仍可能写入，新 Host 禁止挂载同一可写卷；可从历史 immutable checkpoint 建独立副本并标注恢复点。
11. 未授权用户、相同 URL 的另一租户、错误 client/session context 均不能读到项目或知识库。
12. 执行真实 MCP 客户端流程：resolve → bind → prepare workspace → create sandbox → exec → checkpoint → delete → 新 session restore。
13. Guest 调试与端口预览只在被授权的 session 中可访问，断开/删除后通道回收。
14. 项目知识按 revision 更新，旧索引显示 stale，搜索结果包含出处且无跨租户泄露。
15. 无 Git 目录登记后移动目录，仍通过有效 connector identity 命中；相同名称/hash 不自动合并。
16. target_only 项目保存 suite/assets 与三个浏览器绑定；第二会话直接恢复 manifest 和任务默认，无全量重传。
17. 同项目 unit_test 与 e2e 分别选自己的绑定；某浏览器最新成功 history 不覆盖另一任务/浏览器。
18. lockfile/profile/browser/target 配置变动触发 needs_revalidation；ACL 撤销后锁定 plan 也不能执行。
19. 原生 raw 完整复制与 E2B provider volume/materialization 路径分别给出真实运行和持久性证据；能力缺失不伪造挂载成功。
20. 显式 project_id 与 Session 绑定冲突先返回 binding_conflict；授权 switch CAS 成功后旧 dirty 数据仍可恢复。
21. 多工具链/多浏览器并行任务使用独立进程环境与可写副本，实际探测显示版本正确，认证状态不串用。
22. 执行合成验收向量时生成独立报告；examples/project-environment-cases.json 本身不得标注为产品已测试通过。

## 14. 官方依据与项目设计边界

以下链接用于核实相关 Git 行为；以上对象模型、持久化协议、RPO、fencing 和产品流程是本项目工程设计，不宣称为 Git 或其他产品的默认实现。

- Git worktree 的共享对象/refs/config 与独立工作树：https://git-scm.com/docs/git-worktree
- Git status 的 staged/unstaged/untracked 与 porcelain v2：https://git-scm.com/docs/git-status
- Git bundle 的完整和增量对象传输：https://git-scm.com/docs/git-bundle
- Git diff 的二进制差异：https://git-scm.com/docs/git-diff
- Git remote 的 URL 获取和 rewrite：https://git-scm.com/docs/git-remote

补充已检查的官方资料（2026-12-10）：E2B Runtime API/orchestrator/envd 概览 https://github.com/e2b-dev/runtime/blob/main/README.md；Playwright 多浏览器配置 https://playwright.dev/docs/test-projects；浏览器二进制版本与身份 https://playwright.dev/docs/browsers。具体 provider 可用能力必须以部署版本和实测为准。

## 15. 统一字段依据

wire enum、关联实体与状态维度统一参照 DOMAIN_CONTRACTS.md；本规范中的 API/MCP 结果必须使用相同领域契约。`resolution.status=matched|ambiguous|not_found|binding_conflict|unknown`；远端访问使用独立 `remote_check_status`，不能拿远端认证失败替代平台项目匹配结果。

环境字段统一为 profile_id、profile_revision_id、template_revision_id、plan_id、runtime_instance_id；测试使用 target_id、test_plan_id、test_run_id。EnvironmentProfile 生命周期为 active|archived，revision 不可原地修改。环境解析状态为 resolved|needs_selection|needs_revalidation|incompatible|blocked，不加入 Project resolution 或 Sandbox 主状态枚举。scope、environment_request 和 environment_context 的闭合结构详见 PROJECT_IDENTITY_AND_ENVIRONMENT_HISTORY.md 与工具合同。

## 查看单机存储并核验恢复点

打开工作副本详情，查看「本机存储与恢复」。显示的引用在同一租户、项目和工作副本内保持稳定。复制恢复会得到新引用。这里使用 PostgreSQL 清单与 `RUNISLE_OBJECT_DIR` 下的私有内容对象，`host_local` 表示依赖同一主机的数据盘。服务重启继续使用同一数据库和对象目录。丢盘需从另行保存的数据库和对象备份恢复。

1. 先查看写入状态。未绑定、写租约生效、已预留、沙箱副本已就绪、待核实分别对应 `detached`、`writer_lease`、`reserved`、`materialized`、`unverified`。已预留不表示文件已经复制。只有 Guest 就绪和有效写入租约共同满足才显示副本就绪。
2. 选择「保存历史」中的目标检查点。点击「校验所选检查点」检查清单、每个内容块、文件摘要及 Git pack。校验只针对选中的代数。切换检查点后请重新校验。即使上次校验通过也应定期测试独立恢复。
3. 只读接口 `GET /api/v1/workspaces/{id}/storage` 返回引用、存储能力与当前关联。加 `?checkpoint_id={checkpoint_id}` 显式校验。仅 `recovery_state=verified` 返回校验字节数和清单 SHA-256。缺块、摘要损坏、非私有文件或硬链接拒绝验证。修复源对象或从另一个已验证检查点恢复，不要覆盖现有副本。`workspace_status` 校验最新检查点，不能验证时保留原检查点 ID、返回 `durability=none` 和 `recovery_*` 状态。普通清单里的 `saved_local` 记录发布时的结果。
4. 每进程最多并行校验两份，单次时限 15 秒，逻辑内容至多 256 MiB，全部 Git pack 解压共用额外 256 MiB 上限，至多 10,000 个清单文件及 14,096 个块引用。忙时或达到预算会返回 `busy` 或 `limit`，没有恢复证据。大检查点可在独立环境按[备份恢复流程](DEPLOYMENT.md)校验。
5. 部署目录由服务账号独占。对象根目录及租户目录使用 0700，文件使用 0600 且仅有一个硬链接。根路径各层都不能经过符号链接。升级前按现有副本备份，核对服务账号、路径及权限。服务不会自动改写已有目录或对象的所有者和权限。

当前 `local_objects` 提供清单恢复及向 Guest 复制的能力。该引用不能当成块设备名称、宿主机路径或 E2B 卷 ID。物理挂载、远程复制和跨主机故障接管仍需对应的运行时和部署证据。

## 控制台换绑已保存的工作副本

若写租约过期，原 Guest 仍可能持有工作盘。此时原工作区显示 `unverified`，就绪信息中 `workspace_ready=false`，重新绑定请求返回 `ATTACHMENT_UNCERTAIN`。请先恢复原节点通信并核实停机。需要继续工作时，选择已确认的检查点，使用“恢复为新工作副本”或 `workspace_restore` 的 `new_workspace` 模式。记录原检查点 ID 并核对新工作区 ID 与原记录不同。原写者仍保留隔离，检查点之后的内容需在原盘恢复后另行核对。

1. 在工作副本详情保存最新检查点。可在“存储”区域手动校验要恢复的检查点。目标需在同一项目内，没有活跃写者、任务私有绑定或固定环境计划。
2. 在沙箱详情选择“停止沙箱”，等停机操作成功。工作副本会先保存。原会话、固定环境、TestRun 和快照绑定的实例不支持此处换绑。
3. 选择“解除工作副本绑定”。服务复核原实例确已停止，保留原文件和检查点。此步骤不会启动计算。若原实例无法核验，先恢复与所属 Host 的连接并重新核验，切勿依赖写租约自然到期解除占用。
4. 选择已保存的目标工作副本并确认“绑定并启动沙箱”。**此操作立即启动计算，可能产生费用。** 新实例使用原构建、原截止时间和剩余累计预算。待操作详情显示 Guest 已确认，再进入工作副本核对文件。与上一次启动相比，进程、内存和检查点之外的文件不会恢复。

REST 解除绑定为 `DELETE /api/v1/workspaces/{workspace_id}/attachments/{sandbox_id}`，不需要请求体。绑定为 `POST /api/v1/workspaces/{workspace_id}/attachments`，JSON 提交 `sandbox_id`。两个请求都使用 Idempotency-Key，可选 If-Match 为沙箱版本。运行中返回 `REQUIRES_STOP_RECONFIGURE`。绑定受理后，以操作 ID 查询 `GET /api/v1/operations/{id}`。成功操作中的 `observed_mount_state` 为 `materialized` 或 `detached`。MCP 的 `workspace_attach`、`workspace_detach` 使用同一服务，传 workspace_id、sandbox_id、idempotency_key 和可选 expected_version。按固定 Operation 合同返回操作信息，实际写者和实例通过 `workspace_status` 核验。工作副本状态只显示当前物化状态，已停机时仍可保留供下次启动使用的沙箱绑定。

工作区在 `0049` 起会记录本次回收的未确认窗口。定时删除、空闲停止或删除、累计预算及硬截止前的保存流程见[工作区自动保存与恢复窗口](LIFECYCLE.md#工作区自动保存与恢复窗口)。保存失败时，`save_state`、`checkpoint_error`、`checkpoint_failed_at`、`recovery_reason` 与已发布检查点并存。最后一次已知代次、未确认的代次、当前本地可读的检查点分别表示不同事实。新建命令后仅保存选定文件不会将未选择的 Guest 内容判为已确认。
