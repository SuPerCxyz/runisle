# Native Host 注册与放置验证

0049 已通过[双节点真实隔离与回联](native-two-hosts.md)。以下为 0036 的历史验收。

2026-12-12，包含 `0034`、`0035`、`0036` 的隔离副本。使用 Go 1.26、PostgreSQL 17.12 和现有前端依赖锁。

| 路径 | 结果 | 覆盖 |
| --- | --- | --- |
| `TestPostgresNativeHostsPlacement` | 通过，9.69 秒 | 两个独立 Host 协议夹具与真实数据库。校验分页、异租户拒绝、只读主体拒绝、资源不兼容、并发争用一个槽位、排空幂等、版本冲突、相同构建回退、维护拒绝、断联时对外状态和执行拒绝、回联核对及回收 |
| `TestPostgresNativeCatalogRouting` | 通过，7.00 秒 | 两个固定镜像的探测、隔离调用和 Guest 标记 |
| `TestNativeCapacityIncludesUnobservedCopies` | 通过 | 并发磁盘预留、物理可用内存、实测占用与数据库预留 |
| `TestNativeHostOwnershipIncludesDebugCapabilities` | 通过 | RPC 身份与调试能力的 JSON 往返，错误能力和无归属创建被拒绝 |
| `TestOpenAPIRegisteredRoutes` | 通过 | 新路由的 OpenAPI 文档注册 |
| `bash scripts/test-console.sh native-hosts.spec.ts --grep 'show empty'` | 通过，1 项 | TypeScript、生产构建、真实 API、空租户节点列表和 390 px 布局 |

数据库测试在一次 `go test -race -count=1 ./internal/httpapi -run '^TestPostgresNative(HostsPlacement|CatalogRouting)$'` 中完成，用时 17.745 秒。环境变量 `RUNISLE_TEST_DATABASE_URL` 应指向隔离测试库。第一次容量检查已记录 512 MiB Guest 和 192 MiB VMM 共 704 MiB，复验断言明确核对两项之和。

在专用 Jailer 控制台环境设置 `RUNISLE_UI_TEST_NATIVE_HOST` 为测试实例 ID 并运行 `pnpm --dir frontend test:ui native-hosts.spec.ts --grep 'probe and drain'`。脚本要求独占该测试实例，读取测试凭证文件，执行探测、排空、创建拒绝、维护和恢复。在 0034、0035、0036 合入后，已于 `kvm2` 的生产 Jailer 验证本流程。Chromium 用例通过，共 2.9 秒，核对 390 px 布局和排空后创建返回 `NATIVE_HOST_UNSCHEDULABLE`，三个调度模式的版本累计增加 3。结合真实 Guest 调试用例共 2 项通过，1 项空租户检查按配置跳过，后者另有独立测试。临时目录与 cgroup 回收通过。当前物理磁盘容量指该 Host 的内核、根盘和工作盘副本所在文件系统。断联重连及相同构建回退已用两个 Host 协议夹具核验，跨物理节点迁移和存储 fencing 有待实测。 [使用手册](../docs/NATIVE_RUNTIME.md#节点注册调度和回联)

## 单槽位连续使用

2026-12-12，生产 Jailer 单槽位 Host。前一个调试用例释放 Guest 后立刻请求分配，第一次遇到 `NATIVE_CAPACITY_UNAVAILABLE`。主动探测确认归零后成功。随后取消主动探测，保留普通心跳与控制台表单。两轮实测均从数据库预留 0、Host 活跃数 1 变成两个读数都为 0，观察到新心跳分别用时 2897 和 2891 毫秒。两轮控制台均成功创建。第一轮后续创建目录时使用了 REST 和 MCP 写入前的旧版本，收到 `STALE_VERSION`。补上对话框版本刷新和输入保留校验后，最终 3 项通过，33.9 秒。空态检查因已登记 Host 跳过，另有独立无 Host 用例。单次等待时间受上次心跳时刻影响，不能当作释放时延上限。 [文件回归](guest-files.md)
