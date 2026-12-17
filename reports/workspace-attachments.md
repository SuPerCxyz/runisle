# 工作副本绑定与停机换绑

2026-12-12 实测。绑定调用会启动计算，只有确认新实例的构建、Guest、检查点归档摘要、代次与写租约后，操作才成功。解除绑定只在确认旧实例停机和已保存检查点后执行，不启动计算。此处是工作副本物化。独立块设备另行验收。

## 业务证据

- PostgreSQL 与 Go 竞态检测 `TestPostgresSandboxPower` 通过，用时 8.71 秒。原工作副本写入标记后停机，解除绑定，换到另一项目内工作副本。新 Guest 无旧标记。修改新副本并重启，恢复新标记，原检查点不变。再次换回后读到原字节。覆盖版本过期、异租户、运行中换绑、未保存的副本、租约争用、队列等待期间不同写者取得并释放租约、租约到期但原实例仍可能写入、停机未证实以及 REST/MCP 重放。同轮 `TestPostgresSandboxPowerRevocation` 5.16 秒通过。
- 与独立工作盘克隆合并后，5 个定向测试通过，含 `TestPostgresSandboxFork` 7.49 秒、`TestPostgresSandboxPower` 8.01 秒与 OpenAPI 校验。克隆拒绝已有 Workspace、会话及 TestRun 绑定。见[克隆证据](sandbox-fork.md)。
- kvm2 使用生产 Jailer、Firecracker、PostgreSQL、进程 UID 65534 的控制面和 Chromium。定向 `frontend/tests/native-power.spec.ts` 通过，19.8 秒。检查累计预算、停止、启动、重启、解除绑定、390 像素宽下选择副本和计费提示、绑定后 Guest 就绪、原文件摘要、旧资源回收。脚本退出 0，测试 cgroup 与目录已回收。
- kvm2 专用 E2B Embed 使用 [0041 固定模板](guest-transfers.md)运行 `RUNISLE_TEST_E2B_ATTACH=1` 的 `TestPostgresLiveE2BWorkspaceLifecycle`，6.40 秒通过。写入文件、控制停机、保留检查点和释放租约、拒绝异租户、MCP 绑定与 REST 幂等重放，确认提供方实例已变、原硬期限未变、文件 SHA-256 为 `8551ed47fcd21f407236ae2721ff1685802ac558867a2c93699735744a537917`。再次停机后释放写租约。起止均核对沙箱 0，结束时环境内服务容器 0，来宾已关机。
- 第一次 API 测试通过测试工具传入 JSON null，按请求约束返回 400。改为传入空对象，重跑验证了实际 409 冲突。第一次 Jailer 测试在进入上级目录时因读取权限不足拒绝启动。修复后祖先仅需可搜索，终点仍需服务账号独占的 0700 目录。隔离容器 UID 65534 定向测试验证仅有 0100 的上级可穿越但无法列目录，无搜索权限、错误属主、终点或上级为软链、权限丢失均被拒绝。0041 交付包未含这项修正。

尚未验证同一可写卷跨节点转移或在线热插拔。恢复到另一工作副本基于保留的已确认检查点，未纳入检查点的临时文件、进程或内存不在本次恢复范围内。

## 0047 单机竞争与旧写者复验

2026-12-12，独立 PostgreSQL 及 Go 竞态检测。

- `TestPostgresAttachmentContention` 用时 4.97 秒。两个停机沙箱并发提交同一已保存工作区的挂载请求，两个 worker 各自认领。只有一个收到物化回执，另一操作以 `WORKSPACE_BUSY` 失败，其目标仍为停机。重放两个请求未产生额外 Guest 或检查点。
- `TestPostgresSandboxPower` 8.89 秒，再次拒绝已过期但原实例仍可能写入的附件。`TestPostgresGuestCheckpointPersistsAndFences` 7.68 秒，采集结束后原实例更换或写租约过期时无法发布。`TestCheckpointFinalFenceRollback`、`TestExpiredUploadReservationReclaimsOnlyOrphans` 核对发布前最终版本守卫和仅回收无引用、已过保留的对象。
- `TestNativeHostWriterFences` 与 `TestNativeRecoveryRejectsForeignClaimsBeforeCleanup` 同轮通过。单个 Host 在保留原私有 claims 目录的前提下，重启后按租户和工作区恢复最高写入纪元，旧或相等纪元不能重新认领。即使新纪元较大，旧 Guest 尚未退出也无法替换。新建 Guest 首次导入必须绑定创建时的工作区、实例代次和纪元，缺少归属的请求在读取原始归档前被拒。不同租户可以拥有相同工作区 ID。
- kvm2 重新构建相同代码的 Host、Guest 和控制面，以生产 Jailer、PostgreSQL 和 Chromium 复测 `frontend/tests/native-power.spec.ts`。1 项通过，18.5 秒，含工作区停机、重启、换绑、再物化后的文件 SHA-256 和窄屏入口。已确认专用 cgroup 与目录删除。

保护范围限于同一 Host 身份和完整的本机历史记录。旧版无归属记录不会生成虚构的历史纪元。宿主机失联时仍需由控制面阻止新挂载。已核验的[独立恢复副本](workspace-storage.md)与[无引用回收](project-retention.md)不能证明另一台宿主机已被物理隔离，跨 Host 物理 fencing 保留为独立缺口。

## 租约到期与副本恢复

0053 集成版的 `TestPostgresAttachmentContention` 在独立 PostgreSQL 上启用竞态检测，运行 5.04 秒。两个独立 worker 竞争同一工作区，获准方成功启动一次。保持该 Guest 夹具存活并使其写租约过期，原工作区的存储状态变为 `unverified`，就绪信息显示 `workspace_ready=false`。REST 和 MCP 将相同工作区挂到另一台停机沙箱都返回 `ATTACHMENT_UNCERTAIN`。使用 `workspace_restore` 的 `new_workspace` 从原检查点恢复，新工作区有独立 ID 且处于未绑定状态。原检查点未变，原工作区保持隔离，另一沙箱依然停机。

这是 PE-044 的故障注入。实际独立盘的跨运行节点恢复与字节核对见[双节点记录](native-two-hosts.md)。此项没有在两个物理宿主间强制隔离同一块共享盘。
