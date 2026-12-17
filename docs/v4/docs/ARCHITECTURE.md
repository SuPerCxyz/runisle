# RunIsle V4 架构与边界

本文是实现目标。主要对象和行为以完整主提示词及JSON Schema为准。

## 控制入口与计算边界

```mermaid
flowchart TD
    U["用户 / 管理员 Web"] --> A["平台 API 与授权"]
    M["AI Agent HTTP MCP"] --> A
    A --> B["统一业务服务 / Operation"]
    B --> D["PostgreSQL / 元数据"]
    B --> I["模板 / 镜像构建 / 环境注入"]
    B --> S["调度器 / 存储 Provider"]
    I --> S
    S --> N["Node Agent / RuntimeProvider"]
    N --> V["真实 Sandbox VM"]
    V --> G["Guest Agent / Exec / 文件 / 调试"]
    G --> W["独立持久 Workspace"]
    G --> T["本地应用 + 浏览器测试"]
    N --> C["受控模板、镜像与产物存储"]
```

平台入口是外部访问面；VM与Guest服务没有外部入站入口。Node跨物理机用内部认证RPC，本机Guest优先vsock或经验证的运行时通道。两者不能混为同一种连接。

## 默认技术决策

采用统一业务层：Web / REST / HTTP MCP → Application Service → 身份、项目、环境、工作区、镜像、构建、凭据、任务、测试、生命周期服务 → Scheduler/RuntimeProvider/StorageProvider → Node Agent → 本机 Guest Agent 或经验证的运行时执行通道。

后端 Go；数据库默认 PostgreSQL，单机将其部署在同一机器并使用本地持久目录，因而不依赖外部数据库或存储。集群复用相同数据模型。SQLite 是可选实现，不要求为两种部署维护两套有差异的业务语义。持久 Operation、事务 outbox、claim/lease/retry/reconcile 负责长操作。Redis 仅在有明确必要时增加。

前端 React + TypeScript + Vite，使用 Tailwind、shadcn/ui、Lucide、TanStack Query/Table 和受维护的图表组件，中文优先、浅深主题、桌面及手机适配。版本按实际构建锁定，记录依赖许可证。

平台入口是 Web、REST、`/mcp` 和受鉴权的事件/终端/产物通道。内部 Node RPC 默认 gRPC+mTLS。Node Agent 与本机 Guest 优先采用 vsock；E2B 管理的资源优先使用其公开 envd 等稳定通道，不能未经验证强行改写其内部管理路径。vsock 不是跨物理节点网络，也不自带完整租户授权和加密。

单机可 Compose 部署控制面/数据库并以 systemd 运行 Node Agent；集群部署同一套控制面和多个 Node Agent。运行负载始终在真实 VM 内，控制面用容器部署不改变这一点。不得强制用户先搭建 Kubernetes 才能完成单节点部署。

运行时必须有单一所有者。同一 Sandbox incarnation、根盘、工作卷、TAP/netns/cgroup、快照不得同时由 E2B orchestrator 和自研 Node Agent 修改。保留 E2BProvider 时，对公开 API、节点 placement、镜像来源映射、存储和凭据注入做真实能力验证；不能假装普通 SDK 支持任意 host pinning 或外部块卷。

Project/Workspace 长期数据不只存在短期 rootfs 中。执行产物、模板、用户镜像、checkpoint 和卷具有明确存储归属与引用关系。S3 可作为镜像导出、对象、备份或测试产物存储；不能直接冒充在线可写块卷。

必须写 ADR：所选运行时及版本、单机/集群支持范围、工作卷后端、数据库、Guest 控制通道、快照及秘密策略。合理工程选择自主完成，不把每个配置选择变成用户确认步骤。

## 对象关系

- Admin `BaseTemplateRevision` → 用户 `ImageRecipeRevision` → `ImageBuild` → `CustomImageRevision`。
- `Project` → 多条 `ProjectEnvironmentBinding` → 精确 `EnvironmentProfileRevision` → `ResolvedEnvironmentPlan`。
- `Project/Session/AgentTask` → 独立 `Workspace` → 可更换 `Sandbox`；持久数据独立于计算回收。
- `EnvironmentInjectionProfile` → `SecretVersion`引用 → 授权 `InjectionAttempt` → `AppliedCredentialManifest`。
- `TestPlanRevision` → 预检矩阵 → `TestRun/Cell/Attempt` → 真实结果/产物/环境证据。

## 单机与集群

单机同机部署控制面、PostgreSQL、Node和本地数据；集群复用相同服务和协议。新任务调度依据架构/能力/容量/存储位置；已有local卷固定所属节点，共享卷接管要求旧写者停止或fencing。

## 详细合同

- [部署、存储、运行时](DEPLOYMENT_STORAGE_AND_RUNTIME.md)
- [镜像工厂与秘密注入](IMAGE_FACTORY_AND_SECRETS.md)
- [数据模型](DATA_MODEL.md)
- [MCP工具](MCP_TOOL_CATALOG.md)
- [完整验收](ACCEPTANCE.md)
