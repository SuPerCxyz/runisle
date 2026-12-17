# Tasks

按下列依赖顺序实施。任务同时覆盖对应的接口、测试与需要同步的用户文档。以 `docs/ACCEPTANCE.md` 和 `checklists/requirements.csv` 核对上线和端到端验收，以 `specs/` 核对行为；状态更新附可定位证据。

## 恢复实施（2026-12-14）

主目录已合入数据库迁移 `0001`–`0019`、`0021`–`0027`、`0029`、`0031`–`0036`、`0039`–`0043`、`0045`–`0052`、`0055`–`0056` 和 `0060`。0053 调度与 0054 委托预览未增加迁移。0044 的受限克隆没有额外迁移。启停与预算续期复用已有表。部署 `0040` 之前要用原 worker 清空在途测试及子操作。PostgreSQL、Linux 浏览器、Jailer 恢复盘、多镜像路由、双 Go 版本和 Rocky 跨节点恢复的实测基线见验收记录。132 个工具的原始合同 SHA-256 为 `bfa5ad2c970aa53d7a0eb082a8dc711b2130bd08d5d76c512a298b8ef536ac52`。 [总验收](../../../reports/acceptance.md) · [运行时限](../../../reports/runtime-budget.md) · [跨节点恢复](../../../reports/rocky-cross-node.md)

| 接手范围 | 当前证据和剩余步骤 |
| --- | --- |
| Native 快照与 E2B 生命周期（3.3、3.6、3.9） | `0013` 已合入。真实 Firecracker v1.16.2 完整快照恢复和 PostgreSQL 操作重领通过。`kvm2` 上的独立 Ubuntu 来宾已部署 E2B Embed v0.32.0，官方冒烟、Python SDK 暂停恢复和产品 REST/MCP 创建、执行及终止回执均已实测。[Native 测试](../../../reports/native-runtime.md) · [E2B 测试](../../../reports/e2b-runtime.md) |
| 产品 TestRun（4.6、4.8、4.12） | `kvm2` 已验证单镜像和多镜像三引擎、依赖就绪、取消、并发分片和回收。`0019` 已接固定失败复跑预检。`0021` 验证 Linux Firefox 远程 WebDriver。生产 Jailer 多 Guest、完整产物和其余远端浏览器继续验收。 [TestRun 测试](../../../reports/native-test-run.md) · [多镜像](../../../reports/native-dag.md) · [WebDriver 测试](../../../reports/webdriver.md) |
| 卷、模板、项目保留（2.1、2.6、3.7、3.10） | [单机卷](../../../reports/local-volumes.md)、[两种真实模板](../../../reports/image-builds.md)和[审批回收](../../../reports/project-retention.md)已接入。原生 E2B 卷与跨节点 fencing 仍未验。 |
| 沙箱启停、预算与预览（3.8、3.9、4.10） | 两个 Provider 已在 `kvm2` 验证停止、启动、重启、工作文件和延长运行预算。私有静态预览已测 Native、同进程 E2B 和[独立 API 与 worker 的 E2B](../../../reports/e2b-preview-worker.md)。未配置独立域或缺少委托时拒绝。 |
| 测试矩阵（4.5） | 迁移 `0040` 提供租户预算。升级先排空在途运行，复验上一版输入并重建派生计划。 |
| AgentTask、三方合并、知识库（4.1、4.3） | 已合入 `0015`–`0017`，完成私有任务工作区、取消/重试、文件三方合并和本地版本知识索引。后续验收见 4.1、4.3。 |

一期交付[单节点单盘入口](../../../docs/SINGLE_DISK.md)，控制面启停、升级与恢复继续沿用现有部署工具。0058 用现有授权表实现[项目成员管理](../../../reports/project-access.md)，0060 已接[远端首次导入和单盘 Guest 恢复](../../../reports/remote-import.md)。[工作区对象](../../../reports/object-storage.md)的逻辑存储接口与本地目录隔离，生产路径仍为单机目录。独立运行节点继续兼容。

0054–0057 已合入[分进程预览](../../../reports/e2b-preview-worker.md)、[身份签章](../../../reports/project-signatures.md)、[受控远端分支](../../../reports/remote-fetch.md)、[三引擎诊断](../../../reports/browser-capture.md)、[分片汇总](../../../reports/native-dag.md#分片报告实测)和[单机隔离恢复](../../../reports/business-recovery.md)。未接入新外部存储。原始 132 个工具合同未改。

0050–0053 已接入[授权目录同步](../../../reports/connector-transfers.md)、[签发方与外部应用](../../../reports/application-identities.md)、[E2B 终端](../../../reports/e2b-terminal.md)及[双 Host 选址与恢复](../../../reports/native-two-hosts.md)。0053 复用既有环境计划和节点表，无新迁移。

0048、0049 的[仓库身份](../../../reports/repository-aliases.md)、[到期自动保存](../../../reports/automatic-checkpoint.md)和[逐工具观测](../../../reports/mcp-acceptance.md)已合入。后续实施以主目录为基线。当前重点包括 E2B 产品生命周期、多镜像调度、剩余控制台入口、整体验收和交付 ZIP。真实 Safari/macOS 和 Windows 验收需要获授权的 WebDriver 节点。 [部署手册](../../../docs/DEPLOYMENT.md)

当前工程目录没有 Git 元数据。`CHECKSUMS.sha256` 来自原规格包，现有 `README.md` 和 `docs/DEPLOYMENT.md` 已更新为实施文档，与该历史清单的摘要不同。最终打包时为当前源码生成独立校验清单。

## 1. 共享基础和身份

- [x] 1.1 写环境探测和 `versions.lock.json`，锁 Go/PostgreSQL/Node/pnpm、MCP、Provider/Guest、浏览器与模板来源。记录环境探测、锁文件和现有规格包校验；后续各接入步骤补齐实际版本及许可。（OPS-01、INF-01）
  - 已复查本机和 `kvm2`，实测完整复制及原 ZIP 内 39 个文件的摘要。新增制品继续随实现更新版本锁。[环境报告](../../../ENVIRONMENT_REPORT.md) · [版本锁](../../../versions.lock.json) · [探测脚本](../../../scripts/check-environment.sh)
- [x] 1.2 建可启动 Go 控制面和 worker、配置、健康端点、PostgreSQL 迁移与租户约束。空数据库迁移、二次启动和更新/读取同一记录的集成验证。证据见 `reports/control-plane.md`。（IAM-01、OPS-01）
- [x] 1.3 实现用户、租户、成员角色、API Key 和 Secret 引用、配额及审计。验证过期 key、撤权、跨租户、配额并发、审计脱敏与操作授权。（IAM-01）
  - 已验证基础租户和角色权限、凭证撤销与重放、并发配额和审计。成员、角色与密钥控制台已核验单次回执、重放、停用、恢复和降权后撤回回执。已实测[仓库凭据](../../../reports/repository-secrets.md)的用途隔离、启用、撤回、失效及轮换，[项目成员](../../../reports/project-access.md)已核验级别变更、旧 Key、旧会话和等待期间撤权。[隔离恢复](../../../reports/business-recovery.md)已复核单项目撤权及其他授权保持。浏览器测试账号和目标凭据的运行中注入随 4.6 单独验证。[成员与密钥](../../../reports/access-management.md) [控制面报告](../../../reports/control-plane.md)
- [x] 1.4 实现持久 operation、CAS、幂等键、任务租约、outbox、取消和恢复接口，接通分页、类型化错误、日志与指标。实测 worker 重启、任务重投、失回执和过期派发。（IAM-01、LIFE-01）
  - 已验证持久操作、租约与 fencing、outbox、进程重启续办、幂等重放和创建回执丢失。0047 复验已通过锁等待跨期、重投、重试后撤权、取消保护、丢失回执的只读恢复、审计分页与指标。生命周期数据窗口继续跟踪 3.9。[控制面报告](../../../reports/control-plane.md) · [部署复验](../../../reports/deployment.md)
- [x] 1.5 建立领域 wire 和 OpenAPI 3.1 的统一契约验证，接通初始 REST 类型层，锁定测试入口。用可用的 SDK/JSON Schema 校验器验证 required、enum、附加字段、统一错误与 HTTP 层封装。（MCP-01、MCP-02、UI-01）
  - `TestCatalogueProjectWire` 和 `TestPostgresControlPlaneHTTP` 覆盖初始契约校验与 `/api/v1/openapi.json`。全接口类型与业务覆盖仍按后续任务验收。
- [x] 1.6 接入 React/Vite 与 shadcn `dashboard-01`、Sidebar Blocks，保存来源、版本和许可。验证构建、登录、权限限定的空态和桌面/手机导航，之后随业务模块接真实页面。（UI-01）
  - 真实管理台验证登录、跨租户拒绝、未配置 Runtime 空态、桌面和 390px 手机导航。[模板来源](../../../frontend/NOTICE.md) · [测试报告](../../../reports/management-console.md)

## 2. 项目、同步和持久化

已取得分块增量、非 Git 多来源、逻辑工作区、租约、checkpoint、恢复和归档导出的本机 HTTP 证据。详见 `reports/workspace-storage.md`。

- [x] 2.1 实现 Project CRUD、归档/保留、ACL、来源关系、五种身份，以及 Web/REST 列出、撤销、CAS 重绑和 `project_get.data.identities`。以项目 ID 与审计验证目录移动、同 URL、同名/内容、撤权和跨租户判定。（PROJ-01、PROJ-02）
  - Chromium 实测项目身份核验、撤销及原工作区继续可读，REST 确认旧 manifest 不再匹配及跨租户拒绝。[项目归档保留、版本审批、撤销与回收](../../../reports/project-retention.md)已验。[项目级权限](../../../reports/project-access.md)经真实 PostgreSQL、两个独立浏览器登录、390 px 布局和隔离恢复验证。核对同租户无权、跨租户、只读、编辑、降级、撤回、CAS、重放和审计。 [控制台](../../../reports/management-console.md)
  - PostgreSQL、REST 与 MCP 核验平台发布 manifest、登记 suite 和已验证 Git 的 CAS、错误证明、同仓库多项目歧义、撤销重绑及跨租户隔离。[Connector 独立凭据](../../../reports/connector-identity.md)和[外部应用登记](../../../reports/application-identities.md)已验。[签章与独立套件证明](../../../reports/project-signatures.md)已验证同名项目区分、签发用途、撤权、篡改、过期与重放。 [身份证据](../../../reports/environments.md) · [向量](../../../reports/acceptance-vectors.md)
- [x] 2.2 实现受限 Git 来源探测、实例/alias ID 与多 remote/fork/upstream 解析，分离远端状态、授权项目匹配和同步。执行 32 个 Git 向量及空库、权限、断网、ref、重定向、LFS 和 submodule 负向用例。（REPO-01、REPO-02）
  - 匿名 HTTPS 探测以真实 Git/回环 TLS 验证空库、已存 ref、缺 ref、权限及连接状态。GitHub Cloud 别名用公开 API fixture 验证。[私有 HTTPS 凭据](../../../reports/repository-secrets.md)和[审批推送](../../../reports/repository-push.md)已在受控 TLS 端点验证。[SSH 别名与稳定 ID](../../../reports/repository-aliases.md)已用独立 HTTPS 身份夹具和浏览器核实，[32 个 Git 向量](../../../reports/acceptance-vectors.md)均有业务证据。受控 HTTPS 验证重定向拒绝、[Git LFS 指针和子模块拒绝](../../../reports/remote-fetch.md)、[父仓与分叉隔离](../../../reports/connector-transfers.md#git-007)。未以 SSH 地址解析代替实际 SSH 传输或外部私库实测。[探测结果](../../../reports/repository-sync.md)
- [x] 2.3 实现 Connector、授权根、忽略与秘密预览、上传会话、受控归档及 Git 缺失对象传输。测授权和大小限制、文件变动/断点续传、无 Connector 与同步字节。记录安装、目录授权和导入步骤。（SYNC-01、SYNC-02）
  - 0050 限定本机 Connector 实例、授权根和目录，跨会话固定环境与零重传、目录改名、撤权、复制凭据拒绝均有[独立业务证据](../../../reports/connector-identity.md)。[受控归档与断点续传](../../../reports/connector.md)、[大小限制、变动拒绝和缺失对象](../../../reports/connector-transfers.md)覆盖分块中断、保密预览、原始字节、[无 Connector 时拒绝不存在的暂存](../../../internal/httpapi/git_connector_integration_test.go)和两轮目录比较。
- [ ] 2.4 实现多来源版本与内容对象发布、Git index 与 dirty overlay、非 Git manifest 与删除墓碑。中断、已确认旧版本、哈希冲突、三方变化、binary/Unicode/链接与未推送对象往返验证。（SYNC-01、SYNC-02）
  - 本地 Connector 已验证授权目录预览、非 Git 对象断点续传、原版本零上传、删除墓碑和业务 Session 恢复。Git 支持本机脱敏采集及离线恢复 HEAD、index 和工作树。已通过 Connector 暂存与 MCP `project_import` 发布 Git 聚合来源，并验证 MCP plan、REST apply 和 MCP 重放。实测相邻提交将 2,098,896 字节的完整 pack 按缺失对象上传 612 字节，重复暂存上传 0 字节。`kvm2` 两台 Native Guest 从固定来源恢复 HEAD、index 和 dirty 文件，并实际验证分支引用隔离。[混合目录和 Git 来源](../../../reports/mixed-sync.md)验证重叠挂载与旧计划拒绝、两个来源的墓碑、同路径冲突、恢复双方工作区和跨租户隔离。[普通目录三方比较](../../../reports/connector-stale.md)在两条命令中均已验证只读计数、拒绝发布、跨期授权和保留原基线。文件合并另验二进制、权限与链接等 16 项。Git 暂存无充分来源证明时仍拒绝自动比较。工作区合并、Git 向量及受控传输分别有独立证据，未覆盖 E2B Git 实际物化或 Git LFS、子模块递归传输。[平台 Git 测试](../../../reports/git-connector-source.md) · [实机报告](../../../reports/native-runtime.md) · [使用文档](../../../docs/CONNECTOR_USAGE.md) · [同步报告](../../../reports/repository-sync.md)
- [x] 2.5 实现独立 Workspace、完整复制、版本读取/diff、checkpoint、CAS sync、restore 和 export。注入对象/事务失败，验证没有半版本，旧 checkpoint、generation、保留和独立副本真实可恢复。（WS-01、PROJ-01）
  - 节点本地业务存储验证了两写者、缺块、过期提交回滚、重启后的独立副本与导出字节完整性。[内部对象接口](../../../reports/object-storage.md)验证旧布局读取、条件回收、发布故障、两服务独立文件根和权限跨期。[单盘恢复](../../../reports/single-disk.md)对照原件、原数据重启与新数据库恢复后的清单和归档摘要。Guest 和跨节点验收见 3.7、3.12。[测试报告](../../../reports/workspace-storage.md)
- [x] 2.6 实现工作区写入租约、epoch 检查和不确定附件状态。用旧写者、并发重挂请求及受控恢复副本核验存储接收端，校验重复发布和无引用 GC。（WS-01、STORE-01）
  - 单机目录和私权限、隔离逻辑引用、检查点文件及 Git 校验、当前租约与物化状态查询已实测。[换绑](../../../reports/workspace-attachments.md)已验证停机、租约过期时禁止第二写者、恢复旧工作副本和独立检查点。已验证[单机物理卷](../../../reports/local-volumes.md)独占挂载、同机恢复和[项目无引用 GC](../../../reports/project-retention.md)。0047 的[并发重挂与 Host 接收检查](../../../reports/workspace-attachments.md#0047-单机竞争与旧写者复验)已验证同一单机数据根的旧纪元、首导入、两个 worker、写者未知时拒绝、重启和重复发布。[对象暂存与回收](../../../reports/object-storage.md)另验对象并发替换、重复回收、取消、短读与写失败。跨 Host 的物理 fencing 不在这些实测证明范围内。[工作区存储](../../../reports/workspace-storage.md)
- [x] 2.7 实现业务 Session 映射、列表、切换、解绑、关闭与旧工作区保留。测试连接重建、缺 external ref、多个候选、绑定冲突与并行 CAS，接通项目、会话和工作区页面状态。（SES-01、UI-01）
  - REST/MCP 及 Chromium 实测通过创建、继续旧 Workspace、冲突、显式重绑、解绑和关闭。检查原 Workspace 保留和跨租户拒绝。Guest 编排继续跟踪 3.12。 [测试报告](../../../reports/sessions.md)

## 3. Runtime、镜像、环境与会话就绪

3.2–3.9 的实现和契约验证先接通。涉及实际 Guest 的验收在 3.10 固定镜像构建和 5.2 获准的部署环境就绪后执行，证据补回对应任务。

- [x] 3.1 建立 RuntimeProvider、实例身份、能力及版本证据、真实 readiness 和资源对账；显式开发 Mock 独立。验证不支持能力、归属检查、超时后重查和未验证状态。（RUNTIME-01、INF-01）
  - [两端实际就绪和归属](../../../reports/acceptance.md#必做需求)、[原节点失联与回联](../../../reports/native-two-hosts.md)已验。[独立开发 MockProvider](../../../reports/devmock.md)通过六项竞态测试，显式演练了失回执后按创建键重查、归属和期限及未验证状态。生产注册拒绝该类型。
- [x] 3.2 接 E2B 固定 Embed 公开 API 与 envd，实现实际建 VM、精确 build、连接、执行/文件/PTY、预览与终止。验证令牌权限、实际 Guest 版本和 A/B build 移动别名回归；按实际部署资料记录探测与版本。（VM-01、RUNTIME-01）
  - 已接入持久化 Sandbox 创建、连接、重查、终止及 envd argv 执行。验收证据由 `TestPostgresRuntimeHTTP`、`TestE2BOwnershipProofAndProviderTransport` 和 `TestEnvdCompletionFrames` 覆盖 PostgreSQL、权限、断连、帧和输出确认。Provider HTTP 由锁定报文夹具模拟。
  - 真实 Embed 验证同一模板的两个固定 build、团队凭证、产品创建和 readiness、MCP argv、文件范围读取、REST CAS 写入以及终止回执。[0052 PTY、丢失回执与旧模板](../../../reports/e2b-terminal.md)已验。[同进程预览](../../../reports/guest-preview.md)已验。[0054 独立 API 和 worker 预览](../../../reports/e2b-preview-worker.md)已在真实 Embed、TLS 及 Compose 核验。[专属 A/B 移动别名实测](../../../reports/e2b-alias.md)补验入队后更换别名、重启服务重放 A、新建 B、Guest 标记错版禁止执行及回收。 [E2B 测试报告](../../../reports/e2b-runtime.md)
- [ ] 3.3 实现 E2B pause/resume、snapshot/fork、provider 保留和独立 admin 能力映射。用 E2B 实机验证暂停/恢复/终止与状态语义，证据覆盖租户访问管理边界。（VM-02、LIFE-01、RUNTIME-01）
  - `0018` 实机验证暂停保留、`HIBERNATED`、恢复后新 incarnation、tmpfs 状态和终止回执。真实 PostgreSQL 验证失回执后重领及旧 worker 拒绝。显式 snapshot/fork、文件休眠和 admin 能力映射待验。 [实机报告](../../../reports/e2b-runtime.md)
- [x] 3.4 实现 Native Host 注册/心跳/容量/维护/drain/placement、Jailer、限额、私有 API、raw 盘和启动清理。执行 KVM、Host/Guest 与资源隔离探测；失联触发 `UNKNOWN` 和对账。（INF-01、VM-01）
  - `kvm2` 上生产 Jailer 的专用 UID/GID、挂载命名空间、cgroup 限额、Guest 执行和 Host Agent 重启回收通过。`0036` 已实测注册、节点探测、调度禁用、维护与恢复。并发容量、回退、断联重联由 PostgreSQL 和两个 Host 协议夹具验证。[实机双节点](../../../reports/native-two-hosts.md)已验证断联保留、拒绝原盘重挂、同一检查点恢复独立副本和回联回收。0053 在双节点公开入口核对已验证构建、自动选址、固定计划拒绝、原回执重放、独立盘摘要和回联后的原节点归属。 [Host](../../../reports/native-hosts.md) [实机报告](../../../reports/native-runtime.md#jailer-专用-host-启动与恢复)
- [x] 3.5 实现 Native Guest Agent 与 Vsock 握手、命令作用域、进程/PTY/文件、指标、超时及进程树回收。真实 Guest 验证版本与字节、执行权限、限额、任务取消及传输重连。（VM-01、DEBUG-01）
  - [Guest 握手、执行 UID、Vsock 重连、限额与进程树超时](../../../reports/native-runtime.md)、[进程取消、采样和日志](../../../reports/guest-files.md)、[8 MiB 文件与授权](../../../reports/guest-transfers.md)、[PTY 丢回执重试及重连](../../../reports/native-pty.md)由真实 Guest 验证。帧短读和损坏由独立测试验证。
  - `0029` 在 `kvm2` 验证 Native Guest PTY、REST/MCP、字节游标、尺寸与重放。开发机真实 KVM 补验同租户隔离、关闭 worker 重启与后台子进程清理。真实 Chromium 经 `kvm2` 生产 Jailer 核验输入回执丢失、重连、移动尺寸和关闭。 [终端报告](../../../reports/native-pty.md)
- [x] 3.6 实现 Native resident pause、hibernate、快照/恢复/fork，验证驻留内存、退出、关联版本和磁盘一致性、重新认证以及不兼容拒绝。（VM-02）
  - [生产 Jailer 实测](../../../reports/native-power-jailer.md)确认暂停时 VMM PID 保持，RSS 为 72,294,400 字节，休眠后进程和 cgroup 退出，唤醒后读取原内存与工作盘，新身份不能复接旧回执。分别修改副本的格式和发行版均返回 `SNAPSHOT_INCOMPATIBLE`，创建键没有实例。控制面和 worker 分进程验收成功。
  - 主目录锁定 Firecracker/Jailer v1.16.2。本机和 `kvm2` 验证了同进程暂停恢复与 Vsock 重连。`0013` 的 Host Agent 实测验证源 VMM 退出、完整磁盘及内存读回、缺盘拒绝和新 Guest 身份。REST/MCP 及 worker 重领通过 PostgreSQL 回归。生产 Jailer 已实测[独立工作盘克隆](../../../reports/sandbox-fork.md)，带卷、会话等源仍限制。 [实机及回归报告](../../../reports/native-runtime.md)
- [ ] 3.7 实现 Volume/附件、扩容、脱离、备份与业务 checkpoint 物化，核对 MMIO 前置挂载和物理 fencing。对 E2B 验证卷完整数据面和独占，实测未启用卷时的物化恢复。（STORE-01、WS-01）
  - `0010` 在 Native 实机导入并导出 2,101,760 字节，摘要一致。`0018` 在真实 E2B 导入固定 checkpoint、执行 CAS 写入并验证归档导出。`0022` 实现从 Guest 读取普通文件并提交当前业务 checkpoint，实测 Native 跨 Sandbox 恢复及 E2B 暂停恢复后持久保存。已验证 [Native 和 E2B 停机换绑](../../../reports/workspace-attachments.md)，以及 [Native 受控克隆](../../../reports/sandbox-fork.md)。[Native 本地卷](../../../reports/local-volumes.md)实测独占 MMIO、扩容、整盘备份与独立恢复。E2B 原生卷及多节点 fencing 待验。 [Native](../../../reports/native-runtime.md) · [E2B](../../../reports/e2b-runtime.md) · [Guest checkpoint](../../../reports/guest-workspace-checkpoint.md)
- [ ] 3.8 实现 Runtime 网络和代理、DNS/双栈策略、授权预览和实例停止撤权。核验允许连接、过期令牌、越界重定向及管理面和元数据隔离。（NET-01、DEBUG-01）
  - `0039` 已验证独立来源、一次性票据、同步撤权、受限端口与路径。分进程 E2B 无可用流量凭证时拒绝，双栈出站策略仍待补齐。 [授权预览](../../../reports/guest-preview.md)
  - [PE-036 页面跳转](../../../reports/native-test-run.md#0060-跳转约束未通过)在 0060 基准未通过，锁定 Chromium 向第二个隔离回环端口发出 8 个请求。旧执行器不得用于不受信页面或未批准的跳转。
- [ ] 3.9 实现运行时间、idle、硬期限、绝对回收、休眠保留、自动恢复、提醒、续期与保留调度；验证折叠状态机与调度重启、重复投递、Host 掉线、保存失败和保留到期差异。（LIFE-01、VM-02）
  - `0025` 分离服务器硬期限 worker，验证并发去重、原发起 key 撤销、进程重领、无终止证据保留 UNKNOWN。`kvm2` 用生产 Jailer 核对独立计时器、VMM 回收及恢复盘中的真实 Guest 文件。`0031` 已验证独立定时删除、修改和取消、提醒去重、已休眠 E2B 的删除协议，Native 实际回收，以及 Chromium 的策略设置与回收结果。`0032` 实现累计时长、可信活动及空闲策略。已验证 PostgreSQL 升级、并发、租约、REST/MCP 和 Native Chromium 实机含正常关机。真实 Embed 验证预算放宽、清除及空闲休眠恢复。提前保存、自动恢复和断联时定时删除继续跟踪。 [运行与空闲报告](../../../reports/runtime-budget.md) [硬期限报告](../../../reports/hard-expiry.md) · [定时删除报告](../../../reports/scheduled-deletion.md)
  - 已验证停止、启动、重启与延长运行预算。覆盖跨角色授权、撤权期间回执、有效预留、末盘位、工作文件与冷启动后保留策略。 [启停报告](../../../reports/sandbox-power.md)
  - [0049 自动保存](../../../reports/automatic-checkpoint.md)覆盖 E2B 默认周期配置、两端到期前尝试、失权与空闲到期、旧检查点与恢复盘。独立保留期限和自动恢复仍待验。
- [x] 3.10 实现 E2B/Native 模板构建、固定镜像、探测发布、模板和目录查询。真实构建并核验安装/默认/验证组合、摘要、失败和退役状态，保存构建日志与许可。（TPL-01、ENV-01）
  - [模板构建与日志](../../../reports/image-builds.md)记录 Native 及 E2B Embed 的真实构建、探测、隔离发布、默认路径与共存版本、摘要、许可声明、历史实例和退役验证。故障处理包括实际默认路径检测失败及隔离测试。验证限于各配方列出的工具组合。
- [x] 3.11 实现 Profile revisions、ProjectEnvironmentBinding CAS、history、可重复 fingerprint、分析约束及确定性计划，复核 scope 路径/目标、旧计划与并行工具链激活。用授权代码与浏览器实际版本验证选择、过期和隔离。（ENV-02、ENV-03、ENV-04）
  - [会话与环境复验](../../../reports/environment-vectors.md)补验固定方案撤权、联合工具探测、依赖变更、默认绑定和终态重投。[非 Git 套件](../../../reports/native-suite-retention.md)实测仅上传一份 21 字节变更，保留三个绑定与四条历史后由新来宾读回，保存级别为 `saved_local`。[双任务实机](../../../reports/native-agent-git.md)核对版本、工作盘、分支、全局配置和日志。
  - REST/MCP 已验证多 Runtime 的历史候选排序、有效绑定优先、同级歧义、依赖变化、归档检查和私有 Workspace 隔离。显式锁定独立保存其来源，复验探测与 Workspace 代次。`kvm2` 验证同一 Native 根镜像内 Go 1.24 和 1.25 的独立激活、PTY 路径、并行测试和保存。[相同构建的节点选址与锁定计划](../../../reports/native-two-hosts.md)已验。[目标授权和到期复用](../../../reports/native-suite-retention.md#pe-019-已授权目标与环境复用)已通过。浏览器实际版本、构建和授权按[浏览器实机](../../../reports/native-playwright.md)与[环境验收](../../../reports/environment-vectors.md)分别核对。 [环境报告](../../../reports/environments.md) · [双 Go 实机](../../../reports/native-toolchains.md)
- [x] 3.12 串接 `session_open` 的三种恢复、增量同步、环境计划、Provider 创建和逐阶段 readiness。对已验证 Git/非 Git 项目执行新会话恢复和重复操作，核对 Workspace 哈希、Git index、上传统计和失败原因。（SES-02、SYNC-01、WS-01）
  - `0023` 将 `session_open` 连到真实 Sandbox。`kvm2` 的 Native 流程核对新会话恢复 Git 分支、index 和 dirty 工作树。固定 Embed 上通过 Chromium 验证从会话启动到 Guest 就绪、重访和检查点保存。[非 Git 目录双会话](../../../reports/connector-identity.md)实测首传、改名和增量分别为 6、0 和 3 字节。[受控 HTTPS 读取](../../../reports/remote-fetch.md)已验证固定远端 HEAD、授权变更、传输量和多源工作副本。[首次授权导入和真实 Native](../../../reports/remote-import.md)在单机 XFS 上核对五个会话各四项就绪。Git 传输按样本为 233、298 和 0 字节，断开上游、撤销连接后保留 HEAD、index 和 dirty 内容，客户端未重传源码块。 [会话报告](../../../reports/sessions.md) · [物化报告](../../../reports/native-runtime.md)

## 4. 任务调试、浏览器测试、MCP 和全路由 UI

- [x] 4.1 实现并行 AgentTask/AgentRun、固定计划、测试日志、diff、任务取消重试、三方合并和受控 commit/push。真实并行实例修改同路径，验证分支和存储独立、CAS、冲突、未授权远端写入拒绝。（TASK-01、SYNC-02）
  - 迁移 0015 新增私有 AgentTask/Run、每个尝试的 Workspace 与确认 checkpoint、固定环境计划、真实执行记录及再试。迁移 0016 通过共同项目基线和两个固定 checkpoint 计算文件冲突，按目标 generation 应用。迁移 0022 用真实 PostgreSQL/REST/MCP 验证任务取消时实际回收 Native 协议夹具的进程，并保存该进程产生的文件。Native 的普通 Guest 文件 writeback 已通过两 Sandbox 隔离与恢复验收。`0035` 已在两台 Guest 验证 Git index、commit、分支和未提交内容的跨会话恢复，离线 bundle 校验通过。[双 Guest 任务](../../../reports/native-agent-git.md)验证同一修订、同名路径、并行工具链、独立分支与保存差异。[工作区提交](../../../reports/workspace-commit.md)及[受控 TLS 审批推送](../../../reports/repository-push.md)另验授权、拒绝、分支与回执。未向真实第三方仓库发布。 [AgentTask](../../../reports/agent-tasks.md) · [合并](../../../reports/workspace-merge-knowledge.md) · [Guest checkpoint](../../../reports/guest-workspace-checkpoint.md)
- [ ] 4.2 接通终端、文件、日志、进程、预览与指标管理界面，集成 Guest Delve/debugpy 与授权 DAP。执行实际断点、单步、栈和变量，验证版本不匹配、时间和清理限制。（DEBUG-01、DEBUG-02、UI-01）
  - `0034` 在生产 Jailer 核验两语言的断点、栈、单步、变量、授权和按操作清理。适配器版本、断点未确认、过期失效、跨用户隔离有定向测试。既有进程 attach、日志、源码变化与实机超时回收待验。 [调试报告](../../../reports/native-debug.md)
- [x] 4.3 建版本知识库、来源可跳转、任务和依赖索引、检索范围、stale、重建和撤权清理。用两个独立 Project/Workspace 比较版本、秘密排除和撤销后查询，不引入必需外部模型。（KB-01）
  - 迁移 0017 支持固定项目版本和私有 checkpoint 的正文、文档、依赖、Go 符号及任务/测试状态，查询保留来源、行号、哈希与 stale。已验证两项目和私有工作副本隔离、正文和敏感路径排除、来源跳转、历史引用、项目撤权及删除、旧索引重建和移动布局。[知识验收](../../../reports/project-knowledge.md) · [使用文档](../../../docs/WORKSPACE_MERGE_AND_KNOWLEDGE_USAGE.md)
- [ ] 4.4 实现 TestTarget 和 suite/assets 创建、归档/修改、TestPlan revision 及目标授权。验证 `empty` 起步经 workspace checkpoint 派生 suite、`target_only` 从新会话恢复，同 URL 隔离以及目标和凭证复核。（E2E-01）
- [x] 4.5 实现矩阵 preview、有效期、include/exclude、确定性 cell/component plan、必测集合、并发和预算。验证超限、过期、重复提交和能力不匹配，确认分配资源前已做检查。（E2E-02）
  - `0009` 验证非 Git 测试资产、版本权限和矩阵展开。`0014` 接通 Native 单 Guest 执行预检，检查实际镜像、回环目标、预计资源和版本失效。`0040` 提供租户限额、有效期、固定组合及组件摘要复查、覆盖集合与重试预算。已验证以旧库升级、在途保护、重复提交、矩阵与资源超限、失效目标、无支持能力时阻止分配和权限撤回。 [预算预检](../../../reports/matrix-preflight.md) · [矩阵测试](../../../reports/test-matrix.md) · [产品实测](../../../reports/native-test-run.md)
  - [浏览器环境诊断](../../../reports/browser-environment-vectors.md)已验证相同 URL 不合并项目、无 Safari 端点时阻止运行、版本失配要求重新探测，以及必测单元部分失败时保留未尝试状态。
- [ ] 4.6 实现真实 Linux Playwright Chromium、Firefox、WebKit 镜像和同镜像/多镜像 DAG。运行应用/runner/依赖的受控就绪与清理，验证独立 attempt + component + port 路由、并发取消、测试数据、账号和产物路径。（E2E-03、E2E-04）
  - 固定版本的 Chromium 151.0.7922.34、Playwright Firefox 153.0 和 WebKit 26.5 在 `kvm2` 通过同镜像和多镜像产品 TestRun。多镜像验证两构建、三 Guest 数据链、依赖超时、取消，以及两个 Chromium cell 的执行重叠和独立清理。并发取消、测试账户和生产 Jailer 多 Guest 继续验收。 [同镜像](../../../reports/native-test-run.md) · [多镜像](../../../reports/native-dag.md)
- [ ] 4.7 实现 Generic WebDriver/Selenium、受控 Provider 页面/REST、认证引用与探测。验证会话实际 capabilities、协议不兼容、截图/日志、取消/quit/失联回收，保存真实 Safari/macOS 和 Windows 的端点验收或阻塞说明。（E2E-04）
  - `0021` 通过真实 Firefox 162.0 与 geckodriver 0.37.1 验证能力、页面点击、截图字节和退出回执。取消、能力不符及访问边界有协议夹具证据。真实 macOS/Safari、Windows 与通用 Grid 需要获准的端点。 [测试报告](../../../reports/webdriver.md)
- [ ] 4.8 实现 attempt、shard、结果/coverage/flaky、自动 retry_policy、Web/REST 由原 run 派生预检、run 取消与受控产物浏览。在 REST/授权 run resource 验证覆盖齐但有断言失败、阻塞、重试、缺 shard、过期下载和越权，保持工具响应字段兼容。（E2E-05）
  - `0014` 接通 attempt、截图、环境证据、取消和租约耗尽。`0019` 的失败复跑固定原输入，`0027` 的自动尝试验证先确认回收再分配新副本，并保留原失败和 flaky。`kvm2` 上验证框架重试使用新浏览器上下文、断言失败有完整覆盖及缺分片时覆盖不完整，REST 与获授权 MCP 运行资源读回一致。[三引擎诊断、受限时间线及撤权](../../../reports/browser-capture.md)和[完整分片汇总](../../../reports/native-dag.md#分片报告实测)已验，原生 blob、固定失败复跑实机待验。 [TestRun 测试](../../../reports/native-test-run.md) · [分片实测](../../../reports/native-dag.md#并发分片与框架重试)
- [x] 4.9 接通官方 MCP SDK 双传输与两个协议 profile、resources/templates/prompts、认证与审计。使用真实 client 核验现代 discover、legacy initialize、版本拒绝和 stdio 协议、重连到同业务会话。（MCP-01）
  - SDK v1.9.1、双传输和两个 profile 已核验。已验证资源模板、全部 10 个 Prompt 的发现、租户隔离、撤权、现代 HTTP 断连取消和业务 Session 重连。已验证现代 HTTP、现代及旧版 stdio 的订阅、取消、权限降级与撤销，旧版无状态 HTTP 不声明订阅。同 URI 多租户隔离及 HTTP 断连释放全部 16 个订阅位经竞态检测和真实客户端验证。 [测试报告](../../../reports/mcp.md)
- [x] 4.10 将 132 个工具及错误/权限/操作挂接真实服务，保留原 95 个及原 49 个。逐项验证 schema 和成功/拒绝/不支持，运行 Git、环境、无 Git E2E、Connector 缺失及 `test_run_get` → 锁定输入/`include_only` → preview/start 失败环境复用流程。（MCP-02）
  - 接线覆盖项目、会话、工作区、运行时、环境、测试预检及 Git 同步。`TestRegisteredToolCoverage` 核对 132/132 个处理器已注册，包含[受审批保护的仓库推送](../../../reports/repository-push.md)。已接 5 个卷工具、模板构建和项目删除。已实测两个工作副本附件调用与 Native 克隆。`0041` 两项传输工具已实测 Native、新版 E2B 与旧模板拒绝。[传输报告](../../../reports/guest-transfers.md) · 4 项调试工具、8 项目录、文件、进程、采样、日志工具、4 项启停与续期、5 项网络与端口工具和本地工作副本提交已合入。[目录工具](../../../reports/guest-files.md) · [工作副本提交](../../../reports/workspace-commit.md) 其余按授权和 Provider 能力启用。原 132 个 schema 保留，[逐项验收](../../../reports/mcp-acceptance.md)记录 1,056 次拒绝、272 条业务事件，103 项收到过 ok，另外 29 项收到 accepted 并独立核对后续断言。无 Git 的真实矩阵覆盖已锁定的失败单元复用。 [集成测试](../../../internal/httpapi/mcp_integration_test.go) · [工作区工具](../../../reports/workspace-tools.md)
- [ ] 4.11 完成 `docs/UI_DESIGN.md` 的全路由，包括项目、会话、工作区、任务、知识、Host、Sandbox、模板、快照/卷、网络、生命周期、操作、MCP 与管理。用对授权测试主体的定向 UI E2E 核对实际请求、状态和副作用。（UI-01）
  - 新增 Host 调度与 Native 调试控制台，定向 Chromium 实机通过。生命周期总览接入实际策略、提醒与回收操作。Chromium 验证了查看、修改、取消、到期和 390 px 布局。[沙箱生命周期](../../../reports/scheduled-deletion.md)
- [ ] 4.12 完成环境目录多值属性、绑定与历史、Provider、TestTarget/TestPlan、矩阵与结果页面。用实际操作验证配置保存、换会话找回、预览超限、取消、失败复跑、过期/阻塞与手机布局和主题。（UI-02）
  - Chromium 在 390 px 下创建独立应用、运行器和依赖配置，从 PostgreSQL 读回拓扑并检查真实受阻预检。已配置 Native 的执行证据由独立硬件用例覆盖。 [控制台](../../../reports/management-console.md) · [多镜像](../../../reports/native-dag.md)

## 5. 私有部署与交付验收

- [x] 5.1 完成交付 Compose、受控 TLS/反代、初始化账户、持久目录、环境探测、迁移、监控和健康检查。实际在隔离环境启动、登录、重启并验证持久数据和管理网隔离。（OPS-01）
  - 隔离 Compose 已实测受信 HTTPS、管理网回环、租户隔离、健康检查、重启续办和 9 项 Chromium 用例。`/metrics` 对照数据库中的待处理和完成操作验证，并核对未经认证和跨租户访问。 [部署报告](../../../reports/deployment.md)
  - [单盘预检、登记与启动](../../../reports/single-disk.md)已核对本机数据库、对象、原始卷、错误目录、低空间和 inode、卸载保留、隔离恢复与校验。磁盘策略保存在部署层，旧模式保留。
  - [同机 E2B 实测](../../../reports/e2b-single-node.md)在一台 KVM 测试来宾的同一根盘核对 25 条路径、源库和恢复库、两个真实沙箱、授权复核、重启与清理。首装官方制品和控制面部署分别有独立证据。
- [ ] 5.2 完成固定 E2B 官方安装/探测、Native systemd/Guest 构建/网络脚本、Connector 和环境/浏览器构建。验证版本和安装幂等，从 `kvm2` 隔离 Native 验收开始，在满足前置的独立环境执行完整 E2B 及浏览器实测。（OPS-01、RUNTIME-01）
  - [原版服务安装与重启](../../../reports/native-systemd.md)已在批准的独立 Rocky 10.3 上实测 SELinux Enforcing、二次安装、UID 检查、真实 Guest 与卸载。[官方 Embed](../../../reports/e2b-runtime.md)、[单机离线重启](../../../reports/e2b-single-node.md)、[Connector](../../../reports/connector-transfers.md)和[三引擎](../../../reports/native-playwright.md)有各自证据。当前 Native 使用无 NIC 和受限 Vsock 路径，通用网络脚本及同机完整重复安装证据仍需补齐。
- [ ] 5.3 完成升级、卸载、孤儿清理、备份和恢复脚本与运维手册。演练 v2 升级/回退并核对 PostgreSQL、manifest/字节、测试产物、权限与 RPO，分别记录真实旧实例/客户端和合成迁移证据。确认正常卸载保留业务数据。（OPS-01、PROJ-01、WS-01）
  - [本机受限恢复](../../../reports/business-recovery.md)核对原始对象、Git、测试产物、相同快照逐检查点清单、备份后撤权和旧任务隔离。状态目录和数据库卷缺失拒绝已测。v2、存储故障域切换和 Native 实盘不能以本地控制面备份代替。
  - 隔离 Compose 已验证卸载重装、重启续办、HTTPS、锁定版 Chromium 和损坏归档拒绝。`0023` 到 `0024` 备份升级及回退核验通过。`0026` 备份在独立 Rocky 10.3 节点恢复，复核权限、迁移与确切文件字节。`0035` 隔离部署记录可信 TLS、13 项 Chromium 通过和 8 项条件跳过。已验证旧库补装 `0034` 及二次迁移，保留已有租户和 `0035` 摘要。真实 v2 仍需要旧基线。 [部署报告](../../../reports/deployment.md) · [Rocky 跨节点](../../../reports/rocky-cross-node.md)
  - [0060 旧版原地升级与新目录恢复](../../../reports/deployment.md#0060-独立源码复验)复验五行有标签卷与四行无标签卷、旧版回退、原始字节和拒绝重新初始化。两个基线都是隔离的 v3 测试装置。
- [ ] 5.4 执行授权的全量项目验收，包括真实 Web/MCP/REST 的 Git 断线恢复、无 Git Linux 三引擎两个矩阵策略、绑定复用/失效、双 Provider 状态与硬期限、持久数据和远端浏览器。验收报告追踪 48 个项目环境向量、Git 向量与 `docs/ACCEPTANCE.md` A–K 的实际证据。（全部 Must）
- [ ] 5.5 独立 Code Review 核对协议兼容、数据库迁移和 CAS、租户边界、Guest 执行和资源所有权、镜像计划及矩阵结果。补跑修复影响范围，保存可定位的审查结果、故障证据、资源清理和恢复点。（全部 Must）
  - 已记录[单机部署审查](../../../reports/single-disk.md#单机部署的独立代码审查)，覆盖重启、备份前后卷身份与拒绝重建、路径和镜像校验、本机受限桥接。[同机专项](../../../reports/e2b-single-node.md)复现并修正应用容器同时重建期间的桥接拒绝，收尾复核未发现遗留测试沙箱。完整产品各域的交叉审查与复验仍按本项跟踪。
  - [单盘与构建交叉复核](../../../reports/deployment.md#测试清理与解压权限)记录跨版本缓存冲突、文件和执行位核验、匿名测试卷的定位与回收。此项仍等待其余产品域完成。
- [x] 5.6 提供可复核的使用与运维文档、环境与版本报告、OpenAPI 和 schema、源码/许可证及脱敏交付 ZIP。按 36 个需求 ID 核对实现、命令、版本、结果、日志/截图或剩余验证。包内敏感与临时产物清单通过检查。（全部 Must）
  - [0060 基准的交付资料](../../../reports/acceptance.md#源码与校验清单)覆盖 36 个 ID、32 个 Git 和 48 个环境向量。独立源码包含版本锁、第三方许可、验收证据、部署与恢复手册、245 个 OpenAPI 操作和原始 132 个 MCP 工具。已核对内部清单、权限、凭据特征和临时文件排除。资料齐备与 5.4、5.5 的产品验证分开判定，PE-036 保留未通过记录。
