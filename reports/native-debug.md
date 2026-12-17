# Native Guest Launch 调试验收

2026-12-12 在 `kvm2` 的生产 Jailer 路径验证，宿主内核为 `5.14.0-687.10.1.el9_8.0.1.x86_64`，使用 Firecracker 和 Jailer v1.16.2、Guest Linux 6.1.155、PostgreSQL 17.12 与 `0034_guest_debug_sessions.sql`。调试程序由 Go 1.26.8 构建，Guest 装有 Delve 1.26.3、CPython 3.11.15 和 debugpy 1.8.22。测试根盘 SHA-256 为 `d9feda19c224c1535506aa3bc97c1d3b4e44d9ca4aa0626fa065d032076e720a`。

| 核验 | 结果 |
| --- | --- |
| Guest 与入口 | 按固定模板创建带持久 Workspace 的沙箱，Guest readiness 报告两种调试适配器。使用 Chromium 从真实控制台启动两种调试会话，MCP `2026-07-28` 枚举四个工具。 |
| Go 和 Python | 两种程序分别在 Workspace 源文件的断点暂停。Chromium 从调用栈选择栈帧，页面和 MCP 都读到 `answer = 27`，执行单步后核对实际 `step` 事件。 |
| 授权与输入 | 跨租户读取返回 404，符号链接程序路径返回 `INVALID_DEBUG_PATH`，未开放的表达式求值请求返回 `INVALID_ARGUMENT`。 |
| 回收 | 两种适配器各自的停止操作达到 `succeeded`，再次提交返回同一操作。Guest 随后可执行普通命令并读回唯一的 `debug process released`。Sandbox 终止操作完成，临时目录与 cgroup 已回收。 |

`pnpm test:ui tests/guest-debug.spec.ts` 退出 0，1 项通过，合计 10.9 秒。同一测试轮的服务日志出现两条请求错误，其中一次伴随数据库回滚错误。该轮日志只记录错误类型，尚不能确定关联的请求及根因。上述操作的已完成状态及业务结果由独立 REST 查询核对。

`TestAdapterLaunchBreakpointsAndVariables` 使用真实 Delve 和 debugpy 在本机运行，`-race` 通过。它另核对同一暂停的栈帧可以在后续请求直接读取，以及单步后的旧栈帧返回拒绝。相邻 Go 包测试、`go vet`、前端类型检查和生产构建通过。

## 主目录合入复测

2026-12-12，旧版 `0035` ZIP 内部摘要核对通过。从该包构建控制面，在隔离 PostgreSQL 创建租户，核实仅有 `0035` 而缺 `0034`。合入调试后连续执行两次 `runisle migrate`。旧租户与 `0035` 迁移摘要均保留，`0034` 只登记一次。新增的 `TestPostgresDebugRESTMCP` 使用真实数据库和 Host 协议夹具，验证两个同租户管理员之间互相隔离、被拒启动的幂等重放、Guest 未声明能力、重复单步、到期终态、过期后重启和清理，`-race` 通过，耗时 4.95 秒。首轮用例最后一次删除沙箱提交了 JSON null，返回 400，改用已有接口约定的空对象后通过。

`TestDebugAdapterPins` 核对两种适配器的锁定版本、空版本和版本不符。 `TestUnverifiedBreakpointCanBeCleared` 验证拒绝未生效断点并支持替换。真实 Delve 和 debugpy 重跑断点、单步和变量用例通过。调试适配器探测使用独立临时目录，消除旧版写入 `.config` 导致首次 Workspace 导入失败的问题。

合入 `0036` 后，重编 Guest Agent、Host、API 并生成根盘，SHA-256 为 `80cd6b860d84eebd2f779e18484f2dfb8a44e172c2000822cba903cdfcfc864b`。生产 Jailer 上两种调试语言的 Chromium 用例耗时 10.5 秒，另有 [Host 用例](native-hosts.md) 通过。该轮仍有两次请求错误及一次回滚错误，历史日志未记录具体请求路径。

单步后清空旧帧并仅请求最新栈，新增浏览器断言核对单步响应后不会继续请求旧局部变量。重新生成的根盘 SHA-256 为 `7c0bd39e64bee5dcd6213b34a4eac3e2e23c2f7e528b28f852c16e0d462ccc09`。在 `kvm2` 生产 Jailer 复测，调试 9.0 秒、Host 2.9 秒，合计两项通过，1 项仅适用于空 Host 的测试跳过。日志中未再出现请求失败或回滚错误，临时目录与 cgroup 已回收。

该报告覆盖 Native launch 路径。Guest 既有进程 attach、源码版本差异、调试日志及超时回收需按 DEBUG-02 继续验收。 [使用与复验](../docs/GUEST_DEBUG.md)

2026-12-12，集成主目录根盘 SHA-256 为 `11b4894c2ee335418c8031a096a0d76d93d5d191de9146ea5b1354a0f121e917`。增加由同一主体从 MCP 发起单步，已显示局部变量的页面自动清理旧帧，读取新栈、显示下一行，停止后继续执行。Chromium 调试用例 14.9 秒通过。本次服务日志无 ERROR 级别记录。调试、文件和 [Host 调度](native-hosts.md#单槽位连续使用) 合计 3 项通过，1 项按配置跳过，33.9 秒。测试后临时目录与 cgroup 回收通过。
