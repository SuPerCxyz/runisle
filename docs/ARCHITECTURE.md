> **0065.1 单机管理台** 模板只负责界面和交互。沿用 0065 路由和受控 API。字体在构建时内联，线上静态资源保留 index.html 与 assets 下的 JS、CSS。 受信工作站通过 HTTPS 18899 接入管理台，代理清理来源与代理凭据后经专用 SSH 隧道转发至来宾回环 API。API 同时核对本机对端、代理凭据、来源、Cookie、CSRF 和当前角色。命令与测试由独立 API Key 经 REST 或 MCP 执行。详见 [部署说明](V4_WEB_LOGIN.md)。

# 系统架构 v3 · 持久项目、多环境与测试矩阵

## 1. 架构选择

控制面管理业务与持久档案；运行时负责隔离执行。默认复用 E2B Runtime 的 API/orchestrator/envd，保留 NativeFirecrackerProvider。镜像属性目录、环境匹配、项目/会话/工作区、E2E 和 MCP 属于本平台服务。官方运行时组件职责参考 [E2B Architecture](https://github.com/e2b-dev/runtime/blob/main/docs/ARCHITECTURE.md)，下图的业务服务是本产品设计。

```mermaid
flowchart TB
  UI["Web / CLI"] --> App["统一应用服务"]
  MCP["MCP Server"] --> App
  App --> Project["项目与环境档案"]
  App --> Schedule["任务 / 测试矩阵调度"]
  Project --> DB[("元数据 / 版本 / 历史")]
  Project --> Store[("代码 / 检查点 / 产物")]
  Schedule --> Resolver["环境计划与能力验证"]
  Project --> Resolver
  Resolver --> Runtime["RuntimeProvider"]
  Runtime --> E2B["E2B Runtime / envd"]
  Runtime --> Native["Native Host / Guest"]
  Schedule --> Browser["BrowserExecutionProvider"]
  Browser --> Grid["受控远端浏览器"]
```

BrowserExecutionProvider 是浏览器协议边界，RuntimeProvider 是运行测试代码的计算边界。远端 Safari 的浏览器可在 macOS，测试 runner 在 Linux Sandbox；不能把两个位置混同。资源所有权按 runtime_instance_id + provider resource ID + incarnation 唯一记录。

### 一期单节点存储边界

控制面和启用的同机运行时使用一块本地盘。部署层检查当前内核的单盘拓扑、挂载、UUID、可用字节和 inode，并保存本机目录、Docker 卷和数据库集群身份。服务层按租户、项目、版本和内容摘要授权，写租约与 epoch 仍由数据库和实际运行时共同约束。部署策略不进入业务对象、MCP 合同或数据库迁移。详见[单盘安装](SINGLE_DISK.md)和[对象存储](OBJECT_STORAGE.md)。

| 持久化边界 | 当前数据位置 | 扩展时需保持 |
| --- | --- | --- |
| 关系数据 | 同机 PostgreSQL 本地卷，包括权限、版本、清单、历史、恢复记录和测试产物正文 | 一致性快照、事务约束和版本 CAS |
| 项目对象 | API 与 worker 挂载受保护的同一目录，经内部对象接口按逻辑标识读取 | 服务间不传递宿主路径，保留摘要、条件删除、配额和授权复核 |
| 运行时 | Native Host 独立资产与工作盘，Embed 自有模板、缓存、运行盘和数据卷 | 明确实例及盘所有权，未知写者禁止重挂，独立核实释放与恢复 |
| 交付与恢复 | 部署状态、配置和密钥独立保护。控制面备份用同一数据库快照核对对象与检查点 | 备份需独立介质，恢复后先复核旧授权、操作与写者 |

未来多运行节点或外部存储可在部署和适配器边界扩展。当前已有运行节点从中央服务按授权取回独立副本的能力，生产对象后端仍是本机目录。多控制节点共享、跨主机物理写入隔离和远程备份的耐久级别需分别验收。单机成功保存记为 `saved_local`，未观测的来宾修改和最后保存点分开显示。

## 2. 模块职责

| 模块 | 责任 | 关键不变量 |
| --- | --- | --- |
| Local Connector | 授权目录、身份描述、缺失字节上传 | 远程服务不能凭路径读用户电脑 |
| Project Resolver | Git/非 Git 身份、业务绑定、候选 | ACL 先过滤；弱相似性不授予权限 |
| Environment Catalog | 多语言/多版本/浏览器属性与探测 | 声明、已安装、已验证分别记录 |
| Profile/Binding Service | 版本化配置、项目任务默认、历史 | 多条绑定，不用 last_used 覆盖全部任务 |
| Environment Resolver | 任务约束、指纹、候选过滤、固定 plan | 选择可解释；运行前再验证 |
| Workspace Service | 增量同步、基线、独立写者、checkpoint | 字节/元数据满足持久性才 saved |
| Session Service | 跨会话恢复项目/环境/任务 | 与 MCP transport session 独立 |
| Agent Task Service | 多 Agent 隔离副本、diff/merge | 保存不隐含 commit/push |
| E2E Service | 目标、版本化计划、矩阵/cell/attempt | 覆盖范围固定，必测阻塞不可 all passed |
| RuntimeProvider | 生命周期、执行、文件、状态/能力映射 | 一个资源一个管理者，unsupported 不假成功 |
| BrowserExecutionProvider | local Playwright/Remote WebDriver | 品牌/OS/实际版本验证、独立 endpoint 授权 |
| Knowledge Service | 代码/结构/任务索引 | ACL/revision/provenance，不是源代码真相 |
| Artifact Service | 截图/trace/日志/导出、hash、retention | 不可信 HTML 隔离预览、下载有授权 |

API、Web、MCP 复用以上服务、错误与权限，不各自维护一套状态机。

## 3. 对象关系

```mermaid
erDiagram
  PROJECT ||--o{ PROJECT_IDENTITY : "可验证线索"
  PROJECT ||--o{ ENVIRONMENT_BINDING : "按任务绑定"
  ENVIRONMENT_PROFILE ||--o{ PROFILE_REVISION : "版本"
  PROFILE_REVISION ||--o{ ENVIRONMENT_BINDING : "引用"
  PROFILE_REVISION ||--o{ ENVIRONMENT_PLAN : "固定"
  PROJECT ||--o{ WORKSPACE : "持久工作副本"
  PROJECT ||--o{ TEST_PLAN : "测试计划"
  TEST_PLAN ||--o{ TEST_RUN : "执行"
  TEST_RUN ||--o{ TEST_CELL : "组合"
  TEST_CELL ||--o{ TEST_ATTEMPT : "重试"
  ENVIRONMENT_PLAN ||--o{ TEST_ATTEMPT : "运行环境"
```

一 Project 可无 Git、有多个 Git、或混合来源；同一仓库可属于多个业务项目。一任务可有 app_under_test、test_runner、dependency 等多个环境角色；一个镜像也可服务多个浏览器 profile。数据库结构见 DATA_MODEL，wire 字段见 DOMAIN_CONTRACTS。

## 4. 新会话自动恢复

```mermaid
sequenceDiagram
  participant C as Client
  participant A as API/MCP
  participant P as Project/Environment
  participant W as Workspace
  participant R as RuntimeProvider
  C->>A: project hints + task context
  A->>P: ACL 内解析与检查绑定
  alt 歧义或冲突
    P-->>A: candidates / binding_conflict
    A-->>C: 选择或受控切换
  else 唯一授权项目
    P->>P: 找回 profile 并核对指纹/能力
    P-->>A: 固定 plan / required action
    A->>W: 固定基线并同步缺失内容
    W-->>A: 独立 Workspace 与租约
    A->>R: 用固定 build/资源启动
    R-->>A: 实际版本与 readiness 证据
    A-->>C: session / workspace / plan / sandbox
  end
```

缺失配置与环境失效分别返回。已保存代码不用再从客户端完整上传；新节点物化可以读取后端存储，计量与客户端上传分开。

## 5. 两级调度

第一层选环境：Project+scope+task_kind+role+target → profile revision → 已核验镜像 build/工具激活 → ResolvedEnvironmentPlan。第二层选执行资源：Native 由平台按容量/能力/数据位置调度；E2B 委托所部署 Runtime placement。普通公开 API 不保证固定 nodeID，所需额外能力通过 admin/扩展验证后开放。

E2E 先生成有版本的 matrix preview，再按 parallelism_limit/配额/预算产生 cell jobs。每 job 的组件 DAG 检查环、依赖、就绪、网络和清理；服务端幂等提交与 worker lease/epoch 防重复。重试固定输入计划或明确新计划，不覆盖原 attempt。

## 6. 三层持久状态

| 层 | 保存内容 | 回收关系 |
| --- | --- | --- |
| 项目事实 | 源版本、suite、profile/target/TestPlan revisions、绑定和历史 | 独立于会话和 Sandbox TTL |
| Workspace 数据 | 可写副本、checkpoint、dirty/index overlay、durability | 默认不随计算删除 |
| Runtime 状态 | Sandbox、VM snapshot、provider disk/缓存 | 用于运行/加速恢复，能力和保留受 provider 限制 |

WorkspaceStorageBackend 基础方案是内容对象+原子 manifest 发布+可验证 checkpoint materialization。Native 可配独立 raw/ext4；E2B Volume 仅在完整数据面与限制验收后启用。不能直接让自研 Host Agent 给 E2B 资源改盘。浏览器 profile/cookies 按 cell 隔离，必要状态以 secret/受控资产引用恢复。

project_revision_manifests 固定所有 Git/非 Git source 及 scope/overlay。保存 current_generation、checkpoint_generation、dirty_state、save_state、durability、durability_scope，旧 checkpoint durable 与新修改 dirty 可并存。

## 7. 生命周期与故障

E2B pause 映射为 HIBERNATED；Native resident pause 对应 PAUSED，保留内存。Provider 原始状态单独保存。E2B provider_paused_expires_at 不得套用平台旧 expires_at→hard_expires_at 别名规则。

硬期限由持久后台任务执行，active test 不可无限续期。提前 checkpoint 并按 bounded shutdown 停止计算；Native 保留失败保存的受控盘为 recovery asset。E2B kill 后不可承诺访问内部 raw 盘，保证基于最后确认的业务 checkpoint/已保留 provider artifact；若最新变更未保存，明确数据窗口和错误，不能标 durable。失联资源 UNKNOWN，资源所属 provider 对账后才能确认清理。

单写 Workspace 使用 lease/epoch 与真实 fencing；旧节点是否仍写盘不由数据库租约推断。并行任务使用独立副本，服务端 checkpoint 以 CAS 发布，防止晚到旧 worker 覆盖新版本。

## 8. 安全、观测与部署

身份在服务端确定；Git URL、目标 URL、manifest 内 project_id、client namespace 都不是权限凭据。源码/测试配置/网页/日志是数据，不能提升 Agent 权限。Secrets 仅引用、短期注入，不进入普通历史/镜像/索引。

记录 request/session/project/profile/plan/workspace/sandbox/test_run/cell/attempt/operation IDs；所有实时页面标采样时间和 stale 状态。E2B admin 和内部端口不公开；RuntimeProvider capabilities 是探测后的事实。

控制面 Compose + E2B Embed 单机是默认验证拓扑，Native systemd 和多 Host 模型完整保留。多节点、高可用和存储耐久都需要部署实测，不由目录结构或 README 推断。详细条件见 RUNTIME_PROVIDERS 与 DEPLOYMENT。
