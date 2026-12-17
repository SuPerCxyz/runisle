# 外部应用身份验收

验证使用临时 PostgreSQL 17.12、仅供测试的独立租户、临时 Ed25519 公私钥、内存中的合成声明和本机 Chromium。没有访问客户签发方、测试网址或远端仓库。示例程序通过本机临时目录运行，详情见[使用手册](../docs/APPLICATION_IDENTITIES.md)。本轮没有评估生产签发方的签发权限、私钥保护或密钥分发。

## 服务与权限

在隔离数据库设置 `RUNISLE_TEST_DATABASE_URL` 后，从代码根目录执行以下定向回归。

```bash
go test -race -count=1 -v ./internal/httpapi -run '^TestPostgres(ApplicationIssuer|RegisteredConnectorSessions|ProjectIdentityBindProofs|OpenAPIWire|ProjectDeletion)$'
bash scripts/test-console.sh tests/application-issuer.spec.ts --workers=1
```

- 首轮前四项数据库测试通过，耗时 19.470 秒。覆盖新 API 的 OpenAPI 描述、目录连接器、原有身份绑定、REST 与两版 MCP、应用身份和项目选择。
- `TestPostgresApplicationIssuer` 拒绝无权登记、保留命名空间、同租户命名冲突、重复公钥和无效公钥。拒绝伪签、过期、未来签发、不同项目或版本、错误受众、不同签发方和重复 nonce。相同幂等键可取回有效证明，新的幂等键不能重复使用同一声明。
- 不同项目可有相同测试地址。只有正式绑定的身份能命中，两个受权项目共享一个应用时需显式选择。另一租户和无权成员得到空候选集。签发命名空间隔离，变更测试地址不会切换项目，也不会使测试目标通过验证。会话不会因此自行创建沙箱，数据库无新增推送和推送批准。
- 解除项目关联、吊销签发方、换钥和到期后验证旧证明失效。原绑定与会话幂等请求不能绕过吊销。签名、应用原始 ID 和 nonce 未出现在受测的幂等响应或审计记录中。
- 追加删除保留期回归时，首次把测试保留日期调至过去后只等了七秒，未触发每分钟一次的清理。按既有删除用例重启测试 worker 触发初始扫描，未修改生产定时器。随后 `TestPostgresApplicationIssuer` 和 `TestPostgresProjectDeletion` 在竞态检测下分别通过，耗时 5.20 和 5.74 秒，合计进程耗时 12.010 秒。保留中吊销签发方改变审批清单，旧删除决定进入 `blocked`。旧项目版本不能撤回删除。按当前版本撤回再恢复，旧身份仍然失效。

## 浏览器

首次用例在整页跳转后等待按钮超时。控制台登录凭据仅存于内存，修正用例以在每次整页跳转后重新认证。定向 Chromium 复测通过，单项耗时 3.5 秒，总耗时 4.0 秒。管理员登记签发方、项目导入临时文件、证明响应禁止缓存、页面无签名回显。吊销后核实项目详情与 API 均显示已撤销，项目修订未改变。390 像素视口下设置页和项目详情无水平溢出。构建仍有入口体积与环境页静态导入影响分块提示。

与本轮配套的[目录身份和跨会话](connector-identity.md)、[代码库来源和身份](repository-aliases.md)、[项目删除保留](project-retention.md)各有独立验证边界。
