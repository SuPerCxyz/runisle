# Git 来源探测与同步计划

本机 Connector 暂存 Git 文件清单和 pack 后，可直接导入或先审阅固定差量。打开已发布版本和探测 Git 远端是独立操作。

Connector 会保留每个 remote 的 fetch 和 push 地址。若新会话只提交多个 remote，服务返回 `ambiguous`，可指定已授权的项目 ID，或在 `hints.repository_url` 中指明所选 fetch 地址继续核验。未知 Git 服务的路径区分大小写。选择地址后仍需受信证明才能直接匹配项目。

## 探测已授权的来源

Git 项目详情的「Git 来源探测」同时显示平台匹配与远端状态。可按项目登记的仓库 ID 查询，也可填脱敏 HTTPS URL。启用远端查询时可填写 `refs/heads/...`，服务端按允许列表执行。

在「当前项目版本」展开任一 Git 或目录来源的「查看来源文件」，可以按相对路径筛选文件、链接及删除记录，并核对保存的字节数和 SHA-256。清单取自界面显示的固定项目版本。

`repository_probe` 接受项目内仓库 ID 或远端地址。只传仓库 ID 可读取当前主体能访问的已登记仓库状态。未请求远端检查时返回 `not_checked`。在服务端设置 `RUNISLE_REPOSITORY_PROBE_ORIGINS`，用逗号分隔精确 HTTPS origin。远端检查只连接允许列表的公开可路由地址，保持 TLS 验证，拒绝跳转和带凭证的地址。它只获取 Git Smart HTTP 的 `upload-pack` refs 广告。REST `POST /api/v1/repositories/probe?ref=refs/heads/main` 可检查一项指定 ref。

GitHub Cloud 身份验证需同时允许 `https://github.com` 和 `https://api.github.com`。向 `POST /api/v1/projects/{id}/repositories/{repository}/verify` 提交已有来源的 `repository_url` 与幂等键，从 GitHub API 校验稳定数字 ID 和 canonical 路径。私有凭据和自托管实例的受信映射见[凭据](REPOSITORY_SECRETS.md)与[别名](REPOSITORY_ALIASES.md)。仅授权探测无法读取对象。为已登记来源单独配置[远端只读分支](REMOTE_FETCH.md)后，在会话中选择「从 Git 引用创建副本」。SSH 地址映射不会执行 SSH 探测，旧路径跳转仍需拒绝并复核目标。

## 审阅后应用 Connector 版本

在 Git 或多来源项目详情打开「Git 同步计划」，填入同一账号执行 `git-stage` 得到的 `manifest_id`，点击「审阅计划」。可展开新增、修改、删除、挂载冲突和缺件清单，核对项目基线与待上传字节。需稍后继续时，记下同步计划 ID，在「计划来源」选择「打开已有计划」。

确认内容后点击「应用计划」和「发布 Git 来源版本」。操作链接可查询持久化结果，项目详情会显示新的聚合版本。已有工作副本保留原基线。若项目已经更新，请从当前项目版本重新暂存并生成计划。缺少对象时先用 Connector 补传，挂载相冲突时调整暂存的挂载目录。

- 调用 MCP `repository_sync_plan`，传入项目 ID、暂存结果的 `manifest_id` 作为 `source_manifest_id`、暂存时返回的 `expected_version` 作为 `base_generation`，以及可选的项目仓库 ID 和固定 HEAD。REST 对应 `POST /api/v1/projects/{id}/repository-sync-plans`。
- 查询 `GET /api/v1/sync-plans/{id}` 查看相同记录。计划区分内容改动、删除、挂载冲突和当前缺失对象。对象在暂存时已验证，因此正常情况下缺失字节为零。报告缺块时通过当前项目的已授权上传会话恢复对象。
- 使用 `repository_sync_apply` 应用计划，或向 `POST /api/v1/sync-plans/{id}/apply` 发送项目版本和幂等头。服务端复核基线、对象完整性、挂载关系及项目写权限。成功后返回固定聚合版本，不改写正在使用的工作区。
