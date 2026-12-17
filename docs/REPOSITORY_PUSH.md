# 发布已提交的 Git 版本

保存检查点、创建工作分支提交、合并工作副本都不会更新外部仓库。推送仅发送所选 HEAD 可达的提交、树与文件对象。暂存对象、未提交的文件及索引不会因为保存在同一个归档中而一并上传。请审查完整提交历史中是否有敏感内容。

## 部署和授权

1. 运行 `0045` 策略授权、`0046` 凭据引用和 `0047` 推送迁移。在 API 与 worker 上配置同一私有对象目录、受信的 HTTPS 来源和相同的凭据清单。专用 worker 按租户、用户、项目和仓库匹配部署配置。缺少匹配 worker 时请求保持排队，可在首次认领前取消。等待超过批准期限的任务不会发送。
2. 由运维在 `RUNISLE_REPOSITORY_SECRETS_FILE` 绑定项目、仓库 ID、用户、`repository_push` 用途、HTTPS 仓库 URL 和远端名称。在凭据管理中启用该来源。只读探测使用另一个 `repository_probe` 授权。禁止将口令拼入 URL、提交配置、命令行或模型提示。
3. GitHub Cloud 要求先验证仓库的固定提供方 ID，并允许精确的 GitHub 与 API 来源。私有仓库的身份复查需要同名、同一目的地址的独立探测凭据。推送凭据仅供原 HTTPS 仓库使用。自托管服务由运维固定仓库 URL、来源和本地仓库 ID，要求 TLS 证书可信且 DNS 解析符合现有公开地址策略。这里不能推断托管方内部 ID 或自动识别仓库改名。
4. 使用管理员账户打开 Git 工作副本，保存当前代数并释放写入租约。进入“Git 工作分支”，选择“预览推送”。若有多个连接，请明确选择名称。每次只可选择一个完整的 `refs/heads/...` 分支。检查目标地址与实例、仓库、检查点、新旧提交、凭据版本、包体大小及审批摘要。预览只读取远端并校验本地文件。
5. “批准推送”为当前租户、项目、管理员和同一登录密钥签发一次授权，最长 5 分钟，受密钥剩余有效期限制。审批包含来源工作副本、版本、检查点、仓库、远端连接与版本、旧提交和目标提交。此项目同一密钥之前尚未消费的推送批准失效。可刷新并重新登录后撤销，或选择“执行推送”。当前批准在入队时消费，worker 派发时仍需有效。
6. 打开“查看推送操作”跟踪进展。分支为空时会创建它。已有分支仅允许从已证明的祖先提交快进，拒绝强制覆盖、标签、删除分支、批量推送和切换目标。工作副本写者、版本、提交、成员、凭据、项目或远端发生变化都会阻止原请求。

## REST 和 MCP 共用审批

所有 REST 路径相对于 `/api/v1`。变更携带 `Idempotency-Key`。预览与执行支持 `If-Match`，推荐指定带双引号的十进制工作副本版本。签发和撤销批准必须携带该版本。

| 操作 | 请求与结果 |
| --- | --- |
| 查询连接 | `GET /projects/{id}/repository-connections`，仅选择当前仓库且用途为 `repository_push` 的有效连接 |
| 预览 | `POST /repositories/{id}/push-plans`，提供 `project_id`、`workspace_id`、`source_revision`、`destination_ref`、`remote_name`。可使用当前 HEAD、当前检查点 ID 或尚未被覆盖的来源版本。仅有一个绑定时可以省略远端名 |
| 审批 | `POST /repositories/{id}/push-grants`，按原样提交预览响应。服务端重新计算计划，完整一致后返回授权 ID、摘要和 UTC 截止时间 |
| 撤销 | `DELETE /projects/{project}/repositories/{repository}/push-grants/{grant}`，无请求体 |
| 入队 | `POST /repositories/{id}/pushes`，与预览输入一致，返回 202 与操作 ID。MCP 工具 `repository_push` 另需 `repository_id` 与 `idempotency_key`，用 `expected_version` 表示相同版本。调用者不能自行声明确认或填入任意令牌 |
| 状态 | `GET /operations/{operation}` 保留任务结果。`GET /repositories/{id}/pushes/{operation}` 返回业务结果与固定计划。`GET /workspaces/{id}/repositories/{repository}/push-status` 返回当前审批、失效标志与最近一次推送，优先展示未确认项 |
| 核验 | `POST /repositories/{id}/pushes/{operation}/reconcile`，无请求体。只读取原分支，确认远端已指向目标后写入核验记录 |

## 超时和恢复

- 接口回执丢失时用相同用户、密钥、版本、幂等键和参数获取原入队收据。每次授权仅能消费一次，不能对失败的推送调用通用“重试”。
- 已持久化派发标记而未取得最终证明时，状态为 `unknown`。worker 切换、网络中断或进程退出均不会触发第二次写入。未确认、排队或派发中的请求阻止同一租户再次写入同一目标分支，并阻止该项目清理。
- 收到 `PUSH_UNCONFIRMED` 时使用“核验远端”。相同用户在同一个已验证仓库及目的地址下，可用轮换后的授权做只读查验，原审批无法用于重发。核验成功后业务状态为 `confirmed`，原操作的失败记录继续保留。若授权被取消，需要恢复同一目标的读取权限。若项目已经归档，需要先由管理员恢复项目。若分支已指向其他提交，保留未确认标记并由仓库维护者核对历史，不自动重发或强行解除保护。
- `REMOTE_TIP_CHANGED` 或 `NON_FAST_FORWARD` 表示必须先同步、审阅差异并重新审批。接收端明确拒绝时状态为 `rejected`。派发前校验失败为 `failed`。

## 协议范围

使用 [Git Smart HTTP](https://git-scm.com/docs/gitprotocol-http) 的 HTTPS 服务发现与 [receive-pack 协议](https://git-scm.com/docs/gitprotocol-pack) 的单分支比较更新，要求 `report-status` 和兼容的 SHA-1 或 SHA-256 对象格式。响应不允许重定向，引用广告最大 4 MiB，结果最大 64 KiB，单次 HTTP 请求限时 8 秒。按平台已验证 Git pack 限制及租户临时存储配额预留空间。大包可能超时并进入待核验状态。

不运行用户提供的 Git 配置、钩子、SSH 命令或凭据助手。当前不提供 SSH 写入、LFS 上传、子模块递归推送、自动创建 PR 或强制更新。网络只能到达运维核准的 HTTPS 来源。实测范围见[专项报告](../reports/repository-push.md)。
