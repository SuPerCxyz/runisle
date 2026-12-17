# 独立工作盘克隆验收

2026-12-12 在授权的 kvm2 和隔离 PostgreSQL 上执行。产品能力仅包括同主机、同构建、同项目的 Native 独立工作盘冷启动。不可克隆已绑定业务 Workspace、会话或 TestRun 的沙箱。用户入口与操作方式见 [Native 使用指南](../docs/NATIVE_RUNTIME.md)。

## 产品验证

- PostgreSQL 与竞态检测通过 4 组，合计 27.352 秒。克隆场景 7.46 秒，另含共享 MCP 操作、常规 Runtime HTTP 和既有快照恢复。模拟创建响应丢失后依照唯一创建键找到子 VM，验证 REST/MCP 幂等重放、同用户更换凭据拒绝、异租户拒绝、名称与项目绑定、父版本变化拒绝、错误快照拒绝。派发后撤权时只留下不可访问的待回收身份，管理员可以核验并释放。子沙箱定时删除后检查 `hard_expiry.reason=delete_at`、`state=DELETED`、操作成功、Guest 探针关闭及提供方已停机。其后父快照仍可恢复。E2B 夹具确认 `POST /fork` 返回 422 和 `UNSUPPORTED_CAPABILITY`。
- 真实生产 Jailer、Firecracker、控制面、MCP、PostgreSQL 与 Chromium 联测通过。首次 14.0 秒，补测到期回收后 16.9 秒。父实例写入文件和 tmpfs 标记，完整快照后保持暂停。控制台冷启动副本，MCP 与控制台重放取得相同操作 ID，异租户请求被拒绝。子实例读取冻结文件，找不到内存标记，覆盖文件未修改原盘。恢复父实例后读取到原内存和原文件，子实例仍保留独立修改。单独设置子实例定时删除，观察回收操作成功和子实例不可执行，父实例仍能读取原盘。最后主动回收父实例并确认专属 cgroup 和临时目录已清除。
- 同版本的 `TestNativeFullSnapshotKVM` 在隔离的 kvm2 容器上通过，用时 19.30 秒。读取休眠快照，错误磁盘摘要或大小被拒绝。先冷启动子沙箱并修改其工作盘，再用原快照恢复父沙箱，确认内存和盘内容完整。已消耗的快照无法再克隆。冻结工作盘 SHA-256 为 `7d2e8514024471e0a13f424a105231e3b3894ff1e455e10c7d469ab55ef574e4`。已确认测试容器退出。
- 前端类型检查和生产构建通过。已有大入口分块和动态导入告警。OpenAPI 操作与 MCP 注册检查通过。本功能复用持久化创建操作、取消和回收流程，无新增迁移。

## 锁定 E2B 部署的独立探测

专属虚拟机和临时团队测试对象使用已验证的工作副本 helper。以下是公开 API 实测，不作为 E2B 产品克隆通过的证据。

| 路径 | 结果 |
| --- | --- |
| 直接 fork | HTTP 201，子实例 ID 不同，但继承父实例的创建标记。按该标记查询同时得到两个实例。同一幂等键重放再次创建不同实例。不能安全确认丢失的创建回执。 |
| 无内存快照 | `memory=false` 返回 HTTP 400，所属团队未启用该能力。 |
| 含内存快照 | `memory=true` 返回 201，产生私有模板，按父实例筛选可验证归属。同一幂等键重放又产生第二个模板。使用模板的固定 build ID 创建子实例，独立的创建标记可唯一找回。 |
| 子实例执行边界 | 认证材料仅比较是否非空且不同，未记录凭据。envd 认证不同，公网与公共流量均被禁用，无附加卷。父子盘写入隔离。子实例继承父进程及其无敏感数据的测试环境标记、监听套接字、tmpfs、临时文件和内核 boot ID。没有验证现存外部连接能否继续，也没有使用真实业务密钥或挂载用户数据。 |

实测临时子、父实例均已回收，临时快照模板删除响应 204，最终按父实例查询快照数量为 0，团队沙箱清单为空。保留原模板和虚拟机磁盘。专属容器已退出，QEMU 正常关机，隧道退出，转发端口与 PID 文件均已核销。

将来开放此项需要验证无内存冷启动、工作盘和执行身份隔离、创建标记唯一性、丢失响应后的单次派发和可恢复清理。当前 E2B 项目数据应通过独立业务检查点恢复。

## 定向复验

使用隔离 PostgreSQL、测试二进制和经授权的专属 Native Host。为控制台提供测试 URL、API Origin 和私有管理员、异租户凭据文件。Host 须支持完整快照、驻留暂停和两个并发 VM，测试模板包含 BusyBox。设置 `RUNISLE_UI_TEST_NATIVE_FORK_TEMPLATE` 后运行控制台用例。

```bash
go test -race -count=1 -run '^TestPostgres(SandboxFork|SnapshotRESTMCP|MCPSharedOperations|RuntimeHTTP)$' ./internal/httpapi
pnpm --dir frontend test:ui tests/sandbox-fork.spec.ts --workers=1
RUNISLE_NATIVE_SMOKE_SNAPSHOT=1 bash scripts/test-native-kvm.sh
```
