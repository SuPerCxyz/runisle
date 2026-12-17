# Connector 目录三方比较验收

本项对应 2.4、SYNC-01 和 SYNC-02 的本机目录旧基线。使用 [Connector 操作说明](../docs/CONNECTOR_USAGE.md) 中既有的 `sync` 和 `sync-local`。接口的旧基线错误码、退出状态、CAS 门禁和服务端数据结构保持不变。没有引入文件覆盖、自动发布或替用户选择基线的行为。

## 复验条件

Linux 构建机应支持 `openat2` 和 `statx` 目录出生时间，Go 与模块缓存应符合版本锁。PostgreSQL 使用专属临时测试库，仅允许回环访问。测试脚本在私有临时目录构造授权根、凭据、普通目录、合成 Git 和对象目录。传输上限验证还需支持 32 GiB 稀疏文件，测试只设置长度，并在扫描时拒绝超限输入。

使用隔离的数据库准备 `RUNISLE_TEST_DATABASE_URL`，避免命令回显。按下列命令只运行相关验收。

```bash
GOPROXY=off go test -buildvcs=false -count=1 -v -run '^TestStale' ./internal/connector
GOPROXY=off go test -buildvcs=false -count=1 -v -run '^TestWorkspaceThreeWayRetainsBothInputs$' ./internal/platform
GOPROXY=off go test -buildvcs=false -race -p 1 -count=1 -timeout 125s -v \
  -run '^TestPostgres(ConnectorStaleComparison|DirectoryConnectorRecovery|RegisteredConnectorSessions|ConnectorTransferGuard)$' ./internal/httpapi
```

## 2026-12-14 实测

- 两组 Connector 定向测试及 28 项子测试通过。覆盖相同和冲突修改、模式和链接变化、删除碰撞、父子路径冲突、选定范围、错误来源与挂载、同一来源修订返回不同清单、客户端目录被替换、读取时撤权、取消和 Git 关联不足。旧服务无权限入口时保持原拒绝，不返回统计。
- 北京时间 00:45:33 到 00:46:14，四项 PostgreSQL 与 CLI 验收在 Go 竞态检测下通过，包测试用时 22.558 秒。复验使用临时限容数据库，退出码 0，已停止并核验容器消失。首次包装命令遗漏回环参数，在启动数据库前即被拒绝，修正调用后完成上述实测。
- `TestPostgresConnectorStaleComparison` 用时 5.12 秒。命令真实读取固定普通目录基线、另一个副本发布的新修订和本地未发布的文件。两条命令均返回旧基线错误并附带 `local_only=1 incoming_only=1 same_change=1 conflicts=1`。明确排除冲突路径后冲突数为 0。读取来源期间撤销登记后不再提供计数。上传会话数、已上传字节和同步发布次数均无新增。旧修订和已发布输入摘要不变，本机内容保留。
- `TestPostgresRegisteredConnectorSessions` 与 `TestPostgresDirectoryConnectorRecovery` 验证目录改名、未改重传 0 字节、失回执恢复、过滤和跨租户访问拒绝。`TestPostgresConnectorTransferGuard` 复验 14 类路径输入、7 种传输期间的文件与根目录变化，验证旧修订保留、仅补缺块和缺失对象恢复。

## 已保存工作区的三方比较

`TestWorkspaceThreeWayRetainsBothInputs` 的 16 个子用例通过。用真实二进制摘要和拆分内容块构造输入，测试内容一致或冲突、仅权限变化、修改与删除碰撞、文件与目录冲突、链接目标变化和组合后的链接环。出现冲突时不应用无冲突部分，三份输入保持不变。独立的[混合项目实测](mixed-sync.md)覆盖工作区合并预览、实际提交被拒及双方归档字节。

## 适用边界

统计只代表当前授权和可核对目录清单。只读诊断不承担原子发布职责，后续同步仍执行原版本检查。`git-stage` 输入中的本地 Connector ID 和自报仓库引用无法证明两个已发布 Git 修订对应的来源身份、分支、HEAD 和暂存区。即使同名、同挂载或只有一个候选，也不会自动匹配或对比 Git。若需要 Git 自动三方比较，还需要可核查的仓库身份绑定和两个固定修订的 Git 元数据证据。独立工作区文件的三方差异、合并冲突和可复原的 Git 数据使用混合来源验收另行验证。
