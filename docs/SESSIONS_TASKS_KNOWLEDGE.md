# 项目、会话、多 Agent 任务与知识库

版本 2.0。此文为必须实现的产品与技术合同，不是已部署系统的状态报告。

## 1. 产品目标

用户第一次导入代码后，新会话能够根据显式选择、业务 Session 绑定或已验证 Git 仓库身份找到项目；继续上次工作或创建独立任务分支。正常删除临时 MicroVM 不删除项目代码。多个 Agent 可以并行修改隔离副本，最后审阅 Diff、解决冲突、集成结果。

管理台必须同时显示项目、代码状态、业务任务、运行环境和保存结果。单纯显示 VM Running 不能代表代码已经持久保存或任务已经完成。

## 2. 对象模型与生命周期

| 对象 | 生命周期与职责 | 不能混淆的对象 |
|---|---|---|
| Project | 长期产品项目，ACL、来源、配置、主版本；可含多个仓库 | 不等于 remote URL |
| Repository | Git 源及其规范化身份、别名、授权连接 | 不等于某个 branch 或 project |
| Project Revision Manifest | 聚合全部 source 的固定 commit/目录 manifest 与挂载路径 | 单个 Git commit 不能代表多仓库 Project |
| Source Revision | 单个 Repository 的固定 commit 或目录 immutable manifest | 不等于易变分支名 |
| Workspace | 某基线的独立可写文件状态，可跨 VM 保存 | 不等于 VM 的 rootfs |
| Checkpoint | 工作区文件状态，包含允许的未提交变化 | 不等于 Git commit 或 VM snapshot |
| Session | 业务会话，多个项目绑定与任务关联 | 不等于 MCP transport session |
| AgentTask | 用户目标与结果，跨多次执行与多个 Agent | 不等于单次 exec 或内部 operation |
| AgentRun | 一个 Agent 的一次尝试，独立工作副本和日志 | 重试不是覆盖历史执行 |
| Sandbox | 暂时的 Firecracker 执行环境 | 删除它不等于删除 Project |
| Operation | 同步、创建 VM、保存检查点等可恢复后台动作 | 不承载整个用户任务语义 |

每个对象都使用平台 ID、版本、租户归属、创建/更新时间和可审计状态。Session/Project 为多对多；同一 Project 可由多个会话引用。关系写入须验证真实对象 ACL，不能只验证 ID 格式。

Workspace.base_revision 必须引用项目级 project_revision_manifest ID；每个 manifest 列出 source_id、repository_id、固定 source revision、挂载位置和目录 manifest。工作区、Checkpoint、任务与知识结果同时保留 project_revision_manifest_id 或 per_source_revisions。项目只有一个仓库也沿用聚合结构，不把接口悄悄改成裸 commit SHA。

## 3. 项目识别与无重复上传

顺序：当前明确选择 → 有效会话绑定 → 验证过的 Git 仓库身份/别名 → 名称和内容候选。现有绑定不能覆盖用户当前明确选择；已有任务正在使用旧项目时，保留任务绑定并要求明确新建任务或切换，不悄悄改变其挂载。

project_resolve 的统一结果为 matched / ambiguous / not_found / binding_conflict / unknown。它可只读返回授权 workspace_candidates、建议 workspace_id 和可恢复条件，供自动化客户端选择；不创建绑定或写租约。只在授权范围内做唯一强匹配。Project 关系与 Repository 身份分开，因为同一远端可用于多个不同产品配置，也可能是一个多仓库项目中的一部分。弱匹配显示候选，不因 LLM “置信度高”而访问另一个项目。

Git URL 至少能帮助回答：当前本地仓库关联哪个远端、平台是否已导入这个仓库、当前身份能否读取远端。三个判断独立；私有仓库访问失败不能断言不存在。remote_check_status 统一使用 accessible_with_refs / accessible_empty / ref_not_found / auth_required_or_not_found / forbidden / unreachable / unknown / not_checked，不得把空仓库或指定 ref 缺失判成远端仓库不存在。具体规范化和同步见 Git/Workspace 专项文档。

第一次全量导入后复用服务端仓库/Checkpoint。无变化会话只传元数据；本地新变化用 Git 缺失对象与文件 Manifest 差量传送。代码在平台内部向新 Host 物化仍可能有数据传输，要分别统计“用户上传量”和“节点物化量”。

## 4. 本地 Connector

提供 CLI 或 IDE Connector，它在用户已允许的目录读取 Git 状态。远程 MCP 不直接读取客户端文件。职责：

- 上报 client_namespace、external_session_ref、Git remotes、HEAD、branch、dirty/manifest 信息。
- 获取 project_resolve / session_open 的候选或同步计划。
- 上传缺少对象、patch 和允许的 untracked 文件；默认排除 secrets、缓存和构建产物。
- 把平台返回的 session_id/project_id/workspace_id 保存在客户端本地配置或 IDE 工作区状态。
- 显示同步字节、冲突、Checkpoint 保存状态；不自动执行 git push 或覆盖本地目录。
- 下载 Agent 修改到本地时用三方基线和冲突提示，不能盲目 rsync --delete。

Roots 只能作为旧客户端兼容提示，不能成为新实现依赖或授权来源。官方依据：[Roots](https://modelcontextprotocol.io/specification/2026-07-28/client/roots)。

## 5. `session_open` 编排

```mermaid
flowchart TD
  A["授权身份与会话"] --> B["解析项目与基线"]
  B --> C{"唯一且无冲突？"}
  C -->|否| D["返回候选或绑定冲突"]
  C -->|是| E["绑定与增量同步"]
  E --> F{"数据已保存？"}
  F -->|否| G["等待 Connector 或上传"]
  G --> E
  F -->|是| H["准备独立 Workspace"]
  H --> I["配置磁盘并启动 VM"]
  I --> J["核验 Guest 与工作区"]
  J --> K["Ready 与证据"]
```

业务 Session 先保存，再进行可重试子任务。每一步的目标状态、实际观测、idempotency_key 和操作 ID 入库。重试从已完成阶段继续，不重复复制、创建 VM 或覆盖目录。

恢复模式：

| resume_mode | 语义 |
|---|---|
| continue_workspace | 继续指定 Workspace，取得合法单写者 lease |
| new_from_saved_revision | 从明确 checkpoint 或项目级 revision manifest 新建副本，保留旧会话变化 |
| new_from_remote_ref | 按 source_refs 固化每个来源后生成项目 manifest；单来源可用 remote_ref 简写；不自动包含本地未提交变化 |

状态 returned：accepted、needs_selection、needs_sync、conflict、ready/failed（ready 在 data.stage）。只有 Guest 健康、文件系统挂载和基线/generation 校验通过，workspace_ready 才为 true。

## 6. 多 Agent 任务

AgentTask 至少保存：session_id、project_id、goal、baseline、requested_agents、state、created_by、权限边界、预算/超时、workspace_ids、result_artifacts、checkpoint_ids、version。AgentRun 保存 agent identity、attempt、workspace、sandbox、执行日志、测试结果、保存结果。

每个有写入动作的 Agent 默认独立工作区；不是共享同一个 ext4 卷。平台可以在可信存储/构建服务内用 Git 对象缓存/worktree，Guest 不能获得共享 Git metadata 可写路径。共享基础层只读，依赖缓存按租户和信任域隔离。

结果集成流程：保存各工作副本 → 差异审阅 → 三方合并计划 → 检查目标 generation 未变化 → 应用合并 → 运行测试 → 保存新 checkpoint。Git commit、merge、push 为独立动作；不允许保存文件时暗中推送远端。

任务取消先请求停止执行并回收进程，再保留可恢复代码。取消不假定回滚已写文件；任务失败也不删除用户修改。重试创建新 AgentRun，保留前次证据。

## 7. 文件保存与故障语义

保存使用互相独立的字段，不能设计为单一枚举：

| 字段 | 合法值或含义 |
|---|---|
| dirty_state | clean / dirty / unknown，代码相对项目基线的变化 |
| save_state | idle / saving / replicating / failed，当前保存工作流 |
| durability | none / saved_local / durable，已确认检查点结果 |
| durability_scope | host_local / replicated / object_backup_verified |
| current_generation | 当前工作区代数 |
| checkpoint_generation | 最近完整检查点代数，可为空 |
| last_durable_checkpoint_id / last_durable_checkpoint_at | 最近 durable 检查点证据，可为空 |

例如 Git 未提交修改为 dirty，同时可以已保存成 durable；反之已有 durable 检查点后再次修改，current_generation > checkpoint_generation，不能宣称最新内容已持久化。remote_synced 另外表示 Git 远端同步，与以上字段独立。checkpoint 请求使用 target_durability 表达目标，不把请求参数当成完成证据。

Checkpoint 必须包括 project_revision_manifest_id、per_source_revisions、checkpoint_generation、文件内容 hash、模式/符号链接、删除记录、允许的未提交和未跟踪文件、完成时间、存储后端、durability/durability_scope 与校验结果。Git-only commit 无法代表未提交工作树全部内容。

durability=saved_local 且 durability_scope=host_local 表示跨 Sandbox 删除/重建保留，不能保证 Host 磁盘故障恢复。durability=durable 必须有已确认复制或对象备份证据，并记录 scope、checkpoint_generation 与确认时间；UI 展示实际恢复点，不能宣称零数据丢失。

正常回收顺序：阻止新写入 → 停止/协调活动任务 → flush/fsync 和文件系统一致性处理 → 原子完成 checkpoint → 确认存储引用持久 → 停止 VM → 清理临时资源。保存失败时不把工作区标记为 durable；保留待处理状态，按明确强制销毁策略处理紧急回收。

VM snapshot 恢复需要与磁盘状态匹配；仅保留运行内存不代表项目代码已备份。Native resident pause 不释放 Guest 内存，Native hibernate 是保存并退出的工作流，恢复重建 Vsock。E2B pause 映射 HIBERNATED，恢复通过其 API/envd 通道；网络重连、短期凭证和克隆身份由各 Provider 重新建立。

## 8. 调试产品闭环

“调试”至少包含运行测试与日志定位，并交付真实基础断点调试：Go 使用 Delve，Python 使用 debugpy，通过 Guest 内 DAP Adapter 接入平台 Debug Service。

页面提供 Debugger Tab：选择运行配置、设置/移除断点、继续、暂停、单步、调用栈、变量、调试日志、结束会话。MCP 提供 debug_session_start/get/action/stop，调用同一服务。

debug_session 绑定 task/run/workspace/sandbox，源码路径必须匹配被调试的 workspace revision；代码发生变化时显示版本不匹配。调试端口默认私有且鉴权，不允许用户输入任意 Host 地址作为 attach 目标。变量显示限量，debugpy/Delve 进程退出有可重试清理。

参考：[DAP](https://microsoft.github.io/debug-adapter-protocol/overview)、[Delve](https://github.com/go-delve/delve)、[debugpy](https://github.com/microsoft/debugpy)。

## 9. 项目知识库

首版必须实际提供：版本化文件检索、代码/文档索引、依赖 Manifest 汇总、测试结果与历史任务/Bug 记录、引用来源。向量检索、embedding、跨版本影响分析是可选优化，不应阻塞基础功能交付。

索引 key：tenant + project + project_revision_manifest + source/repository + source_revision + workspace_checkpoint + path + content_hash + indexer_version。工作区 dirty 代码拥有独立索引范围，不能污染项目稳定版本。检索先限定授权范围，再查关键词/向量；跨租户缓存、检索过滤和历史索引撤权都需验证。

结果必须包含 path、行范围、project_revision_manifest_id、source_id、source_revision_id、checkpoint、content_hash、source_type、indexed_at、stale。LLM 生成摘要与静态分析事实分开标识。调用图按语言分析器支持能力生成，不支持时明确标记；不让模型编造完整调用关系。

搜索用于定位，修改前仍读取当前工作区文件确认内容。项目删除/权限撤销同步清理或隐藏索引、缓存、引用和 artifact；不能只删主表。默认不索引密钥、.env、私钥、凭证、缓存目录或二进制构建产物；用户添加例外需授权、可审计。

## 10. Web 页面

Projects：项目及仓库关系、Git 来源、分支/版本、最近 checkpoint、存储/备份、访问者、最近会话。

Sessions：业务 session、client namespace、项目绑定历史、任务、工作区与 Sandbox 状态。自动识别必须显示匹配依据，歧义给候选。

Workspaces：项目级基线及 per-source 版本、dirty count、Diff、写租约、独立 dirty/save/durability/scope、current/checkpoint generation、最后 durable 时间、Checkpoint、合并计划和冲突。

Agent Tasks：目标、并行 AgentRuns、各自工作副本、测试和调试状态、产物、保存结果、取消、重试、集成。

Knowledge：索引范围、版本、排除规则、更新状态、检索、来源引用、重新索引。高级向量功能未启用时不能影响普通检索。

MCP：当前支持协议版本、客户端连接/调用、工具 Schema、scope、失败原因和 operation 链路。禁止显示凭证明文。

使用已选择的 shadcn/ui 精美模板，所有页面与真实服务连通；测试模式醒目标识，不以空卡片或假随机数据宣称完成。

## 11. 必须验证的场景

| 场景 | 验收证据 |
|---|---|
| 首次导入→新会话 | Project ID 一致，用户无需重新上传全量；真实 upload bytes |
| 不同协议重连 | modern/legacy 测试，业务 session 不随传输改变 |
| 本地修改保留 | unpushed commit、staged、unstaged、untracked 恢复；ignored secrets 排除 |
| 项目歧义 | 同仓库两个 Project 返回候选，不错挂载 |
| 多 Agent | 不同写入盘/工作副本；同文件冲突可见 |
| 重复请求 | 相同 idempotency_key 不产生双任务、双 VM 或覆盖 |
| 删除 Sandbox | 项目及 durable Checkpoint 仍可恢复 |
| 保存失败 | save_state=failed 可见；上次 durable 记录仍保留，当前 generation 未保存不得掩盖；自动回收按策略处理 |
| Host 故障 | 如声称备份能力，实际恢复到明确已保存版本 |
| 调试 | Go/Python 断点命中、栈、变量、单步、清理日志 |
| Knowledge | 指定版本引用、hash 与内容一致；权限撤销后不可查 |
| UI | 每个页面 Loading/Empty/Error/Unknown/Conflict 状态，真实 API |

每一项记录实际测试命令、输入版本和结果。环境缺 KVM 时不编造真实挂载、Vsock 或调试完成；继续验证其余代码与协议，同时保留清晰的外部验收步骤。

## v3 项目环境与测试任务关联

业务Session保存本次task/scope/role/target和plan引用，不把一个会话锁成一个固定镜像。新会话从项目默认绑定、有效历史和当前需求解析profile，已记录配置无需重新输入。普通执行历史由真实任务事件追加，默认绑定独立更新。

AgentTask可以引用TestPlan revision/preview/TestRun，测试子任务依照cell/attempt隔离。项目知识库可以索引授权的失败摘要、栈、环境版本与修复diff；截图/trace/认证态按各自敏感等级，不自动全量送模型。对话只保存必要结构化摘要和引用，不要求归档完整私聊。

E2E suite、profile、target、源版本共同构成复现输入。测试记录的“成功”绑定确切输入和覆盖集合，不能泛化成整个项目在所有浏览器均兼容。所谓“重跑上次失败”必须解析为已授权的具体run/cell与新执行plan。
