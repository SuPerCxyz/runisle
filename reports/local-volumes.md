# 单节点 Native 持久卷验收

2026-12-12，在隔离 PostgreSQL 和 kvm2 的专用 Native Host 上执行。范围及可操作步骤见[使用手册](../docs/LOCAL_VOLUMES.md)。

- `go test ./internal/runtime -run '^TestNativeVolumeLifecycle$'` 用真实预分配的 ext4 文件检验大小限制、双写拒绝、重复创建、丢失回执、重启前后锁、同尺寸替换、软硬链、过期授权、删除墓碑、扩容和独立恢复的 SHA-256。Host 全程不挂载来宾文件系统。
- `TestPostgresNativeVolumes` 通过真实 REST、MCP 和数据库验证五个工具、拒绝运行中变更、停机重挂新纪元、离线扩容与 Guest 实际容量分离、版本审批和保留。0045 合并后的竞态测试耗时 6.83 秒，还覆盖领取前取消、恢复副本保护源备份、项目删除预览可见三个实际卷记录，以及原凭据重放删除不重复投递。该用例的 Host 为协议夹具。单独的 Native 验收使用下述真实 Guest。
- 为受控测试凭据配置 `RUNISLE_UI_TEST_ADMIN_FILE`、同源地址 `RUNISLE_UI_TEST_URL`、专用模板 `RUNISLE_UI_TEST_NATIVE_VOLUME_TEMPLATE`，运行 `pnpm --dir frontend test:ui tests/native-volume.spec.ts --workers=1`。独立重装演练还通过私有控制目录信号触发受测节点的维护脚本。常规运行不触发重装。
- kvm2 的生产 Jailer 通过 Chromium 完成创建、受控停机、启动前 MMIO 接盘、写入 marker、卸载、64 至 96 MiB 的预分配与 Guest 内扩容、再次读取，随后封存完整磁盘。确认盘离线后停止该测试 Host 进程，保留原目录，逐文件生成 SHA-256 清单。以非 reflink 复制到原位置的全新卷目录，逐项比对通过后重装同版 Host 可执行程序并启动。Node 身份、原控制面和历史 claims 保持不变。
- 首次重装时尚无有效心跳，校验操作返回 `NATIVE_HOST_UNKNOWN`。复验先执行 `POST /hosts/{id}/probe`，确认在线后完成备份摘要校验，恢复至独立盘并改写 marker，原盘再次挂载仍读到最初的文件摘要。390 像素宽度无页面溢出。1 项通过，48.0 秒，退出码 0。测试 cgroup、进程、目录、临时数据库和隧道已退出或回收。
- 重装覆盖同机原身份的离线新卷目录恢复，未测试更换 Host 身份、跨节点接管、磁盘完全丢失、异步复制或 E2B 原生卷。控制面备份与此演练独立。真实测试后收紧了删除重试、到期校验与失权观察，删除走定向实盘与数据库测试。没有在真实业务节点运行删除操作。

## 原写者失联

0053 集成版 `TestPostgresVolumeExpiredUnreachableWriter` 使用独立 PostgreSQL、正式 REST 和 MCP 及两个 Native Host 协议夹具，启用 Go 竞态检测，耗时 5.32 秒。第一台来宾确认挂载后使附件租约过期，保留来宾运行，令第一台 Host 的管理探测失败。Host 健康状态为 `unknown`，仍保留 1 个预留。卷观察值为 `uncertain`，沙箱的 `guest_agent_ready` 与 `workspace_ready` 均为 false。

请求把同一读写卷挂到另一台 Host 的停机来宾时，REST 返回 HTTP 409，MCP 返回错误，两端都给出 `ATTACHMENT_UNCERTAIN`。原来宾继续持盘，绑定、版本和写入纪元 1 不变，目标保持停机。既有卷生命周期回归 `TestPostgresNativeVolumes` 也通过，耗时 7.24 秒。此项验收 GIT-024 要求的失联拒绝，不涉及跨宿主接管共享块设备。

```bash
go test -race -count=1 -v ./internal/httpapi -run '^TestPostgres(VolumeExpiredUnreachableWriter|NativeVolumes|AttachmentContention)$'
```

仅使用专用空白测试数据库，预先在当前进程中安全设置 `RUNISLE_TEST_DATABASE_URL`。故障注入会改变测试资源的租约。
