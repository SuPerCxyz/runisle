# 排障

| 现象 | 检查与恢复 |
| --- | --- |
| 存储绑定不符或旧卷缺失 | 停止该部署，核对实际挂载、状态目录和对象属主、原卷归属及 PostgreSQL 集群标识。不得接受重建已有卷的交互提示。无法恢复原物时从可信备份恢复到全新目录，避免在旧路径初始化。 [单机恢复](ISOLATED_RESTORE.md) |
| 恢复后无端口或无法解除隔离 | 受限模式仅允许容器内 `reconcile`，无宿主端口。若存在 `restore-pending`，检查恢复失败原因并换新目录。若有 `recovery-isolated`，先核对备份之后撤销的权限、旧任务、审批以及实际写入者，重新执行 `review`。清单摘要变化后必须重新复核。 [逐项操作](ISOLATED_RESTORE.md) |
| 控制台打不开，或 API 未就绪 | 用部署脚本查询 `compose STATE_DIR ps` 和 API、worker、数据库日志。核对状态目录权限、应用数据库连接和 API 发布的回环端口。远程入口还需核对证书、代理目标和允许的 MCP Origin。 [HTTPS 与日常操作](DEPLOYMENT.md#https-与日常操作) |
| Session 返回 `needs_sync` | 读取返回的同步计划。用 Connector 从已授权目录发布缺少的内容，然后以新幂等键和已发布的固定版本重试。 [本地 Connector](CONNECTOR_USAGE.md) |
| 环境返回 `needs_revalidation` | 查看原计划标明的作用域、依赖变化与证据，重新探测所需镜像或解析计划。通过固定计划启动后核对 Guest、工具、镜像及工作区就绪。 [镜像计划](CONTROL_PLANE_USAGE.md#镜像目录与固定环境计划) |
| 工作区返回 `WORKSPACE_BUSY` | 查找原 Sandbox 或写入者。先保存检查点并确认释放租约。Guest 已失联时先核验其所属 Provider 的运行状态，或由已确认的检查点创建独立副本。 [恢复操作](CONTROL_PLANE_USAGE.md#备份恢复与导出工作区) |
| 操作停在 `pending` | 核对 worker 是否运行以及它与 API 是否使用相同数据库、对象目录和 Runtime 配置。恢复 worker 后读取原操作 ID。 [Compose 运维](OPERATIONS.md) |
| E2B 沙箱停在 `KILLING` 或 `UNKNOWN` | 读取终止回执并发起核验，确认 API 和 worker 能访问同一 Embed 团队。工作副本可从最后一个已确认的检查点继续。 [运行状态检查](CONTROL_PLANE_USAGE.md#api-验证路径) |
| Native 沙箱无法启动 | 在已授权的计算节点检查 `/dev/kvm`、Host Agent 日志和私有 socket 所有权，核对运行制品摘要、Jailer cgroup 委派及专用 UID/GID。 [Native 安装及复验](NATIVE_RUNTIME.md) |
| 必测浏览器组合显示 `blocked` | 展开矩阵预览，检查固定目标、镜像、框架和浏览器版本。远端组合需要相符且已探测的浏览器 Provider。 [WebDriver 配置](WEBDRIVER_USAGE.md) |
| 恢复目录中出现 `restore-pending` | 保留失败证据，核对数据库和对象归档的完整性。在新状态目录重试原备份。 [离线恢复](DEPLOYMENT.md#离线备份与恢复演练) |
