# 控制面首批实测

2026-12-10，在本地开发机 Linux `7.0.0-42-generic` x86_64 上执行。Go `1.26.8`、Docker `29.6.1`、Compose `5.3.1`、Node `24.18.0`、pnpm `11.25.0`。页大小 4096，已启用 cgroup v2。本地 `/dev/kvm` 实际打开失败（`EACCES`），TUN 可打开。此轮仅使用本机隔离 PostgreSQL。

| 命令 | 结果与范围 |
| --- | --- |
| `bash scripts/check-environment.sh` | 通过，记录实际本地工具、磁盘、内存、设备访问。 |
| `bash scripts/test-control-plane.sh` | 使用 `versions.lock.json` 中的 PostgreSQL 17.12 镜像摘要，构建 CLI，两次执行迁移，运行下列控制面测试和 `go vet ./...`。 |
| `TestCatalogueProjectWire`、`TestCatalogueTargetOriginPattern` | 编译原合同 132 工具的输入/输出，验证必填、枚举、封闭字段及目标 URL 用户信息拒绝。 |
| `TestPostgresControlPlaneHTTP` | TCP HTTP 与真实数据库。健康、认证、项目创建/读取/修改/归档、schema 拒绝、跨租户拒绝、CAS、幂等、重启归档续办、身份撤销、事件、审计、密钥重放/撤权及并发配额。 |
| `TestOperationLeaseReclaimAndFencing`、`TestConcurrentProjectUpdateAndArchiveClaim` | 过期 lease 重新领取、旧 epoch 失效、原请求重放、归档与同项目修改交错执行。 |
| `TestRefuseUnknownMigration` | 拒绝数据库中超出当前应用认知的迁移版本。 |

初次构建发现资料包缺 Git 工作树，复跑采用 `-buildvcs=false`。初次真数据库运行发现 INSERT 别名语法和合同中 ECMAScript lookahead 的适配差异，随后分别修正语句和 schema 编译器，并补回归自检。API 进程重启在真实 PostgreSQL 上由测试启动新 HTTP listener 和独立连接池，旧进程退出前持久待处理操作由新 worker 领取。

当前证据覆盖基础控制面的部分 `IAM-01`、`PROJ-01` 与后续接口的契约准备。项目内容导入与 checkpoint、可信外部身份源、运行时和 MCP 服务有各自后续验收路径。本轮没有部署 E2B、运行真实虚拟机或浏览器，也没有执行真实 v2 应用迁移。

## 对迁移 `0023` 基线的复验

2026-12-11 合入 Jailer 复验脚本和 `sandbox_events_list` 后，`bash scripts/test-control-plane.sh` 退出 `0`，通过 74 个顶层 Go 用例并完成 `go vet ./...`。该轮用固定 PostgreSQL 新建数据库并连续运行两次迁移，覆盖 Git 增量、Guest 检查点发布的 fencing、业务会话启动与恢复、镜像选择、测试矩阵、两个 MCP 协议版本及两种传输。实机检测有 7 个环境开关未启用。 [Native 实测](native-runtime.md) · [Embed 实测](e2b-runtime.md) · [WebDriver 实测](webdriver.md)

## 对迁移 `0026` 基线的复验

在隔离 PostgreSQL 上运行 `RUNISLE_TEST_GECKODRIVER=/snap/bin/geckodriver RUNISLE_TEST_FIREFOX_VERSION=162.0 bash scripts/test-control-plane.sh`，退出 `0`。78 个顶层 Go 用例、`go vet`、真实 Firefox 和工作区工具通过。5 个依赖真实 Embed 或 KVM 的用例由环境开关跳过。 [WebDriver](webdriver.md) · [工作区工具](workspace-tools.md) · [多镜像实机](native-dag.md)

## 0047 组合复验与丢失回执后的恢复

2026-12-12，使用隔离 PostgreSQL 和 Go 竞态检测，平台包 9 项、HTTP 包 6 项全部通过。平台包用时 8.969 秒，HTTP 包用时 46.124 秒。下表仅列关联路径。

| 入口 | 实测结果 |
| --- | --- |
| `TestPostgresRetryLostVolumeReceipt` | 11.71 秒。经真实 HTTP，模拟 Host 落盘后持续丢失回执，自动重投耗尽后卷为 `uncertain`。旧版本被拒，重试响应重放返回原 ID 与版本，取消被拒，卷的操作引用仍保留。撤销原密钥后新 worker 只读核验同一卷，一次物理动作、一次只读核验、单一可用卷。检查审计按两条一页翻页、outbox 单次成功、管理员指标与普通成员拒绝，未检出原始密钥。Host 使用受控夹具，真盘测试见[卷报告](local-volumes.md)。 |
| `TestOperationLeaseReclaimAndFencing`、`TestRuntimeLeaseFencesReplacedOrExpiredWorkers` | 0.45 秒和 3.34 秒。重新认领后旧 worker 和锁等待中过期的 worker 均不可提交。 |
| `TestPostgresRuntimeBudgetExpiryAndWorkerRestart`、`TestPostgresHardExpiryReclaimsAndPreservesWorkspace` | 重启调度、过期回收与保留证据通过。 |
| `TestPostgresControlPlaneHTTP`、`TestPostgresRepositoryPush` | 分别为 4.05 秒和 2.66 秒。核对独立服务恢复、旧凭据拒绝、配额并发，以及推送已派发、撤权和回执丢失时禁止重发。 |
| 已发布 0045 的[隔离 Compose 验收](deployment.md) | 脚本验证停 worker 后入队、重启 API 和 worker、待处理操作完成、接入指标及检查点字节不变。该基线早于本轮取消保护。 |

修复了显式重试重置尝试次数后可能将旧操作误判为首次排队的问题。具有接收记录的卷按实际派发标记核验，正在运行的卷操作拒绝取消。启停、删除文件按不可回退的租约纪元判定。所有变更含幂等重放会重新核对当前权限。操作方法见[运维手册](../docs/OPERATIONS.md#重试和取消后台操作)。
