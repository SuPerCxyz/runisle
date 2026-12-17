# 单机 0065 资源管理台与网页登录验收

2026 年 12 月 14 日，范围为单节点单盘上的管理入口、认证、成员管理、元数据、检查点恢复和既有客户端兼容。原始业务基线是 [0061.1](v4-single-0061.1.md)，源码 ZIP 的 SHA-256 为 `7a565d2fd4b509952808d231838e441f11f884d2dc65ac751209972a3880dabb`。本次只追加 0065。0062、0063、0064 候选未并入。旧日期和旧报告的 Guest 运行结果仅属对应版本。

## 控制面与权限

- 隔离 PostgreSQL 使用项目锁定的 17.12 镜像。0061.1 旧程序创建独立 studio 测试租户。新程序连续两次执行 migrate 成功，init-web-admin 绑定最初的管理员，写入权限 0600 的新文件，重复初始化被拒绝且未创建第二个文件。独立空库完成新装迁移和密码登录。
- 正式候选使用 Go 1.26.8、Linux amd64、CGO_ENABLED=0、-mod=readonly、-buildvcs=false 和 -trimpath。以候选二进制复验升级和 CLI 引导，以同源 Go 测试验证 API。TestPostgresAccessDirectory、TestOpenAPIRegisteredRoutes、TestPostgresOpenAPIWire、TestPostgresMCPAuthorization 和 TestPostgresMCPTransports 通过。后者覆盖 2025-11-25、2026-07-28 的 HTTP 与 stdio。旧 API Key 保持可用，网页令牌不能用作 Bearer。
- 同源 race 定向通过 TestWebPasswordPolicy、TestPostgresWebExpiry、TestPostgresConsoleControls、TestConsoleProjection、TestPostgresWebLogin 及工作站 HTTPS 代理测试。覆盖错误来源、缺少证明、混合凭据、首次登录限制、密码不匹配、改密重登、管理员设置和重置、陈旧版本拒绝、查看者权限、停用再启用、会话过期、登出、事件流中止、限速和脱敏审计。操作按状态、版本和种类提供控制提示，开发命令及测试操作受限。写入继续在服务端事务内复核。
- 前端以锁定依赖执行 pnpm run build，包含 tsc --noEmit 与 Vite 生产构建。构建成功，存在超过 500 kB 的分块提示。HTTPS 代理只接受配置允许的地址，原生 MCP 使用受控回环隧道。前端构建不含旧版工作台的独立页面资源。登录页、操作管理与资源显示以本版实测为准。

## 授权与恢复

隔离空库的定向回归用时 10.094 秒。TestPostgresWebLogin 增补检查点与 HTTPS 拒绝场景后，以普通模式复验通过。原生 REST 创建项目、源副本和检查点，网页会话查询资源元数据，检查点列表不含清单摘要和 Git 状态，存储核验返回 verified。文件请求被拒绝，恢复以新名称和当前版本创建独立 saved_local 副本，列表中原副本和新副本同时存在。Bearer 管理员通过密码重置接口时缺少来源、代理令牌、代理来源或控制台标记中的任一项都被拒绝。TestPostgresMCPSharedOperations、TestPostgresProjectAccess、TestPostgresWorkspaceStorageHTTP 和 TestPostgresMCPWorkspacePrepareRestoreExport 同批通过。此处的 Cookie 恢复测试直接经过 HTTP 处理器，未在真实用户项目执行恢复。

## 浏览器

初版隔离 HTTPS 验收后，操作详情新增控制台专用 can_cancel 和 can_retry。首次复验脚本将总览的正常沙箱列表请求误判为开发请求，随后仅放行总览的指定列表请求，仍拒绝旧链接读取沙箱详情和工作副本。正式候选 API 和前端字节保持一致。最终 `frontend/tests/console-https.cjs` 的 SHA-256 为 `cd94d436b8c1880eb19d0d2858a492e339756fcf0f2f72acbe69ceed837ee442`。在独立 127.0.0.1:18971 TLS 夹具中完成 27.8 秒的定向浏览器测试，退出码 0。覆盖登录错误、首次改密、重登和刷新、成员设置与重置、停用、项目创建、归档排队时不显示未允许的取消和重试、旧深链、MCP 连接信息、手机和桌面布局、语言、主题及登出。受验首页见下表。测试以隔离数据运行，未将临时密码或会话写入交付包。

[桌面登录](assets/v4-0065/login.png) · [窄屏深色登录](assets/v4-0065/login-mobile.png) · [隔离环境的管理台总览](assets/v4-0065/overview.png)

## 现场升级

2026-12-14 北京时间 11:07:02 至 11:07:14，现场升级窗口约 12 秒。核对旧程序、首页、磁盘、任务和租约后停止写入，离线备份并校验，替换 API 和全套 17 个 Web 文件，再启用首次管理员。服务恢复后核对 API 与前端制品，原密钥、租户成员、项目和工作副本记录比对一致。原 SSH 隧道与 TLS 身份保留。

管理入口为 `https://192.168.100.170:18899/`，MCP 为 `http://127.0.0.1:18898/mcp`。受控工作站经原回环隧道请求 /api/v1/me 返回 200。HTTPS 管理入口 /readyz 返回 204，/login 返回 200，/mcp 被拒绝为 403。原管理员登录和会话读取均为 200，尚未首次改密时请求项目返回 403，退出为 200，再查原会话返回 401。原 API Key 再次访问 /api/v1/me 返回 200。现场保留管理员自行首次改密，不修改真实用户项目。临时密码、代理密钥、Cookie、证书私钥、实际连接参数和原始日志均未纳入源码包。

### 现场浏览器复核

工作站浏览器通过旧 API Key 查看两个项目和 1/1 在线节点，核对资源菜单。初次使用临时密码进入强制改密页后，本地验收脚本误拦 /login 刷新文档，该轮未执行退出。临时浏览器已销毁，其受限会话仍可能在服务端存在，首次改密时撤销，或在登录后 8 小时过期。

2026-12-14 11:10:03 至 11:10:06 北京时间，修正同源文档处理后，Chromium 151.0.7922.34 以 TLS 1.3 复核证书公钥指纹、入口资源哈希及 WebCrypto。临时密码登录 200，强制改密页刷新后仍受限，退出 200 并清除 Cookie，再次刷新会话返回 401 并回到登录页。未改动正式管理员密码。此处记录现场执行回执摘要，未保存线上浏览器跟踪文件或截图。未在其他终端验证网络连通性或证书信任。

## 复验方法

在隔离测试机使用专用的空 PostgreSQL 数据库，禁止连接真实用户库。测试会创建租户、成员、密钥、项目和操作。将测试连接通过私有方式放入 RUNISLE_TEST_DATABASE_URL，RUNISLE_TEST_BINARY 指向同版已核验的 runisle 二进制。

```bash
set -euo pipefail
: "${RUNISLE_TEST_DATABASE_URL:?isolated PostgreSQL required}"
: "${RUNISLE_TEST_BINARY:?verified executable required}"
go test -p 1 -count=1 -run '^Test(PostgresAccessDirectory|PostgresOpenAPIWire|PostgresMCPTransports|PostgresMCPAuthorization|OpenAPIRegisteredRoutes|E2BRejectsUnsafeCredentialFiles)$' ./cmd/runisle ./internal/httpapi
go test -p 1 -race -count=1 -run '^Test(WebPasswordPolicy|PostgresWebExpiry|PostgresConsoleControls|ConsoleProjection|PostgresWebLogin)$' ./internal/platform ./internal/httpapi
go test -race -count=1 ./scripts/single-node/https
go test -p 1 -count=1 -run '^Test(PostgresWebLogin|PostgresWorkspaceStorageHTTP|PostgresProjectAccess|PostgresMCPWorkspacePrepareRestoreExport|PostgresMCPSharedOperations)$' ./internal/httpapi
pnpm --dir frontend run build
openspec validate upgrade-runisle-v4 --strict
```

浏览器脚本 `frontend/tests/console-https.cjs` 仅用于专用可销毁的 HTTPS 夹具。它消耗临时密码，写入测试成员、密钥和项目。独立 127.0.0.1:18971 前端代理需绑定对应证书与独立数据库，关闭 worker 以检查排队状态。RUNISLE_UI_DISPOSABLE_FIXTURE 指向含 password 和 identity/server.crt 的私有临时目录，TMPDIR 使用 /dev/shm 下的私有目录，设置已核验的 PLAYWRIGHT_BROWSERS_PATH，关闭 DEBUG。执行 `node frontend/tests/console-https.cjs` 后回收夹具，不得在业务节点运行。

## 制品与边界

| 对象 | SHA-256 |
| --- | --- |
| API 与 worker | `e67448742b2ab6b1c7a268a86d6e74a648e442e3f99f77a8a04131baf890117c` |
| 管理台 index.html | `576d2b57262a204ca0f594feee0501bee436d68feb7000c1a0dd8048a7030143` |
| 工作站 HTTPS 代理，见[专用构建参数](../docs/V4_WEB_LOGIN.md#复现受验工作站版本) | `48ae7696dc93ca01030995a04fbc39dc417ffeaf8678eac29bedb5f5482c06a8` |
| Native Host | `7494dcab295a94659d11b15f04a61c415494b56bebbd798c3f8384b6d2e66dbf` |
| OpenAPI，208 路径、246 操作 | `b8dc7f511ddb79b61a4e827dd2a609fd933d3db562da3d73b85b8359b1be23f4` |
| 离线 tar.gz | `46498c875f723445f4af07eb4201fefa36715b837e2d0042a20afa6240dbf187` |
| 离线清单 | `aca8d319b3bf81c3f630caf2314ce85123bf15dbeb695887d771432f6b89bced` |

旧包全套摘要和离线清单验真后沿用其 Host、Guest、VMM、内核、空白磁盘与 PostgreSQL 资产。替换正式 API 和完整管理台并重新生成清单，执行安装脚本 verify 通过。离线包解压后重新执行 verify 成功，清单覆盖每个独立文件。源码中的本轮截图仅取自最终隔离夹具。旧报告引用的旧图见原版交付。未重新制作磁盘、部署全新 Rocky 节点、执行全量 E2E 或处理独立候选功能。未覆盖所有 152 个 MCP 工具、所有故障恢复路径、跨节点或外部存储。完整 V4 的剩余项见[44 项状态](../checklists/v4/implementation-status.csv)。

## 解包复核

受验源码独立编译的 API、Host、专用代理和 17 个管理台文件与对应受验制品逐字节一致。Guest Agent 从 0061.1 离线包沿用，摘要为 `bd19a2e8a9208832c5dc0e317e69f99d9f3a56a8a45984c72fe7f111628727be`。使用 debugfs 从离线包 root.ext4 提取 /sbin/runisle-guest，与包内 guest-agent 逐字节一致。0065 源码经 connector 间接链接变更后的 platform，额外从源码重建的 Guest 摘要为 `003cc60f7091a865a705aaf0e6e81fa07ef88fe527cc664c130ef33d975ece8a`。该重建版本未投入现场或替换离线包中的原 Guest 和根盘，不计为已经通过 Guest 运行验收。
