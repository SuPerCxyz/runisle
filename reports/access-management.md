# 租户与凭证管理验证

2026-12-12，隔离副本，Go 1.26.8、PostgreSQL 17.12、Playwright 1.62.0 Chromium。复用现有成员和 API Key 表，不需要新增数据库迁移。

| 验证 | 实际结果 |
| --- | --- |
| `TestPostgresAccessDirectory` | 通过，5.16 秒。管理员分页、按成员筛选、本次登录标记、异租户与非管理员拒绝、降权后的旧主体拒绝、成员停用与签发并发、恢复后旧凭证仍然失效、过期凭证拒绝、审计 |
| `TestPostgresControlPlaneHTTP` | 通过，4.02 秒。密钥幂等重放、撤权、服务重启和并发配额 |
| `TestPostgresOpenAPIWire` | 通过，4.14 秒。实时与离线 OpenAPI 相同，校验新读接口并拒绝在密钥列表项中出现完整密钥 |
| `TestOpenAPIRegisteredRoutes` | 通过，核对路由及请求参数 |
| `frontend/tests/access.spec.ts` | 通过，5.2 秒。增加成员、角色 CAS 冲突再提交、390 px 布局、一次性显示、关闭回执后无页面和浏览器存储残留、真实请求失回执重放、撤销后认证失败、成员停用恢复和审计 |
| `change tenant quotas and verify the audit record` | 通过，1.6 秒。配额编辑、服务端读回和审计 |

设置指向独立测试库的 `RUNISLE_TEST_DATABASE_URL` 后，数据库复验命令为 `go test -race -count=1 ./internal/httpapi -run '^TestPostgres(AccessDirectory|OpenAPIWire|ControlPlaneHTTP)$'`。本次用时 14.383 秒。未配置该变量时，相关数据库用例会跳过。

控制台复验命令为 `bash scripts/test-console.sh access.spec.ts management-console.spec.ts --grep 'manage membership|change tenant quotas'`。本次生产构建和 TypeScript 检查通过，2 项 Chromium 共 7.9 秒。仍有既有的入口包较大和 `environment-profiles` 动态导入警告。使用独立测试租户和一次性凭证，不保留含密钥的截图。

密钥轮换和成员操作见 [使用手册](../docs/ACCESS_MANAGEMENT.md)。此处未验收外部 Secret 引用解析、自定义权限模型和丢失全部管理员密钥时的恢复。

## 主目录合入验证

2026-12-12，`pnpm --dir frontend typecheck` 和 `bash scripts/test-console.sh tests/access.spec.ts` 退出 0。使用新建的隔离 PostgreSQL 和服务，Chromium 两项通过，共 16.6 秒。验证了 390 px 布局、角色冲突、签发、失去响应后的幂等重试、审计和恢复成员时不复活原密钥。第二名管理员把当前管理员降为只读时，页面在下次授权检查收到拒绝，收起仍打开的签发回执。再次恢复管理员并重试查询后，密钥列表恢复，原回执不再出现。服务端读列表在事务内重新校验成员和密钥。角色变更后，已在浏览器中显示的内容最多保留到下一次查询，外部已复制的内容无法远程撤回。
