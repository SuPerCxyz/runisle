> **0065.1 单机管理台** 现有 31 条页面统一采用 satnaing/shadcn-admin 指定版本的组件和交互，延续中英文、浅深主题、键盘操作和窄屏适配。 单机 Web 面向管理员与成员的资源查看和管理，使用用户名、密码与受控会话。项目内可查看关联存储、校验检查点和恢复新副本。原开发、文件、终端和测试工作流保留在 REST 与 MCP。下方 V3 的页面要求仅供历史比对。

# PRD · MicroVM Studio v3

## 1. 产品目标

让用户只导入一次项目，后续会话通过显式项目选择、已有会话绑定、Git/非 Git 已验证身份找回代码、环境配置和测试计划，在独立 Firecracker Sandbox 中编译、测试、调试，并持久保存修改。计算实例可以回收；项目、版本、工作副本和任务记录按独立策略保存。

这是完整可部署产品的实现规格。下列 Must 均是本次开发合同的一部分；实施顺序不代表可以仅交付前几项。

## 2. 对象及核心关系

| 对象 | 含义 | 生命周期/关系 |
| --- | --- | --- |
| Tenant / Principal | 权限与配额边界 | 所有检索/操作先鉴权 |
| Repository | Git 来源身份 | host/provider/repo ID/URL aliases；不是项目本身 |
| Project | 长期逻辑项目 | 可无 Git、含多个 Repository 或只有测试目标/资产；同仓库可建多个 Project |
| Revision | 不可变代码版本 | commit、tree、manifest、artifact 引用 |
| Session | 一次业务会话 | 可关联多个 Project；可跨 MCP 重连 |
| AgentTask | 可观察具体工作 | 一个 Session 下可有多个并发任务 |
| Workspace | 可写工作副本 | 绑定基线 revision、独立持久盘、checkpoint |
| Sandbox | 可回收计算实例 | 一次运行可预挂多 Workspace/Volume |
| EnvironmentTemplate | 软件环境 | kernel/rootfs/runtime/Guest Agent/版本 |
| Checkpoint / Snapshot | 保存对象 | 代码检查点与 VM 内存快照分开 |

## 3. 功能范围与需求编号

| 编号 | Must 要求 | 完成判据 |
| --- | --- | --- |
| RUNTIME-01 | E2B Runtime 与 Native RuntimeProvider，所有权及能力映射 | E2B API/envd真连通；无双重管理，unsupported有证据 |
| ENV-01 | 多属性多语言多版本镜像目录与真实探测 | 安装、默认、验证组合独立；固定digest/build |
| ENV-02 | EnvironmentProfile版本、项目多任务多角色绑定 | 一个项目多配置并存，CAS与不可变revision |
| ENV-03 | 跨会话环境历史与确定性自动匹配 | 新会话复用正确scope/task环境；临时override不污染默认 |
| ENV-04 | 环境指纹、版本激活与运行时核验 | 依赖变化触发复核；并行工具版本不串用 |
| PROJ-02 | 非Git项目身份、资产与目标独立建模 | 无Git项目可保存恢复；同URL不误合并 |
| E2E-01 | 版本化TestTarget与TestPlan及测试资产 | 无产品源码也能执行测试；配置跨会话保存 |
| E2E-02 | 浏览器矩阵预览、资源限额与隔离调度 | 每cell有固定plan与真实支持度；矩阵超额被拒 |
| E2E-03 | 同镜像多浏览器和多镜像组件DAG | app/test/dependency服务就绪和清理可验证 |
| E2E-04 | 真实浏览器版本、OS与远端WebDriver | Linux三引擎通过；Safari无配置明确blocked |
| E2E-05 | cell/attempt结果、失败重试、产物与覆盖率 | 原始失败保留；必测blocked不汇总allpassed |
| MCP-02 | 镜像环境历史身份与E2E全部MCP工具 | 新增37工具和原95工具均有实现及真实client证据 |
| UI-02 | 项目环境档案、镜像多值筛选、E2E矩阵页面 | 真实API与loading/error/blocked状态，非静态demo |
| INF-01 | Host 探测、注册、心跳、容量、维护、drain | 真实 KVM/版本/状态可见，失联显示 Unknown |
| VM-01 | E2B Runtime 执行路径与独立 Native Firecracker/Vsock 路径 | Web 和 MCP 可创建真实 VM 并执行 Guest 命令；Provider 所有权明确 |
| VM-02 | Start/Pause/Resume/Hibernate/Stop/Kill/Delete/快照/Fork | 操作语义明确、能力检测、资源回收可验证 |
| LIFE-01 | 运行时限、idle、绝对删除、休眠保留、续期、提醒 | 后台持久化调度，重启和重试不丢任务 |
| PROJ-01 | 项目 CRUD/归档/导入/保留/备份 | Sandbox 删除后项目字节仍可恢复 |
| REPO-01 | Git remote 身份解析与平台去重匹配 | HTTPS/SSH 与多个remote正确，不能只按目录名 |
| REPO-02 | 上游可访问状态与平台项目存在状态独立 | 权限失败/空库/超时不会误建项目或覆盖 |
| SYNC-01 | Git 增量 fetch + 本地 dirty overlay + 非 Git manifest | 第二会话不用重新上传未变化文件 |
| SYNC-02 | staged/unstaged/untracked/delete/rename/大文件/冲突 | 保留用户工作状态，冲突不静默覆盖 |
| SES-01 | 业务会话绑定、恢复、多个项目、审计 | 换新会话仍能找项目，多个候选要求选择 |
| SES-02 | `session_open` 一次完成解析到 ready | 返回绑定、同步、工作区、VM 和具体基线 |
| WS-01 | 独立持久工作区、clone、checkpoint、restore、export | 不共享可写盘，断线/回收可找回修改 |
| TASK-01 | 多 Agent 任务、分支隔离、日志、结果、重试/取消 | 两任务并发不相互改写；合并冲突可见 |
| DEBUG-01 | Web 终端、文件、进程、日志、端口预览、测试视图 | 所有调试进程在 Guest；有运行和授权证据 |
| DEBUG-02 | Go/Delve、Python/debugpy 调试适配器及断点会话 | 代理经平台授权；CPU/ptrace限制可配置 |
| KB-01 | 项目知识库、依赖/结构/历史任务检索 | 绑定 revision/checkpoint，来源可定位且不越权 |
| TPL-01 | 模板构建、发布、兼容矩阵和构建日志 | 不能将 Docker 镜像直接当可启动内核/根盘 |
| STORE-01 | Volume 生命周期、挂载、扩容、retention、备份 | 受驱动能力约束；不可在线操作时安全重建 |
| NET-01 | Host 网络策略、DNS/IPv4/IPv6、预览地址 | 默认策略可验证；调试/端口不暴露管理网络 |
| MCP-01 | 完整 MCP tools/resources/prompts 和双传输 | 真客户端按目标协议运行端到端任务 |
| UI-01 | 成熟精美模板 + 全页面真实 API | 不是截图/静态样例；无缺失的操作反馈 |
| IAM-01 | 用户、租户、RBAC/API Key/配额/审计 | 共享代码与共享控制均有明确授权 |
| OPS-01 | Docker Compose、systemd、安装/升级/备份恢复 | 新 Linux 主机按文档完成安装与验收 |

性能优化（userfaultfd、跨节点内存惰性恢复、内容全局去重、GPU 后端）可另列规划；不得因此取消以上可用的正确基础实现。

## 4. 项目识别产品规则

- 用户明确指定项目时优先使用；如果与旧绑定冲突，展示切换及现有任务影响，不能直接改挂运行盘。
- 没有显式选择时先查授权范围内已有业务会话绑定，再查 verified provider repo ID / canonical remote aliases。
- 唯一仓库匹配可能对应多个项目；此时让用户选择业务项目。名称、历史相似度、LLM推断只能提出候选。
- `resolution.status`、`remote_check_status`、`revision_status`、`dirty_state` 分开返回和展示。
- 已保存的离线项目可按显式选定 checkpoint 继续，显示远端未验证/缓存版本；不可假装取得了最新代码。

## 5. 关键用户旅程

### 首次导入

选择 Git URL 或授权本地文件夹 → 解析远端与本地状态 → 选择 Project 和导入内容 → 传输缺少的对象/文件 → 校验并提交不可变 revision → 创建工作副本 → Guest Agent ready → 测试/调试 → 自动 checkpoint。

### 新会话继续上次工作

新 client conversation → Resolver 找到授权项目 → 选择“继续上次工作区”或“从主分支新建任务” → 无变更不再上传 → 重新准备环境/恢复计算 → 上次未提交修改仍在 → 显示本次使用的 checkpoint。

### 多 Agent 并行

同 Project、同基线创建任务 A/B → 独立 Workspace 与 Sandbox → 独立修改、执行测试 → 分别保存 → 显示 diff/测试证据 → 显式 merge plan → 检测目标分支变化和冲突 → 授权后合并。不可默认自动 push。

### 自动回收

到期 → 通知并停止接受新执行 → 保存策略规定的工作数据 → Hibernate 或删除计算实例 → 验证 Host 资源回收 → Workspace/Project 保留 → 到数据保留期限才走独立归档/删除流程。

## 6. 管理页面

Overview、Projects、Project Detail、Sessions、Workspaces、Agent Tasks、Knowledge、Hosts、Sandboxes、Templates、Snapshots、Volumes、Network Policies、Ports、Lifecycle、Operations、MCP、Users/Tenants、Audit、Settings 全部具备路由、权限与真实 API。

项目详情包含仓库身份、remote可访问、分支/commit、未提交修改、同步字节、冲突、保存状态、工作区、任务历史、知识索引版本、容量与保留。

## 7. 非功能要求

- 安全：鉴权与数据隔离是服务端不变量，不靠 prompt。
- 一致性：所有异步动作可重试；状态以实际资源对账为准；无相互覆盖。
- 可靠性：文档中给出本地盘与备份的不同 RPO/RTO，恢复任务有故障注入验收。
- 性能：记录冷启动/恢复、materialize、增量传输字节、首条命令 ready 耗时；目标通过实测制定，不照抄竞品营销数值。
- 可观测：request/session/task/workspace/sandbox/operation ID 可关联；工具文本来自不可信代码，不作为新指令执行。
- 易用：已有授权配置下零重复上传；需要选择的仅限歧义、冲突、明确外部写入等实际决策。

## 8. v3 新增用户旅程

### 同项目多环境与自动找回

用户在一个 Project 中配置 backend/Go 调试、frontend/Node 构建、Python 单测和 E2E；每套环境保存 profile revision、task/scope/role 绑定及选择理由。新会话“继续调试后端”命中 backend/debug 的配置并检查指纹，重新创建计算后保留代码和必要参数。最近一次 E2E 用过的浏览器镜像不会覆盖后端默认。

历史可查看期望/实际镜像、工具/浏览器版本、资源、命令、非敏感变量、secret refs、workspace/checkpoint、结果、耗时与产物。只有明确“设为默认”或已有策略会更新绑定，失败运行不会变默认。需求改变时保留旧配置并提示具体变化。

### 无 Git 的网站兼容性项目

创建 target_only 项目，保存被测 staging URL、测试 suite/步骤/数据和认证引用；配置 Chromium/Firefox/WebKit、viewport 等矩阵。preview 检查镜像、版本、目标权限和额度后分配独立 cell。用户通过 Web/MCP 查看每个组合截图、trace、日志、结果；回收 Sandbox 后，新会话按项目或已验证 suite identity 找回测试配置与历史，不要求上传产品源码。

### 同一任务多镜像

一个 E2E 任务可由 app_under_test、test_runner、dependency 多角色组成；不同 profile 映射不同镜像，服务通过本次 run 的受控网络互联。多个浏览器也可共享同一镜像 revision 但各用独立实例/目录。矩阵 preview 显示实际拓扑，不把某一方案写死。

## 9. 范围与完成界限

新增要求与原需求共同必做。实际 Safari/macOS、Windows、不同 CPU 架构需要对应外部 BrowserProvider/受测部署；未配置显示 environment-blocked，不能伪造 Linux Sandbox 支持。Native 与 E2B 不同能力经同一 Provider 合同表达，不能为复用 E2B 而从文档删除原生命周期、存储、UI 或 MCP 能力。真实无法支持的组合需给出已实现替代流程和明确边界。
