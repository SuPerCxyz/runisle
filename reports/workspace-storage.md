# 项目与工作区持久化实测

2026-12-10，在与控制面首批相同的本地开发机执行 `bash scripts/test-control-plane.sh`。使用独立的 PostgreSQL 17.12 容器和权限为 `0700` 的临时对象根。`0001_control_plane.sql` SHA-256 校验保持通过，`0002_project_storage.sql` 在空库应用后重复迁移通过。

`TestPostgresWorkspaceStorageHTTP` 经 TCP HTTP 和真实数据库验证以下路径。

- 其他租户不能读取上传会话或工作区。错误哈希被拒，继续上传只要求缺失的块。重复计划已有内容为零上传字节。
- 两个来源组成不可变聚合版本。缺块、过期基线和逃逸路径均被拒，项目仍引用上一次发布成功的版本。
- 第二写者被拒，转移租约递增 epoch，旧 writer 的晚到请求被拒。删除和符号链接出现在工作区 diff，checkpoint 的 generation 与已有保存状态分开。
- 暂时移走一个块后，保存和恢复失败，并保留上一个 checkpoint ID。恢复块、重新启动 HTTP 服务和数据库连接池后，从相同 checkpoint 创建新工作区。
- tar 导出校验分块文件原字节、可执行位和链接目标，删除的文件没有重新出现。尝试要求复制级保存返回能力限制。

本次证据覆盖本机内容对象、非 Git 来源和逻辑工作区。真实 Guest 物化和块设备 fencing、跨 Host 持久化、回收流程、Git index/dirty overlay、Connector 和业务 Session 仍在相应 OpenSpec 任务中跟踪。OpenSpec 的 2.3–2.7 本轮保留为未完成。

## 独立审查回归

2026-12-10，`bash scripts/test-control-plane.sh` 通过，包含 PostgreSQL 17.12 两次迁移、Runtime Adapter 传输和状态回归，以及以下存储用例。

- `TestPostgresWorkspaceStorageHTTP` 验证同内容重传保留原 inode、错误重传不覆盖、链接冒充对象返回缺块、同尺寸损坏后幂等上传计划继续报告原上传 ID 及缺块、旧来源损坏时拒绝聚合发版、修复后可继续。拒绝链式逃逸、循环和路径通过普通文件。导出缺块先返回错误，成功导出按整个响应字节核验 `Content-Length`、`Content-Digest` 和冻结的 manifest 摘要。
- `TestCheckpointFinalFenceRollback` 在真实 PostgreSQL 中注入快照提交前的 lease 过期、epoch 与 generation 变化，验证冲突回滚后无 checkpoint 残留。随后使用有效租约成功保存。
- `TestPostgresStorageQuotaReservesBeforeReadingBody` 暂停第一个请求的上传 body，验证预留占用预算，第二个请求被拒，失败释放预留，累计配额继续生效，重复与已计费损坏对象仍可修复。
- `TestExpiredUploadReservationReclaimsOnlyOrphans` 模拟文件到位而元数据未提交，确认 worker 回收孤儿及超期预留，并保留既有内容与可重传的输入。

`platform.WorkspaceArchive` 读取的是已完整预生成的私有归档，附 manifest、总长度和 SHA-256。调用者需要关闭读取句柄。失去上下文或达到归档期限会释放描述符，worker 清理潜在遗留预留。Runtime 端接收与 Guest 文件树核验仍随运行时物化任务交付。本轮 Runtime 测试使用本地合同替身和 PostgreSQL，对实际 E2B 环境没有实机证据。

## 单节点对象与检查点校验

2026-12-12，在已合入知识库、0041 传输和单节点校验的独立副本上，使用隔离 PostgreSQL、REST、MCP 和 Chromium。使用方法见[单机存储](../docs/PROJECT_WORKSPACES.md#查看单机存储并核验恢复点)。

- `TestPrivateObjectDirectories` 和 `TestLocalRecoveryLimits` 覆盖父目录符号链接、权限变化、并发上限和预算超限。后端以目录文件描述符逐级打开。既有合规目录、文件及清单无需迁移。
- `TestPostgresWorkspaceStorageHTTP` 覆盖授权、跨租户、重复参数、单写者、多块内容、硬链接、非私有文件、同长度篡改、缺块、MCP 不可恢复状态、同目录重启和独立副本恢复。首轮该用例使用只提供 REST 的服务启动客户端，MCP 初始化收到 404。接入同数据库和同服务的真实 MCP 监听器后单独复验通过，用时 4.90 秒。
- 同轮另外 7 个 PostgreSQL 竞态用例及 OpenAPI 路由测试通过，含 `TestPostgresSandboxPower` 物化、停止解绑、启动重联，`TestPostgresWorkspaceCommit` 两个仓库的 Git 校验，`TestPostgresGuestTransfer` 传输和到期回收。该批运行使用受控 Guest。
- 前端类型检查及生产构建通过。执行 `bash scripts/test-console.sh tests/checkpoint-history.spec.ts`，Chromium 390 px 下 1 项通过，用时 2.4 秒。核对不同版本分别校验、摘要不可串用、恢复新副本及合并。
- 该组校验只验证节点本机对象与当次检查点，未证明主机丢盘后的可用性。物理卷挂载及跨节点 fencing 未纳入本组。

### 复核与撤权

首次审查发现加载工作副本出错后可能仍显示此前的摘要，Git pack 头损坏可能只显示不可用，且读取完整清单发生在占用校验槽之前。修正后元数据查询只加载摘要、代数、租约和 Git 引用。显式校验在读取完整检查点前分配并发槽并计时，Git 解压累计另限 256 MiB，未链接或服务账号无权限的根目录拒绝访问。页面收到访问失败后隐藏原引用、检查点及内容摘要，并刷新页头项目列表。

- PostgreSQL 竞态检测在同一源码树验证矩阵锁、复跑证据、工作副本、Guest 传输、启停和 Git 物理 pack 改写。9 项 PostgreSQL 和两项单元测试通过。单独增加 Git 解压上限后复测，5 项单元及 2 项 PostgreSQL 通过，后者分别为 4.81 秒和 4.82 秒。
- `bash scripts/test-console.sh tests/checkpoint-history.spec.ts` 最终 2 项通过，用时 8.2 秒。新增另一管理员撤回权限的场景，验证已校验的工作副本、引用、摘要及页头项目名均从页面消失。
