# 登记、核验与撤销仓库地址

## 配置边界

在所有控制面、工作进程和 MCP 实例启用迁移 `0048_repository_aliases.sql`。服务以非 root 用户运行。为 `RUNISLE_REPOSITORY_PROBE_ORIGINS` 配置相同的受信 HTTPS 来源，如 `https://git.example.invalid:8443`。GitHub Cloud 要同时启用 `https://github.com` 和 `https://api.github.com`。生产探测使用隔离子进程、固定 HTTPS 请求和系统信任根，拒绝私网、回环、自动重定向及代理。私有仓库单独配置[读取凭据](REPOSITORY_SECRETS.md)。

先用 Connector 在项目登记 Git 来源。在项目详情「仓库地址与历史」核对当前仓库 ID、稳定身份、地址版本、登记时间、期限与状态。记录只提供识别依据，读取代码、同步、推送和切换会话各有自己的授权。

## 管理员核实的自托管仓库

1. 租户管理员通过受信渠道核对实例和稳定仓库 ID，选择「登记自托管仓库」。填写本项目仓库 ID、实例 ID、稳定仓库 ID、准确的 HTTPS 地址和到期时间。可逐行登记最多 16 个精确 SSH 地址，例如 `git@work-git:team/App.git` 或 `ssh://git@git.example.invalid:2222/team/App.git`。
2. 点击「确认可信映射」。系统同时建立一条带期限的项目身份。大小写、端口、后缀和路径逐字匹配。服务只用登记的 HTTPS 地址探测 Git 引用，不执行 SSH、不读取调用者 SSH 配置，也不验证 SSH 登录。
3. 仓库改名后，从对应记录选择「更新地址」，复核实例和稳定仓库 ID。旧地址立即停用。若旧地址已由其他仓库接管，先撤销原映射并登记另一仓库，禁止借改名覆盖稳定 ID。
4. 在「项目身份」撤销对应记录，刷新后可查看历史。过期、撤销、停用来源均无法通过旧地址或旧证明匹配。重新启用来源前核实旧映射仍可信，永久停用应撤销对应身份。

## GitHub Cloud

在「Git 来源探测」选择项目仓库并填写允许的 HTTPS 地址，勾选连接远端。私有仓库使用「我的私有仓库连接」的「探测私有远端」。探测成功后选择「验证仓库身份」，核对本项目仓库 ID、当前与目标地址、服务商仓库 ID，确认登记。首次登记后在「项目身份」绑定「已核验 Git 仓库」，服务实例填 `github.com`。已有稳定 ID 的仓库只能更新到同一 ID 的新地址。私有仓库变更地址时，先由管理员按新地址轮换读取凭据。

服务商身份依赖 GitHub API 的 ID、标准路径、HTTPS 和 SSH 地址一致。旧地址返回其他仓库 ID 时，系统记录冲突，停止使用该地址，返回 `REPOSITORY_IDENTITY_CHANGED`。原代码与工作区保持原归属。明确拒绝访问或核验失败后，请复核账号、地址、连接版本与权限后重试。401 和 404 不能证明仓库不存在。管理员映射和服务商 API 证据分别展示。

## REST 与 MCP

以下路径使用 `/api/v1` 前缀。写入使用 `Idempotency-Key`，项目变更另带项目当前版本 `If-Match`。若地址或项目版本已变，重新读取并核实后再提交。

- `GET /projects/{id}/repository-aliases` 以 `limit`、`cursor` 分页，可按 `repository_id` 筛选。首条未被替代的记录提供当前 `alias_id`。
- `POST /projects/{id}/repositories/{repository}/aliases` 由管理员提交 `provider_instance_id`、`provider_repo_id`、`repository_url`、可选 `ssh_aliases` 和 `expires_at`。更新还需提交 `previous_alias_id`。
- `POST /projects/{id}/repositories/{repository}/verify` 提交 `repository_url`、可选 `credential_connection_id`。控制台提交 `expected_provider_repo_id` 锁定展示的 ID，已有地址另带 `previous_alias_id`。跨地址修改必须核对上一版本。
- `DELETE /projects/{id}/identities/{identity}` 撤销项目身份。历史仍可审计。
- `repository_probe` 或 `POST /repositories/probe` 只有明确传 `check_remote=true` 才发起网络访问。`project_resolve` 与 `POST /projects/resolve` 只使用有权读取的登记信息和已有证明。多条读取地址需要指定选择，推送地址不参与读取匹配。
- 服务商 URL 解析还要求相同租户、用户、API Key 和有效读取连接的近期证据，有效期最长五分钟。历史升级时仅保留地址，使用者需要重新探测。精确项目 ID、已绑定会话或已授权检查点仍可独立打开。会话与新来源冲突时，先核对旧工作区保存状态，再按会话版本显式切换。

