# MCP 工具目录与 V3 迁移

契约版本 4.0；共 152 个目标工具。该目录是开发规格，不是运行中Server，也不表示工具已实现。

默认 Streamable HTTP `/mcp`；普通Agent仅发现其已授权且已实现的工具。BaseTemplate上传/发布、Host/Storage管理、Secret明文写入由Web管理API承担。

## V3 工具调整

| V3 工具 | V4 处理 |
| --- | --- |
| `sandbox_port_expose` | Guest外部入站在当前范围禁用，旧调用返回FEATURE_DISABLED。 |
| `sandbox_port_list` | 不再暴露Guest预览端口；旧记录仅用于管理员迁移和审计。 |
| `sandbox_port_revoke` | 由管理员迁移/清理已有入口；新Agent目录不发布该工具。 |
| `image_catalog_register` | 原始基础产物仅Admin经Web管理API上传/验证/发布；普通Agent改用image_recipe_create和image_build_start。 |

`image_build_start` 改为引用已保存的 `recipe_revision_id`；原任意配方artifact必须先经配方导入/校验。`image_catalog_set_status`仅管理授权CustomImage状态，不能操作平台模板。旧`template_id`和`ProfileSpec.secret_refs`是受限迁移字段，新调用使用`image_revision_id`和`injection_profile_refs`。

## 通用执行语义

每次调用重新鉴权、资源ID类型与归属校验；JSON Schema不能证明真实模板发布、能力、权限、字段hash一致或执行完成。后台accepted与最终ready/succeeded分开，status查询断线不取消已接受的Exec/Operation。输出仅由真实服务生成。

## 完整目录

### sandbox

| 工具 | 功能 | 权限 scopes |
| --- | --- | --- |
| `sandbox_create` | 创建真实执行环境，完成前返回 operation。 | `sandbox:write` |
| `sandbox_get` | 读取授权 Sandbox 状态。 | `sandbox:read` |
| `sandbox_list` | 列出当前身份有权访问的 Sandbox。 | `sandbox:read` |
| `sandbox_start` | 执行 Sandbox start；基于能力和状态机检查。 | `sandbox:write` |
| `sandbox_pause` | 执行 Sandbox pause；基于能力和状态机检查。 | `sandbox:write` |
| `sandbox_resume` | 执行 Sandbox resume；基于能力和状态机检查。 | `sandbox:write` |
| `sandbox_stop` | 执行 Sandbox stop；基于能力和状态机检查。 | `sandbox:write` |
| `sandbox_kill` | 执行 Sandbox kill；基于能力和状态机检查。 | `sandbox:write` |
| `sandbox_reboot` | 执行 Sandbox reboot；基于能力和状态机检查。 | `sandbox:write` |
| `sandbox_destroy` | 执行 Sandbox destroy；基于能力和状态机检查。 | `sandbox:write` |
| `sandbox_extend_ttl` | 更新有效期；不越过 hard deadline。 | `sandbox:write` |
| `sandbox_set_lifecycle_policy` | 设置持久化生命周期策略。 | `sandbox:write` |
| `sandbox_exec` | 仅在 Guest 内执行 executable + argv，限制超时、输出和并发。 | `sandbox:exec` |
| `sandbox_exec_start` | 仅在 Guest 内执行 executable + argv，限制超时、输出和并发。 | `sandbox:exec` |
| `sandbox_exec_get` | 读取已登记执行结果。 | `sandbox:read` |
| `sandbox_exec_cancel` | 请求取消 Guest 执行；返回实际取消状态。 | `sandbox:exec` |
| `sandbox_process_list` | 列出 Guest 进程。 | `sandbox:read` |
| `sandbox_process_kill` | 向 Guest 进程组发送受控信号。 | `sandbox:exec` |
| `sandbox_pty_open` | 建立 Guest PTY，不是 Host shell。 | `sandbox:exec` |
| `sandbox_pty_write` | 写入 PTY 字节序列；输入可能触发任意 Guest 命令。 | `sandbox:exec` |
| `sandbox_pty_resize` | 修改 PTY 尺寸。 | `sandbox:exec` |
| `sandbox_pty_close` | 关闭授权 PTY 会话及其执行资源。 | `sandbox:exec` |
| `sandbox_list_files` | 列举授权工作区目录。 | `workspace:read` |
| `sandbox_read_file` | 读取限量文件内容并返回内容hash。 | `workspace:read` |
| `sandbox_write_file` | 条件写入 Guest 工作区文件。 | `workspace:write` |
| `sandbox_upload_file` | 将已授权上传产物写入 Guest；大文件不经 MCP 内联。 | `workspace:write` |
| `sandbox_download_file` | 导出 Guest 文件到短期私有产物。 | `workspace:read` |
| `sandbox_mkdir` | 创建工作区目录。 | `workspace:write` |
| `sandbox_delete_file` | 删除限定工作区中的文件/目录。 | `workspace:write` |
| `sandbox_watch_directory` | 查询工作区目录变更游标；不无限阻塞。 | `workspace:read` |
| `sandbox_snapshot_create` | 编排一致性磁盘 checkpoint 和 VM 状态快照。 | `snapshot:write` |
| `sandbox_snapshot_list` | 列出授权 VM 快照。 | `snapshot:read` |
| `sandbox_snapshot_restore` | 恢复已校验的 VM/磁盘联合快照。 | `snapshot:write` |
| `sandbox_fork` | 克隆独立磁盘和执行身份的新 Sandbox。 | `sandbox:write` |
### volume

| 工具 | 功能 | 权限 scopes |
| --- | --- | --- |
| `volume_create` | 创建持久卷。 | `volume:write` |
| `volume_list` | 列出授权持久卷。 | `volume:read` |
| `volume_attach` | 在支持的状态下编排卷连接；不伪造热插拔。 | `volume:write` |
| `volume_detach` | 在支持的状态下编排卷连接；不伪造热插拔。 | `volume:write` |
| `volume_delete` | 删除未挂载持久卷，独立高风险授权。 | `volume:delete` |
### sandbox

| 工具 | 功能 | 权限 scopes |
| --- | --- | --- |
| `sandbox_network_get` | 读取 Sandbox 网络策略应用状态。 | `sandbox:read` |
| `sandbox_network_policy_set` | 应用经授权网络策略。 | `network:write` |
| `sandbox_metrics_get` | 读取带采样来源和时间的真实指标。 | `sandbox:read` |
| `sandbox_logs_get` | 读取已脱敏日志。 | `sandbox:read` |
| `sandbox_events_list` | 读取生命周期事件。 | `sandbox:read` |
| `sandbox_operation_get` | 读取异步 Sandbox operation。 | `sandbox:read` |
| `sandbox_health_check` | 检查执行环境就绪和 Guest Agent 健康。 | `sandbox:read` |
| `sandbox_hibernate` | 休眠/唤醒工作流；休眠包含保存磁盘+VM状态并退出VMM释放内存。 | `sandbox:write` |
| `sandbox_unhibernate` | 休眠/唤醒工作流；休眠包含保存磁盘+VM状态并退出VMM释放内存。 | `sandbox:write` |
### project

| 工具 | 功能 | 权限 scopes |
| --- | --- | --- |
| `project_create` | 创建长期项目，可为Git、本地目录、归档、产物、空项目或只含测试目标。 | `project:write` |
| `project_import` | 导入 Git 或已经上传的本地项目。 | `project:write`, `workspace:write` |
| `project_list` | 列出有访问权限的项目。 | `project:read` |
| `project_get` | 读取长期项目状态。 | `project:read` |
| `project_resolve` | 只读匹配项目，不隐式绑定、导入或同步。 | `project:read` |
| `project_archive` | 项目archive，不因 Sandbox 删除自动触发。 | `project:write` |
| `project_delete` | 项目delete，不因 Sandbox 删除自动触发。 | `project:delete` |
### repository

| 工具 | 功能 | 权限 scopes |
| --- | --- | --- |
| `repository_probe` | 分别检查平台仓库登记与授权远端可访问性。 | `repository:read` |
| `repository_sync_plan` | 生成不覆盖现有工作区的差量同步计划。 | `repository:read`, `workspace:read` |
| `repository_sync_apply` | 按校验后的计划和代数原子提交上传变更。 | `repository:write`, `workspace:write` |
| `repository_push` | 向授权Git远端推送指定ref，不由保存动作自动触发。 | `repository:push` |
### session

| 工具 | 功能 | 权限 scopes |
| --- | --- | --- |
| `session_open` | 一次编排项目/身份、会话绑定、增量同步、任务环境解析、独立工作区和Runtime实检就绪。 | `session:write`, `project:read`, `workspace:write`, `sandbox:write` |
| `session_get` | 读取业务会话，不是MCP连接。 | `session:read` |
| `session_list` | 列出授权业务会话。 | `session:read` |
| `session_bind_project` | 更新业务会话的项目绑定并记录依据。 | `session:write`, `project:read` |
| `session_unbind_project` | 更新业务会话的项目绑定并记录依据。 | `session:write`, `project:read` |
### workspace

| 工具 | 功能 | 权限 scopes |
| --- | --- | --- |
| `workspace_prepare` | 恢复指定工作区或从不可变基线生成独立工作副本。 | `workspace:write` |
| `workspace_get` | 读取工作区及保存状态。 | `workspace:read` |
| `workspace_list` | 列出授权工作区。 | `workspace:read` |
| `workspace_attach` | 绑定/解绑隔离工作区，遵守块设备能力和单写者lease。 | `workspace:write`, `sandbox:write` |
| `workspace_detach` | 绑定/解绑隔离工作区，遵守块设备能力和单写者lease。 | `workspace:write`, `sandbox:write` |
| `workspace_status` | 读取dirty、保存、绑定和租约状态。 | `workspace:read` |
| `workspace_diff` | 比较工作区与显式基线，保留未提交修改。 | `workspace:read` |
| `workspace_checkpoint` | 保存文件状态含允许的未提交变化；不是Git commit。 | `workspace:write` |
| `workspace_restore` | 从代码checkpoint恢复独立工作副本，覆盖需授权。 | `workspace:write` |
| `workspace_export` | 导出代码或补丁到鉴权产物。 | `workspace:read` |
| `workspace_commit` | 在工作区创建Git commit，不自动推送。 | `workspace:commit` |
| `workspace_merge_plan` | 生成可审阅的三方合并计划。 | `workspace:read` |
| `workspace_merge_apply` | 应用已检查代数和冲突的合并计划。 | `workspace:merge` |
### agent

| 工具 | 功能 | 权限 scopes |
| --- | --- | --- |
| `agent_task_create` | 创建持久化Agent任务及独立工作副本；与平台operation分开。 | `task:write` |
| `agent_task_get` | 读取Agent任务状态与产物。 | `task:read` |
| `agent_task_list` | 列出授权Agent任务。 | `task:read` |
| `agent_task_cancel` | 请求取消任务，保留代码检查点。 | `task:write` |
| `agent_run_get` | 读取一个Agent尝试及其独立工作区。 | `task:read` |
### project

| 工具 | 功能 | 权限 scopes |
| --- | --- | --- |
| `project_index_build` | 构建指定revision/checkpoint的代码、依赖和文档索引。 | `knowledge:write` |
| `project_knowledge_search` | 在已授权版本范围检索并返回来源和freshness。 | `knowledge:read` |
| `project_knowledge_get` | 读取有来源/版本的索引条目。 | `knowledge:read` |
| `project_index_delete` | 删除授权索引；不删除项目源文件。 | `knowledge:write` |
### operation

| 工具 | 功能 | 权限 scopes |
| --- | --- | --- |
| `operation_get` | 读取平台后台任务的持久化状态。 | `operation:read` |
| `operation_cancel` | 请求取消可取消operation，不假设已回滚。 | `operation:write` |
### debug

| 工具 | 功能 | 权限 scopes |
| --- | --- | --- |
| `debug_session_start` | 在Guest内启动Go/Delve或Python/debugpy会话，通过平台代理DAP。 | `sandbox:debug` |
| `debug_session_get` | 读取受控调试状态、栈和变量；限制输出。 | `sandbox:debug` |
| `debug_session_action` | 执行continue/pause/step或设置断点，不暴露通用任意Host DAP。 | `sandbox:debug` |
| `debug_session_stop` | 停止Guest调试会话并回收adapter，不隐式删除工作区。 | `sandbox:debug` |
### image

| 工具 | 功能 | 权限 scopes |
| --- | --- | --- |
| `image_catalog_list` | 列出授权且可见的镜像目录及固定模板修订。 | `image:read` |
| `image_catalog_get` | 读取镜像版本、固定产物和真实工具探测结果。 | `image:read` |
| `image_catalog_set_status` | 改变目录可选状态；enabled不等于验证成功。 | `image:write` |
| `image_build_start` | 从已保存的不可变ImageRecipeRevision启动隔离VM构建，基础只能是Admin发布模板；接受返回后台构建状态。 | `image:build` |
| `image_build_get` | 查询真实构建状态、步骤、引用和清理状态，AVAILABLE只在新产物冷启动验收成功后出现。 | `image:read` |
### runtime

| 工具 | 功能 | 权限 scopes |
| --- | --- | --- |
| `runtime_provider_list` | 列出授权Runtime实例及实测能力；不返回管理凭证。 | `runtime:read` |
| `runtime_provider_get` | 读取单Runtime实例的版本、能力来源和健康状态。 | `runtime:read` |
### environment

| 工具 | 功能 | 权限 scopes |
| --- | --- | --- |
| `environment_profile_create` | 创建可复用环境Profile及不可变首个修订。 | `environment:write` |
| `environment_profile_get` | 读取Profile当前或指定历史修订。 | `environment:read` |
| `environment_profile_list` | 分页列出有权限的环境Profile。 | `environment:read` |
| `environment_profile_update` | CAS创建Profile新修订；历史修订与锁定plan不变。 | `environment:write` |
| `environment_profile_archive` | 归档Profile，保留已有修订、运行证据与历史绑定。 | `environment:write` |
### project

| 工具 | 功能 | 权限 scopes |
| --- | --- | --- |
| `project_environment_bind` | 按项目scope/task/role/target保存环境绑定。 | `project:write`, `environment:write` |
| `project_environment_unbind` | 解除指定绑定并保留历史。 | `project:write`, `environment:write` |
| `project_environment_list` | 查询项目多环境绑定及集合版本。 | `project:read`, `environment:read` |
| `project_environment_history` | 读取服务端生成的期望/实测环境与结果历史。 | `project:read`, `environment:read` |
### environment

| 工具 | 功能 | 权限 scopes |
| --- | --- | --- |
| `environment_analyze` | 分析固定代码/测试套件清单，保存可追溯环境需求。 | `project:read`, `environment:write` |
| `environment_resolve` | 解析任务环境并保存不可变执行plan，不启动Sandbox。 | `project:read`, `environment:write` |
| `environment_plan_get` | 读取不可变ResolvedEnvironmentPlan；不会重新匹配或改写。 | `environment:read` |
### project

| 工具 | 功能 | 权限 scopes |
| --- | --- | --- |
| `project_identity_bind` | 验证并绑定稳定项目身份，不以URL或名称自授访问权。 | `project:write` |
### test

| 工具 | 功能 | 权限 scopes |
| --- | --- | --- |
| `test_target_create` | 创建项目拥有的测试目标；URL不是项目身份。 | `project:write`, `test:write` |
| `test_target_get` | 读取授权测试目标，凭证只显示引用。 | `test:read` |
| `test_target_list` | 分页列出项目测试目标。 | `test:read` |
| `test_target_update` | CAS更新目标配置，旧run保留其固定目标版本与hash。 | `test:write` |
| `test_target_archive` | 归档目标并拒绝未授权的新运行，不删除历史产物。 | `test:write` |
| `test_plan_create` | 创建版本化测试矩阵及多角色环境拓扑。 | `test:write` |
| `test_plan_get` | 读取指定测试计划修订。 | `test:read` |
| `test_plan_list` | 列出项目测试计划。 | `test:read` |
| `test_plan_update` | CAS创建新TestPlan修订，不改变历史矩阵与run。 | `test:write` |
| `test_plan_archive` | 归档测试计划且保留修订、run与证据。 | `test:write` |
| `test_matrix_preview` | 展开矩阵、逐角色解析环境并保存有期限的能力预检结果。 | `test:write`, `environment:write` |
| `test_run_start` | 锁定已预检矩阵，启动真实TestRun与隔离子job。 | `test:execute`, `sandbox:write`, `workspace:write` |
| `test_run_get` | 读取测试父run、子job、固定环境与产物引用。 | `test:read` |
| `test_run_list` | 分页列出项目真实运行记录。 | `test:read` |
| `test_run_cancel` | 幂等请求取消run与子job，按执行器实际状态收敛。 | `test:execute` |
| `test_artifact_list` | 读取有授权的测试产物索引与私有资源URI。 | `test:read`, `artifact:read` |
### template

| 工具 | 功能 | 权限 scopes |
| --- | --- | --- |
| `template_list` | 列举当前身份可见且Admin已发布的平台基础模板。 | `template:read` |
| `template_inspect` | 读取Admin模板指定修订的digest、兼容性和验证证据，不返回磁盘上传/外部源控制权。 | `template:read` |
### image

| 工具 | 功能 | 权限 scopes |
| --- | --- | --- |
| `image_recipe_validate` | 校验统一ImageRecipe结构及授权基础模板/资产引用，返回可执行的字段错误，不启动构建。 | `image:read` |
| `image_recipe_create` | 保存基于Admin平台模板的ImageRecipe并生成不可变首修订。 | `image:build` |
| `image_recipe_update` | 按expected_version创建ImageRecipe新修订，保留旧构建输入。 | `image:build` |
| `image_recipe_get` | 读取有权限的配方及不可变修订；所有构建凭据仅返回引用。 | `image:read` |
| `image_recipe_list` | 分页读取当前主体有权使用的配方。 | `image:read` |
| `image_search` | 按工具/语言/版本/架构/能力查找实际已验证的可用镜像，返回匹配证据。 | `image:read` |
| `image_versions` | 读取自定义镜像不可变版本，tag变化不改历史计划。 | `image:read` |
| `image_build_list` | 列举授权构建任务及attempt摘要。 | `image:read` |
| `image_build_logs` | 按游标有界读取已脱敏构建日志，标记截断和EOF。 | `image:read` |
| `image_build_cancel` | 请求取消构建并回收其临时VM/卷；返回operation，不假设即时已清理。 | `image:build` |
### injection

| 工具 | 功能 | 权限 scopes |
| --- | --- | --- |
| `injection_profile_list` | 列出当前身份可使用的启动注入配置，仅元数据。 | `environment:read` |
| `injection_profile_get` | 读取注入配置的非敏感字段与秘密引用，不返回值。 | `environment:read` |
### sandbox

| 工具 | 功能 | 权限 scopes |
| --- | --- | --- |
| `sandbox_environment_list` | 读取Sandbox绑定、已应用配置版本、失败和重启需求，隐藏秘密值。 | `environment:read` |
| `sandbox_environment_bind` | 绑定已授权注入配置；不因为绑定取得未授权Secret的使用权。 | `environment:use`, `sandbox:write` |
| `sandbox_environment_unbind` | 解除授权配置绑定并安排清理；不声称撤回已复制秘密或外部会话。 | `environment:use`, `sandbox:write` |
| `sandbox_environment_refresh` | 重新鉴权并刷新已绑定配置，默认影响后续exec，已运行进程返回restart_required。 | `environment:use`, `sandbox:write` |
| `sandbox_exec_read` | 有界增量读取后台任务stdout/stderr，返回游标、截断和退出结果。 | `sandbox:exec` |
| `sandbox_exec_write_stdin` | 向已有授权Guest执行会话写入stdin，可显式关闭输入；不回显敏感字节。 | `sandbox:exec` |
| `sandbox_exec_signal` | 向经boot_id/starttime校验的Guest任务进程组发信号。 | `sandbox:exec` |
| `sandbox_pty_read` | 按游标读取授权PTY，不要求将Guest端口公开。 | `sandbox:exec` |
| `sandbox_console_read` | 读取Guest启动串口日志诊断Agent未就绪问题，不提供Host shell或外部VNC。 | `sandbox:read` |
### artifact

| 工具 | 功能 | 权限 scopes |
| --- | --- | --- |
| `artifact_get` | 读取授权测试/构建/导出产物元数据及平台下载引用，不暴露Guest入口。 | `artifact:read` |

## 契约生成与验证

每个工具在 `contracts/mcp-tools.json` 中包含完整 inputSchema/outputSchema。`x-runisle` 是实现注册表元数据，不是MCP标准字段。字段名、权限、幂等、错误映射必须由实际服务落实。新工具、V3保留工具和Deprecated字段都需契约测试；未实现的工具不在生产tools/list宣传可用。

本版保留V3的非Git项目、suite创建、项目环境解析、测试矩阵与历史合同。旧拓扑字段只用于兼容与明确阻塞，不能解释为已实现跨Sandbox网络。
