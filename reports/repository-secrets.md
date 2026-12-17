# 私有仓库凭据与探测验收

2026-12-12 在隔离目录、临时 PostgreSQL 17.12 与临时 TLS 服务验证迁移 0046。接口与部署参见[使用说明](../docs/REPOSITORY_SECRETS.md)。原始 132 个 MCP 工具合同未修改。

| 范围 | 实际结果 |
| --- | --- |
| 文件与权限 | `TestRepositorySecretCredentialsRejectUnsafeFilesAndDestinations`、`TestRepositorySecretManifestIsolation` 拒绝软链接父级、硬链接、多余权限、目标漂移与未授权的 GitHub API origin。 |
| 网络 | `TestPostgresRepositorySecretTLSRotation` 在临时 TLS 服务验证固定身份认证、Git 引用、未找到的 ref、401、403、404、503 和重定向。重定向未产生第二次请求。反射值未出现在返回结果、历史或审计。 |
| 身份 | `TestPostgresRepositorySecretProviderIdentity` 把两个固定的 GitHub 请求限定到测试专用 HTTPS 夹具，验证 API 身份和空仓库读取。稳定 ID 改变后未发送第二次 Git 读取。撤销后重放原身份验证被拒。 |
| 生命周期 | `TestPostgresRepositorySecretGrantEpoch`、`TestPostgresRepositorySecretExpiredWhileBlocked` 覆盖权限删除后重建、旧 Key、凭据被替换、授权行锁等待期间过期，过期后没有网络请求。并发轮换只有一个成功，旧版本不能操作新引用。 |
| REST 与 MCP | `TestPostgresRepositorySecretsHTTPMCP` 通过 HTTP、MCP 现代 HTTP 和旧版 stdio 访问同一 PostgreSQL。生产子进程对回环地址返回不可达，旧引用在两种协议下拒绝。`TestPostgresOpenAPIWire`、访问目录、Git 来源和项目身份回归通过。 |
| 控制台 | `RUNISLE_UI_TEST_REPOSITORY_SECRETS=1 bash scripts/test-console.sh tests/repository-secrets.spec.ts --workers=1` 通过。Chromium 操作启用、项目探测、轮换、历史、撤销、重新登录并与 REST 和审计结果核对，390 像素宽度无全页横向溢出。 |

第一轮 `go test -race` 运行 10 个关联用例全部通过，第二轮 4 个用例通过，包括 2 个新增用例和 2 个回归。定向 Chromium 1 项通过，用例耗时 3.6 秒。前端类型检查及构建通过。构建仍报告入口块大小与环境配置页面的动态导入提示。

没有使用客户仓库、真实第三方托管账户或 SSH 连接。测试代码使用专门的回环 TLS 服务与临时认证材料，不提供生产回环、代理或 TLS 豁免配置。凭据探测不等同于已验证第三方真实账户、私有 fetch、LFS、子模块或推送。
