# 工作副本 Git 提交验收

在隔离副本上使用 PostgreSQL 17.12、真实 Git、Go 控制面、官方 MCP 客户端与 Chromium。所有写入仅作用于测试自动创建的临时仓库、对象目录和数据库，未访问外部 Git remote。

| 验收 | 实际结果 |
| --- | --- |
| `TestPostgresWorkspaceCommit` | 4.66 秒通过。两个 SHA-256 仓库共用一个固定聚合基线。验证跨仓库路径、越界与密钥路径拒绝，无检查点、活跃租约、错误 HEAD 和过期版本拒绝，跨租户及只读角色隔离，排队取消，同版本竞争与 REST/MCP 幂等。 |
| 本地 Git 校验 | 独立目录通过 Git bundle verify、读取工作分支和 git fsck --strict。两代提交保留父链、作者、删除、链接、二进制、含换行中文路径和未选中的 index 文件。恢复旧检查点不改变当前工作副本。审计仅产生两条成功提交记录。 |
| `TestPostgresGitConnectorSourceRoundTrip`、`TestPostgresMCPSharedOperations`、`TestPostgresOpenAPIWire` | 与上项合并执行 Go 竞态检测，四项通过，总计 21.635 秒。 |
| `TestPostgresMCPTransports`、`TestPostgresMCPAuthorization`、`TestPostgresMCPRevisionSourceLimit` | 配置测试二进制后重跑，两个协议版本的 HTTP 与 stdio、授权及多来源限制均通过，21.765 秒。 |
| `bash scripts/test-console.sh repository-sync.spec.ts` | 类型检查及构建通过。390 px Chromium 通过 1 项，6.3 秒。真实 Connector 上传未产生首个 commit 的 SHA-1 仓库，先提交 index 再按路径提交工作树，下载 bundle 后通过 Git 分别读回父版本和最新字节。 |
| Git 对象校验、OpenAPI 路由、工具注册 | Go 定向检查通过。 |

本次 SHA-256 仓库导出 bundle 的摘要为 `fff25c104c5c0477f3cc62f7327712ac86e45f4e3f22f6eff16685c7bc58db5b`。作者 ID、时间和工作分支随临时夹具变化，复验需按内容和提交关系验证。首次未配置 MCP 测试二进制的运行跳过两项协议测试，随后已补齐。前端仍有既有的入口分块及环境配置页面重复导入警告。

[使用说明及范围](../docs/WORKSPACE_COMMIT.md) · [后端验收](../internal/httpapi/workspace_commit_integration_test.go) · [控制台验收](../frontend/tests/repository-sync.spec.ts)。本用例未执行外部推送或新建远端分支，未用真实并行 AgentTask 代替提交接口测试。Guest Git 检查点见[跨会话验证](guest-workspace-checkpoint.md)。

2026-12-12，合入主目录及目录句柄加固后，`TestPostgresWorkspaceCommit` 在 Go 竞态检测下用时 4.75 秒通过，导出 Bundle SHA-256 为 `f4fdf2f50201c9b7fe8d56badb7b68d280f7a7e103159a770a40737a73fe65f9`。重跑上述 Chromium 流程，1 项通过，合计 6.4 秒。
