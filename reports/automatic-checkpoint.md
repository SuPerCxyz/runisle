# 0049 工作区回收前保存验收

2026-12-12。测试要求隔离数据库、对象目录和专属运行时。使用说明见[生命周期](../docs/LIFECYCLE.md#工作区自动保存与恢复窗口)。用例来自[工作区到期测试](../internal/httpapi/automatic_checkpoint_integration_test.go)、[E2B 来宾验收](../internal/httpapi/e2b_lifecycle_live_test.go)和[Native 浏览器验收](../frontend/tests/native-power.spec.ts)。

| 环境 | 验证结果 |
| --- | --- |
| Go 与 PostgreSQL 竞态测试 | `TestCheckpointIntervalBounds` 核对启动默认 300 秒、最短 30 秒、最长 86400 秒和 15 秒回收前尝试窗口。非法值拒绝。 |
| PostgreSQL 与 Native 接口夹具 | `TestPostgresAutomaticCheckpointRecovery` 通过，12.66 秒。两个 worker 竞争只生成一份新检查点。再次收集不变内容复用原代次，未刷新空闲时间。模拟第三次导出直至到期仍无回执，手动保存被拒，计算有停机回执，原盘有恢复标识，已确认的检查点和本机保存状态仍在。REST、MCP 与审计显示失败。 |
| 空闲停止和删除 | `TestPostgresIdleCheckpointAuthorization` 通过，28.29 秒。原始启动凭据在导出期间失效，操作未使用设置策略的另一份密钥，停止后保留原始检查点与恢复盘。正常空闲删除前已发布新检查点。 |
| Native 生产 Jailer | `kvm2` 390 像素的 Chromium 用例通过，单项复验 34.0 秒，合并 0048 和 MCP 后再验 34.4 秒，测试 cgroup 和目录已回收。真实工作副本换绑后，先关闭临期保存，改文件，再开启并提交定时删除。新检查点代次与工作区一致，空闲时间不变，终止后可查恢复盘和未确认窗口。 |
| E2B Embed | `kvm2` 单项 52.52 秒，合并后再次通过，52.60 秒。固定 0041 模板，演练设周期为 30 秒，关闭临期保存、修改第一版内容后仍有周期保存，空闲时间不变。修改第二版并开启临期保存，删除后用两份独立归档逐字节验证。沙箱与来宾服务容器均清空，测试来宾关机。 |
| 组合版 UI | 类型检查与 Vite 构建通过。Chromium 四项通过，13.3 秒，覆盖工作区版本恢复、撤权隐藏数据、SSH 地址映射及私有仓库连接轮换。 |

首次 Native 页面用例在刷新后因登录状态仅存于内存而超时。已按真实会话重新登录后复验。扩展证据时首次测试直接比较了精度或时区表达不同的日期，还将创建工作区时的空检查点与启动时生成的基线混用。统一记录精度，改为核对启动后基线，复测通过。

运行单项数据库验收可先使用控制面的隔离测试脚本，也可对已设置 `RUNISLE_TEST_DATABASE_URL` 的专属测试库执行下列命令。配套需要 Go、Git、解压后的完整源码、版本锁所列依赖和测试二进制。

~~~bash
go test -race -p 1 -count=1 -v ./internal/platform ./internal/httpapi \
  -run '^Test(CheckpointIntervalBounds|PostgresAutomaticCheckpointRecovery|PostgresIdleCheckpointAuthorization)$'
~~~

E2B 请按[固定运行时说明](e2b-runtime.md)配置专用测试场景，另设 `RUNISLE_TEST_E2B_AUTO=1` 并运行 `TestPostgresLiveE2BWorkspaceLifecycle`。Native 用例需要独占 Jailer、独立测试数据库、控制台凭据和可导入导出工作副本的固定模板，设置 `RUNISLE_UI_TEST_NATIVE_POWER_TEMPLATE`、`RUNISLE_UI_TEST_ADMIN_FILE` 和 `RUNISLE_UI_TEST_URL` 后运行 `pnpm --dir frontend test:ui tests/native-power.spec.ts --workers=1`。不得在生产实例执行。来宾不可达时无法确认最新写入，计算回执与数据可恢复性分开核验。以上不承诺固定 RPO、跨宿主复制或未经核实的 E2B 原盘恢复。
