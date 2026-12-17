# 版本知识库与权限回归

2026-12-12 在隔离副本使用 PostgreSQL 17.12 Alpine、Go 竞态检测、真实控制面 API、MCP 双协议和 Chromium。测试运行的 Guest 采用 Native 协议夹具。本轮未运行实体 KVM，未引入向量服务或外部模型。

| 路径 | 验证结果 |
| --- | --- |
| 文件、依赖和引用 | `TestPostgresProjectKnowledgeRevisionsAndRevocation` 通过，4.08 秒。真实上传、Go 声明与正文、依赖清单、来源修订、dirty checkpoint 和新版本 stale 均符合预期。二进制、敏感路径、未加引号凭据和跨 24 行分片的授权头未进入索引。撤权后搜索与条目读取被拒绝。 |
| 私有历史和旧版重建 | `TestPostgresKnowledgePrivateHistory` 通过，4.52 秒。两个独立项目和工作副本、管理员、编辑者和其他租户交叉访问。无法列出他人私有索引、按 ID 获取或删除，含敏感目标仅可检索到状态。取消任务后标记 stale。以旧版标识验证授权范围内元数据可见，内容和直接链接隐藏，重建后只出现新版条目。撤权前已连接的 MCP 客户端和同键重放也遭拒绝。 |
| 测试历史 | `TestPostgresNativeMatrixProduct` 通过，18.98 秒。运行正在等待分配回执时索引版本，取消、回收后该引用过期。重建后新引用保存了实际终态版本、结论和必测计数。旧条目返回 404。 |
| 控制台 | Chromium 3 项最终全部通过，共 16.4 秒。校验公开索引原范围重建、删除和原文件保留，私有检查点独立检索，个人任务引用，受阻运行链接与覆盖未完成，390 px 布局。另一个管理员收回管理员角色后，页面与页头的项目名称、任务内容、来源链接和索引元数据均消失。 |

首次 Chromium 运行通过 2 项。撤权后，独立的页头项目选择器仍保留旧项目名。权限失败时增加项目列表刷新，重新运行相同三项通过。类型检查和生产构建通过，仍有大于 500 kB 的入口文件和 `environment-profiles` 动态导入未独立分块的提示。

以下命令中的 PostgreSQL 集成测试需要设置独立的 `RUNISLE_TEST_DATABASE_URL`，缺少该配置会跳过。自动化脚本创建独立控制台环境。

```bash
go test -p 1 ./internal/platform -run '^TestKnowledgeExcludesSensitiveSources$'
go test -race -p 1 -count=1 -v ./internal/httpapi -run '^TestPostgres(KnowledgePrivateHistory|ProjectKnowledgeRevisionsAndRevocation|NativeMatrixProduct)$'
bash scripts/test-console.sh management-console.spec.ts knowledge-access.spec.ts --grep 'knowledge|save a test target'
```

单元测试覆盖敏感文件和路径、跨行内容，以及普通凭据说明文档正常保留。检索与过滤的适用范围见[使用说明](../docs/WORKSPACE_MERGE_AND_KNOWLEDGE_USAGE.md#控制台检索和重建)。浏览器打开期间约每 5 秒刷新。撤权后服务端所有新请求即时重新鉴权，不保证抹除既有下载、本地副本或数据库备份。
