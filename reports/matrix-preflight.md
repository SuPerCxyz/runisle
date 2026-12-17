# 矩阵预检与租户预算

2026-12-12 在隔离副本使用 PostgreSQL 17.12 Alpine、Go 竞态检测和真实控制面 API 验证迁移 `0040_test_matrix_quotas.sql`。本轮运行使用受控的 Native 和 WebDriver 协议夹具。真实虚拟机、浏览器观测和跨节点网络的范围见下方实测记录。

| 验收路径 | 结果 |
| --- | --- |
| 旧租户迁移和新建租户 | 用 `0032` 之前的库创建租户并写入在途计时记录，连续迁移两次，校验旧租户预算为 24 / 4 / 2 / 86400、独立版本 1 和历史计时。新租户自动初始化。 |
| 旧版在途、历史与失败复跑 | 在迁移前的源码副本实际生成 `runisle-matrix/1` 未消费预览和两组合失败运行。旧版仍在清理时迁移被拒绝，旧 worker 正常收敛。新版本接管同库后旧预览启动返回 409。总时长调低至 209 秒后复跑预览被拒绝，恢复 210 秒后用原环境和固定组合生成 `/2` 预览，成功执行 1/2，结果为 incomplete，原失败版本不变。 |
| 权限、CAS、幂等和审计 | 管理员部分更新、同键重放、同键异参、过期版本及非法上下限。成员拒绝、跨租户隐藏。校验两条生效审计和一条拒绝审计，旧租户响应和版本未改变。 |
| 矩阵和资源 | 测试来源、目标、版本、排除原因、必测和可选集合、include_only、稳定组合标识、过期、同键 REST/MCP 和跨键复用。计划超限、并行 5、平台尝试 3、下调组合数、并行和超时均遭拒绝。修改已落盘的预算或必测数据后原摘要失效。直接查询项目，只有一个受阻运行，无执行操作和 VM。 |
| 容量和重试 | 两路并行的固定矩阵在 Host 仅剩一个槽位或进入 draining 时无法启动。失败组合复跑从两路缩到一路并保留原始必测总数。自动重试验证隔离、产物、清理顺序和 flaky。第一次清理中下调尝试限额后，仅保留首次失败，无第二次分配。 |
| 在线权限和归属 | 归档、目标变更、撤权、租约失效的事务边界复验通过。运行所有者独享 attempt 工作区和派生计划。 |
| 控制台 | 管理员更新并读回四项预算，390 px 布局检查，恢复配额后查询审计。固定预览显示总时长、组合和尝试预算，展开查看未解析的组件，阻塞运行无虚假成功。 |

复验使用独立的 `RUNISLE_TEST_DATABASE_URL`，前端依赖使用锁文件离线安装。

```bash
go test -p 1 -count=1 -v ./internal/platform \
  -run '^Test(LegacyCellRebuild|MatrixCoverageAndJSONBRoundTrip|MatrixPeakResourcesAndBudget|NativeCapacityIncludesUnobservedCopies)$'
go test -race -p 1 -count=1 -v ./internal/platform ./internal/httpapi \
  -run '^TestPostgres(RuntimeBudgetMigratesPriorObservations|TestRunAllocationCAS|TestRunLeaseExhaustionAndFencing|OpenAPIWire|NativeHostsPlacement|MatrixQuotas|NonGitTestMatrix|NativeMatrixProduct|BrowserProviderProduct)$'
bash scripts/test-console.sh management-console.spec.ts --grep 'change tenant quotas|save a test target'
```

4 项单元测试通过，包含旧版 DAG 有效期刷新及环境、路由、项目修订变化拒绝。旧版测试程序与新版本使用同一临时库的升级复验分别用时 7.08 秒和 4.78 秒。PostgreSQL 首轮 9 项中 7 项通过。并行执行后失败组合不保证在第一位，拒绝请求也会生成审计记录。修正两条断言并扩充 Host 及重试限额用例后，`TestPostgresNativeMatrixProduct` 与 `TestPostgresMatrixQuotas` 定向复验通过，分别用时 19.61 秒、3.43 秒。加入旧版升级路径后再跑 PostgreSQL 9 项全部通过，platform 用时 2.646 秒，httpapi 用时 48.272 秒。Chromium 两项通过，共 8.4 秒。控制台类型检查和构建通过，仍有入口文件超过 500 kB 和 `environment-profiles` 动态导入未独立分块的警告。

已有实测覆盖 [Native 三引擎](native-test-run.md)、[多镜像 DAG 和分片](native-dag.md)、[远程 WebDriver](webdriver.md) 和 [0033 工作区归属与分配](test-run-allocation.md)。本次未重跑 KVM、Firefox 实体端点、Safari/macOS、Windows 或第三方 Grid。默认预算限制单次运行，各运行仍共享 Host 实际容量。升级前应排空旧测试，旧版未消费预览需重新生成。详见[操作说明](../docs/E2E_TESTING.md#租户矩阵预算)。

## 配额行锁等待与重试到期

2026-12-12 复核时发现，旧实现在首次检查后可能等候配额行锁直到预览过期。失败复跑还会无条件给出新的 15 分钟有效期。已在获取配额、复核执行证据和写入后检查时钟，失败复跑使用所选证据与路由的最短有效期限并重算摘要。

PostgreSQL 17.12 Alpine 的 5 项 `-race` 定向回归通过。WebDriver 协议夹具在独立库中将探测有效期缩至 2 秒，实际生成可运行的预览。使用 `pg_blocking_pids` 确认 REST 启动请求正在等待租户配额行锁，跨过到期时间后释放。初次、同键重放和新键重发均返回 409 与 `PLAN_EXPIRED`。运行、子操作、工作副本及 VM 计数不变。缩短到 3 分钟的 Native 镜像与 WebDriver 探测各自产生失败记录，其复跑均不得延长证据时间，新摘要可正常启动。已接收的 WebDriver 运行在后续探测改变后仍可同键读取。

```bash
go test -race -p 1 -count=1 -v ./internal/platform ./internal/httpapi \
  -run '^TestPostgres(BrowserProviderProduct|NativeMatrixProduct|NonGitTestMatrix|TestRunAllocationCAS|TestRunLeaseExhaustionAndFencing)$'
```

本轮 platform 用时 1.989 秒，httpapi 用时 35.911 秒。未新增真实 KVM 或外部 WebDriver 实机复验。
