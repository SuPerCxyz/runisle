# 日常运维

**恢复前隔离并按当前授权重施撤权。** 旧管理员、API Key、项目权限、Secret 引用和待执行操作可能随数据库回滚。先按[隔离恢复](ISOLATED_RESTORE.md)关闭独立写入者，核对旧任务和已撤销权限，确认审批摘要及实际磁盘归属再恢复对外访问。

| 操作 | 入口 | 检查 |
| --- | --- | --- |
| 确认服务状态 | `bash scripts/control-plane.sh compose STATE_DIR ps` | API 与 PostgreSQL 健康。`/readyz` 返回 204。 |
| 追踪后台操作 | 管理台「操作」或 `GET /api/v1/operations/{id}` | 读取实际 operation 状态和错误。使用资源详情核对业务状态。 |
| 对账运行资源 | 沙箱详情「核验运行状态」，或 `POST /api/v1/sandboxes/{id}/reconcile` | 查询 Provider 观测、就绪时间和已验证的终止回执。 |
| 收集运行日志 | `bash scripts/control-plane.sh compose STATE_DIR logs --tail=40 api worker db` | 按请求或操作 ID 查找。Native Host 另查对应 systemd 服务。 |
| 轮换凭据 | 用有效管理员签发新 key | 用新 key 访问 `/api/v1/me` 后撤销旧 key。 |
| 保留和恢复项目 | `control-plane.sh backup` 与 `restore` | 新栈核对租户、项目版本、工作副本和导出字节。备份开始时间对应本轮恢复点。 |
| 卸下控制面 | `bash scripts/control-plane.sh compose STATE_DIR down` | 对应 API、worker、数据库容器和网络移除。状态目录和数据库卷保留。 |

采集租户操作指标时，向受信地址的 `/metrics` 提交该租户管理员的 Bearer 凭据。将备份、证书与凭据分别保存在受控位置。 [状态目录与备份恢复](DEPLOYMENT.md#离线备份与恢复演练)

升级前用原版本对独立备份做恢复演练，记录固定镜像、凭据引用及被验证的检查点摘要。维护窗口冻结所有使用相同数据库和对象目录的写入者。保留原部署与版本锁，以便需要回退时启动对应的新恢复栈。 [部署手册](DEPLOYMENT.md) · [排障](TROUBLESHOOTING.md)

## 重试和取消后台操作

用原操作 ID 查询进度及资源状态。下一步按实际业务回执决定。

- 确认可重试的失败，先读取操作 `version`。向 `POST /api/v1/operations/{id}/retry` 发送带双引号的版本头 `If-Match` 以及新的 `Idempotency-Key`。响应丢失时使用相同版本及幂等键重放。重试沿用同一个操作 ID。若收到 `STALE_VERSION`，重新查询当前操作和资源。
- 操作尚未开始时可尝试 `POST /api/v1/operations/{id}/cancel`，使用独立幂等键和当前版本。`cancel_requested` 表示还在等待 worker，只有终态或资源回执才说明实际结果。卷已派发、文件删除或启停已被 worker 认领后，即使重试回到排队状态，也不能通过取消丢弃旧回执。
- 卷为 `uncertain` 时先按[本机卷排障](LOCAL_VOLUMES.md)核对原 Host 和文件身份，保留原卷与占用。撤权后的 worker 只能观察已派发卷的确切回执。引用缺失或仍无法确认时禁止重新分配。
- 用 `GET /api/v1/events?after=序号` 查看后续事件，审计权限允许时通过 `GET /api/v1/audit-logs?limit=50` 返回的 `next_cursor` 继续翻页。按操作 ID、请求 ID 和状态核对同一次变更，管理员可从 `/metrics` 读取租户内各状态的操作数。

若 worker 在首次派发之前反复失去租约，操作最终失败时卷仍可能保留占用。核实没有在途请求且原 Host 身份一致后，由仍有权限的原用户或管理员重试同一操作。保留原操作与回执用于核对。
