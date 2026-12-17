# 仓库地址与身份回归

## 验证条件

迁移至 `0048_repository_aliases.sql` 的一次性 PostgreSQL 17.12 数据库，Go 竞态检测，REST、MCP 新旧协议和单工作进程 Chromium。上游使用合成响应与进程内 HTTPS 回环测试服务。生产路径未启用测试传输或回环豁免，未访问真实私有仓库。配置与使用见[仓库地址](../docs/REPOSITORY_ALIASES.md)。

## 实测结果

| 入口 | 结果 | 业务效果 |
| --- | --- | --- |
| `internal/platform` 定向竞态测试 | 6 项通过，1.937 秒 | 稳定仓库 ID、受信别名、授权、过期、离线恢复、上游拒绝与证据竞争 |
| `internal/httpapi` 定向竞态测试 | 4 项通过，17.831 秒 | REST 登记、双协议 MCP 解析、远端选择、会话绑定、OpenAPI |
| `scripts/test-console.sh` | 2 项通过，5.8 秒 | 管理员界面登记、修改、撤销及 REST 确认匹配变化，390 像素窗口，私有连接轮换与撤销 |
| `pnpm --dir frontend typecheck` 及构建 | 通过 | 原有约 684 kB 主块和环境配置模块混合导入警告仍在 |

## 向量与证据

- GIT-001、002、004、006。`TestRepositoryAliasSecurity`、`TestPostgresRepositoryAliasesAdminAndSession`、`TestGitHubIdentityRequiresMatchingProviderEvidence` 和 `TestPostgresConnectorRemoteChoice` 核对已验证 SSH/HTTPS 表示、未登记别名、非标准端口、路径大小写、Fork 和上游、多条读取地址以及推送地址排除。
- GIT-012、014、016。`TestPostgresRepositoryAliasesAdminAndSession` 模拟已登记远端超时，离线解析未出网，从检查点打开其他工作区。新来源与现有会话冲突不切换。`TestPostgresRepositoryAliasesHTTPMCP` 用真实 REST 与 MCP 调用验证外租户无候选、同仓库多项目消歧和撤销生效。`TestPostgresSessionRESTMCP` 验证会话协议。
- GIT-029、030。`TestPostgresRepositoryAliasesProviderTransfer` 检查同 ID 改名先核对地址版本，初次登记 ID 与用户确认值不符被拒，旧 URL 被不同 ID 重用时返回 `REPOSITORY_IDENTITY_CHANGED`，新地址仍保留，未覆盖项目。`TestPostgresProjectIdentityRequiresVerifiedGitRepository` 确认仅有提示不足以绑定未经验证的仓库。
- `TestPostgresRepositorySecretProviderIdentity` 校验同一私有连接先成功、后收到 403，旧证据随后无法匹配。重新授权后，迟到的失效请求不能删除较新的证据。若新拒绝先到且还没有旧记录，迟到的旧成功同样不能恢复匹配。此次补测 3 项平台竞态用例通过，耗时 1.787 秒。停用自托管来源时，旧地址和直接身份证明同时失效。
- `TestPostgresOpenAPIWire` 检查请求与响应。浏览器用例位于 `frontend/tests/repository-aliases.spec.ts` 和 `frontend/tests/repository-secrets.spec.ts`，测试开关为 `RUNISLE_UI_TEST_REPOSITORY_SECRETS=1`。

## 未验证边界

管理员核实映射依赖登记人正确核对自托管实例，系统不连接 SSH，也未实测真实 GitHub 或第三方自托管服务。GitHub 远端拒绝、转让和地址冲突由服务层测试验证，浏览器测试覆盖自托管映射与凭据管理。服务商地址证据具有最多五分钟的有效窗口，在外部变更后应主动复核。地址身份不证明远端写权限、工作区同步完成或跨节点持久性。

