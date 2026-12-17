# MCP 控制面测试报告

[逐工具验收](mcp-acceptance.md)提供传输和版本矩阵、受理与最终操作的区别、真实 Guest 场景以及[逐项可核对的脱敏事件](mcp-events.json)。详见[工具表](mcp-matrix.md)。0049 复验 39 个测试，1,301 条 PostgreSQL 事件逐条比对一致。

0047 组合版在隔离 PostgreSQL 下执行 `TestRegisteredToolCoverage`，结果为 `registered=132 catalogue=132 unregistered=0 []`。新增 [repository_push](repository-push.md) 依赖管理员身份、仓库和用途匹配的[凭据引用](repository-secrets.md)与单次审批。发现工具不代表已获写入授权。受控 Git 端点验证实际分支更新、重放和失回执后的只读复核。全量工具跨角色、跨协议逐项业务验收仍在进行。

0045 组合版的 `TestRegisteredToolCoverage` 统计已注册 131/132 个工具。双协议 HTTP、stdio、权限及共享操作的 PostgreSQL 竞态测试通过。未接运行时的管理员发现 82 个工具，受限查看者发现 43 个，测试 E2B 管理员发现 96 个。

在卷、构建与项目删除合入之前，`TestPostgresMCPTransports`、`TestPostgresMCPAuthorization` 及 `TestPostgresMCPSharedOperations` 在 PostgreSQL 竞态检测下通过。未接运行时的管理员发现 80 个工具，受限 viewer 发现 43 个。配置 E2B、未配置工作副本辅助程序且未启动单独预览监听器的管理员发现 94 个。工具可用性由角色和实际运行时共同决定。[启停与续期](sandbox-power.md) · [私有预览](guest-preview.md)

0041 新增 `sandbox_upload_file` 和 `sandbox_download_file`。 [传输验收](guest-transfers.md)分别记录 Native 真实 8 MiB、E2B 新版模板 1.25 MiB 和 E2B 旧模板拒绝。另有 [工作区换绑](workspace-attachments.md)和 [Native 工作盘克隆](sandbox-fork.md)三个工具。这些测试仅覆盖相应用例。

0042–0045 新增[持久卷五个工具](local-volumes.md)、[项目删除](project-retention.md)和[构建及查询](image-builds.md)。该历史基线只有 `repository_push` 尚未注册。未配置存储节点或固定配方时，按实际能力隐藏相关变更入口。完整工具逐项业务验收继续跟踪。

## 早期控制面验证

测试日期为 2026-12-10。使用 Go 1.26.8、官方 MCP Go SDK v1.9.1 和版本锁中的 PostgreSQL 17.12 容器。[版本锁](../versions.lock.json)

| 验收 | 结果与证据 |
| --- | --- |
| 协议与传输 | `TestPostgresMCPTransports` 的四个组合通过。HTTP 和真实 `runisle mcp-stdio` 子进程分别验证 `2026-07-28` 的 discover 与 `2025-11-25` 的 initialize/initialized 顺序、协商版本与能力。 |
| 跨入口幂等 | 同一项目创建经四个 MCP 组合和 REST 重放，返回同一项目 ID。PostgreSQL 仅有一个项目。参数变化返回 `IDEMPOTENCY_CONFLICT`。 |
| Wire 与发现 | 测试将客户端收到的工具描述、annotations、输入和输出 schema 与原始合同逐项比较。配置 E2B 的管理员发现 17 个工具，未配置 E2B 的管理员发现 15 个，测试中的 viewer 发现 11 个。 |
| 认证与隔离 | `TestPostgresMCPAuthorization` 核验无凭据返回 401、未经允许的 Origin 返回 403、过旧协议 HTTP header 返回 400。跨租户工具、资源和 Prompt 访问被拒，审计记录保存在请求租户。撤销凭据后，同一客户端连接无法继续使用 HTTP 或 stdio 查询。 |
| 工作区与项目来源 | REST 保存检查点后，MCP 返回同一检查点 ID 和 `saved_local`。 `TestPostgresMCPRevisionSourceLimit` 通过真实 REST 发布 64 个来源，拒绝第 65 个，使用拒绝前的版本更新现有来源，并从 MCP 读到完整固定清单。 |
| 现代请求取消 | `TestPostgresMCPModernRequestCancellation` 在数据库中锁住项目行，等待实际 MCP 请求进入锁等待。取消 HTTP 请求后，数据库查询退出，归档没有入队。解除行锁后，同 key 请求可成功入队。 |
| 项目归档、Sandbox 与执行 | `TestPostgresMCPSharedOperations` 验证归档取消后项目仍为 active、Sandbox operation 范围校验、创建受理与 Guest 就绪分开、执行版本校验、禁止通过其他 Sandbox ID 访问执行、未派发执行取消、退出码与输出上限。测试使用真实 PostgreSQL 与 E2B API/envd 协议夹具，夹具收到一次创建、一次执行和一次终止。 |

运行 `bash scripts/test-control-plane.sh` 完成两次数据库迁移、合同、Runtime、控制面、存储及以上 MCP 测试，脚本末尾执行 `go vet ./...`。最终执行退出码为 0。补充运行中，编译后的 `runisle serve` 通过 `/readyz`、实际 `/mcp` 路由、legacy stateless 握手和未认证请求探测。MCP 与 REST Runtime 集成用例在共用的临时数据库中连续三轮通过。

上述首批测试涵盖 17 个工具。后续加入业务 Session、Native 文件和驻留操作及 18 个环境工具。现有 E2B 配置下，管理员协议测试枚举并校验 41 个工具、环境及其他共 11 个资源模板和 1 个 Prompt。其他目录条目、订阅通知、完整资源和 Prompt 集及私有 E2B 实机验证继续在 OpenSpec 跟踪。[业务 Session 报告](sessions.md) · [环境报告](environments.md) · [任务清单](../openspec/changes/build-microvm-studio-v3/tasks.md)

2026-12-11，临时 PostgreSQL 上复跑 `TestPostgresMCPTransports` 和 `TestPostgresMCPAuthorization`，退出 `0`。未配置 Runtime 的管理员通过两个版本和两种传输枚举 71 个工具，协议测试逐项与原合同校验。`prompts/list` 返回规范规定的 10 个模板，项目流程参数绑定到主体可见项目。另一租户的 Workspace Prompt 及资源读取仍拒绝。132 项原始合同 SHA-256 保持 `bfa5ad2c970aa53d7a0eb082a8dc711b2130bd08d5d76c512a298b8ef536ac52`。 [E2B 实机协议测试](e2b-runtime.md) · [原始工具合同](../contracts/mcp-tools.json)

旧版 `sandbox_exec`、`sandbox_kill`、`sandbox_destroy` 与 `sandbox_health_check` 已连接控制面。真实 PostgreSQL、官方 MCP 客户端和 E2B 协议夹具验证，旧版执行、现代执行和 REST 重放返回同一执行与操作 ID。Guest 退出后旧版读取同一退出码和输出。Kill、Destroy 在 REST 和 MCP 间重放各只派发一次。普通成员的自填批准值无法取得终止权限，要求执行时传入 stdin 或随终止保存工作区时返回当前不支持。健康工具返回已保存的 Guest 观测，并核查当前运行状态及期限。更新后的 `TestPostgresMCPTransports`、`TestPostgresMCPAuthorization` 和 `TestPostgresMCPSharedOperations` 共耗时 6.107 秒，退出 `0`。覆盖的测试账号分别枚举 73、40、83 个工具。 [复验入口](../scripts/test-control-plane.sh)

`sandbox_events_list` 与 REST 沙箱事件返回同一分页数据，已验证终止观测、游标、沙箱间隔离和非授权角色拒绝。合入 `0024` 后，双协议双传输均验证无 Runtime 管理员可发现 77 个已接工具。新增 `workspace_prepare`、`workspace_restore` 和 `workspace_export`，实测跨传输幂等、恢复文件与 Git 产物。 [集成测试](../internal/httpapi/mcp_integration_test.go) · [工作区工具](workspace-tools.md)

## 运行时代码对公开示例的校验

2026-12-12 在主目录运行 `go test -count=1 -run '^TestPublishedMCPFlows$' -v ./contracts`，68 项示例断言通过。测试直接从两个公开流程读取 JSON，并调用 MCP 和 REST 使用的同一 Go 注册表。38 个有效输入被接受，17 个无效输入被拒绝，13 个输出依其期望结果通过或被拒。涵盖缺少路径来源、两个环境选择器、自报身份核验、未固定构建、真实 Safari 的协议约束，以及客户端提交成功结果。服务端业务效果与权限另由 PostgreSQL 和协议客户端用例验证。 [可执行回归](../contracts/flows_test.go) · [会话输入](../examples/mcp-session-flow.json) · [环境与矩阵输入输出](../examples/mcp-environment-e2e-flow.json)

## 资源订阅与撤权验证

2026-12-12，官方 MCP Go SDK v1.9.1。使用真实 PostgreSQL、Streamable HTTP 端点和 `runisle mcp-stdio` 子进程验证。首次运行 `TestPostgresMCPResourceSubscriptions` 的 9 个子项全部通过，耗时 27.66 秒，启用 Go 竞态检测。[测试源码](../internal/httpapi/mcp_subscriptions_integration_test.go)

| 协议 | HTTP | stdio |
| --- | --- | --- |
| `2026-07-28` | `subscriptions/listen` 以同一 POST 的 SSE 发送确认及变化通知 | 同一方法，以协议消息传递确认和通知 |
| `2025-11-25` | 保持旧版无状态模式，能力中不声明订阅。GET 返回 405，订阅返回 method not found | `resources/subscribe` 与 `resources/unsubscribe`。旧版客户端请求 `2025-06-18` 后协商到 `2025-11-25` 也取得通知 |

测试先由 REST 保存项目，再用 MCP 验证通知 URI 与订阅 ID，读回最新项目内容。通知不传入新项目名或凭据。资源无变化、取消订阅、权限不足、密钥撤销和角色降级后不发送更新。现代订阅失去访问权后结束，旧版 stdio 停止监听，后续读取须重新鉴权。二进制导出与单个测试产物仅在请求读取时传输。多次操作若在同一采样间隔发生，只能观察到采样时的最终资源变化。

2026-12-12，合入目录、进程、访问管理与工作副本提交后，以 `-race -p 1 -count=1` 执行访问管理、双协议传输与授权、现代取消、共享操作、资源订阅、快照、业务会话、工作副本提交等 9 个 PostgreSQL 用例，均通过，共 74.047 秒。订阅 11 个子项共 29.67 秒，补测两个租户拥有相同 URI 的独立项目，另一租户的更新不会产生通知。单个用户的 16 个订阅位已满时拒绝额外订阅，HTTP 断开后可再次占满全部 16 个订阅位，未遗留计数。已验证真实资源变化、无变化静默和权限下降。
