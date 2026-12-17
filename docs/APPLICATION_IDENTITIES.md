# 外部应用签发方与项目绑定

RunIsle 把签发命名空间和外部应用的稳定 ID 组合成身份。只有经管理员批准、签名核验和项目登记的关系才参与匹配。项目、测试目标和仓库权限相互独立。同一应用关联多个可见项目时，必须选择具体项目。目标 URL 改动仍要单独验证其网络策略和所有权。

## 管理员登记

1. 在签发方的受信管理界面核实 Ed25519 公钥及独立的公钥指纹。请勿上传私钥。租户设置中的“外部应用签发方”支持登记、查看有效期、吊销和换钥。
2. 输入独立的小写命名空间、无填充的 Base64url 公钥和到期时间。平台保留 `runisle` 命名空间。一个租户的同一命名空间只能存在一个当前登记。绑定关系不跨租户。
3. 核对公钥指纹，向签发方提供登记产生的签发方 ID、租户 ID、使用者 ID、项目 ID 和当前项目版本。客户端不得自行把应用名、文件或 URL 当成签发证据。

## 导入和撤销

项目编辑者在项目详情选择“关联外部应用”，导入签发方为当前人和当前项目版本生成的 JSON 声明。请勿将签名文件复制到日志、版本库、普通消息或长期存储。服务先核验一次性声明，再用同一 API Key 和项目版本绑定证明。签发方、声明或项目版本失效时，重新取得新声明。若网络中断，用户可在同一版本和有效期内用相同文件重试，或先在项目详情核实身份是否已登记。

项目身份中可以查看签发命名空间、证明引用和不含凭据的指纹。撤销一条项目身份只终止该关联。吊销整个签发方会使该公钥的所有未使用证明和已登记项目身份永久失效。需要换钥时，先吊销旧公钥，再在对应条目中登记新公钥，使用新声明逐项目重新绑定。已保存的工作副本和测试目标保留。若关联的项目正处于删除保留期，吊销签发方会使此前确认的身份清单失效。后台回收将进入 `blocked`。管理员应以最新项目版本撤回删除，核对变更后的清单，按当前意图重新申请删除。撤回删除和恢复项目都不能重新启用已吊销身份。已经完成删除的项目墓碑保持原状。

管理员在审计页按 `application.issuer.register`、`application.issuer.revoke`、`application.proof.register`、`project.identity.bind` 和 `project.identity.revoke` 追踪操作。

## 隔离环境示例

示例程序不连接网络，只在进程内创建临时密钥。请在无生产数据的隔离租户和受信本机使用。先创建测试项目，记录当前项目和成员 ID。以下命令从源码根目录执行。

```bash
runisle_demo_parent="$(mktemp -d)"
go run ./examples/application-issuer "$runisle_demo_parent/demo"
```

用程序写入的 `issuer-public.json` 在测试租户设置中登记公钥，填写文件中的签发命名空间、公钥及对应本地到期时间。按程序提示依次输入签发方 ID、租户 ID、用户 ID、项目 ID 和当前版本号。程序将短时声明写入同一专属目录内的 `statement.json`。请在四分钟内完成导入，随后删除这两份临时文件并吊销测试签发方。该示例的私钥不会保留，不能给生产租户提供长期签发服务。

## API 对接

- `POST /api/v1/application-issuers` 登记新命名空间。`GET /api/v1/application-issuers` 分页列出当前登记。`DELETE /api/v1/application-issuers/{id}` 吊销。`POST /api/v1/application-issuers/{id}/replace` 为已吊销记录换钥。吊销和换钥都需传当前签发方版本的 `If-Match`。
- `POST /api/v1/projects/{id}/application-proofs` 只接受 `statement` 和 `signature`。签名使用 Ed25519 对 `ApplicationStatement.SigningPayload()` 的 UTF-8 字节签发，采用无填充 Base64url 编码。各字段顺序和类型见 `internal/platform/application_proofs.go`。签发方以 `runisle.project-identity/v1` 为受众，以 `bind_external_application` 为唯一用途。标识仅允许受限 ASCII 字符。签发方须在自己的系统中核实用户、应用和项目关系，使用不可预测且不重复的随机 nonce。
- 时间使用 UTC Unix 整秒。`issued_at` 不晚于服务器当前时间，`bind_before` 须在签发后五分钟内，`expires_at` 是绑定本身的有效期，必须覆盖绑定窗口且不得超出公钥有效期。服务器仅持久化不可复用的引用、必要关联元数据和摘要。
- 使用返回的 `identity` 调用 `POST /api/v1/projects/{id}/identities` 或 MCP `project_identity_bind`。两次 HTTP 请求均需独立的 `Idempotency-Key` 和同一项目版本的 `If-Match`，MCP 使用 `expected_version` 和 `idempotency_key`。后续在 `project_resolve` 的 `hints.identity_hints` 中提供这一身份。无权项目不会出现在候选列表。密钥轮换、撤销或过期后不能根据旧证明重建绑定。


## 签发并核验平台清单

在已有确认修订的项目详情选择“签发清单证明”。核对页面显示的修订 ID，设置有效期，签发后从对应的身份条目下载 JSON 证明。需要找回项目时，从项目列表点击“凭证明找回项目”，选择这份证明。平台只会打开当前用户有权访问且证明有效的项目。证明过期、撤销、损坏或账号无权访问时不会自动选中同名项目或启动运行环境。下载文件包含公开身份信息，应按项目的共享边界保存。

`POST /api/v1/projects/{id}/manifest-signatures` 接受当前 `project_revision_manifest_id`、RFC 3339 的 `expires_at`、项目版本 `If-Match` 和独立的 `Idempotency-Key`。平台使用一次性 Ed25519 密钥，签名绑定租户、项目、身份、修订 ID、清单摘要、签发时的项目版本和到期时间。私钥签发后清除。公开的 `mf1_` 证明通过 `project_resolve` 或 `session_open` 的 `hints.identity_hints` 提交。服务只在受信登记中读取公钥、绑定和撤销记录。证明本身不能用来登录或越过 ACL。原有平台内部修订登记仍可使用。需要换发时，先撤销当前修订的旧签名。已签发证明只标识原项目和签发修订，恢复工作区时仍应独立选择并验证可用的基线。

## 受信测试套件注册表

1. 租户管理员在“测试套件注册表”选择“登记套件注册表”。使用独立的命名空间和 Ed25519 公钥。应用登记与测试套件之间不能共用公钥或互换声明。
2. 从注册表取得发给当前用户、无代码项目（`target_only`）及其当前版本的短时声明。使用项目详情的“关联外部套件”导入。平台内部由工作区检查点注册的套件仍按原入口操作。
3. 在身份条目下载公开证明，使用“凭证明找回项目”核验。该流程不会访问 Git 远端、创建测试目标、运行测试或扩大仓库权限。仅在文件中填写套件 ID 不会自动绑定。
4. 一个租户、一个注册表内的套件 ID 同时只能指向一个项目。撤销旧绑定时记录原身份 ID，供注册表核对。到期、撤销或换钥后重新关联时，必须使用旧身份失效后生成的新声明，并在签名中指定 `replaces_identity_id`。时间按整秒计算，最早在失效后的下一个整秒签发。若当前归属已变，请与注册表重新核实，不能重放旧版本。删除保留期内的吊销和重新确认流程与外部应用一致。

管理员接口使用 `/api/v1/suite-issuers`，登记、查询、吊销和换钥方式与外部应用相同。项目证明由 `POST /api/v1/projects/{id}/suite-proofs` 换取，沿用同一用户、同一 API Key、项目版本、时间和幂等要求。声明中使用 `purpose=bind_test_suite` 和 `suite_id`，省略 `application_id`。初次登记省略 `replaces_identity_id`。`POST /api/v1/projects/{id}/identities` 或 MCP `project_identity_bind` 只接收换取的身份提示。审计事件包括 `manifest.issue`、`suite.issuer.register`、`suite.issuer.revoke`、`suite.proof.register`、`project.identity.bind`、`project.identity.revoke`。

在专属隔离租户中创建一个无代码项目，运行以下示例。按前文方式登记 `issuer-public.json` 并输入登记字段，首次登记时最后一项填 `-`。声明有效四分钟，使用后删除临时文件、吊销示例发行者。

```bash
runisle_suite_parent="$(mktemp -d)"
go run ./examples/application-issuer "$runisle_suite_parent/demo" suite
```
