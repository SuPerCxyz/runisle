# 管理私有仓库凭据

## 适用范围

部署人员在各 API、Worker 和 MCP stdio 实例的私有目录提供文件。租户管理员只能启用、轮换和撤销已登记的引用。只有指定账户在指定项目和仓库上可使用连接。项目使用者需为有效租户管理员、项目所有者或项目编辑者。推送还有独立的审批授权。

探测仅使用 HTTPS。私有连接固定一个完整地址，不能传入另一个远端、SSH 命令、用户名、文件名或 secret 值。GitHub Cloud 的固定地址使用小写的 `https://github.com/owner/repository.git`。API 与 Git 域名必须同时获准。自托管服务保留地址大小写、路径、端口与后缀。Git 智能 HTTP 探测结果不会自行建立项目身份。

## 准备部署

1. 配置非 root 服务账户。启用迁移 `0046_repository_secret_refs.sql`，保持 API、Worker 和 MCP stdio 的私有挂载和来源策略一致。未设置 `RUNISLE_REPOSITORY_SECRETS_FILE` 时不会启用私有凭据。旧 `secret_refs` 记录不会自动获得新权限。
2. 通过已有 Connector 在项目登记 Git 仓库，或按[授权读取](REMOTE_FETCH.md#首次从远端导入)为未同步仓库启用受控导入。确认项目、仓库、租户和实际使用者的 ID。向托管方申请专用最小权限凭据。`repository_probe` 仅用于查询身份和读引用，`repository_push` 必须使用另一个凭据。不同用途、账户、项目或仓库均应使用独立凭据。
3. 使用部署密钥管理设施将各凭据分别写入服务账户独占的文件。最终目录权限 `0700`，文件 `0600`，属主为服务账户。清单和凭据均使用绝对路径，禁止路径任一层软链接、文件硬链接或特殊文件。凭据文件内容为单条 20 至 4096 个可打印非空格 ASCII 字符，可附单个换行。不要把凭据值放进命令行、环境变量、清单、日志、仓库、截图或工单。
4. 设置 `RUNISLE_REPOSITORY_PROBE_ORIGINS`，按逗号分隔准确的 HTTPS origin。示例 `https://git.example.invalid:8443`。GitHub Cloud 使用 `https://github.com,https://api.github.com`。生产路径只连接允许的公网地址，拒绝私网、回环及保留地址。禁用代理、自动跳转和重定向凭据转发，不允许跳过 TLS 校验。程序通过 `/proc/self/exe` 启动非 root 子进程，使用空环境、私有管道和固定请求，按最早到期的凭据、API Key 或 12 秒预算停止探测。
5. 将 `RUNISLE_REPOSITORY_SECRETS_FILE` 指向同样受保护的 JSON 数组文件，最多 512 个来源，总计不超过 512 KiB。以下全部为演示数据。请使用实际的已授权记录和服务私有挂载，保持源 ID 不含个人信息或敏感片段。

```json
[
  {
    "source_id": "origin-read-2026",
    "tenant_id": "tenant_example",
    "user_id": "user_example",
    "project_id": "project_example",
    "repository_id": "repo_example",
    "repository_url": "https://git.example.invalid:8443/Team/App.git",
    "remote_name": "origin",
    "purpose": "repository_probe",
    "username": "service-reader",
    "token_file": "/run/secrets/repository/origin-read",
    "expires_at": "2027-01-01T00:00:00Z"
  }
]
```

6. 在维护窗口依次更新所有相关实例并重新启动，确认服务就绪。新清单只登记候选项，启用前不会向目标发送请求。服务启动时读取清单，每次使用重新校验凭据文件、授权范围及版本。原地替换文件内容会使当前连接不可用。轮换应新增来源，原文件保留至旧引用成功关闭。

## 使用与撤权

- 管理员进入 **租户设置 → 仓库凭据 → 启用引用**，核对使用者、项目、仓库、用途、准确远端与到期时间。`secret_ref` 是历史记录的稳定 ID，`credential_connection_id` 指向一次授权版本。
- 被授权用户在项目详情的 **我的私有仓库连接** 中查看个人读取连接，选择 **探测私有远端**。系统区分无法访问、拒绝、需要认证或找不到、空库、有引用与未知响应。未验证的私库 404 不代表仓库不存在。验证过的 GitHub 地址可进一步登记官方仓库 ID。探测不会执行 fetch、推送或切换工作副本。
- MCP `repository_probe` 或 `POST /api/v1/repositories/probe` 可传 `repository_id` 和 `credential_connection_id`。`check_remote` 为 `true` 才访问远端。若填写 `repository_url`，它必须与授权地址一致。REST 可使用 `ref=refs/heads/main` 检查单个引用。私有仓库不返回分支名列表或上游响应正文，避免第三方把凭据反射到控制台。
- 轮换时使用同一使用者、项目、仓库、远端名称、完整 URL 与用途的新来源和新凭据。旧连接立即失效，相关审批须重新申请。撤销不可恢复，需要重新登记新来源。租户角色发生变动、项目编辑权限撤销或重建都不会让旧授权重新生效。撤销平台引用后仍须在托管方撤销上游凭据。
- 在 **版本历史** 核对生效与结束时间。在 **审计日志** 按 `secret.create`、`secret.rotate`、`secret.revoke`、`secret.probe` 对照引用或连接 ID。管理员保留已关闭和失效版本的审计元数据，项目成员仅见自己的当前可用连接。无权来源不会出现在候选列表。

## REST 操作

均在 `/api/v1` 下。写请求使用 `Idempotency-Key`。轮换与撤销还需发送当前版本的带引号 `If-Match`，如 `"1"`。变更后重新读取当前记录，旧幂等请求不会恢复旧授权。

| 操作 | 路径 | 输入或结果 |
| --- | --- | --- |
| GET | `/secret-sources` | 管理员查看本租户可选来源 |
| POST | `/secret-refs` | 仅 `{"source_id":"origin-read-2026"}` |
| GET | `/secret-refs` | 当前或最后撤销的引用，按 `cursor` 和 `limit` 分页 |
| GET | `/secret-refs/{id}` | 单个引用和当前版本 |
| GET | `/secret-refs/{id}/versions` | 分页获取版本历史 |
| POST | `/secret-refs/{id}/rotate` | 指定新的 `source_id` |
| DELETE | `/secret-refs/{id}` | 不带请求体 |
| GET | `/projects/{id}/repository-connections` | 个人可用连接 |
| POST | `/projects/{id}/repositories/{repository}/verify` | `repository_url` 和可选的 `credential_connection_id` |

`CREDENTIAL_UNAVAILABLE` 时检查来源清单部署一致性、文件权限、到期时间和角色变化。`CREDENTIAL_CONFLICT` 时检查是否已登记相同用途和目标，或重复使用历史来源、凭据。`STALE_VERSION` 时重新读取版本再核对操作。切勿把凭据写进故障报告。
