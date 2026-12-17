# 测试资产与矩阵预检

## 实现范围

- `0009_test_planning.sql` 保存项目内的目标与目标修订、套件与来源修订、测试计划修订、预检、运行及各 cell。checkpoint 导入使用保存后的 manifest 和已校验对象。写入通过项目 ACL、CAS、幂等和审计事务。已登记套件可以作为后续业务会话的固定恢复基线。
- 新增 17 条 REST 路由、17 个既有 MCP 工具的服务实现和 4 种 MCP 资源模板。REST 输入输出和 MCP 工具使用原有合同。发现阶段按角色和受测能力过滤。校验工具的输入、输出和 annotations 与 canonical catalog 逐项一致。
- 预检使用规范化轴、笛卡尔积或 `include_only`、显式排除、可选组合、DAG 顺序、固定 target/Suite/Project revision 和逐组件环境结果。服务端上限为 24 个 cell、4 路并行、每 cell 2 次平台 attempt。预检期限最多 15 分钟，并受已有环境探测证据期限约束。
- `test_run_start` 复核 preview hash、计划版本、Suite、目标版本和已有环境证据。同一预检及执行策略重复提交会取回原 run。未验证的 cell 保存为 blocked，数据库无 Guest 分配或执行 attempt。

## 验证

隔离 PostgreSQL 17.12 Alpine 从空库运行迁移。测试使用源码构建的 `runisle` 作为 stdio 可执行文件。以下命令均退出 `0`，5 项集成测试通过，测试时长 9.041 秒。`RUNISLE_TEST_DATABASE_URL` 指向该数据库，`RUNISLE_TEST_BINARY` 指向本次构建产物。

```bash
go test -count=1 -v ./internal/httpapi -run '^(TestPostgresNonGitTestMatrix|TestPostgresMCPAuthorization|TestPostgresMCPTransports|TestPostgresMCPSharedOperations|TestPostgresEnvironmentDirectoryExecutionAndRevocation)$'
go vet ./internal/platform ./internal/httpapi ./internal/mcpapi
```

| 验证 | 证据 |
| --- | --- |
| 同源 REST 与 MCP | 从空项目创建 Workspace，上传字节并保存 checkpoint，通过 `project_import` 登记套件，从 REST 重放同一操作，在另一会话用 suite revision 恢复已保存的 Project revision。 |
| 目标与计划 | 同 URL 的不同项目分别保存目标。验证历史计划版本、目标和计划归档、跨项目及跨租户读取拒绝。 |
| 矩阵与运行 | 验证超限、DAG 成环、排除和可选规则、`include_only`、稳定 cell ID、hash 不符、过期、目标更新失效、重复开始、已结束运行取消拒绝。MCP 和 REST 可重查持久 cell；直接核对项目未分配 VM。 |
| MCP 发现 | 两个协议 profile 在 HTTP 和 stdio 各发现 56 个工具。带 Runtime 的测试发现 58 个工具，viewer 发现 30 个读工具。MCP 资源发现 15 种模板。 |
| 环境封装 | 锁定 Provider 协议夹具测试覆盖已有镜像证据、精确工具版本、撤销和跨租户规则。 |

测试入口见 `internal/httpapi/test_matrix_integration_test.go` 和 `internal/httpapi/mcp_integration_test.go`。

## 0009 当时的剩余验收

以下为本阶段记录。后续 Native 单机、DAG、远程浏览器、私有工作区和预算复验见[矩阵预检与预算](matrix-preflight.md)。

- 套件支持固定 `project_source` 及从保存 checkpoint 登记的 `test_suite`。`project_import` 的直接 archive/artifact、Connector、Git 和已有套件关联路径仍待接通。Workspace 会话恢复当前提供持久逻辑副本。
- 外部目标只保存配置及引用。真实所有权验证、授权发布、凭据重验、网络策略、DNS 策略及隔离后的可达性仍待实现。本轮未对外部目标发出请求。
- 矩阵尚无可允许运行的 Provider 路由。Guest 工作区物化、应用与依赖 DAG 启动、每 attempt 独立工作副本、浏览器启动探测、数据隔离及受控服务地址仍待接入。浏览器组合缺少验证时返回 unverified。
- 已落盘的 run/cell 代表预检阻塞，attempt 集合为空。支持项实际调度、运行中取消、分片合并、自动重试、失败重建、产物生成与下载和覆盖汇总仍待实现。无真实 Linux 三引擎、macOS Safari、Windows WebDriver 结果。
