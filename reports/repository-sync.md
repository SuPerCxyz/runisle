# Git 远端探测与同步计划验证

本地仓库使用真实 Git upload-pack 生成空仓库和已提交仓库的 refs 广告。通过自建回环 TLS fixture 复验空库、存在分支、缺指定 ref、权限拒绝、私有库或不存在的 404、服务暂不可用及不正确的协议广告。受控客户端没有跟随服务器跳转。地址策略测试拒绝回环、私网、IPv4-mapped IPv6、link-local、metadata、共享地址和 DNS64 前缀。GitHub 身份测试从内存 HTTP fixture 验证 HTTPS、SCP SSH、标准 SSH 及大小写形式归一到同一个数字 ID，拒绝未配置域名和别名、非默认端口以及带凭证地址。没有向任何真实外部仓库发送测试流量。

使用锁定 PostgreSQL 和官方 MCP 客户端的 `TestPostgresGitConnectorSourceRoundTrip` 验证从真实工作树暂存后 MCP 计划、REST 查询、REST 应用、MCP 重放。过程覆盖跨租户隐藏、挂载冲突拒绝、明确删除、当前缺失块数、项目 ID 解析与原始文件和 index 恢复。计划保持项目版本 CAS，复用既有上传、对象校验和原子聚合发布。

`TestPostgresGitConnectorSourceRoundTrip` 验证旧单块 pack 可按原 MCP 导入。当前 Connector 使用对象边界上传同一仓库的后续版本。第三个本地提交对应完整 SHA-256 pack 2,098,896 字节，实际上传 612 字节，随后用新项目基线重复暂存上传 0 字节。从平台下载自包含 pack 后，在独立工作目录恢复并核对提交历史、index、Git porcelain 状态和未提交的二进制文件。`TestGitPackBoundariesPreserveObjectBytes` 比较同一 Git 对象在不同 pack 内的原始帧，兼容性测试验证 SHA-1 pack 超过分块上限后采用原传输方式。

当前 GitHub Cloud 仅实现公开 REST 证据。私有凭据、Git/SSH 远端抓取、跨托管实例别名和远端新 ref 后建立 Workspace 仍待实现和验收。

2026-12-12 执行 `bash scripts/test-console.sh tests/repository-sync.spec.ts`，前端构建与 1 项 Chromium 用例通过。测试在 390 px 视口使用真实 Connector 和 PostgreSQL，暂存含中文路径的 Git 仓库，从管理台预览变更、按 ID 重开计划，再显式应用并读回新聚合版本。预览后项目版本未变，另一租户读取计划返回 404。Connector 从新版本恢复后，暂存区与工作树分别保留原先不同的字节。再次审阅旧计划时，页面提示基线已变并禁止应用。 [浏览器回归](../frontend/tests/repository-sync.spec.ts) · [操作步骤](../docs/REPOSITORY_SYNC_USAGE.md)
