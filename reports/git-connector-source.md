# Git 来源与平台持久化

2026-12-10 在独立副本运行固定版本 PostgreSQL、真实 Git、REST 和 MCP SDK。`TestPostgresGitConnectorSourceRoundTrip` 从有未发布提交、不同 index/worktree 字节、未跟踪文件和符号链接的 SHA-256 仓库采集开始，经缺块续传、权限域内暂存、MCP `project_import` 和聚合版本发布，验证如下。

- 混合项目保留既有非 Git 来源。Git 来源以 `project_repository_id` 引用固定版本。环境分析能在该来源内读取依赖文件，Session 恢复包含 dirty 字节的工作区，MCP 报告固定 Git 来源。
- 本机下载服务端生成的固定归档，核对归档摘要，由 Git 重建同一 HEAD、逐字节相同的 index 及相同工作树摘要。
- 拒绝其他租户导入和下载、拒绝修改过的 HEAD、拒绝过时 CAS 基线。幂等键重放返回同一 Operation。相同归档零字节且保留原项目版本，只修改工作树上传该文件的新字节并发布删除墓碑。
- `TestGitPackVerifierRejectsInvalidGraph` 拒绝缺失索引 blob、无关对象、错误对象类型、delta、坏校验和、尾随字节和历史凭证路径。

此批验证平台版本与本机 Git 往返。Guest Git 恢复、待验证的远端身份和 Git 对象差量 pack 仍在 OpenSpec 的 SYNC/REPO 任务中。
