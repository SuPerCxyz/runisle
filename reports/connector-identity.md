# 本地 Connector 身份与会话恢复

本次使用独立 PostgreSQL、两个临时租户、进程内的 REST 和 MCP 服务，以及临时目录与无远端 Git 仓库。测试代码见 `internal/httpapi/connector_identities_integration_test.go`、`git_connector_integration_test.go`、`internal/connector/grant_linux_test.go` 和 `frontend/tests/connector-identity.spec.ts`。命令和重新授权步骤见 [Connector 使用说明](../docs/CONNECTOR_USAGE.md)。

| 场景 | 核对内容 |
| --- | --- |
| PE-001 / GIT-028 | 项目级 build 环境固定到同一 profile 修订。不同请求创建独立会话和写工作区，按检查点恢复之前的文件。目录首次上传 11 字节，改名后未变化上传 0 字节，修改一个文件后上传 3 字节。带计量的 Guest 测试替身收到两次独立的 3072 字节导入。 |
| PE-002 | 在原授权根下改名，不改变项目、来源或 Connector 实例。真实文件描述符拒绝复制状态、授权根替换、符号链接改挂和读取硬链接。 |
| PE-003 | 复制 opaque token、替换实例 ID、把解析证明改用于打开会话、跨租户和公开指纹均未取得已授权会话。撤销后旧回执、解析和同步均拒绝。重新登记使用新身份，原修订保留。 |
| GIT-019 / GIT-020 | 已发布普通目录和无 remote 的合成 Git 仓库均可登记。Git 在 HEAD 前移后只传 612 字节新增包内容，同次完整包为 2098896 字节。具体 pack 字节数取决于测试数据。 |
| GIT-021 | 远程 API 将客户端本地地址归为 `LOCAL_SOURCE_UNAVAILABLE`。服务端不尝试读取工作机路径。 |

受控调用不会将工作站授权根、私钥和可复用 token 放入服务端项目记录、审计或常规调用。客户端使用 Linux 目录描述符、挂载身份和创建时间核对来源。授权只针对当前主体、API Key 与本机受信 Connector，不能据此断言来自防篡改硬件。测试没有使用用户仓库、第三方私有端点或生产密钥。

## 验证记录

- PostgreSQL 17 的六项 `-race` 集成用例均通过，用时 31.470 秒。包括登记后的目录会话、显式目录恢复、Git 离线往返、OpenAPI 实际响应、项目身份绑定和既有工作区续用，覆盖 REST 和两版 MCP。
- `TestConnectorBoundFD` 检查真实 Linux 描述符，扫描与上传阶段分别拒绝越界。前端类型检查通过。
- 独立 Native 验证使用 KVM、Firecracker、Jailer、当前 Guest Agent、控制面、独立 PostgreSQL 和 Chromium。首次在单槽 Host 释放检测沙箱后立即排下一台来宾，旧心跳仍显示槽位占用，收到 `NATIVE_CAPACITY_UNAVAILABLE`。测试改为释放后调用 Host 实际探测并要求活跃和预约数均为零。
- 同一场景随后通过，共 12.2 秒。先实际探测模板并固定环境修订，再创建两个独立会话，各自启动新的工作区。从第二次使用的固定检查点读回相同的 Guest 文件，检查绑定来源、配置修订及沙箱、工作区就绪状态。目录改名和文件修改前后的客户端上传分别为 6、0、3 字节。在 390 像素宽的项目页撤销，旧凭据无法继续使用，修订保留。每次释放均观察到 Host 活跃和预约数归零，临时目录与 cgroup 回收检查通过。
- 复验时可通过 `RUNISLE_UI_CONNECTOR` 指向当前编译的 Connector，在现有 `scripts/test-console.sh` 上只选择 `tests/connector-identity.spec.ts`。完整实机路径还要求已配置的独立 Native 测试实例和模板，分别由 `RUNISLE_UI_CONNECTOR_INSTANCE` 与 `RUNISLE_UI_CONNECTOR_TEMPLATE` 指定。无这两项时用例仅验证本地同步、授权与控制台闭环。
