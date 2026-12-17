# 分块同步与独立 Git 目标验收

本次验证使用 Linux 临时授权根、临时 PostgreSQL 17.12、独立租户和合成 HTTPS 端点。命令行运行本次编译的 `runisle-connector`。测试代理只对指定 PUT 回执插入目录变化，业务处理仍经过正式 REST 接口。操作步骤、授权限制和恢复方法见 [Connector 使用](../docs/CONNECTOR_USAGE.md)。

## 同步与中断

| 场景 | 观察到的业务结果 |
| --- | --- |
| 初次同步与注册 | 上传 9 字节。登记后按同一修订调用 `sync-local`，返回 `unchanged=true`，新上传 0 字节。 |
| 拒绝不受支持的输入 | 32 GiB 加 1 字节的稀疏文件、10,001 个文件、超过 1 MiB 的变更清单均在申请上传前停止。稀疏文件只设置逻辑大小。校验的文件系统显示物理块占用为零。服务拒绝大于 8 MiB 的块和 4,097 个块的上传请求。 |
| 成功接收一块后修改 | 在回执发回前分别做等长改写、改为根外链接、替换为同内容新文件、增加硬链接、重建同目标软链接、替换目录和替换授权根。七次都未提交项目同步请求。逐次读取确认旧项目版本、来源修订和文件摘要保持不变。 |
| 中途停止后重试 | 8 MiB 加 9 字节的文件按块摘要次序先传 9 字节。恢复原内容后仅补传 8,388,608 字节。旧基线被拒绝，历史清单可读。按新基线重试上传 0 字节。 |
| 修复缺块 | 仅移除临时实例中已核对摘要的 9 字节测试块，再同步只需一次 PUT、9 字节。修复后修订 ID 保持不变。 |
| 丢失回执 | `TestPostgresDirectoryConnectorRecovery` 覆盖从同一上传会话确认已落盘分块、复用发布幂等键、排除项、明确删除和陈旧基线。 |
| 目录改名与 Git 增量 | 原有跨会话用例复验得到 11、0、3 字节客户端上传和两次各 3,072 字节模拟来宾导入。Git HEAD 前进后上传 612 字节，同次完整 pack 为 2,098,896 字节。早期实机证据见 [Connector 身份](connector-identity.md)。 |

分块大小与上述计量均指内容字节，排除握手、证明、清单和 HTTP 头。前后两次扫描检测可观察到的变化。客户端逐块验证内容和授权，不能防范工作机已被完全控制的情况。

## GIT-007

合成 Git 父仓库和分叉仓库分别托管于同一个临时 TLS 服务的独立路径。读取父库只允许无凭据的 `git-upload-pack` 引用发现，实际读取 422 字节。MCP 解析分别提供拉取与推送地址后选中父库对应项目。另一租户从 REST 得到空候选。该读取未克隆父库的完整历史。

仅检测和客户端自报确认都未产生写入。管理员审核具体计划并批准一次后，由 MCP 提交，REST 用同一键重放，得到同一操作。分叉仓库只收到一次 `git-receive-pack` 请求，正文为 384 字节。再次使用已消费的授权被拒。父库仍只有原主分支，分叉库指向批准的提交，暂存区专属对象未传入分叉库。所有 Git 写入只出现在本次测试生成的临时仓库，未访问用户仓库和外部远端。

## GIT-031

来源同步和受租约保护的工作区修改均验证 14 种输入，涵盖 `../private/key`、绝对路径、UNC、反斜杠、元数据路径、嵌套路径、链接越界、链接循环及多级间接越界。两类接口均返回 HTTP 400 和 `WORKSPACE_PATH_VIOLATION`。现代 MCP 读取确认修订和工作区代次不变。旧版 MCP 的越权查询返回 `NOT_FOUND`。MCP 不提供直接写入原始来源清单的工具。

Linux 上的 `C:marker` 通过 CLI 上传并原名读取。旧清单中的 `C:/old` 在平台兼容测试中可重建，新的变更不能覆盖该路径。存在时允许按基线显式删除，随后可通过导出路径校验。该旧名由单元测试构造，未迁移持久化数据库。

Git 暂存清单额外通过 REST 验证了 `../private/key`、越界链接和盘符绝对路径三例。均返回相同路径错误，现有伪造 HEAD 用例仍返回 `INVALID_ARGUMENT`。

## 复验

先在独立数据库设置 `RUNISLE_TEST_DATABASE_URL`，再执行定向测试。

```bash
go test -race -count=1 -p 1 ./internal/platform ./internal/httpapi -run '^(TestManifestPOSIXCompatibility|TestPostgres(RepositoryPush|RepositoryPushTransports|RepositoryAliasesAdminAndSession|ConnectorTransferGuard|RegisteredConnectorSessions|DirectoryConnectorRecovery|WorkspaceStorageHTTP|GitConnectorSourceRoundTrip))$'
go test -count=1 ./internal/connector -run '^Test(InspectDirectory|ConnectorBoundFD|OfflineGitArchiveRoundTrip)$'
```

首次回归有两项失败。单独进程的仓库探测没有继承合成端点的临时 CA，改用既有凭据测试中的进程内 HTTPS 交换流程，只替换测试传输。生产 TLS 信任和地址限制未修改。受权文件内容变化初始返回通用授权错误，已在同一描述符通过权限和链接检查后区分本地变化，保留对权限异常的拒绝。

修正后，仓库发送和目录传输两项先单独复测通过。完整定向组共九项通过，其中平台包 8.553 秒，HTTP 包 28.787 秒。随后新增对历史条目显式删除、Git 清单路径拒绝的覆盖。首次补测收尾与另一组临时数据库准备工作有短暂重叠，因此只用于诊断。在相同代码上单独串行重跑兼容测试和四项受影响的数据库用例，全部通过。平台包 1.040 秒，HTTP 包 20.941 秒。测试使用临时 TLS 服务和自动销毁的数据库，临时目录及稀疏样本已回收。
