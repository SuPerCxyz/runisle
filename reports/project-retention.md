# 项目保留与授权删除验收

本轮仅在独立 PostgreSQL 容器、临时私有对象目录和临时测试租户执行。没有使用用户数据，未修改远端仓库。操作见[项目保留与删除手册](../docs/PROJECT_RETENTION.md)。

| 验收路径 | 实测结果 |
| --- | --- |
| PostgreSQL 竞态检测，项目保留和 MCP 共享操作 | 两项通过，13.192 秒，其中项目保留 5.78 秒 |
| PostgreSQL 竞态检测，MCP 双协议 HTTP 和 stdio、会话及归档后恢复、工作区存储 | 四项通过，24.125 秒 |
| Chromium 定向控制台测试 | 一项通过，单项 6.9 秒，测试进程报告 7.4 秒 |
| TypeScript 和前端构建 | 通过，仍有既有入口体积和环境配置模块混合导入警告 |

验证覆盖已发布两个版本、工作副本与已保存检查点的项目，另一个项目持有相同摘要。活跃写租约可见。无授权、伪造确认、任意令牌、其他租户、查看者、同一主体其他 Key、失效摘要、版本冲突和已撤销授权均被拒绝。排队后授权过期无法进入保留阶段。REST 与 MCP 重放同一幂等请求只得到同一操作。项目进入保留后直接读取、旧操作、历史创建回执、工作副本及上传入口被拒绝。取消恢复后原版本可读。

只把测试租户指定保留行的时间调到过去，验证到期后取消被拒，显式吊销阻止回收，已生效策略下凭据自然到期允许按期执行。独占对象的合成硬链接使回收延迟，解除该测试链接并触发队列重试后，独占字节消失，历史检查点和审计仍存在。另一项目的共享字节完整并成功创建工作副本。审批后新增共享引用会阻止原删除请求。测试过程中修正了按墙钟排序可能取到旧请求和预览读取导致到期行被跳过的问题。

浏览器从归档项目进入保留页，验证默认 7 天、非法值拒绝、修改为 14 天、审批、跨租户复验失败隐藏旧审批与摘要、重试、撤销、安排删除、UTC 取消时限、390 像素宽度列表重新进入、取消及恢复使用。保留期按天的自然流逝和外部备份恢复不在该定向测试内。正式备份保留遵循独立部署策略。

复验需要隔离数据库和已构建的测试二进制。

```bash
go test -race -count=1 -run '^TestPostgres(ProjectDeletion|MCPSharedOperations)$' ./internal/httpapi
go test -race -count=1 -run '^TestPostgres(MCPTransports|SessionRESTMCP|SessionCheckpointRestoreAndArchivedBinding|WorkspaceStorageHTTP)$' ./internal/httpapi
bash scripts/test-console.sh project-deletion.spec.ts
```

0045 组合版增加独立卷引用阻断。项目预览、提交审批、派发和实际回收共用同一引用检查。跨组件测试 `TestPostgresNativeVolumes` 核对原卷、备份、恢复盘全部列入清单。项目保留流程不能代删这些内容。参阅[卷使用手册](../docs/LOCAL_VOLUMES.md)。
