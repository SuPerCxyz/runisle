# Design

## Context

现有基线由产品文档、132 项工具合同、合成向量、打包校验脚本组成。OpenSpec 从空 capability 目录开始。开发主机已观察到 Go 1.26.8、Node 24.18.0、pnpm 11.25.0 和 Docker 29.6.1。`kvm2` 可经 SSH 访问且探测到 KVM/TUN，当前内核 5.14、约 1.85 GiB 可用内存。该容量用于后续隔离的单 Native Guest 冒烟评估。E2B Embed 的宿主设置会涉及 udev、sysctl、hugepages 和转发，完整验证使用符合固定发行版要求的专用环境。

## Goals / Non-Goals

- 让多个外部入口共用授权、状态、自恢复的工作流和审计，并为两个计算 Provider 提供明确的所有权与失败证据。
- 为持久化提交、Provider 创建、能力复核和浏览器覆盖指定可重复验证的状态转换。将保存证据与计算状态分开存储与展示。
- 按单机 Compose 控制面及实际 Provider 能力交付。分布式 HA、全局去重/预取、GPU 和实时迁移沿用 Roadmap 可选范围。

## Decisions

### 一期采用单节点单盘

[部署入口](../../../docs/SINGLE_DISK.md)显式选择本机盘，保留未登记旧版的启动与升级路径。部署时校验控制面状态、对象、Docker 数据根、PostgreSQL 卷、可选 Native 和 Embed 运行时的磁盘拓扑与容量，启动前重新核对已保存的文件系统、目录和集群身份。已有状态不能自动迁移、格式化、登记或改用新的空卷。独立备份介质不受同盘限制。重新开放恢复实例前必须复核授权、队列与运行实例归属。

[对象接口](../../../docs/OBJECT_STORAGE.md)将逻辑对象读取和条件回收与路径隔离。当前生产仍走受限本地目录。单盘部署不引入外置数据库或共享文件系统，原有独立运行节点与版本锁定路径继续兼容。未来外部后端仍需独立证明单写者、引用一致性、持久性和恢复能力。

### 1. 统一 Go 应用层与授权

一个 Go 应用边界承载身份、项目、工作区、环境、会话、运维和测试域。REST、MCP/stdio 和后台 worker 调用具备同一资源策略的应用方法。React/TypeScript/Vite 管理台使用类型化 `/api/v1` 客户端。分离 Host Agent、Guest Agent、Connector 和外部 Provider 进程，将权限按实际资源与运行网络边界拆分。

使用资源 ACL、外键和 tenant 约束组合隔离；将认证主体、作用域、截止时间、不可变参数和幂等键传给 worker。授权随被保护资源和操作核验，复用已有有效策略。受审阅操作授权绑定主体、实际计划摘要、版本和作用域，输入 token 和结构化错误均脱敏。最高权限的 Host Agent 接收固定动作，用户代码只进入各 Runtime 的 Guest 进程通道。

### 2. PostgreSQL 元数据、操作与对象发布

采用带版本迁移的 PostgreSQL。候选 PostgreSQL 17.12 与 pgx v5.13.0 由构建镜像、依赖校验和和真实数据库集成结果定稿。核心资源采用稳定 ID 与复合租户外键。可修改资源使用 CAS 版本，每写入租约附单调 epoch。工作表记录状态、引用和审计，正文及大产物进入受控内容存储。

同一事务持久化应用状态、operation、去重键和 outbox。后台领取、续租、可重试 I/O、重新观测与终态发布分步；外部资源使用幂等标签和不可变 incarnation 对账。超时先查旧操作和真实状态再决定重试。版本锁、队列重启和事件投递均留可回放证据。

持久化先收齐并哈希验证暂存字节，再将完整 manifest 按 generation/epoch 原子发布。发布前的孤儿临时对象可重试或过保留期后清理。默认本地完整复制与验证，具备已验证对象备份或复制能力时才提升对应 checkpoint 的耐久等级。备份恢复必须同时验证引用和内容，明确最后 durable 代次、时间及 RPO。

### 3. 项目版本、源隔离与运行计划衔接

以 `provider_instances` 与经授权验证的仓库身份解析 Git，五类通用身份共用解析器。项目级 manifest 固定所有 source revision、overlay 和 mount。Connector 使用授权根和 manifest 仅上传缺失内容，staged、unstaged 和未推送对象分开保存，Git/LFS/submodule 由各自获准的受限通道处理。匿名路径、用户传入的项目 ID 和相似元数据均仅按合同解释。

`session_open` 通过持久 operation 的阶段推进，分别保存 Session、输入解析、Workspace、环境计划、Guest 和 Workspace readiness。恢复保存版本与恢复内存单独核验。写租约除数据库 CAS 外在接收端检查，原卷重新挂载必须有独占、旧实例终止或实际 fencing 证明。未知时使用 checkpoint 生成新写副本并明确恢复点。任务重试保留独立 attempt，取消的副作用和保存状态分别记录；知识索引绑定授权版本，可撤权和重建。

领域状态及别名以 `docs/DOMAIN_CONTRACTS.md` 为准。旧描述中“显式选择优先”适用于无绑定冲突；冲突走独立 CAS 切换。`session_open` 的字段形状及含义以现有 MCP JSON 为准，REST 用 HTTP header 映射幂等和版本前置条件。`project_get.data.identities` 已能列出调用者可见的登记身份，MCP 通过 `project_identity_bind` 验证和绑定。Web/REST 接通身份读取、CAS 登记、撤销和显式重绑，并补 BrowserProvider 管理和从原运行派生失败组合。132 个既有 MCP 工具的名称与字段保持兼容。

### 4. 两个 Runtime 的能力与生命周期映射

E2B 默认路径使用独立 Runtime 的公开 API、envd 和代理。候选部署证据为 Runtime `08b89af151af03fd58f215de5f776412a35684e8`、Compose 核心 v0.32.0。发布计划使用公开精确选择器 `templateID=<namespace>/<template>:<buildUUID>`，启动后核验真实构建。验收构建 A/B 设不同 Guest 标记，移动默认 tag 后旧 plan 仍读到 A。管理员适配器单独配置，只呈现部署版本已证实的操作。 [精确构建选择](https://docs.e2b.dev/template/tags#referencing-a-specific-build) · [固定源码](https://github.com/e2b-dev/runtime/blob/08b89af151af03fd58f215de5f776412a35684e8/packages/api/internal/handlers/sandbox_create.go#L466)

Native 使用专用 Host Agent、Jailer、cgroups、私有 API socket 和独立 Vsock Guest Agent。raw/ext4 基线按独占附件启动前配置。Host 创建和清理标识附 incarnation、实例归属和进程时标，必须等待回收并实测。E2B Volume 在部署数据面和独占能力通过前用 checkpoint 物化专用副本；两种路径均有可验证的完整复制。Native pause、hibernate 和 E2B pause 的驻留资源、兼容性、快照介质证据、计算硬期限与 Provider 保留期限独立保存。到期在有界保存后按所有权释放计算，持续追踪可恢复字节。

阶段 3 先形成 Provider/Agent、构建及探测入口与契约结果。E2B 实机需要独立部署和已发布的固定 build；Native 实机需要兼容 kernel、rootfs、编译后的 Guest Agent 和可用 KVM 节点。3.10 的镜像生成与 5.2 的受控部署前置实际 Guest/版本验收，未取得这些证据时分开记录实现与实机验收状态。

### 5. 确定性环境选择与隔离测试执行

将安装清单、默认值、组合验证、profile revision、绑定和历史分表。分析提案提供约束和证据，选择器按授权/硬要求、scope 分段特异性及已声明继承、显式目标、有效历史与目录证据求解，同级保留歧义。不可变 plan 绑定真实镜像、Provider、所有输入及指纹，准备和启动复核，进程级激活并记录 observed 版本。历史由受控 worker 追加真实事件，通过 attempt/event 幂等去重。

E2E 预览持久化优先级、必测集合、稳定 cell、每组件 plan、容量和授权有效期。父 run 根据固定 DAG 领取多个独立 attempt，隔离应用/依赖/runner 的网络路由、工作区、用户目录、秘密和测试数据，分配资源前做有界预算检查。`test_service_bindings` 以 attempt + component + port 为身份，并通过完整租户/项目/run/cell 归属校验。每个绑定只授权当前 attempt 的路由；取消父 run 枚举所有子 attempt，由实际 Provider 撤销各连接和租约后对账。Linux 固定 Playwright 及对应浏览器二进制，Generic WebDriver 使用登记的独立 Provider revision、协议匹配和真实返回的 capability。产物校验和分片覆盖计算后追加结果。HTML/trace 经隔离源受限渲染。

根据原必测集合、实际运行和分片证据独立计算 `coverage_complete`。全部实际覆盖但一个断言失败时，允许 `coverage_complete=true` 且 `outcome=failed`。必测未运行、blocked、跳过或缺片保留覆盖缺口。REST 和鉴权 run resource 显示覆盖值；132 个闭合工具响应继续使用合同规定字段。

自动重试按 `retry_policy` 在原 run/cell 追加 attempt。手动复用失败环境由 `test_run_get` 定位失败 cell 和原输入版本，`test_plan_get`、`environment_plan_get` 读取固定版本和环境；关联的 `microvm://test-runs/{test_run_id}` 受 ACL 保护，按需提供从原 preview 读取的组合选择和组件计划引用。客户端以 `test_plan_create` 生成衍生 TestPlan，将失败组合写入 `matrix.generation=include_only` 和明确的 `include`，并把原组件 plan 用 `locked_plan` 固定。不同组件锁定计划的 cell 按所需配置分别派生，矩阵轴不得改写已锁定输入。使用原项目 manifest 走 `test_matrix_preview` 与 `test_run_start`，按当前权限、目标版本、指纹、策略和能力证据重新校验，旧计划失效或输入缺失时显示具体原因。Web/REST 通过同一服务直接从原 run 派生预检；原 run、归档证据和覆盖范围保留，新结果关联所复用的输入和源运行。

### 6. Schema、MCP 兼容和管理台

版本化 Go SDK 以已核验支持 `SupportedProtocolVersions` 的 v1.9.1 为候选。测试固定 2026-07-28 现代 stateless HTTP/profile 和 2025-11-25 legacy 生命周期，stdio 保持仅协议输出。以合约 catalog 生成或校验注册、输入/输出和权限注册表，处理器映射到真实应用方法。REST 输出与 MCP 共享领域对象和业务决策，长操作返回可追踪操作引用。

保留官方 shadcn `dashboard-01` 与 Sidebar Blocks 来源、固定版本和许可，适配 Vite。控制台路由使用服务端查询、能力和观测时间，异步操作通过状态查询或 SSE/WebSocket 完成反馈。项目、环境和矩阵页面使用同一版本化对象；终端、文件和 DAP 通过经授权的代理连到对应 Guest。

## Risks / Trade-offs

- **跨 Provider 语义及版本漂移** → 保留部署固定版本、适配器契约与实测 capability；把 Provider 不支持、环境缺失和实际失败作为可区分的结果。
- **双写与数据误报** → 校验内容、generation/epoch 与实际附件状态；故障注入覆盖晚到 worker、重复请求、丢失回执、上传和 DB 发布中断。替换工作区与续用同一原附件状态分别验收。
- **权限或数据跨界** → Git/归档/目标 DNS 与重定向、秘密注入、远端浏览器端点、产物和知识索引分别校验；用创建者/其他租户测试归属、存在性和撤权。
- **外部环境限制** → 分别保存 `kvm2` 隔离 Native 验证、专用 E2B 环境、Linux 三引擎和远端品牌浏览器的结果。缺少宿主能力或已配置 Provider 时保留实际错误与复验步骤。

## Migration Plan

1. 空环境按固定依赖建立数据库、会话映射和数据根，运行迁移与隔离环境健康检查。
2. v2 升级前备份 PostgreSQL、对象、镜像引用和试验资产，先做恢复演练。增量迁移身份、profile revisions、绑定、历史和测试矩阵；保留既有 template、TTL、旧输入及工作区，只迁移显式配置为默认绑定。资料包未提供已运行的 v2 DDL 或旧客户端。合成旧数据迁移、当前版本前向兼容与真实 v2 实例/客户端升级分别记录证据，后者以获得实际基线为前置。
3. 通过 API/MCP 契约、幂等 replay、Runtime 探测及业务工作流验证。发布证据和访问限制按部署配置核验。回退按备份版本停止写入并按同一发布点恢复数据库和对象，保留用户数据与实际 RPO。
