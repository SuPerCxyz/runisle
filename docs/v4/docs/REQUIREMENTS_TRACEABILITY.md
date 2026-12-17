# RunIsle V4 需求来源与变更追踪

版本：V4 · 2026-12-13（北京时间）  
用途：说明 V3 哪些要求保留、哪些被最新用户指令覆盖，以及哪些仅为实施默认值。  
本文记录的是规格追踪，不是代码实现或实机验收报告。

## 1. 已核对的真实 V3 基线

已读取的主提示词为 `MicroVM_Studio_Master_Prompt.md`，528 行、50,278 字节；与原开发包内 `microvm-studio-v3/MASTER_PROMPT.md` 字节一致。两者 SHA-256 均为：

```text
8ab60430f7caf79b3733a3d6f1e169a5c111fe4e3f0ec3c3616095a6950a3dff
```

同时核对了原包的 `AGENTS.md`、`docs/DOMAIN_CONTRACTS.md`、`docs/DEPLOYMENT.md`、`docs/ACCEPTANCE.md`、`docs/PROJECT_IDENTITY_AND_ENVIRONMENT_HISTORY.md`、`docs/E2E_TESTING.md`、`docs/MCP_SPEC.md`、`checklists/requirements.csv` 及 MCP 目录相关项。

V3 工具目录确有 132 个工具，其中包括本次需要删除的三个 `sandbox_port_*` 工具，以及本次需要收紧权限的 `image_catalog_register`。**132 是历史工具数，不是 V4 的验收目标。**工具是否有必要、是否授权正确、是否接通真实业务比数量优先。

本交付包的 [MCP 机器目录](../contracts/mcp-tools.json) 为 152 项：132 − 3 项 port 工具 − 普通 Agent 的 `image_catalog_register` + 24 项新增工具。登记基础产物的职责转到 Admin REST/内部服务，不留在普通 MCP 发现列表。这里记录的是版本目录变化，不把工具数量当作产品完成证据。

本轮用户最新明确要求优先于 V3；其余 V3 需求继续保留。前面助手关于开源项目的新功能、闭源时间、部署规模或 MCP 接口数量的陈述，不自动成为本版事实或实现保证。

## 2. 编号与状态约定

| 前缀 | 含义 | 是否代表已经实现 |
| --- | --- | --- |
| KEEP-xx | 从 V3 保留的功能及不变量 | 否 |
| REQ-xx | 本轮新增、明确或修订的用户硬要求 | 否 |
| DEC-xx | 为完成要求选定的默认工程决策 | 否；也不代表用户逐字指定了该技术 |
| EXC-xx | 当前移除的能力或后续扩展范围 | 否 |
| ACC-xx | 完成实现后必须执行的验收项 | 否 |

这些编号与 [V3 增补提示词](../RunIsle_V3_to_V4_Incremental_Prompt.md) 一致。[完整主提示词](../RunIsle_V4_Master_Prompt.md) 使用模块表达同一要求；本表提供来源和追踪，不要求开发者为了匹配编号另写一套业务模型。

变更状态含义：

- **保留**：原需求继续有效，不得因 V4 新增镜像/凭据功能而遗漏。
- **增强**：保留原语义并增加真实页面、自动化、版本或权限要求。
- **替换**：最新用户指令改变原流程或范围，按新行为实现。
- **收紧**：业务能力仍存在，但主体、来源或授权范围缩小。
- **当前不开放**：保留必要历史记录或扩展抽象，不对外声称可用。
- **默认决策**：工程实施采用的方案，可以有经过说明的等价实现。

## 3. 本轮用户原话到 V4 的映射

以下原话为需求依据；产品实现细节与推导另列，避免把助手建议包装成用户已经确认的选择。

| 来源 | 用户原话/明确意思 | V4 编号 | 处理 |
| --- | --- | --- | --- |
| U01 | “我需要的是mcp原生支持对sandbox做各种擦做” | REQ-03、KEEP-20 | 完整生命周期和操作经原生 MCP 提供，不能仅给 SDK 示例 |
| U02 | “sandbox需要是虚拟机因为可能有各种调试以及e2e这样的操作” | REQ-01、REQ-02、KEEP-10/11/18 | 虚拟机作为执行边界，开发调试测试完整闭环；不将其写成容器理论上无法运行 E2E |
| U03 | “面向aiagent通用虚拟机开发调试测试环境” | REQ-01、REQ-02 | 平台定位从单纯 Coding 执行扩展并明确为通用 VM 工作环境 |
| U04 | “支持单节点部署和集群部署” | REQ-04、REQ-05、REQ-06 | 两种真实部署，统一对象/API/MCP；单机不依赖外接存储 |
| U05 | “默认http mcp调用” | REQ-03、DEC-03 | HTTP 为默认入口；具体标准传输和协议兼容按已验证规范实现 |
| U06 | “ssh或者端口映射不是不是必须的 目前不需要sandbox支持外部访问” | REQ-07、REQ-08、EXC-01/02/03 | 取消 Guest 入站和预览依赖；平台 Web/MCP 入口与 Guest 出站保留 |
| U07 | “支持用户在页面上注入自己的环境信息 密码 ssh密钥等信息” | REQ-09、KEEP-19 | 页面提供普通配置和敏感凭据管理、作用域与引用 |
| U08 | “这些信息随sandbox启动自动注入” | REQ-10 | 启动/恢复编排包含授权与注入，成为 Ready 条件 |
| U09 | “方便agent在sandbox内部执行相关操作时可以自动获取到认证信息避免人工交互” | REQ-11 | 私有仓库、依赖和测试认证免重复输入；无法自动化的外部认证准确阻塞 |
| U10 | “web页面需要支持用户自定义镜像” | REQ-12、REQ-13、REQ-16 | 真实镜像工厂页面与后端异步构建，不仅是文本模板 |
| U11 | “镜像需要使用统一配置方案” | REQ-12 | 表单、API、MCP、YAML/JSON 使用同一模型和服务端校验 |
| U12 | “用户填写关键信息例如安装的包 指定的内容 环境的修改等标准化镜像制作内容” | REQ-13 | 软件包、文件、环境与系统修改、受控脚本、验证为结构化配方 |
| U13 | “镜像基础模板只能选定平台提供的” | REQ-15、EXC-05/06 | 仅引用平台授权模板；不能任意外部 URL、上传根盘或用户产物继承 |
| U14 | “平台admin上传模板镜像” | REQ-14、REQ-16 | Admin 上传/验证/发布基础模板；普通用户构建自定义产物 |
| U15 | “再结合我之前的对话内容 生成v3后面到现在所有需求的提示词以及最完整的提示词” | KEEP-01..20、全部 REQ | 分别交付可应用于旧代码库的增补提示词和自包含完整主提示词；不得只保留本轮新功能 |

### 3.1 与历史上下文共同保留的明确要求

| 历史依据 | V4 编号 | 当前解释 |
| --- | --- | --- |
| 单节点、不外接存储；集群能使用不同存储方案 | REQ-04/05/06、KEEP-06/13 | 部署可选存储后端，当前同部署统一配置；本地盘的故障恢复范围如实说明 |
| “目前不需要支持存储不同节点混合部署” | REQ-06 | 不要求跨节点混用本地盘/Ceph/SAN 的混合调度 |
| “多 Agent 文件访问：独立工作副本” | REQ-17、KEEP-07/08 | 一项目多 Agent 并行但不共享可写工作盘 |
| 每用户/项目持久化，新会话自动识别与同步 | REQ-18、KEEP-01..06 | 持久化项目、身份解析、Connector 增量、Session 与 Workspace 继续保留 |
| 记录项目使用的镜像和多个环境属性 | REQ-18、KEEP-15/16 | 保留项目多任务/角色环境档案，不退化为单一 `image_id` |

## 4. V3 主提示词逐节保留与覆盖

| V3 位置 | 原要求 | V4 状态 | V4 映射与具体变化 |
| --- | --- | --- | --- |
| §1 产品目标 | 项目、会话、任务、持久代码、VM、Web/REST/MCP 的全量平台 | 增强 | KEEP-01..20 + REQ-01..18；名称为 RunIsle，通用开发调试测试定位 |
| §1 预览端口 | 将预览端口列为必做 | 替换 | EXC-02；其余终端、文件、进程、调试和测试视图保留 |
| §2 环境检查 | OS/arch/KVM/工具/存储检查，无 KVM 不伪报 | 保留 | KEEP-20、ACC-02/03/05；检查区分单节点/集群/Provider |
| §3 固定技术架构 | Go + PostgreSQL、持久worker/outbox、React、E2B默认、Native可选 | 有条件保留 | DEC-01/02/04/05/07；存量E2B不推翻，新建默认以能力实测决定；不强制SQLite |
| §3 数据持久化 | checkpoint/materialization或已验证Volume | 保留并增强 | KEEP-06/09/13、REQ-05/06；集群统一存储 profile，不伪装卷可用 |
| §4 独立对象 | Repository/Project/Revision/Session/Task/Workspace/Sandbox/Profile/Plan/Test | 保留并扩展 | KEEP-01/05/06/07/16/17/18；新增凭据、基础模板、配方和构建对象 |
| §5 Git身份 | 多remote、URL alias、stable repo ID、ACL、歧义、冲突 | 保留 | KEEP-02；凭据使用路径与自动注入衔接，但身份不等同认证成功 |
| §6 Connector与同步 | 目录授权、dirty/LFS/submodule、增量与冲突 | 保留 | KEEP-03/04；禁止上传基础镜像不影响项目导入和普通资产上传 |
| §7 Session编排 | 项目解析→环境解析→工作区→VM→Ready | 增强 | KEEP-05/16、REQ-10/18；增加凭据解析/注入 readiness condition |
| §8 多Agent与持久化 | 独立工作盘、checkpoint、保存状态、fencing、merge | 保留 | KEEP-06/07/08、REQ-17；本地与共享故障域不混同 |
| §9 RuntimeProvider | E2B与Native能力映射、所有权、Pause/Hibernate | 保留 | KEEP-09/13、DEC-04..07；不强制双新后端，不偷改E2B资源 |
| §10 Guest执行 | exec、PTY、文件、进程、指标、调试 | 保留 | KEEP-10/11、REQ-08；通道不依赖SSH |
| §10 受鉴权预览URL/调试端口 | 用户可访问Guest预览及代理端口 | 替换 | EXC-01/02/03；DAP改为受控内部字节流/执行通道，不开放通用TCP入口 |
| §11 生命周期 | TTL、idle、hard期限、后台回收、保存失败、资源对账 | 保留 | KEEP-12/13；增加注入/构建任务的取消与资源清理 |
| §12 知识库 | 版本索引、来源、ACL、current/stale/derived | 保留 | KEEP-14；不将新秘密值或普通全量环境写入索引 |
| §13 前端 | 成熟模板、真实API、全页面、响应式、状态与证据 | 增强与局部移除 | KEEP-20、REQ-09/12/14；新增凭据与模板/配方页面，移除Port Preview |
| §14 MCP协议 | 官方SDK、双profile、双传输、统一授权、Schema | 保留并调整默认 | REQ-03、DEC-03；HTTP默认、stdio兼容，不混现代与legacy握手 |
| §14 “原有工具全部保留” | 原工具保留要求 | 局部替换 | EXC-02；移除三项port工具，register收紧，不为固定132数量保留无用能力 |
| §15 REST/数据库 | OpenAPI、幂等/CAS、版本化环境与测试表 | 保留并扩展 | KEEP-19/20；新增模板、配方、构建、Secret版本、注入、存储profile |
| §16 安全运维 | Jailer/cgroup、网络、安装升级、备份、multi-host、drain | 保留并增强 | REQ-04..08、KEEP-19/20；单机本地完整部署、集群真实验证 |
| §17 竞品参考 | 核官方能力，不照搬产品假设 | 保留原则 | 只作经过验证的参考，不将旧助手竞品说法当开发合同 |
| §18 验收 | Git、跨会话、多Agent、快照、TTL、UI、MCP、环境、E2E | 保留并修改冲突项 | ACC-01..24；预览改为取消能力负向测试；跨VM私网按默认未启用的能力状态验收；远端BrowserProvider验收保留 |
| §18A 多环境档案 | scope/task/role绑定、多版本、确定性解析、历史、plan复核 | 保留 | KEEP-15/16、REQ-18；把运行凭据引用纳入编排，不用last_used覆盖所有默认 |
| §18B 非Git | 无Git项目、TestSuite创建、独立TestTarget | 保留 | KEEP-17/18；目标可为已授权外部服务，Guest出站访问 |
| §18B 多角色DAG | 多VM app/test/dependency与隔离网络/服务发现 | 数据合同保留，默认不启用私网 | EXC-04、DEC-11；保留组件/依赖/service_bindings与历史；未配置连通能力的运行blocked；多cell不同镜像仍支持 |
| §18B 浏览器真实性 | Linux三引擎、Safari/WebDriver、实际OS、attempt和覆盖 | 保留当前实现与验收 | KEEP-18；Remote Browser接口/Admin页/探测/真实结果保留，Guest出站连服务，浏览器访问授权现有外部目标 |
| §19 最终产物 | 完整源码、协议、部署、文档、证据、ZIP | 保留 | KEEP-20；本包是需求交付，未来产品实现必须单独给代码证据 |
| §20 官方参考 | 固定官方版本与接口 | 保留原则 | 本版不无证升级或宣传SDK兼容；按实际依赖锁与官方规范 |
| §21 132工具目录 | 完整业务服务映射 | 修订 | 业务能力覆盖保留；移除端口、收紧catalog register，增加凭据/模板/配方工具 |

### 4.1 新增工具的统一名称

| 能力组 | 本版固定名称 | 来源/约束 |
| --- | --- | --- |
| 模板只读 | `template_list`、`template_inspect` | 用户只选择管理员已发布模板，不提供上传工具 |
| 配方 | `image_recipe_validate`、`image_recipe_create`、`image_recipe_get`、`image_recipe_list`、`image_recipe_update` | 统一 Schema、CAS、Admin 模板唯一来源 |
| 构建 | `image_build_start`、`image_build_get`、`image_build_list`、`image_build_logs`、`image_build_cancel` | 前两项延续 V3，补足日志、列表、取消 |
| 镜像发现 | `image_search`、`image_versions`，保留 `image_catalog_list`、`image_catalog_get` | 实际产物、属性、版本和授权 |
| 注入配置 | `injection_profile_list`、`injection_profile_get` | 不返回 Secret 明文 |
| Sandbox 环境 | `sandbox_environment_list`、`sandbox_environment_bind`、`sandbox_environment_unbind`、`sandbox_environment_refresh` | 配置关联、实际应用和更新语义 |

上表是相关业务组的名字映射，不是新增 24 工具的完整枚举；全部工具、参数、权限和兼容语义以机器目录为准。

## 5. 原 V3 requirement_id 的逐项去向

以下覆盖原 `checklists/requirements.csv` 的所有 36 项；“保留”表示需求在 V4 仍有效，不表示源代码已经实现。

| V3 ID | V3 内容 | 当前状态 | V4 对应 |
| --- | --- | --- | --- |
| INF-01 | Host探测、注册、心跳、容量、维护、drain | 保留并增强 | REQ-04、ACC-03/05 |
| VM-01 | E2B与Native执行路径 | 保留已存在路径与Provider合同 | KEEP-09/10、DEC-04..07 |
| VM-02 | VM生命周期、快照、Fork | 保留 | KEEP-12/13、ACC-05/23 |
| LIFE-01 | 运行时限、idle、删除、休眠、续期 | 保留 | KEEP-12、ACC-23 |
| PROJ-01 | 项目CRUD、导入、保留、备份 | 保留 | KEEP-01/06、REQ-18 |
| REPO-01 | Git remote识别与平台匹配 | 保留 | KEEP-02、ACC-18 |
| REPO-02 | 远端可达与平台存在分开 | 保留 | KEEP-02 |
| SYNC-01 | Git增量、本地dirty、非Git manifest | 保留 | KEEP-03/04、ACC-18 |
| SYNC-02 | staged/unstaged等完整工作状态 | 保留 | KEEP-04 |
| SES-01 | 业务会话、项目绑定与审计 | 保留 | KEEP-05、REQ-18 |
| SES-02 | session_open解析到Ready | 增强 | KEEP-05、REQ-10、ACC-09/18 |
| WS-01 | 独立持久工作区、clone/checkpoint/restore | 保留 | KEEP-06/07、REQ-17 |
| TASK-01 | 多Agent任务与独立工作副本 | 保留 | KEEP-07/08、ACC-19 |
| DEBUG-01 | 终端、文件、进程、日志、预览、测试视图 | 局部替换 | 保留KEEP-10/11，移除EXC-02预览 |
| DEBUG-02 | Go/Delve、Python/debugpy | 保留且改通道 | KEEP-11、REQ-08、ACC-07/08 |
| KB-01 | 项目知识库与依赖/历史检索 | 保留 | KEEP-14、ACC-20 |
| TPL-01 | 模板构建、发布、兼容、日志 | 大幅增强与收紧 | REQ-12..16、ACC-13..17 |
| STORE-01 | Volume、扩容、保留、备份 | 保留并明确单机/集群 | KEEP-13、REQ-05/06、ACC-04/23 |
| NET-01 | 网络策略、DNS/IPv4/IPv6、预览 | 局部替换 | 保留出站控制，REQ-07/08、EXC-02 |
| MCP-01 | 完整tools/resources/prompts、双传输 | 调整默认 | HTTP默认REQ-03；stdio兼容，不替代HTTP验证 |
| UI-01 | 精美全页面真实API | 保留并增强 | KEEP-20、REQ-09/12/14、ACC-24 |
| IAM-01 | 用户、租户、RBAC、Key、配额、审计 | 保留并增强 | KEEP-19、REQ-09/14/15、ACC-11/14 |
| OPS-01 | Compose/systemd、安装升级备份 | 保留并增强 | REQ-04/05、ACC-01..04/23 |
| RUNTIME-01 | RuntimeProvider、所有权、能力 | 保留 | KEEP-09、DEC-04..07 |
| ENV-01 | 多属性多语言多版本镜像能力 | 保留 | KEEP-15、REQ-12..16 |
| ENV-02 | Profile版本、scope/task/role绑定 | 保留 | KEEP-16、REQ-18 |
| ENV-03 | 跨会话环境历史与自动匹配 | 保留 | KEEP-16、REQ-18、ACC-20 |
| ENV-04 | 环境指纹、工具激活、运行核验 | 保留 | KEEP-15/16、ACC-20 |
| PROJ-02 | 非Git项目、资产、目标身份 | 保留 | KEEP-17、ACC-18/21 |
| E2E-01 | Target/TestPlan与测试资产 | 保留 | KEEP-17/18、DEC-11 |
| E2E-02 | 矩阵预览、限制、隔离调度 | 保留 | KEEP-18、ACC-21/22 |
| E2E-03 | 同镜像多浏览器与多镜像组件DAG | 拆分处理 | 同/不同cell镜像及多组件数据合同保留；同cell跨VM私网默认不启用，EXC-04不是用户永久禁止 |
| E2E-04 | 实际浏览器OS与远端WebDriver | 保留实现，实机受环境条件约束 | KEEP-18、ACC-21/22；受控接口/Admin页/探测/会话/结果和清理均实现；缺Safari/Windows节点明确environment-blocked |
| E2E-05 | attempt、重试、产物、覆盖 | 保留 | KEEP-18、ACC-21/22 |
| MCP-02 | 新37工具+原95工具全覆盖 | 取消数量合同，保留必要业务 | REQ-03、EXC-02；权限收紧与新业务工具另列 |
| UI-02 | 环境档案、能力筛选、E2E矩阵页面 | 保留并增强 | KEEP-15/16/18、ACC-20/21/24 |

## 6. 关键冲突的明确决议

### 6.1 外部访问

V3 的 Preview、sandbox_port_*、鉴权访问 Guest 端口与 managed tunnel 不再作为当前用户功能。普通用户不能从平台新建 Guest 入站映射。历史映射迁移时由后台安全撤销，并保留审计。

保留平台 Web/API/MCP、平台代理的终端/文件/DAP、测试产物下载和受控出站。没有 Guest 入站并不意味着删除 Web 管理台，也不意味着 Agent 无法执行 E2E。

### 6.2 E2E 多镜像与跨 VM 网络

V3 本来要求同一 cell 的 app/test/dependency 可以分布到多 VM，并通过网络和服务发现通信。本轮用户确认不需要 Sandbox 外部入站，但没有明确禁止跨 Sandbox 内部私网。当前版本的实施默认是：同一 VM 中运行应用和 runner，或访问已有授权外部 TestTarget；默认部署不启用跨 VM 私网，作为独立能力扩展。不得将这个工程默认值改写成用户永久禁止内部网络。

保留 TestPlan、TestComponent、component_key、depends_on、service_bindings、readiness、每组件解析计划和历史结果等数据合同。依赖跨 VM 连通且当前 Provider 未配置该能力的运行，预检明确 unsupported/blocked；不能静默删除组件或改写原计划。不同 matrix cell 各用不同镜像的能力仍保留。

**BrowserExecutionProvider/Remote WebDriver/Grid 属于保留的当前功能，不整体降级到后续扩展。**实现受控接口、Admin页面、版本化配置、能力探测、Secret引用、会话管理、结果和清理。Guest runner 主动连接远端服务；浏览器只访问已授权、既有且对相应参与方可达的外部 TestTarget，这条路径不要求 Guest 入站。

远端浏览器无法访问 Guest localhost。需要回连 Guest 应用、CDP 或 managed_tunnel 的组合仍应 blocked/unsupported，不自动启用端口暴露。缺真实 Safari/Windows/macOS/Grid 服务时，该硬件/服务实机验证为 environment-blocked，必测cell不得passed；BrowserProvider接口与页面等可实现内容仍应完成。实际 browser OS/version/session 与 runner OS 分别记录。

### 6.3 镜像来源

V3 镜像目录曾允许登记固定产物，权限边界不足以直接满足新要求。V4 将 Admin 基础模板、用户配方和用户构建产物分开，普通用户不能通过 image_catalog_register、YAML hidden field、URL、磁盘上传或用户镜像继承绕过 Admin 模板来源。

“用户镜像不能作为新构建基础”是对当前唯一模板来源规则的实现解释；用户仍能复制配方，基于平台模板重新构建。后续“提升用户镜像为平台模板”的审批功能不是本轮硬要求。

### 6.4 Runtime 默认值

V3 明确默认 E2B Runtime，Native 是独立后端。不能因为前面助手建议 QEMU 就不作评估地重写已经存在的 E2B 集成。

V4 保留 Provider 抽象、资源所有权与既有 E2B；新建完全自主部署可优先验证 Native Firecracker 或等价 VM Provider。选择必须满足单机/集群、管理员模板、Guest操作、认证注入等硬要求。QEMU 是可选扩展，不强制第一版再实现第二套后端。E2B 是否提供某能力、是否支持多节点，必须以锁定版本和实测为准。

### 6.5 数据库与配置名称

V3 使用 PostgreSQL。单机可把 PostgreSQL放在本地 Compose 中；不需要为了“单节点”强制切到 SQLite。SQLite 是可选工程扩展，不能擅自增加迁移工作或破坏原合同。

旧 EnvironmentProfile 继续表示工具链、任务、资源等可复用配置。新增凭据配置采用独立名称/对象或明确结构化引用，不能覆盖同名旧模型导致项目多环境信息丢失。

### 6.6 凭据、镜像与快照

用户明确要求启动注入，未要求把长期秘密烘焙进镜像。V4 因而区分普通镜像配置、构建临时凭据与运行时授权注入。

tmpfs、ssh-agent、加密存储都是实现方案，不是对秘密绝不泄露的保证。内存快照可能保留凭据；Guest root 可能读到直接注入的值；应用可能把值复制到磁盘。默认应采用可说明的授权、版本、恢复和清理策略，不能在文档写出无法实现的保证。

## 7. 默认工程决策与用户硬要求的分界

| 默认决策 | 需求依据 | 非用户硬选部分 | 可接受调整条件 |
| --- | --- | --- | --- |
| Go/PostgreSQL/React | V3明确技术合同 | 本轮用户没有要求换栈 | 保留旧实现；更换需有必要理由与迁移证据 |
| Streamable HTTP | 用户HTTP MCP | 具体规范/SDK版本不是用户给定 | 固定官方兼容版本并真实客户端验证 |
| vsock | 无Guest入站、VM内部控制 | 用户未逐字指定vsock | E2B envd或等价受控通道满足要求即可 |
| 本地加密Secret存储 | 单机可独立运行、用户凭据注入 | AES算法/Vault/KMS品牌均非用户指定 | 满足访问、密钥分离、恢复、审计即可；不可存明文 |
| EnvironmentInjectionProfile与CredentialBundle分离 | 旧Profile与新凭据职责不同 | 对象名称是设计决策 | 按本版统一名称实现，API/Schema/DB/UI与授权语义一致 |
| ImageRecipe | 用户统一镜像配置 | 名称、具体字段风格是设计决策 | 必须真正统一schema，并限制Admin模板来源 |
| cold boot验证 | 镜像真实可用 | 验证步骤属于工程实现 | 不可省略“新产物可启动且Guest可操作”的证据 |
| 同VM app+runner | 当前无需Sandbox外部入站 | 跨VM私网是否首发未再次确认 | 默认部署不启用私网但保留多组件数据合同；受控远端BrowserProvider继续实现，不能被整体删减 |
| Native FC新建优先、QEMU可选 | 自主VM与通用调试 | 用户未最终指定Runtime组合 | 尊重已有E2B，按能力验证决定，不降低VM隔离 |
| x86_64首测 | V3部署说明 | ARM64全量首发不是本轮明确指令 | 架构能力按证据扩展，不能凭标签开放 |

## 8. 新增需求到验收的矩阵

| 需求组 | 需求编号 | 验收编号 | 必须观察到的用户结果 |
| --- | --- | --- | --- |
| 定位与VM | REQ-01/02 | ACC-01/05/07/08 | 原项目保留，真实VM执行，能完成开发调试测试 |
| HTTP MCP | REQ-03 | ACC-06/07/08/24 | 客户端发现、授权、长任务和恢复真实可用 |
| 两种部署 | REQ-04 | ACC-02/03/04/23 | 单机完整运行；集群两节点真实调度，失联不伪报 |
| 存储 | REQ-05/06 | ACC-04/18/19/23 | 本地持久、统一配置、保存证据与故障域准确 |
| 无入站 | REQ-07/08 | ACC-07/08/21/22 | 不经SSH/映射完成操作；远端浏览器出站路径保留，需Guest回连的组合拒绝正确 |
| 凭据配置 | REQ-09 | ACC-09/10/11/12 | 页面可配置，权限正确，列表/日志不直接漏明文 |
| 自动注入 | REQ-10/11 | ACC-09/10/12 | 启动后直接执行认证操作，失败不Ready，更新语义清楚 |
| 统一镜像 | REQ-12/13 | ACC-13/15/16/17 | 表单/配置统一、Builder VM真实构建、冷启动验证 |
| 模板权限 | REQ-14/15/16 | ACC-13/14/17 | Admin上传，普通用户只能选平台模板，各入口限制一致 |
| 多Agent | REQ-17 | ACC-19 | 独立工作副本，冲突可见，保存不自动push |
| 跨会话 | REQ-18 | ACC-18/20/21/24 | 新会话恢复代码/环境/测试计划，不重复全量上传 |

### 8.1 完整主提示词的章节交叉索引

| V4 需求或不变量 | 完整主提示词位置 | 增补提示词位置 |
| --- | --- | --- |
| 产品、优先级、真实交付 | §1—4、§28—30 | §0—4、§13—14 |
| Project/Repository/Revision独立建模 | §5—6 | §3、§11 |
| Connector与dirty增量同步 | §7 | §3 KEEP-03/04、§13 |
| Session与项目恢复 | §8 | §3 KEEP-05、§8.3、§11 |
| Workspace、多Agent、checkpoint、merge | §9 | §3 KEEP-06..08、§6.2 |
| Runtime、执行通道、调试 | §10—11 | §4、§7.1 |
| 禁止Guest外部入站、E2E拓扑 | §12、§16 | §5、§7.2 |
| 生命周期、快照、恢复、回收 | §13 | §3 KEEP-12/13、§8.3 |
| 知识库 | §14 | §3 KEEP-14、§13 |
| 镜像目录、多环境、历史、自动选择 | §15 | §3 KEEP-15/16、§9 |
| 非Git、测试suite、浏览器矩阵与Remote BrowserProvider | §16 | §3 KEEP-17/18、§7.2—7.3 |
| 环境信息、Secret、注入/刷新/撤销 | §17—18 | §8 |
| Admin模板、ImageRecipe、构建产物 | §19—21 | §9 |
| 单机/集群统一存储与调度 | §22—23、§27 | §6、§11 |
| 用户与Admin页面、权限 | §24 | §12 |
| HTTP MCP与工具演进 | §25及工具附录 | §10 |
| REST/数据库/CAS/迁移 | §26 | §10—11 |
| 安全、部署、备份恢复 | §27 | §6/8/9/11/14 |
| 完整验收与交付 | §29—30 | §13—14 |

## 9. 后续开发报告的状态规则

实施报告逐条记录 `requirement_id / implementation_path / tested_surface / environment / command / result / evidence_path / remaining_risk`。状态至少区分：

- `implemented-and-tested`：有实际代码、成功/失败路径和对应环境的运行证据。
- `implemented-not-tested`：代码已实现，但对应验证未执行；不能称“已验收”。
- `environment-blocked`：缺 KVM、第二节点、外部测试目标或浏览器等；列明阻塞条件与部署步骤。
- `not-implemented`：尚无实际实现，不能通过改名为 Planned 掩盖必做项。
- `removed-by-scope`：对应 EXC 的明确范围变更，保留原因与历史兼容处理。
- `optional-extension`：本版非必做、未启用能力；不得展示成生产可用。

历史提示词、Schema fixture、工具数量、代码编译通过或 UI 截图均不能单独证明 VM、集群、快照、凭据注入、浏览器或恢复功能已经实际成功。

## 10. 最终一致性检查

交付前对完整主提示词、增补提示词、AGENTS、API、MCP、ImageRecipe Schema、README和验收清单共同检查：

1. 没有把用户最新要求退回为“可选功能”。
2. 没有漏掉 V3 的 Git、Connector、dirty、非Git、多环境、知识库、生命周期和多Agent能力。
3. 没有残留“普通用户可上传基础镜像”“任意URL作为base”“直接登记镜像即验证成功”的路径。
4. 没有把 SSH、Port Preview 或 managed tunnel 当成当前必备成功路径；跨VM私网默认不启用但并非用户永久禁止，多组件合同保留。
5. 没有把 HTTP MCP 等同普通 REST，或将现代协议与legacy initialize混写成唯一流程。
6. 没有把业务 Session、协议连接和执行任务混为同一生命周期。
7. 没有把本地盘持久化、数据库租约或VM暂停误写成跨节点容灾和防双写保证。
8. 没有把凭据注入、镜像制作和长期秘密留盘混在一起。
9. 没有把 Firecracker/QEMU双实现、SQLite、Vault、K8s等助手建议写成用户已硬性确认的技术。
10. 没有因取消Guest入站删除受控Remote BrowserProvider接口、Admin页面、能力探测和真实结果；缺Safari/Windows服务必须environment-blocked，不能passed。
11. 没有把本份需求规格的检查结果写成产品实机验收结果。
