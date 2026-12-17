# 项目身份签章与受信测试注册表验收

验证使用临时 PostgreSQL 17.12、同一服务上的 REST 和 MCP 两个协议版本，以及隔离控制台的 Chromium。Ed25519 签发方仅用于当前测试。密钥对由测试程序临时生成，无生产注册表、真实远端或用户凭据参与。

| 场景 | 验证结果 |
| --- | --- |
| PE-004 | 两个同名无代码项目的初始内容一致。清单签章解析到指定项目，MCP 会话显示该项目。跨租户和无项目权限用户得到空候选。 |
| PE-005 | 篡改签章、替换隔离数据库中的登记公钥、撤销、同一幂等键重放均无法复用被撤回的证明。弱名称只产生待选择结果。新签名保留同一项目修订对应的身份指纹。没有创建沙箱或推送授权。 |
| PE-006 | 在受信注册表登记 `synthetic-suite-1`，签名交换、MCP 绑定、REST 和 MCP 解析同一目标项目。拒绝非 `target_only`、冒用应用公钥、跨用途、过期、旧 nonce、跨主体、并行归属冲突和同一秒撤回前的声明。吊销后指明旧身份重新签发，可受控迁移和换钥。项目解析不访问远端，未配置 Git 出口且租户没有探测记录。`project_resolve` 合同不返回单独的 `remote_check_status`，该状态仅由仓库探测等接口提供。 |
| PE-007 | 原有内部注册路径回归。上传文件的自声明套件 ID 不会注册身份，未知证明不能选中项目或派发运行。 |

## 实测记录

- [签章及测试套件](../internal/httpapi/project_issuance_integration_test.go) 的 `TestPostgresSignedProjectIdentities` 在竞态检测下通过，耗时 5.93 秒。第一次把弱名称多候选的 MCP 外层状态预期写为 `ok`，按现有协议修正为 `needs_selection` 并明确断言数据层 `ambiguous`、未自动选中项目，随后重测通过。
- 同一代码的 `TestPostgresApplicationIssuer`、`TestPostgresManifestIdentityRevocation`、`TestPostgresProjectIdentityBindProofs`、`TestPostgresOpenAPIWire` 在首次运行中均通过。签发登记幂等回执在身份已撤销后重新请求也会拒绝。
- `bash scripts/test-console.sh tests/project-issuance.spec.ts tests/application-issuer.spec.ts --workers=1` 通过两项，Playwright 耗时 10.0 秒。覆盖注册、签发、下载和上传公开证明、找回项目、390 像素布局、撤销、吊销后再次查找失败和原修订保留。初验时 UI 把已失效证明显示为连接故障，修正身份错误处理后重测。类型检查和生产构建通过，仍有原有的大分块和重复动态导入警告。
- [临时签发示例](../examples/application-issuer/main.go) 在套件模式实际生成合成声明，验证用途、签名长度、文件 0600 权限和临时文件清理。操作步骤见[身份管理](../docs/APPLICATION_IDENTITIES.md)。

本次仅验证受信服务登记的公钥及项目绑定。只有持有相应 ACL 的调用者才能解析证明。下载的公开证明需要回到服务验证，无法对脱离该服务的第三方提供独立认证。未以真实外部签发系统或生产凭据测试。
