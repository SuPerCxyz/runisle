# 硬期限回收验收

0049 的临期收集、周期保存、失败证据、过期密钥与数据窗口见[自动保存验收](automatic-checkpoint.md)。以下保留此前的终止与隔离盘基线。

2026-12-11 使用迁移 `0025`、Go 1.26.8 与版本锁中的 PostgreSQL 17.12。数据库为临时独立容器，E2B API 响应由本机 HTTP 夹具控制。复验入口为 `bash scripts/test-control-plane.sh`。

| 测试 | 实际验证 |
| --- | --- |
| `TestPostgresHardExpiryWorkerRunsWhileRuntimeQueueIsBusy` | 正常 worker 在一个 E2B 创建请求里等待时，另一个已到期且未派发的实例由独立 worker 自动回收。用同一数据库读取到 `KILLED` 与持久回收记录，原创建仍持有自己的有效租约。 |
| `TestPostgresHardExpiryReclaimsAndPreservesWorkspace/accepted` | 两个并行调度者只生成一个操作。原操作持有效租约时保留，租约过期后原 worker 的回执被拒。撤销原发起者的 API Key 后，新进程仍可完成回收。收到 204 后，503、团队鉴权失败或库存仍可见时保持 `UNKNOWN`。认证库存为空后转为 `KILLED`，释放原附件租约。总计一次 DELETE。 |
| `TestPostgresHardExpiryReclaimsAndPreservesWorkspace/lost_receipt`、`already_absent` | 派发失回执或详情与库存均不可见但无 204 证据时维持 `UNKNOWN`。失回执场景重复领取时未再次派发 DELETE。保持原附件的 fencing，检查点 ID、代次和时间继续可查。 |
| `TestPostgresHardExpiryReclaimsAndPreservesWorkspace/hibernated` | 已确认的 E2B 内存休眠保持 `HIBERNATED`，Provider 快照保留期限不受硬期限更新，释放计算实例的业务写租约且保留检查点。 |

测试与真实 Provider 运行时证据分别记录。E2B 公开详情与库存可隐藏终止过程中的资源，仅靠自然到期与不可见仍无法确认终结。 [硬期限与业务恢复](../docs/LIFECYCLE.md#硬期限回收记录) · [固定版详情实现](https://github.com/e2b-dev/runtime/blob/08b89af151af03fd58f215de5f776412a35684e8/packages/api/internal/handlers/sandbox_get.go)

## Native Jailer 实测

2026-12-11 在授权 `kvm2` 节点用 Linux `5.14.0-687.10.1.el9_8.0.1.x86_64`、Firecracker/Jailer `v1.16.2` 和锁定 Guest 内核运行 `scripts/test-native-jailer.sh --isolated-host`，退出 `0`。测试在两个附带工作盘的真实 Guest 内执行非 root 文件写入和刷盘。一次强制终止测试用 Host Agent 后从相同状态根重启，另一次等待独立计时器在 15 秒硬期限回收对应 Guest。两块 32 MiB ext4 恢复盘都具有原租户、项目、Workspace、incarnation 和写入代次的归属记录，文件所有者为 root、权限 `0600`。使用 `debugfs` 只读检查，两份实际字节均对应各自的 Guest 标记。VMM、cgroup、socket 和临时目录经核对已清理。 [复验步骤](../docs/NATIVE_RUNTIME.md#到期与故障后的工作盘)

## 管理台与合并回归

版本锁中的 Chromium 在 16.8 秒内通过定向回归，使用实际前端、控制面、PostgreSQL 与 E2B HTTP 夹具。真实 API 创建工作副本并返回最后一个已确认的检查点，后台调度触发后在沙箱详情显示相同 ID。点击回收操作进入对应详情，另一租户读取 readiness 得到 404。 [Playwright 用例](../frontend/tests/management-console.spec.ts)

与多镜像迁移 `0026` 合并后，定向 PostgreSQL 测试通过了 AgentTask 回收、Native 矩阵、Guest 检查点、业务 Session 和 Snapshot 的相关回归。Node 生产构建、TypeScript 检查和 Go vet 通过。v3 累计运行时间、空闲调度、提前保存、绝对删除和提醒继续按 OpenSpec 验收。 [实施任务](../openspec/changes/build-microvm-studio-v3/tasks.md)
