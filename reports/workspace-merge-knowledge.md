# 工作区合并与项目知识实测

使用真实 PostgreSQL、REST 与 MCP 官方客户端验证以下路径。

- `TestPostgresWorkspaceMergeCASAndConflicts` 保留冲突双方。不同路径正常合并，应用时拒绝过期目标 generation、未经授权的读和不匹配的目标路径。合并使用计划固定的源 checkpoint，源随后保存新代次不改变计划，而 REST 应用与 MCP 重放对应同一 Operation。
- `TestPostgresProjectKnowledgeRevisionsAndRevocation` 覆盖固定项目来源、文档与依赖、Go AST、正文、常见凭证和二进制排除。不同版本的结果 stale 与来源字段正确，普通检索无法看见私有 dirty checkpoint，撤权后搜索与条目读取立即隐藏，删除索引清除条目。
- 主目录运行 `bash scripts/test-control-plane.sh` 退出 0，包含既有 Git、MCP 双传输/双协议、Native TestRun 产品夹具及新任务。回归保留原 132 个 MCP 工具的合同。对高影响的 merge 与索引删除，服务端各自检查明确的角色与对象权限。

三方合并以文件为最小单位。同文件双方同时改动需要审阅解决。Git commit/push 和与双 Guest 的联合验收仍待补齐。

2026-12-12，真实 Chromium 和 PostgreSQL 验证管理台合并。两份独立副本修改同一路径时显示冲突，应用按钮被禁止，源和目标字节均保留。向另一个持有独立文件的目标应用同一来源后，目标代数增加 1，两个文件的 SHA-256 匹配各自的检查点，来源仍引用原保存点。 [管理台回归](../frontend/tests/checkpoint-history.spec.ts)
