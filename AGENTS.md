# AGENTS.md — MicroVM Studio 工程合同 v3

## 任务与规则优先级

本仓库用于交付真实可部署的 Firecracker AI Sandbox 平台。读取 `MASTER_PROMPT.md`、PRD、架构及相关接口契约后开始实现。用户当前明确指令优先；本文件不能被解释为授权外部发布、推送或删除用户数据。合理、可逆的本地工程决策可自行完成。

需求冲突应说明并消除，不能偷偷删除需求、降低验收标准或用新版本文档掩盖未完成实现。不要把文档、骨架、Mock 页面或工具清单当作产品完成。

## 模块边界

- `frontend`：React 管理台；只访问受控 API，不访问 Host 命令和 Firecracker socket。
- `control-plane`：身份、授权、资源编排、项目、会话、任务、调度、审计；REST/MCP 共用应用服务。
- `project-service`：Project/Repository 身份映射和权限；代码字节存于存储层。
- `workspace-service`：工作副本、版本、checkpoint、租约、增量同步、merge/export。
- `local-connector`：运行在用户已授权的本地目录；采集仓库描述和上传缺少的字节。远程服务不可越过该边界。
- `runtime-provider`：默认 E2BProvider 通过公开 API/envd 管运行资源，NativeFirecrackerProvider 独立实现原生路径；每个资源只能有一个管理者。
- `host-agent`：Native 后端受控特权执行器；不改 E2B 管理的 VM/盘/网络。
- `environment-service`：多属性镜像目录、profile revisions、项目任务绑定、历史和确定性选择；AI 不授予权限。
- `test-service`：非 Git 测试项目、target、TestPlan/matrix、隔离 cell/attempt、BrowserProvider 与产物。
- `guest-agent`：Guest 内执行、PTY、文件、指标和调试适配器；不拥有 Host 权限。
- `mcp-server`：实现真实协议和工具；必须走统一授权/业务层。
- `knowledge-service`：仅处理授权的项目版本；结果有来源、revision、过期状态。

## 持久化与 Git 不变量

1. `Project`、`Repository`、`Session`、`AgentTask`、`Workspace`、`Sandbox` 使用独立 ID 和生命周期。
2. 一个项目可含多个仓库；同一仓库可属于多个有权限的项目；Git URL 不能设为全局唯一 project_id。
3. 仓库识别在授权租户/项目范围内进行；同 URL 不授予访问权限，不能泄漏其他用户是否已导入。
4. 显式 Project 与旧 Session 绑定冲突先返回 BINDING_CONFLICT；独立授权的绑定更新使用 expected_version，保留旧工作区，不在 session_open 静默改挂。
5. 远端地址、provider repo ID、branch、commit、worktree、dirty state、文件 manifest 分开存储。
6. `origin`、`upstream` 和 push URL 的含义可不同；SSH/HTTPS、端口、路径大小写等按 provider 规则处理。
7. Git remote 探测失败不能直接判断仓库不存在；区分私有权限、空库、未匹配 ref、超时、DNS、离线等。
8. 未提交、已暂存、未跟踪修改及删除必须纳入可恢复 checkpoint；ignored/密钥默认排除，必要文件由明确规则加入。
9. Git fetch 只更新来源镜像/指定refs；不得隐式覆盖活跃 Workspace 或自动 reset --hard。
10. 平台保存、Git commit、merge 到目标分支、远端 push 是四个不同动作。默认自动保存不自动 push/merge。
11. 每个并行 AgentTask 使用独立可写 Workspace；原生 ext4 不允许多 Guest 同时写同一块盘。
12. 共享 Git worktree 的对象库/refs 不构成租户隔离；不可信 Guest 不挂载可写的公共 `.git`/bare mirror。
13. WorkspaceStorageBackend 对项目 checkpoint 负责；Native 使用 raw/ext4，E2B 使用受支持的 materialization 或经过验证的 Volume。reflink/LVM/Ceph 等需能力探测，不假装 COW 或热挂盘。
14. 项目/Workspace 持久化保留不受 Sandbox TTL 默认影响；后台清理必须识别资源类型、引用和保留策略。
15. “已保存”表示字节和元数据均达到配置的持久化等级；不能在队列入队时返回保存成功。
16. 节点本地持久化不等于跨节点容灾。声明 RPO、replication status、last_durable_checkpoint_at。
17. 写租约和 fencing epoch 只能在接收端校验并阻止旧写者时提供保障；共享块盘失联须存储/节点 fencing，不能仅更新数据库锁。
18. 同步必须有 base revision、删除墓碑、冲突检测、内容校验和原子 manifest 提交；中断不能发布半个版本。

## 虚拟化与执行不变量

以下直接管理 VMM/Vsock 的规则属于 Native 后端；E2B 后端遵守自己的 API/envd 与版本锁，通过 Adapter 映射。E2B pause 对应保存后停止计算的 HIBERNATED，不伪装 resident PAUSED；pause 成功不能替代 durable checkpoint 证据。

- 验证部署版本和设备传输的能力；不能把 Firecracker main 分支等同稳定版本。
- Freeze/Pause 保留 VMM 内存；只有保存 VM state + memory + 一致磁盘并退出进程的 Hibernate 才释放对应运行内存。
- VM Snapshot 不自动包含磁盘；Workspace checkpoint 不自动包含进程内存。界面和接口明确类型。
- MMIO 基线在启动前准备盘；热插拔仅在受测版本/设备/Guest 能力全部满足时开放。
- raw/ext4 与 qcow2、Host OverlayFS 不是可以随意互换的 Firecracker drive backend。
- Vsock 的 Host UDS 与 Firecracker API UDS 分开；遵循 CONNECT 握手，不把 Vsock 当普通 HTTP socket。
- Host cgroup 的 pids 限制 VMM 线程；Guest 进程数需 Guest 侧 cgroup/rlimit。Host 内存预算包含 Guest 内存和 VMM 开销。
- API accepted、进程启动、Guest boot、Guest Agent ready、Workspace ready 分开记录。
- 不可信命令只在 Guest 执行。默认 executable+argv；显式 Shell 模式也只能在 Guest、受同等限制。
- 进程组不足以防止 daemonize 逃离；执行使用 Guest cgroup/任务作用域清理，限制输出、时间、并发和文件访问。
- 子进程必须 Wait/reap；本地资源清理可重试，不只依赖 PID（包含启动时间/实例归属验证）。

## MCP 与身份

- 实现 stdio 和 Streamable HTTP；stdio stdout 仅协议，日志写 stderr。
- 锁定 SDK、协议版本和兼容矩阵。2026-07-28 的 discover/请求元数据与 2025-11-25 的 initialize 生命周期不得混用。
- 协议 session ID、业务 Session ID、客户端会话标识分别处理；不能假设客户端会传 ChatGPT conversation ID。
- 身份来自服务端认证；client namespace + 用户/租户 + external session reference 只用于限定范围的业务映射。
- 旧 roots 能力只作为可选目录提示，不是读文件授权，新协议不依赖它。
- tools 的描述和 annotations 不是权限控制。破坏性操作使用现有授权策略或可审阅的操作凭证，不能信任 Agent 自填 confirmed=true。
- tools/resources/prompts 同样鉴权与租户过滤；只枚举允许发现的资源。
- 长操作返回 operation_id；可查询/取消/恢复，不以工具调用成功冒充资源 ready。
- 每个新增工具具有 input/output schema、错误分类、权限、幂等和验收证据。

## 工程规范

Go：gofmt、类型化错误、context、deadline、结构化日志、重要状态机/并发测试；禁止吞错。
TypeScript：strict、类型化 API Client、表单验证、可访问控件和无模拟兜底。
PostgreSQL：版本迁移、租户约束、optimistic version/CAS、任务租约、索引、outbox。
安全：最小权限、Host/Guest 双层资源限制、密钥不进入普通日志/代码归档/知识索引；下载、导入和 Git worker 在受限环境执行。
UI：中文优先、中英可切；loading/empty/error/unknown/stale；状态和保存状态分开；实际数据注明采集时间。
文档：同步更新 PRD、架构、API/MCP/Schema、操作手册；保留模板开源许可证。

## 完成定义

每个必做需求必须有真实实现、授权/隔离、成功/失败路径、对应 UI/API/MCP、构建及测试证据。无 KVM 只能记录 `environment-blocked`，仍继续所有可做实现；不能把必做项改成 Roadmap 后声称全量完成。

升级遵循用户授权；自动保存不隐含远端 push、发布或删除持久化项目授权。完成后提供完整源码、部署文件、测试证据和交付 ZIP。

## v3 多环境、历史与非 Git 不变量

1. Project 不强制有 repository；project_kind 与身份线索分开。URL/名称/hash 相似不能跨权限合并项目。
2. 一项目多 profile、task/scope/role/target 绑定；不得把单个 projects.image_id 或 last_used_image 当唯一真相。
3. profile 和 TestPlan 修改产生不可变 revision；绑定有 CAS；运行计划固定 digest/build、依赖与目标版本。
4. 已安装、默认激活、已验证组合分开；多值能力属性不是自由文本可信断言。执行时验证实际工具/浏览器版本。
5. 历史由服务端根据 operation/run/探测记录追加；成功一次不自动变默认。临时 override 不污染持久配置。
6. 新会话从服务端恢复配置，凭证仅 secret refs；environment fingerprint 变化需复核，不能为省配置而运行失效产物。
7. task_kind/role/scope 按 DOMAIN_CONTRACTS；多镜像服务角色使用受控 DAG/隔离网络，不能把跨 VM localhost 当同一地址。
8. E2E matrix preview 在执行前固定覆盖集与 per-cell plans；limits/parallelism_limit/预算/幂等由服务端强制。
9. Playwright WebKit 不标真实 Safari，设备模拟不标真机；remote BrowserProvider 单独授权，不伪造 OS 支持。
10. 每 cell/attempt 独立 workspace/browser profile/登录态/测试数据，原始失败与重试均保留；必测 blocked/skipped 不可成为 all passed。
11. 产物含 tenant/project/run/cell/attempt、hash 与 retention；HTML/trace 以不可信内容隔离预览，权限不因分享链接扩大。
12. E2B 公开 API、admin API 和内部 orchestrator 分开；任何不支持能力必须显式报告，不绕过控制面抢改内部资源。
