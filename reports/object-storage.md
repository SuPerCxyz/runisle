# 单节点工作区存储与适配验证

2026-12-13。适用范围为 WS-01 的内容对象、存储权属、检查点、Git、导出与回收。运行说明见[对象存储与本机恢复](../docs/OBJECT_STORAGE.md)。保留既有路由、字段和迁移。

## 协议与故障注入

使用空白 PostgreSQL 17.12、临时回环 HTTPS Git 服务和合成凭据。在同一测试进程里创建两个 API 服务，各有独立连接池、临时目录和对象客户端。只有 PostgreSQL 和测试用内存映射共享。第二个服务没有配置 Git 凭据或远端读取能力。无公共内容目录，无生产可选的内存后端。

| 用例 | 结果 |
| --- | --- |
| `TestPostgresObjectPeerHTTP` | 首个 API 导入 Git，另一实例从固定版本建工作区。截短的分块被拒，正确上传后首个实例报告需补传 0 字节。跨实例申请租约、编辑、保存、校验、复制恢复并导出。逐字节核对恢复的两份文件和 311 字节 Git bundle 的摘要、HEAD、PACK。未再访问上游。 |
| `TestPostgresObjectPeerHTTP` 的负例 | 异租户读取上传计划、存储证据和 Git 包均返回 404。短读、长读和摘要损坏标记 `damaged`，无法打开或读取关闭失败标记 `unavailable`，均无验证摘要。请求复制级持久化被拒，保存证据保持 `saved_local` 和 `host_local`。 |
| `TestPostgresObjectPublication` | 创建、写、短写、写入关闭、暂存损坏、安装失败、丢发布回执和发布后内容损坏均未登记内容或项目引用。将原预约置为过期，另一服务回收，原上传计划仍可补传并正确复读。 |
| `TestPostgresObjectReadExpiry` | 真实数据库时钟使凭据在导出发布、下载、复用或上传状态读取期间到期。四次均被拒，不返回文件、过期回执或分块明细。未就绪的短期导出不可下载。 |
| `TestObjectProtocol`、`TestObjectProtocolFailures`、`TestObjectReadCompositeEOF` | 相同摘要跨租户仍隔离，临时导出与待提交名称不能充当持久内容。测试条件删除遇到并发替换、读写及关闭故障、取消、重复清理和尾部同时返回 EOF 与传输错误。 |
| `TestObjectLocalHistoricalLayout` 与本地目录测试 | 按旧版路径直接创建内容，由新版按摘要读回。硬链接不提供可用性证明，回收拒绝，移除额外链接后回收原件。保留逐级目录与属主检查。 |

复验需单独空白数据库，将专属 `RUNISLE_TEST_DATABASE_URL` 仅注入测试进程。命令从源码根执行，包含来宾文件传输、CAS 与栅栏、清单恢复、Git 提交、首次远端导入、受控抓取中断、项目清理和 MCP 工具的相邻回归。

```bash
go test -race -count=1 -v -timeout 120s -p 1 ./internal/platform ./internal/httpapi \
  -run '^(TestObject.*|TestPrivateObjectDirectories|TestLocalRecovery.*|TestPostgres(Object.*|WorkspaceStorageHTTP|WorkspaceCommit|MCPWorkspacePrepareRestoreExport|StorageQuotaReservesBeforeReadingBody|GuestTransfer|RemoteImportFirstSync|RepositoryFetchInterrupted|ProjectDeletion.*)|TestCheckpointFinalFenceRollback|TestExpiredUploadReservationReclaimsOnlyOrphans)$'
```


首轮 18 项已通过。独立审查补充慢读授权、临时导出目录同步与复合 EOF 错误后，重新执行上面命令，两个包合计 20 项通过，均启用竞态检测。平台包 25.187 秒，HTTP 包 29.563 秒。来宾文件传输覆盖 1,310,720 字节的读写、权限、独立密钥、损坏和过期清理。

## 同一设备上的生产 Jailer

按[首次导入验收入口](remote-import.md)重编控制面测试程序、Host Agent、Guest Agent 和临时根盘。数据库连接只允许具名用户、密码和端口的 IPv4 回环 URL，库名后仅可省略参数或使用 `?sslmode=disable`，不继承主机和服务覆写变量。使用本次试验专属的回环 HTTPS Git 仓库，数据库、对象、工作区、Host 工作目录和暂存区均落在同一设备，`st_dev=2049`。

`TestPostgresRemoteImportNativeKVM` 在 kvm2 上运行 25.87 秒通过。真实 Firecracker、生产 Jailer、Host 和 Guest 管理程序核验了五次业务会话的四项就绪、禁止来宾网络、Git HEAD、索引和未提交字节。客户端源码上传 0 字节。Git 抓取响应体首次 233 字节、增量 298 字节、无变更 0 字节。关闭 Git 源并撤销授权后，从原工作区和旧检查点各恢复成功。Host 活动来宾及预留均归零，试验数据库、cgroup 和目录回收。

该项使用包含实际业务和 HTTP 路由的 Go 测试程序。完整 Compose 启动、备份和恢复由部署验收单独覆盖。本轮没有验证外部对象存储实现、跨主机失联场景或 `durable` 等级。测试报告正文所在的 PostgreSQL `test_artifacts.body` 沿用既有数据库路径，未迁移到对象后端。

