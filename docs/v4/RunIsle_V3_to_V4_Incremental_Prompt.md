# RunIsle V4：V3 之后全部需求增补与迁移开发提示词

版本：V4 · 2026-12-13（北京时间）  
用途：直接交给正在维护 V3 代码库的 Coding Agent，完成增量开发、迁移、验证与交付。  
性质：开发要求与验收合同；本文不代表相关产品功能已经实现或通过实机测试。

---

## 0. 给开发 Agent 的任务

你是一支具备 Go、React、Linux/KVM、Firecracker、存储、网络、MCP 和平台工程能力的研发团队。请在现有 V3 代码库上完成本提示词规定的 RunIsle V4 升级，交付真实代码、数据库迁移、Web 页面、REST/MCP、部署脚本、测试和文档。不要只写规划、接口占位或模拟页面；不要每完成一小步就要求用户重复确认。

先读取当前仓库的实际代码、AGENTS.md、V3 主提示词、域合同、API/MCP Schema 和部署说明，识别已经实现、尚未实现与实现有误的部分。本文包含全部新增硬要求和必须保留的主要能力，不以“找不到旧聊天记录”为理由遗漏用户需求。若旧包也在工作区，使用其细化合同补齐实现细节；存在冲突时按本节优先级处理。

优先级如下：

1. 用户最新明确要求。
2. 本提示词中的硬要求、移除范围和迁移约束。
3. V3 中与本提示词不冲突的要求、数据语义和已形成的接口兼容合同。
4. 技术选型与实现默认值。可以作合理工程调整，但必须记录原因，不得降低硬要求或伪造完成情况。

阶段划分用于安排依赖。持续完成所有当前范围内工作，不把必做项挪进 Roadmap 后宣称完成。外部发布、远端 push、删除用户持久数据等操作继续遵守真实授权边界；普通可逆代码实现和本地验证自行推进。

产品统一命名为 **RunIsle**。MicroVM Studio 是历史名称；保留必要的旧配置、数据和接口兼容，不因重命名重建数据库或重置项目。

## 1. 本轮已经确定的产品定位

RunIsle 是 **面向 AI Agent 的通用虚拟机开发、调试和测试基础设施**。Agent 通过平台默认提供的远程 HTTP MCP，自主选择环境、创建和恢复虚拟机、读写文件、运行长任务、交互式调试、完成 E2E、获取产物，并在新会话中继续使用持久化项目。

必须同时实现以下用户结果：

- 单节点独立部署可用，不要求外接存储；多节点集群部署可用。
- Sandbox 工作负载在具有独立 Guest 内核的虚拟机内执行。
- 原生 MCP 覆盖完整工作流，不需要用户自行包装 Runtime SDK。
- 默认从平台 HTTP MCP 调用，平台 Web 页面承担管理、配置和结果查看。
- Sandbox 当前不需要外部入站访问；开发调试与 E2E 不依赖 SSH、端口映射或公网地址。
- 用户在页面配置自己的普通环境信息、密码、Token、SSH 密钥等。配置按授权关联，随 Sandbox 启动自动注入，内部命令能够非交互认证。
- 用户在页面通过统一声明式镜像配方制作自定义镜像；基础模板只能选平台 Admin 上传并发布的版本。
- 保留 V3 的跨会话项目恢复、增量同步、多 Agent 独立工作副本、多环境档案、测试矩阵、知识库、生命周期和审计能力。

## 2. 新增与修订硬要求

| ID | 必须实现的要求 | 完成标准 |
| --- | --- | --- |
| REQ-01 | 统一产品名称和通用 VM 开发、调试、测试定位 | 页面、文档、安装路径与配置兼容有明确迁移，不重置用户资源 |
| REQ-02 | VM 作为 Sandbox 隔离边界 | 真实 Guest 内核与执行证据；不能以普通容器或 Host Shell 冒充 |
| REQ-03 | 默认原生 HTTP MCP | 标准客户端可以发现并执行授权工具；无须用户写中间 SDK 包装 |
| REQ-04 | 单节点与集群两种部署 | 同一业务模型/API/MCP；单机完整闭环、集群真实多节点调度与路由 |
| REQ-05 | 单节点本地存储 | 无外接 Ceph/S3/NFS 时仍可保存镜像、项目、工作区和测试产物 |
| REQ-06 | 集群统一存储配置 | Admin 选择部署级存储方案；当前不实现按节点混合不同存储后端 |
| REQ-07 | Sandbox 不提供外部入站访问 | 默认不提供 SSH Server、端口映射、预览网关、公网 Guest IP 或外部桌面 |
| REQ-08 | 所有核心操作经平台控制通道完成 | exec、PTY、文件、调试、测试产物无需登录 Guest 或连接 Guest TCP 端口 |
| REQ-09 | Web 用户环境与凭据管理 | 普通变量、敏感变量/文件、密码、Token、SSH 密钥可配置、授权和版本化 |
| REQ-10 | 启动自动注入认证信息 | 创建、冷启动、恢复等路径按策略重新验证授权与注入状态；成功前不得 Ready |
| REQ-11 | 非交互操作 | Git、私有依赖、授权测试目标等使用已配置认证；缺失时返回具体错误，不能等待无人可答的提示 |
| REQ-12 | 统一镜像制作配置 | Web、API、MCP、YAML/JSON 导入复用同一 Schema、校验和构建服务 |
| REQ-13 | 标准化自定义镜像内容 | 至少含基础模板引用、软件包、文件内容/权限、普通环境修改、构建步骤与验证 |
| REQ-14 | Admin 独占基础模板上传与发布 | 普通用户和普通 Agent 无任意镜像上传、外部 URL 导入、模板发布权限 |
| REQ-15 | 用户构建仅引用平台模板 | 固定模板 ID、修订和内容标识；各入口都执行同样的服务端限制 |
| REQ-16 | 模板、配方、构建和用户产物分开 | 用户构建产物不自动成为平台模板；可以复制配方后重新构建 |
| REQ-17 | 保留多 Agent 独立工作副本 | 不默认共享可写盘或公共 .git；同项目并发任务互不覆盖 |
| REQ-18 | 保留跨会话多环境和项目记录 | 新会话按项目、scope、task、role 找回环境与资产，不重填未改变的配置 |

以上为本轮硬要求。其中 REQ-17/18 是对既有需求的再次强调，而不是另起一套项目模型。

## 3. V3 必须保留的内容

除本文明确替换的部分，V3 不是被废弃的草稿。不得借升级重新做成只有 VM CRUD 的平台。

| ID | 保留内容 | 关键不变量 |
| --- | --- | --- |
| KEEP-01 | Project、Repository、SourceRevision、ProjectRevisionManifest | Project 与 Repository 多对多；Git URL 不是全局 project_id |
| KEEP-02 | Git 身份与远端探测 | 本地是 Git、远端可访问、平台项目命中、内容已同步四种判断分开 |
| KEEP-03 | Local Connector | 只读已授权目录；远程 MCP 不能靠本地路径字符串访问用户电脑 |
| KEEP-04 | 增量同步和 dirty 状态 | staged/unstaged/untracked/delete/rename/binary/symlink/未推送 commit 可恢复；冲突不覆盖 |
| KEEP-05 | Session 与项目解析 | 业务 Session 独立于 MCP 连接；BINDING_CONFLICT 和 CAS 不变 |
| KEEP-06 | Workspace、Checkpoint 与持久化 | 计算删除不等于项目删除；checkpoint、commit、VM snapshot 不混同 |
| KEEP-07 | 多 Agent Task/Run | 每次 attempt 有独立工作副本，结果、diff、产物和重试可追溯 |
| KEEP-08 | merge 与 push 分离 | merge plan 固定目标 tip；保存不隐含 commit、merge 或远端 push |
| KEEP-09 | RuntimeProvider 与单一所有权 | E2B 与 Native 资源不共管；supported/unsupported/unverified 有证据 |
| KEEP-10 | Guest 执行、PTY、文件、进程 | 命令只在 Guest 内运行，支持长任务、取消、退出码与有界输出 |
| KEEP-11 | Web 调试与 DAP | Go/Delve、Python/debugpy 的受控调试工作台保留，取消外部端口依赖 |
| KEEP-12 | 生命周期与后台回收 | TTL、idle、硬期限、定时删除由后端持久任务执行，独立数据保留 |
| KEEP-13 | 快照、恢复、Fork、Volume | 语义和能力限制保留；Fork 生成独立写者与身份 |
| KEEP-14 | 知识库与版本检索 | 代码/依赖/历史任务索引有 revision/checkpoint、来源和 ACL |
| KEEP-15 | 多属性镜像目录 | 安装清单、默认激活、验证组合分开；精确 digest/build 锁定 |
| KEEP-16 | EnvironmentProfile 与项目绑定 | scope/task/role/target 多条并存，revision 不可变，临时 override 不污染默认 |
| KEEP-17 | 非 Git 项目与 TestSuite | directory/archive/artifact/target_only/empty/mixed 均可保存恢复；suite 可通过真实接口创建 |
| KEEP-18 | 测试计划、矩阵、BrowserExecutionProvider 与产物 | 固定 preview/计划、并发上限、cell/attempt；受控远端 WebDriver/Grid 的接口、Admin 页面、能力探测、真实结果与清理继续实现 |
| KEEP-19 | IAM、配额、审计、网络出站控制 | 业务层统一授权，MCP/REST/Web 无双标准；凭据仅在授权路径使用 |
| KEEP-20 | 全量工程交付与证据 | 真实前后端、迁移、部署、备份恢复、源码包；Mock 与未验证能力明确标注 |

旧目录中导入 Git、本地目录或项目 ZIP 的能力继续保留。**限制用户导入基础镜像，不等于禁止用户导入项目源码、测试资产或配方要写入的普通文件。**

## 4. 技术默认值与边界

本节是实施默认方案，不冒充用户已经逐项指定。现有实现如果兼容硬要求，应尽量复用并记录差异。

| ID | 默认决策 | 约束 |
| --- | --- | --- |
| DEC-01 | 沿用 Go 后端、PostgreSQL 和持久 Operation worker/outbox | 单机可使用本机 Compose PostgreSQL；不要求新增 SQLite 迁移负担 |
| DEC-02 | 沿用 React/TypeScript/Vite 与成熟组件体系 | 页面必须接真实接口，中文优先并兼容移动阅读 |
| DEC-03 | HTTP MCP 采用标准 Streamable HTTP | 协议版本与 SDK 固定验证；不能把 SSE 推流接口当成完整 MCP |
| DEC-04 | 现有 E2BProvider 保留 | 不因产品改名或“通用 VM”要求强制重写为另一 Runtime |
| DEC-05 | 新建自主部署优先验证 Native Firecracker 或满足同等能力的 VM Provider | 存量 E2B 与新建默认分别记录；运行时选择由能力、部署与实测决定 |
| DEC-06 | QEMU/KVM 可作为通用设备和系统调试扩展 | 当前不强制同时完成两个新 Runtime；不把可选 QEMU 写成已支持 |
| DEC-07 | Native 使用 Host/Guest Agent + vsock；E2B 使用公开 API/envd | 不能越过 Provider 所有权，把 Native Agent 注入 E2B 内部资源并抢管 |
| DEC-08 | 一部署选定统一存储 profile | Local/共享块/共享文件/对象 checkpoint 的能力分别说明，不混淆对象存储与运行盘 |
| DEC-09 | 普通环境配置与 Secret 分开建模 | 旧 EnvironmentProfile 保留工具/任务语义，凭据通过 SecretRef 与授权配置关联 |
| DEC-10 | 用户配方在临时 Builder VM 中执行 | 不在宿主机 root/API 进程中运行用户 Shell 或包管理器 |
| DEC-11 | 默认 E2E 使用同 VM 中的应用与 runner，或既有授权 TestTarget；保留 Guest 主动连接受控远端 BrowserProvider | 跨 VM 私网默认部署不启用，作为能力扩展；这不是用户明确禁止内部网络 |
| DEC-12 | x86_64 为首个受测架构，其他架构按能力开放 | 管理员模板记录真实 OS/arch/kernel/runtime 兼容性，标签不能代替验证 |

运行时选择要形成 ADR：当前 E2B 是否能按固定版本自托管、模板输入是否满足管理员上传规则、单机/多节点如何管理、执行通道/持久化/凭据注入/内存恢复支持什么。验证结果为 unsupported 或 unverified 时如实展示，并完成满足当前必做功能的可用后端路径；不能仅保留接口却没有实际 VM 实现。

## 5. 当前移除与后续扩展范围

| ID | 项目 | V4 处理 |
| --- | --- | --- |
| EXC-01 | Sandbox SSH Server、SSH 登录入口、SFTP 服务 | 当前不提供；用户 SSH 私钥仍可用于 Guest 出站 SSH/Git |
| EXC-02 | Sandbox 端口暴露、鉴权 Preview URL、Ingress/DNAT、公网 Guest IP | 从默认 UI、普通 MCP 和新建流程移除；迁移时停止新增并撤销既有映射 |
| EXC-03 | 外部 VNC/桌面、浏览器直接访问 Guest/CDP | 不作为当前核心能力或 E2E 必要条件 |
| EXC-04 | 默认部署中的跨 Sandbox 私有服务网络 | 多组件/DAG/service_bindings 数据合同与历史计划保留；默认不启用跨 VM 私网，缺少连通能力的组合明确 blocked/unsupported；不得伪装同 VM localhost |
| EXC-05 | 普通用户任意上传/导入基础虚拟盘、外部基础镜像 URL、任意 OCI base | 服务端拒绝；仅 Admin 管理基础模板 |
| EXC-06 | 用户镜像作为下一次构建基础、自动变平台模板 | 当前不开放；可以复制原配方并继续基于平台模板构建 |
| EXC-07 | GPU、Windows/macOS Guest、嵌套虚拟化、在线迁移的无条件保证 | 只在已实现且实测的 Provider 能力中开放，不列为本轮首发必做；不影响保留远端 Windows/macOS 浏览器 Provider |
| EXC-08 | 强制接入外部 Vault/KMS、K8s 或外部共享存储才能单机运行 | 不强制；本地可运行方案必须完整，扩展后端按实际能力交付 |

平台 Web/API/MCP 对外可达不受 EXC-01/02 禁止。平台控制面、Node Agent 与 Guest 的受控内部通道继续存在。Guest 下载依赖、访问 Git 和授权测试目标的出站连接继续支持；“不提供外部入站”不能错误实现为禁止响应包或完全离线。

## 6. 单节点、集群和统一存储

### 6.1 两种部署使用同一业务模型

单节点包含 Web/API/MCP、后台 worker、PostgreSQL、一个计算节点和本地持久目录。Compose 承载平台服务可以使用容器，但执行用户代码的 Sandbox 仍必须是 VM。安装器验证 KVM、cgroup、内存、磁盘和 Provider 条件，生成可复现配置。

集群至少实现节点注册、身份与心跳、能力与可用容量、调度、reservation/lease、任务路由、drain、重试和资源对账。若由 E2B 管理节点，使用它受支持的公开/admin 接口，不能伪造任意 node pin 参数；Native 的 Node Agent 才管理自己的 VMM、TAP、盘和 cgroup。

控制面多副本高可用与“支持多个计算节点”分别验收。提供多个 API 副本、K8s YAML 或一个调度字段，不等于实现集群或 HA。

### 6.2 存储 profile

平台 Admin 统一配置部署的存储类型、连接信息引用、命名空间/pool、目录、容量、备份和保留策略。敏感连接信息仍通过 Secret 引用。所有节点要验证所选 profile 的可用性；不要求本版支持节点 A 用本地盘、节点 B 用 Ceph 的混搭调度。

区分四类对象：镜像产物、运行系统盘/工作盘、业务 checkpoint/内容对象、测试与构建产物。它们可以共享后端设施，但不能用“存储统一”抹平块、文件和对象数据面的不同语义。

- Local 模式必须可持久化，节点故障后不能承诺天然跨节点恢复。
- 共享块/文件模式按实际锁、写者排他和 fencing 能力开放；数据库 lease 过期不能证明旧写者已停止。
- 对象 checkpoint 可作为跨节点物化恢复基线；必须传输完整对象、验证 hash、原子发布 manifest 后才声明保存成功。
- 无 COW 时完整复制 fallback 应正确可用；不能把普通复制标成秒级零复制 Fork。
- 不因选集群模式自动将 host_local 标为 replicated；保留 dirty_state/save_state/durability/durability_scope、RPO/RTO 与最后 durable checkpoint。
- storage driver 接口与实际实现清单分别列出。尚未接通的 SAN/Ceph/NFS/Object 后端不能通过配置枚举值伪装支持。

## 7. 无外部入站的执行、调试和 E2E

### 7.1 控制链路

默认逻辑路径为：Agent → 平台 HTTP MCP → 统一业务服务 → 所属 Runtime/Node → Guest 执行服务。Native 可用 vsock，E2B 复用其执行/文件通道。前端终端、文件与调试操作也走平台授权，不绕到 Guest 地址。

V3 的 Web 终端和 DAP 不删除。调试适配器在 Guest 内运行，通过平台支持的执行/字节流通道代理 DAP；不对用户开放一个任意 Guest TCP 隧道。如果选定 Provider 不能提供必要内部转发，完成适配或如实报告 capability blocked，不能自动打开公共端口补齐。

执行接口至少支持 executable+argv、明确 Shell 模式、工作目录、进程级环境、stdin、stdout/stderr 游标、退出码、PTY、resize、信号、超时、取消和 Guest 任务作用域清理。长操作返回持久 task/operation ID；HTTP 请求结束不能自动结束编译或测试。

MCP 断线与业务 Session 分开。重新连接后按 ACL 获取任务、事件游标与产物；不能靠 WebSocket 是否仍在线判定任务存活。

### 7.2 E2E 当前可执行拓扑

支持两种基线：

1. 应用、必要依赖和浏览器 runner 在同一 Sandbox VM 内运行，使用 localhost 或该 VM 内受控地址。每个 matrix cell/attempt 有独立工作副本、浏览器配置和测试数据。
2. runner 在 Sandbox 内，通过获准出站访问已经存在的 TestTarget，例如测试环境。目标范围、凭据与策略固定在计划中。

保留“同镜像多浏览器”和“不同 cell 使用不同镜像”的矩阵能力，以及 TestComponent、component_key、role、depends_on、service_bindings、readiness 和 per-component plan 等多组件数据合同。**不同 cell 使用不同镜像，不等于同一 cell 已支持多 VM 服务互联。**默认部署不启用跨 Sandbox 私网；这是一项实施默认值，不是用户禁止所有内部网络。旧 TestPlan 中 app/test/dependency 分布到不同 VM，而当前 Provider 未配置所需隔离连通能力时，新运行预检返回 blocked/unsupported，提示同 VM 配方或既有外部目标，不静默修改原测试计划。

测试图片、录像、trace、日志、JUnit/HTML 由平台产物接口读取。HTML/trace 以不可信内容处理，不在管理台源下直接执行其脚本。必测组合 blocked、skipped、cancelled 或 unsupported 时，coverage_complete 与 all_passed 必须如实计算。

### 7.3 受控远端浏览器是保留功能

继续实现 V3 的 BrowserExecutionProvider、Generic WebDriver/Selenium adapter 和受控 Remote Grid 接入，包含 Admin 登记/更新/停用页面、版本化配置、能力探测、凭据引用、计划解析、实际会话、结果采集、取消与清理。不能因为 Sandbox 不开放入站而将整个远端浏览器功能移到未来扩展。

当前可执行路径是：Guest 中的测试 runner 主动连接管理员登记的远端浏览器服务，远端浏览器访问已授权、已存在且从浏览器服务可达的外部 TestTarget。runner 所需访问范围也独立验证。BrowserProvider endpoint 与被测 TestTarget 是两个不同对象，分别授权、固定版本与策略；普通 Agent 不能提交任意 Grid URL、token 或目标地址绕过注册表。

远端浏览器不能访问 runner VM 的 `localhost`。要求远端浏览器回连 Guest 应用、CDP、调试端口或 managed_tunnel 的组合必须 blocked/unsupported，不能自动增加 Guest 入站映射。已有外部测试站点不需要 Guest 入站，因此可正常作为远端浏览器测试目标。

记录真实 provider session ID、framework/protocol、browser brand/engine/version、浏览器 OS、driver/能力证据、每 attempt 的日志/截图/报告及清理结果。Linux Playwright WebKit 不能标成 macOS Safari，Linux runner 不能证明浏览器运行在 Linux，设备模拟不能标真机。缺真实 Safari、Windows/macOS 浏览器或 Grid 服务时，相关实机验收标 `environment-blocked`，必测 cell 显示 blocked，不能用 Mock 或其他浏览器补成 passed。服务接口、Admin 页面和部署说明仍需交付。

## 8. 用户环境与凭据管理

### 8.1 对象与范围

沿用 EnvironmentProfile 表达工具链激活、命令、资源、网络、生命周期、任务角色等配置。新增 EnvironmentInjectionProfile / Revision / Binding 表达普通配置与凭据的注入要求，不要直接用同名对象覆盖 V3 Profile 的含义。领域名称与完整主提示词、Schema 保持一致。

至少建模：

- Secret：所有者、租户、类型、授权范围、状态、生命周期；不在普通列表保存明文展示值。
- SecretVersion：不可变版本、加密载荷、密钥版本、创建与吊销状态。
- CredentialBundle：按用途组织的 Secret 引用及允许使用范围，不能用 bundle 成员关系绕过单项授权。
- EnvironmentInjectionProfile / Revision：普通环境、文件与 secret refs 的声明及目标路径/用户/模式；修订不可变。
- EnvironmentInjectionBinding：允许哪个用户/项目/环境/Sandbox 使用哪一版本或哪种解析策略。
- InjectionAttempt：本次注入任务、Sandbox incarnation、步骤、结果、错误和审计，不含明文。
- AppliedCredentialManifest：本次实际应用的注入配置/Secret 版本、目标身份、刷新状态和应用时间，不含明文。

普通环境和凭据分别应用授权。配置优先级只能决定同名非敏感配置覆盖，不能授予其他用户 Secret 的访问权。可采用平台普通默认 → 用户配置 → 项目配置 → Sandbox 显式配置的顺序，敏感冲突必须按明确绑定和授权解析。

### 8.2 页面与数据类型

用户页面至少支持：普通环境变量、敏感环境变量、文本/二进制敏感文件、用户名/密码、Token、SSH 私钥及可选 passphrase、known_hosts、客户端证书/CA、kubeconfig 或其他配置文件。类型可归约为结构化 env/file/ssh_key/secret_ref，但 UI 要给出用途、注入目标和作用范围。

保存后默认只回显元数据、掩码和版本，敏感表单不在 URL/query、分析事件或普通日志中传递。用户可以更新、停用、删除自己的配置；引用中的版本与删除/撤销行为明确。长期凭据管理以 Web/受控 API 为入口，普通 Agent 默认只发现和绑定已授权配置，不直接读取长期秘密正文。

SSH 密钥用于 Guest 出站认证。它不要求也不允许因此启用 Sandbox 入站 sshd。处理主机公钥校验、非默认端口、用户名、密钥与 passphrase 的匹配；不能靠关闭主机校验实现“免交互”。目标服务仅支持交互 MFA/验证码时返回具体 blocked，不承诺所有外部认证都可自动化。

### 8.3 注入与 Ready

创建或恢复的流程至少区分：分配资源 → VM 启动 → Guest 通道可用 → 工作区可用 → 授权凭据解析 → 注入 → 必要初始化 → 版本/能力验证 → Ready。状态可以用独立 readiness conditions 表达，不必破坏 V3 生命周期枚举。

注入要求：

1. 服务器鉴权并解析引用，不接受模型直接指定其他租户的 secret ID 获得访问。
2. 传输与节点身份受控；vsock 是传输介质，不等同完整租户鉴权或加密承诺。
3. Guest 敏感文件按目标用户与权限创建，可默认使用受控临时内存目录；普通长期配置与敏感材料分开。
4. 执行服务构造新进程环境，非登录 Shell、后台任务、PTY 和 init 任务均能得到已授权值；不能只写 `.bashrc`。
5. argv、日志、异常、trace、审计、知识索引和测试产物进行有界脱敏；不得声称可以完美识别所有应用自行打印/编码后的秘密。
6. 注入失败或必须的配置缺失时，返回配置项和原因，Sandbox 不进入可工作 Ready。
7. HTTP 重试或 worker 重启不会重复产生不一致文件；按 incarnation、版本和幂等键对账。
8. 凭据刷新对新进程生效；已有进程环境不会自动改变。需要重载/重启时展示影响与执行结果。

快照、Fork、内存恢复前后必须处理凭据生命周期：当前授权重新校验，新实例重新建立执行身份和引用；已吊销配置不能因为老快照含有秘密而被认为已撤销。tmpfs 可能进入内存快照，删除文件也不能保证应用内存、缓存和日志没有副本。涉及敏感配置的可复用镜像不得保留用户长期凭据；无法证明清理时阻止公开发布或要求从可信配方冷构建。

Guest 内 Agent 获得 root 或等价权限时可能读取已注入凭据，直接注入不能承诺“模型绝对看不到秘密”。本版准确实现授权使用和边界；短期凭据/凭据代理可以扩展，但不伪造其已存在。

## 9. Admin 基础模板与用户镜像工厂

### 9.1 分层对象

固定采用以下职责，可按仓库命名风格调整标识：

1. BaseTemplate / BaseTemplateRevision：Admin 上传、验证、发布的基础模板及不可变修订。
2. ImageRecipe / ImageRecipeRevision：用户或项目定义的标准化构建配方，唯一基础来源为授权 BaseTemplateRevision。
3. ImageBuild：一次固定配方和依赖的构建任务、步骤、节点、日志、状态与产物。
4. CustomImage / CustomImageRevision：通过验证的用户镜像及固定产物内容标识。
5. EnvironmentTemplateRevision：兼容 V3 中“可运行镜像能力修订”的业务引用，可映射到前述模板/自定义产物，但不意味着普通用户获得基础模板发布权。

同一镜像有多个语言/浏览器/工具版本时继续记录 installation_id、绝对 executable、版本、默认激活与验证证据。配方声明的标签与实测能力分开。

### 9.2 Admin 上传与验证

Admin 页面提供模板上传、名称/说明、OS/架构、目标 Runtime、磁盘/启动产物、最小资源、Guest Agent 版本、版本/摘要、可见范围、验证任务、发布/停用/撤销与依赖查询。

格式和启动方式按所选 Runtime 支持范围限制。Firecracker 的内核与 raw rootfs、QEMU 的 qcow2/raw/固件等不可混用。用户无需填写或覆盖模板声明的架构和启动链。

上传后至少验证校验和、磁盘格式与容量、是否含外部 backing chain、启动配置、Guest 通道、执行/文件、挂载/扩容及清理能力。不得将未验证模板发布成 Ready。必要的离线镜像修改/初始化由受控管理流程完成，不在 API 进程解析或执行不可信镜像内容。

模板必须实际支持既有 Guest 执行合同。Admin 上传一个缺 Guest Agent/通道的盘不能自动算合格模板；支持受控安装引导或明确验证失败，避免系统只能依赖 SSH 才能补装 Agent。

### 9.3 统一 ImageRecipe

同一结构经 Web 表单编辑、YAML/JSON 导入导出、REST 和已授权 MCP 使用。服务器做最终校验，表单隐藏字段不构成授权。

配方至少包含：

- metadata：名称、说明、所有者/项目关联、标签。
- baseTemplateRef：模板 ID、不可变 revision、内容摘要；只允许平台登记对象。
- packages：安装/移除项、版本约束、发行版包管理器/软件源配置。
- files/directories：路径、文本或已上传内容引用、权限、属主；禁止读取宿主任意路径。
- environment：普通非敏感变量及合并规则。
- system：允许的用户/组、服务、sysctl、时区/区域等修改。
- build steps：有顺序、明确 timeout、执行用户和错误行为的构建命令；Shell 只在 Builder VM。
- build secret refs：可选的临时私有依赖认证引用，与最终运行凭据分离。
- validation：命令、预期结果、Guest Agent/启动和特定工具能力检查。
- output：名字、版本策略、声明属性和可见范围；由服务器赋予真实 digest、build ID 和 observed 能力。

不能接收 `baseImageUrl`、`sourceDiskPath`、任意外部 OCI base 或用户产物作为基础。文件上传功能只能用于配方内容，不得通过上传整个根盘绕过模板来源限制。基础 OS/arch/runtime 的只读元数据来自模板。自定义命令破坏启动链或 Guest 服务时验证失败，不能声称对拥有 Guest root 的构建脚本作了绝对不可修改保证。

系统不必保证跨所有发行版相同包名；展示所选模板的包管理器，错误准确返回。可复现构建要求固定基础模板、软件源/工具版本与下载摘要；无法锁定的输入标记为 non-reproducible，不能只保存一份含 `latest` 的 YAML 就承诺位级重复。

### 9.4 构建状态和发布

配方校验 → 创建 Build Operation → 调度 Builder VM → 克隆管理员模板 → 注入有限构建配置 → 执行各步骤 → 工具验证 → 清理临时配置 → 停机导出 → 新建 VM 冷启动验证 → 生成不可变 CustomImageRevision → 发布目录条目。

用户可以查看逐步日志、取消、失败原因、重试、复制/修改配方和历史版本。取消/失败的 VM、网络、临时盘可重试清理；已生成的诊断日志按保留策略留存。资源配额覆盖 Builder VM，不能无限制挤占交互 Sandbox。

不能在运行着的可写盘上直接打包后宣称一致镜像。基础模板、CustomImage 与它们的依赖按引用关系回收；停用模板不应暗中修改已固定的产物内容，撤销策略需分别说明“阻止新构建”“阻止新实例”“保留历史审计”。

### 9.5 构建秘密与运行秘密分离

镜像内可以包含普通配置、公共证书、软件与工具，长期个人 SSH 私钥、密码、Token、kubeconfig 不作为镜像配方正文。临时构建 Secret 使用经过授权的引用。构建成功不能仅靠删文件宣称无残留；使用私有内容时标明产物可见范围，保留审计，禁止将用户私有构建产物未经授权公开。

用户启动 Sandbox 的长期凭据由第 8 节在运行时注入。更换用户/项目或从镜像启动新实例，重新解析授权，不继承前一个 Builder/用户的运行身份。

## 10. API 与 MCP 增量合同

### 10.1 保留名称与修订目录

优先保留 V3 工具名称和 input/output 兼容。新增字段采用可演进 Schema；破坏性语义变化形成明确版本和迁移说明。工具总数不作为完成标准，不为保留“132 个”而留下已取消能力。

立即从普通工具发现中移除：

- `sandbox_port_expose`
- `sandbox_port_list`
- `sandbox_port_revoke`

若需兼容已有客户端，旧调用返回稳定的 `FEATURE_DISABLED` 或等价错误，说明本版取消 Sandbox 外部入站。历史映射的撤销由受控迁移/管理员服务执行，不能因此继续向普通 Agent 暴露端口管理。

`image_catalog_register` 从普通 Agent 的 MCP 目录移除，原登记职责保留在 Admin REST/内部构建服务。普通用户不能通过它直接登记外部镜像或谎称产物已验证。`image_catalog_set_status` 只管理有权管理的 CustomImage 目录状态；BaseTemplate 发布/停用走 Admin REST，不能用修改用户镜像状态升级为平台模板。普通用户自定义产物只通过受控 `image_build_start` 产生。

本版机器目录为 152 项：原 132 项减去 3 项 port 工具、减去普通 Agent 的 `image_catalog_register`，增加 24 项。此数字描述交付版本，不是为了凑数量而保留无用功能的指标；完整字段、权限与名称以 `contracts/mcp-tools.json` 为准，工具覆盖必须有真实业务实现。

### 10.2 必须接通的新增业务能力

以下名称与本版 `contracts/mcp-tools.json` 一致。实现、文档、客户端示例和契约测试必须使用相同名称，不另建近义工具别名。

| 能力 | 本版工具/接口 | 边界 |
| --- | --- | --- |
| 查询平台模板 | `template_list`、`template_inspect` | 只返回已授权可见模板、固定修订和能力 |
| 校验/保存/读取配方 | `image_recipe_validate`、`image_recipe_create`、`image_recipe_get`、`image_recipe_update`、`image_recipe_list` | CAS，限定平台模板；可由管理员控制 Agent 构建权限 |
| 提交构建 | 保留 `image_build_start` | 固定配方 revision、模板 revision、版本和幂等键 |
| 构建状态/列表/日志/取消 | `image_build_get`、`image_build_list`、`image_build_logs`、`image_build_cancel` | 记录真实步骤/退出码；取消不假装已清理 |
| 用户镜像与版本 | `image_catalog_list`、`image_catalog_get`、`image_search`、`image_versions` | 与 Admin 基础模板分清，实际能力验证 |
| 可用注入配置 | `injection_profile_list`、`injection_profile_get` | 元数据、用途、授权范围、secret refs，无明文 |
| 查询/关联/解除注入配置 | `sandbox_environment_list`、`sandbox_environment_bind`、`sandbox_environment_unbind` | ACL、CAS、审计，不获得他人 Secret |
| 刷新注入配置 | `sandbox_environment_refresh` | 区分新进程生效、旧进程需要重启、失败项；实际应用状态由环境列表及 Sandbox 状态返回 |
| 启动自动注入 | `sandbox_create`、`sandbox_start`、`session_open` 的配置引用扩展 | 调用者无需手工执行注入步骤；Ready包含注入条件 |

Admin 上传模板、发布模板、登记 Runtime、配置存储和管理长期密钥走 Admin Web/REST。普通 Agent 不通过 MCP获得宿主控制、模板上传或 Secret 明文读取能力。

### 10.3 每个工具的共同要求

完整 input/output JSON Schema、权限 scope、tenant/project 绑定、幂等语义、CAS/expected_version、超时、取消、错误、审计与真实 service 实现。资源枚举与读取均鉴权；annotations 不是权限。长任务返回 operation ID；accepted、Ready、saved、published、passed 是不同结果。

固定 MCP SDK 与兼容矩阵。当前规范 profile 与旧 profile 的发现/生命周期不同：2026-07-28 按其 discover/请求 metadata 规则，不硬编码旧 initialize 握手；2025-11-25 兼容路径保留其 initialize/transport 语义。按所选官方规范和 SDK真实客户端测试。HTTP 是默认产品入口；V3 stdio 可保留为 Connector/兼容适配，不作为唯一部署方式，也不能取代 HTTP 验收。

对 MCP session、应用业务 Session、外部聊天标识、exec/operation ID、Sandbox incarnation 分开建模。普通 API Key/组织 SSO 等认证方式按部署支持范围记录；不将模型传入 `confirmed=true` 当作扩大权限的授权。

## 11. 数据库和历史兼容迁移

### 11.1 必须新增或扩展的数据

新增/扩展 BaseTemplateRevision、ImageRecipeRevision、ImageBuild、CustomImageRevision、Secret/SecretVersion、CredentialBundle、EnvironmentInjectionProfile/Revision/Binding、InjectionAttempt、AppliedCredentialManifest、StorageProfile/Revision、节点能力与调度 reservation。可以映射现有表，但关系、版本、来源和 ACL 不得缺失。

ResolvedEnvironmentPlan 固定：源代码/测试基线、工具 EnvironmentProfile 修订、基础/自定义镜像修订与产物 digest、Runtime/能力版本、资源、网络/存储策略，以及凭据配置引用/解析策略。Secret 明文不进入 plan、普通环境变量快照或历史记录。

旧 EnvironmentTemplateRevision 保留 ID 和引用：为其标记来源类型与 lineage；没有管理员来源证明的旧外部镜像不能被自动认证为新的平台基础模板。现有运行实例和历史产物保留，可标 legacy/restricted 并按迁移策略禁止新构建；不能为了满足新限制删除用户历史工作区。

### 11.2 执行顺序

1. 盘点数据库、配置、Provider、镜像、端口映射、正在运行任务、存储目录与备份能力，生成迁移计划和影响清单。
2. 对元数据与必要持久对象做一致的可恢复备份；记录版本、引用和密钥恢复依赖。
3. 先部署可兼容读旧数据的新 Schema/服务字段，不重命名或删除用户持久数据来图省事。
4. 将旧镜像条目标记来源。Admin 模板身份只能由有效来源记录或受控管理员动作赋予。
5. 导入普通配置和 secret refs；旧配置中若发现明文秘密，执行受控迁移与日志处理，不把值打印到迁移报告。
6. 更新 session_open/Runtime ready 路径，注入成功前保留明确 not ready condition。
7. 停止创建外部 Guest 入站映射，按现有授权安全撤销已存在映射；保留审计与历史记录。
8. 修改 TestPlan 执行能力：保留原计划、多组件/DAG/service_bindings 合同与远端 BrowserProvider 配置。默认未启用跨 VM 私网或需要 Guest 入站隧道的组合在新运行预检中明确 blocked；可出站连接远端浏览器并访问授权外部目标的组合正常执行，不静默更改测试。
9. 切换新 UI/MCP 工具目录；兼容旧调用的拒绝错误与版本说明。
10. 完成旧数据读写、新建闭环、失败回滚与备份恢复验证后再清理仅属废弃功能的元数据。

SQLite 不是这次升级前提。V3 PostgreSQL 可继续作为单机和集群统一数据库，单机使用本地服务不等于依赖外部数据库。若仓库已有 SQLite 实现，另行给出等价功能与迁移证据，不让第二数据库稀释主要交付。

单节点升级集群时先保留所有 ID、manifest、配置版本和 ACL；对本地对象提供受控复制/校验/切换计划。不可把数据目录改成远程地址后直接声称完成迁移。

## 12. Web 页面变更清单

保留 Overview、Projects、Sessions、Workspaces、Agent Tasks、Knowledge、Environment Profiles/Bindings/History、E2E、Sandbox、Hosts、Runtime Providers、Browser Providers、Snapshots、Volumes、Lifecycle、Operations、IAM/Audit/Settings 的真实页面。Browser Providers 的 Admin 配置、能力探测、版本/Secret 引用和真实 session 状态属于保留的当前功能。

新增或重构：

- **管理员基础模板**：上传、校验、启动验证、发布、版本、架构/Runtime、权限、停用/撤销、依赖。
- **我的镜像/项目镜像**：平台模板选择、标准配方表单、YAML/JSON 预览与导入导出、构建日志、取消、重试、版本和来源。
- **我的环境与凭据**：普通变量、敏感项、SSH/known_hosts、文件目标、作用域、引用、更新/停用、注入预览与失败诊断；不回显明文。
- **Sandbox 配置与状态**：关联环境/凭据、实际镜像版本、Guest/Workspace/Injection readiness、操作与历史。
- **部署/存储设置**：single-node/cluster、统一 storage profile、节点健康与能力；Admin 权限。

移除 Port Preview、SSH/VNC 地址、一键公网访问、Guest 端口映射等当前取消入口。Network 页展示真实出站策略、DNS和阻断状态，不保留不可用按钮伪装功能。

Web 终端、调试、文件和报告仍在平台内可用。上传基础模板的入口只在 Admin 页面；普通文件上传与项目导入不受错误牵连。每个页面实现 loading/empty/error/permission/unknown/stale/blocked，不使用静态假指标补空。

## 13. 必须执行的增量验收

以下是代码实现后的验收要求，不是本提示词已经通过的结果。

| ID | 场景 | 必须证据 |
| --- | --- | --- |
| ACC-01 | V3 数据升级 | 原 Project/Workspace/Session/Profile/Checkpoint ID 和字节可恢复，无重置 |
| ACC-02 | 单节点新装 | 一台受测 Linux + 本地磁盘完成安装、登录、模板、镜像和 VM 执行 |
| ACC-03 | 集群部署 | 至少两个真实 Worker 的注册/调度/执行路由/drain/失联状态可观测 |
| ACC-04 | 存储范围 | 单机无外部存储；集群统一 profile；未实现后端不可启用或伪装成功 |
| ACC-05 | VM 与 Provider 所有权 | Guest 内核/进程证据；Native 不修改 E2B 管理的资源 |
| ACC-06 | HTTP MCP | 真实客户端完成发现、鉴权、工具调用与长操作；新旧协议 profile 不混用 |
| ACC-07 | 无外部入站闭环 | 从平台 MCP 创建/执行/读写/调试/测试/取产物，全程无 SSH/端口映射 |
| ACC-08 | 长任务和 PTY | 编译/E2E 跨请求超时可继续查询，GDB/交互输入可用，取消清理任务作用域 |
| ACC-09 | 普通环境注入 | 非登录 Shell、PTY、后台进程一致获取授权环境，重启可复现 |
| ACC-10 | 私有 Git/依赖认证 | 使用测试凭据实现非交互操作；缺密钥、过期和主机校验失败有明确错误 |
| ACC-11 | 凭据隔离 | 跨租户/项目引用拒绝，MCP元数据和日志无直接泄露测试秘密 |
| ACC-12 | 凭据刷新/撤销 | 新进程使用新版本，旧进程影响明确；老快照不得绕过当前授权 |
| ACC-13 | Admin 上传模板 | 真实上传、校验、Guest Agent 冷启动验证后才可发布 |
| ACC-14 | 用户基础来源限制 | Web/API/MCP/YAML均拒绝任意 URL/盘上传/用户产物作为 base |
| ACC-15 | 标准化镜像构建 | 包、文件、变量、系统修改和脚本在 Builder VM 生效，冷启动后验证 |
| ACC-16 | 构建失败与重试 | 日志有步骤/退出码，取消回收临时资源，不发布失败或半成品镜像 |
| ACC-17 | 镜像版本和凭据分离 | 模板更新不改旧镜像，构建材料无长期用户认证；产物权限正确 |
| ACC-18 | 跨会话项目恢复 | 删除计算再恢复字节/index/dirty，未变客户端内容不重复全量上传 |
| ACC-19 | 多 Agent 隔离和合并 | 相同基线两工作副本独立，冲突/目标tip变化有保护，不默认 push |
| ACC-20 | 多环境与知识库 | task/scope绑定复用正确，依赖变化复核，检索版本/ACL保留 |
| ACC-21 | Linux E2E矩阵 | Chromium/Playwright Firefox/WebKit记录真实版本、cell/attempt、截图/trace/报告 |
| ACC-22 | 远端浏览器与不可执行拓扑 | Guest主动连受控WebDriver/Grid并测试授权外部目标；真实session/OS/版本/清理可追溯；需Guest入站、未启用私网的跨VM组合blocked；缺Safari/Windows服务environment-blocked，不能all_passed |
| ACC-23 | 生命周期和故障恢复 | TTL后端执行，保存失败/节点失联/双写风险有证据；备份恢复演练 |
| ACC-24 | UI/API/MCP交付一致 | 所有新页接真实服务；新旧Schema、权限、迁移、部署与操作手册同步 |

同时运行 V3 的 Git 身份/同步、dirty、非 Git suite、CAS、负向权限、矩阵覆盖、BrowserExecutionProvider、生命周期和持久化验收；本文替换已明确取消的 Preview/Guest外部入站验收，并按“默认部署不启用跨VM私网”的实际能力验证相关阻塞，不能把内部私网写成用户永久禁止。跨会话、知识库、受控远端浏览器和多组件数据合同不得从回归中删掉。

环境缺 KVM、第二节点、外部私有测试服务或远端浏览器时，继续实现代码和可运行部署脚本，将对应实机验收标为 `environment-blocked`，记录缺少条件。Mock、Schema fixture 或截图原型不能替代真实 VM/集群/浏览器通过证据。

## 14. 执行顺序与最终交付

建议按依赖推进：

1. 仓库与数据审计、差异清单、版本锁和迁移方案。
2. 统一领域模型、API/MCP契约、数据库迁移与权限。
3. 单机/集群实际运行路径和统一存储能力验证。
4. 无外部入站的 Guest 执行、PTY、文件、调试链路。
5. 用户凭据配置、自动注入、Ready、刷新与恢复策略。
6. Admin 模板上传验证、ImageRecipe、Builder VM、用户镜像与目录。
7. 会话、多环境、任务、知识库、E2E 和新 UI 联调。
8. 迁移、兼容、故障与完整验收，修复问题后形成交付包。

至少交付：

- 所有实际源码、前后端构建产物的构建方法、Host/Guest/Connector/Runtime/MCP实现。
- 数据库 migrations、OpenAPI 3.1、完整 MCP input/output schemas、统一配方 Schema、类型与契约测试。
- 单节点与集群安装配置、版本锁、存储设置、模板准备与验证脚本、备份/恢复/升级/卸载。
- 用户手册、Admin 模板手册、凭据与配方指南、无 SSH 的调试和 E2E 操作流程、故障排查。
- `V3_MIGRATION_REPORT`、`IMPLEMENTATION_STATUS`、`TEST_EVIDENCE`、`CAPABILITY_MATRIX`、已知限制与待配置项。
- 最终可下载源码 ZIP，排除真实凭据、临时缓存、无关大文件和用户项目私有内容。

完成报告按本文件 KEEP/REQ/DEC/EXC/ACC 逐项记录：实现路径、是否已实现、是否已测试、实测环境与命令、证据路径、阻塞和限制。**“规格已写全”“有接口”“Mock通过”“已经接受任务”都不能替代产品已经可用。**

现在开始检查现有仓库并执行升级。持续完成实现、构建、测试和修复，不停在计划，也不擅自恢复用户已经取消的 Sandbox 外部入站或普通用户基础镜像导入能力。
