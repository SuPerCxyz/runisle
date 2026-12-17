# 工作区准备、恢复与导出实测

2026-12-11 使用锁定的 PostgreSQL 17.12、Go 1.26.8 和 Git 2.53.0。程序集按当前源码构建，测试使用独立的数据库容器及临时对象目录。

| 用例 | 实测行为 |
| --- | --- |
| `TestPostgresMCPWorkspacePrepareRestoreExport` | REST 与 MCP 重放返回同一操作，项目 revision 与 checkpoint 创建独立副本，继续原副本保持 ID，已有写者拦截覆盖。同租户项目编辑者不能覆盖，也不能借产物 ID 读取另一主体的归档。跨租户被拒。覆盖前的未保存文件可从 generation 2 读回，覆盖产生 generation 3。tar/ZIP 的 SHA-256、下载长度和内容一致，保留 UTF-8 路径、执行位与符号链接，省略默认秘密路径。过期产物不可下载，重新生成保持摘要。 |
| `TestPostgresGitConnectorSourceRoundTrip` | 下载 SHA-256 Git bundle，以真实 Git 验证并 fetch 固定的未推送 HEAD。补丁通过 `git apply --check` 并实际应用，读取修改后的二进制字节以及执行位、删除、符号链接和文件类型切换结果。 |
| `TestPostgresSessionOpenLaunchesAndContinuesWorkspace` | 工作区固定计划被新 Session 使用。普通文件保存后，同一计算实例和启动操作继续可用，历史和派生计划均可查询。依赖文件保存后，原启动幂等重放返回 `needs_revalidation`。 |
| MCP 两代协议及两种传输 | `TestPostgresMCPTransports`、`TestPostgresMCPAuthorization`、`TestPostgresMCPSharedOperations` 通过。使用真实 HTTP 与 `runisle mcp-stdio` 验证工具与资源发现、schema、权限和撤销。 |
| 相关回归 | `TestPostgresWorkspaceStorageHTTP`、`TestPostgresGuestCheckpointPersistsAndFences`、`TestPostgresAgentTaskPinnedGuestAndLiveCancellation`、`TestSandboxWorkspaceMaterialization` 通过。 |

复验入口为 `bash scripts/test-control-plane.sh`。其中 Session 续用使用真实业务 API、数据库与协议夹具。真实 Guest 的先前验收见另附报告。 [操作说明](../docs/CONTROL_PLANE_USAGE.md#备份恢复与导出工作区) · [Guest 保存证据](guest-workspace-checkpoint.md)

2026-12-12 执行 `bash scripts/test-console.sh tests/checkpoint-history.spec.ts`。真实 Chromium 从同一工作副本的两次保存中选择第一代，确认具体检查点 ID 并恢复到独立副本。新副本从 REST 导出的 TAR 含第一代文件字节，源工作副本仍指向第二个检查点，文件摘要与第二代相符。1 项用例通过。 [浏览器回归](../frontend/tests/checkpoint-history.spec.ts)
