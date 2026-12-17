# RunIsle 单机 0065.1 管理台验收

2026 年 12 月 14 日，基于 [0065 资源管理台](v4-single-0065.md) 升级界面与工作站代理。原版源码 SHA-256 为 `c58c71f08b61973334b8fe9f4bd49dc7e130279a3b0b607537f1f7a768119101`。沿用原 API、身份校验、资源权限及数据库。开发和测试仍通过 REST 或 MCP 执行。

## 模板与页面

[31 条原路由、上游参照、实现组件与验证项](../openspec/changes/upgrade-runisle-v4/tasks.md#5-单机-00651-管理台模板复用)见第 5 节。模板为 [satnaing/shadcn-admin 的固定修订](https://github.com/satnaing/shadcn-admin/tree/de00d9aecf83d50a2aba9770fdf25c4811b39281)，来源与许可见 [NOTICE](../frontend/NOTICE.md)。对照上游登录、桌面总览、成员、设置、成员弹窗及手机登录与导航。仅交付本系统隔离环境截图。

- 主题、侧栏、顶栏、菜单、搜索和弹窗采用模板的布局与组件。导航、项目切换和账户操作依实际权限生成。保留现有 React Router 路由与 TanStack Query 业务状态。
- 登录保留用户名和密码、API Key 及首次强制改密，移除模板的演示账号、社交登录和注册入口。退出需要确认。
- 总览显示可访问的项目、沙箱、事件与节点等数据。列表保留游标分页和受权操作。设置页保留租户实际配额与版本校验。数据稀少时不填充演示行、虚构趋势或分页总数。
- 字体使用本地 Inter 和 Manrope 拉丁可变字形，中文回退系统字体。UI 组件使用统一的 Radix 依赖。上游主题、控件样式及动效适配中英文、窄屏和系统减少动态效果设置。

## 原网址和工作站代理

首轮通过 HTTPS 直达环境配置详情时出现 403。原代理只匹配环境配置列表。此次将其移入既有的单 ID 可选组，保留原 ID 规则、Host、Origin 和 Cookie 限制，仍只接收 GET 与 HEAD 页面请求。未新增接口或开放原生 MCP。

`go test -mod=readonly -buildvcs=false -count=1 -v ./scripts/single-node/https` 的 TestRoutes、TestConsoleDocuments、TestRelay、TestHosts、TestSecretFile 全部通过。覆盖全部 31 条页面路径及拒绝边界。独立工作站程序 SHA-256 为 `89c2e1a1d58f0d29ac04f4a3ab33aeb4ca2c1013e3e8970caee45b91c6252d23`，绑定本站原 SSH 用户服务。见[复现及使用限制](../docs/V4_WEB_LOGIN.md#复现受验工作站版本)。

## 隔离环境实测

[桌面登录](assets/v4-0065.1/login.png) · [手机深色登录](assets/v4-0065.1/login-mobile.png) · [运行总览](assets/v4-0065.1/overview.png) · [项目列表](assets/v4-0065.1/projects.png) · [项目详情](assets/v4-0065.1/project-detail.png) · [成员弹窗](assets/v4-0065.1/member-dialog.png) · [手机英文导航](assets/v4-0065.1/navigation-mobile.png)

受验页面共 17 个文件，1,578,460 字节。首页 SHA-256 为 `4c887a46a9e8786175fc0d2a674dd3e23220ca530387429f5c8a81fe28cc0c59`。按相对路径、C 排序、无 ./ 前缀生成的 Web sha256sum 清单摘要为 `a8fc7512d4286972d08343f8310ec881df746b0abd2ede5625ca1c4895a45e89`。CSS 中两份 WOFF2 与依赖包的拉丁字形逐字节一致，JavaScript 含模板、shadcn/ui 和两份字体的许可全文。

Chromium 151.0.7922.34 定向脚本通过。30 条已登录路由在桌面 1440×940 中文浅色及手机 390×844 英文深色各检查一次，共 60 组。另查两种尺寸的登录页、旧开发深链安全返回、键盘搜索、侧栏折叠、外观抽屉、Esc 回焦、减少动效及退出失败重试。移动检查采用浏览器视口，未用实体手机。成员截图另一次隔离复核时隐藏背景账户单元格内容，避免原隐私遮罩盖住弹窗标题。全部截图仅含隔离数据。

恢复检查点的 POST 返回 201，刷新后核对新副本 ID 与原副本仍可见。项目归档返回 202，操作仍排队，未显示不允许的取消和重试。查看者在侧栏及命令搜索均无成员管理入口，改成成员并以密钥重登后可新建项目，停用后登录被拒绝。管理员重置密码后旧网页登录失效。加载和失败分支通过暂挂、断开实际项目请求及重试验证，刷新失败时旧值继续显示并标记过期。

### 31 条页面与对应组件

上游参照相对模板 src/features，confirm-dialog 位于 src/components。本站文件相对 frontend/src/pages，单列 components 的路径相对 frontend/src。下表与 OpenSpec 第 5 节共用同一映射。双尺寸表示检查网址、可见内容、错误提示、语言、主题和页面宽度。未列出的动作、状态组合或交互仅作源码复核，未逐一执行。

| 序号 | 页面 | 上游参照 | 本站组件 | 本轮浏览器实测 |
| --- | --- | --- | --- | --- |
| 1 | `/login` | `auth/sign-in` | `components/console-auth · SignIn` | 双尺寸，双凭据、错误、强改、主动改密、过期和退出重试 |
| 2 | `/overview` | `dashboard` | `overview · Overview` | 双尺寸，刷新恢复、菜单、语言、主题及低动效 |
| 3 | `/projects` | `tasks` | `projects · Projects` | 双尺寸，断网、陈旧提示、重试、搜索、空结果、新建、刷新 |
| 4 | `/projects/:id` | `settings` | `projects · ProjectDetail` | 双尺寸，选择关联副本、取消、恢复、刷新核对新旧副本，归档排队 |
| 5 | `/projects/:id/deletion` | `confirm-dialog` | `project-retention · ProjectRetention` | 双尺寸，未执行删除 |
| 6 | `/projects/:id/environments` | `settings` | `project-environments · ProjectEnvironments` | 双尺寸，未写绑定 |
| 7 | `/projects/:id/environment-history` | `tasks` | `project-environments · ProjectEnvironmentHistory` | 双尺寸，未逐项筛选 |
| 8 | `/tenants` | `settings` | `access · TenantDirectory` | 双尺寸 |
| 9 | `/users` | `users` | `access · MemberDirectory` | 双尺寸，新增、设置登录、改角色、重置及停用 |
| 10 | `/api-keys` | `users` | `access · KeyDirectory` | 双尺寸，日期选择、签发、一次显示、密钥登录、停用后拒绝 |
| 11 | `/settings` | `settings` | `admin · TenantSettingsPage` | 双尺寸，未修改配额 |
| 12 | `/audit` | `tasks` | `admin · Audit` | 双尺寸，未跨页 |
| 13 | `/runtime-providers` | `apps` | `runtime · RuntimeProviders` | 双尺寸，隔离指标 |
| 14 | `/hosts` | `tasks` | `hosts · NativeHosts` | 双尺寸，隔离空列表，线上真实列表只读 |
| 15 | `/volumes` | `tasks` | `volumes · Volumes` | 双尺寸，未写卷 |
| 16 | `/hosts/:id` | `settings` | `hosts · NativeHostDetail` | 双尺寸，缺失 ID 的 404 提示，线上真实 Host 双尺寸只读 |
| 17 | `/snapshots` | `apps` | `snapshots · Snapshots` | 双尺寸，未创建快照 |
| 18 | `/browser-providers` | `apps` | `browser-providers · BrowserProviders` | 双尺寸，未实测提供方探测 |
| 19 | `/mcp-console` | `settings` | `mcp · MCPConsole` | 双尺寸，核实端口、路径、协议、不含工具正文 |
| 20 | `/templates` | `tasks` | `templates · Templates` | 双尺寸，排队记录 |
| 21 | `/templates/:id` | `settings` | `templates · Templates` | 双尺寸，排队详情，未启动构建 |
| 22 | `/image-catalog` | `apps` | `image-catalog · ImageCatalog` | 双尺寸，隔离镜像记录 |
| 23 | `/image-catalog/:id` | `settings` | `image-catalog · ImageDetail` | 双尺寸，未修改镜像 |
| 24 | `/environment-profiles` | `apps` | `environment-profiles · EnvironmentProfiles` | 双尺寸，点击进入详情 |
| 25 | `/environment-profiles/:id` | `settings` | `environment-profiles · EnvironmentProfileDetail` | 双尺寸，站内导航、HEAD 与 GET 刷新 |
| 26 | `/sandboxes` | `tasks` | `runtime · Sandboxes` | 双尺寸，核对沙箱链接及移动导航 |
| 27 | `/lifecycle` | `tasks` | `runtime · Sandboxes lifecycle` | 双尺寸，未修改期限 |
| 28 | `/network-policies` | `settings` | `sandbox-network · SandboxNetwork` | 双尺寸，未修改网络 |
| 29 | `/sandboxes/:id` | `settings` | `runtime · SandboxDetail` | 双尺寸，排队详情，未启动实例 |
| 30 | `/operations` | `tasks` | `operations · Operations` | 双尺寸 |
| 31 | `/operations/:id` | `settings` | `operations · OperationDetail` | 双尺寸，核实排队操作状态、投影及取消与重试限制 |

## 现有站点升级

2026 年 12 月 14 日，北京时间 11:50:23.391 至 11:50:26.589，从停止管理入口到 HTTPS 就绪共 3.198 秒。切换前确认无忙碌的操作、运行实例和副本写入。保留旧 Web 和工作站代理备份，切换 18899 代理与来宾静态资源，重启原 API 重读首页。回环 SSH 隧道、证书及其他服务保留。未触发回退，未迁移数据库。

本站控制器启动时验证工作站本地清单。与旧版相比只更新了 `proxy.go`、`proxy_test.go` 和 `console-proxy` 的摘要。三项与 `https/SHA256SUMS` 一并备份、切换，回退同样需要四件。核对旧清单 SHA-256 为 `cfa4f3a7aa82310fad1c43b50e3faf97ee8b4819cf05fcd65f5ad49d4820516a`，新清单为 `e8357b52a06da944170eabd69e6d1af648734d5c0f668a47a165e28d3225efed`。见[本站升级及回退](../docs/V4_SINGLE_NODE.md#现有-0065-站点仅更新管理台)。

- 核对 TLS、环境配置详情的 GET 与 HEAD，两入口均逐项核对 17 个 Web 文件。工作站代理摘要与交付程序一致。
- 使用旧管理 API Key 只读核验，站点前后均有 2 个项目、8 个副本、1 个已连接的 Native Host。浏览器从总览进入基础设施、节点列表和真实 Host 详情，在桌面及 390 像素宽度查看在线状态。线上没有执行密码登录、改密或成员写入，未保留现场截图。
- 此次核对资源总数和可见状态，没有逐行比对数据库或验证站点外部设备访问。原凭据和首次登录操作参见[快速上手](../docs/V4_QUICKSTART.md)。

## 构建和交付核验

使用 Node 24.18.0 和 pnpm 11.25.0，在干净私有目录只复制源码包纳入的 frontend 文件，依次执行 `pnpm install --offline --frozen-lockfile`、`pnpm run typecheck`、`pnpm run build`。产物与隔离实测版本逐文件相同。Vite 提示主 JS 超过 500 kB，实际约 861 kB，gzip 后约 260 kB。没有单独测量慢速网络上的首次加载时间。

离线包的 11 个非 Web 文件与 0065 的核验清单一致。重封后回解，执行单节点安装脚本的 verify 并核对全部 17 个 Web 文件。未重装虚拟机或重建 Guest。工作站程序单独交付，不能用作其他隧道的通用代理。原 0065 验收报告需要的三张脱敏图在独立历史目录保留。交付件使用外层 `SHA256SUMS`、源码内 `DELIVERY_SHA256SUMS` 分别核验。旧版输入的 `CHECKSUMS.sha256` 不适用于本版验收。

| 交付项 | SHA-256 |
| --- | --- |
| 来宾离线包 | `4d9e95f19de778026bd15b08bb18104b213346ea0af1e567ecf7ccc38ce6e959` |
| 离线清单 | `1ec588a00d5a65b1e48786f7de1023b1e13639a3c2b86ea2e032bcf459588a64` |
| OpenAPI | `b8dc7f511ddb79b61a4e827dd2a609fd933d3db562da3d73b85b8359b1be23f4` |

## 复现隔离验收

仅限受控 Linux amd64 非 root 工作站，使用本机缓存的 Docker PostgreSQL 17.12-alpine、Go 1.26.8、Python 3、OpenSSL、curl、ss、Node 24、pnpm 11.25.0、锁文件对应的 Playwright 1.62.0 和 Chromium 151.0.7922.34。确认 18970 和 18971 均空闲。以下两个终端均从解压后源码的 frontend 目录执行，不加载生产设置。离线运行前需备妥构建依赖和浏览器缓存。

第一终端将 API 指向核验过且可执行的 0065 二进制，WEB 指向受验页面目录，均使用绝对路径。若从交付包提取的 API 不可执行，请复制到工作站独立私有目录并赋予副本 0700，保持原制品不动。

```bash
env -i HOME="$HOME" PATH=/usr/bin:/bin LANG=C.UTF-8 bash tests/console-fixture.sh \
  --disposable "${API:?}" "${WEB:?}"
```

第二终端只使用本次 READY 行的 RUNISLE_UI_DISPOSABLE_FIXTURE 目录和已核对的 PLAYWRIGHT_BROWSERS_PATH 绝对路径。该测试会消耗临时密码并创建、修改隔离资源。每轮新建夹具，默认不写出截图。若需本地留图，另向浏览器进程传入 RUNISLE_UI_PUBLIC_SCREENSHOTS，指向专用 0700 空目录，逐张复核脱敏后再使用。

```bash
(
  set -eu
  umask 077
  [[ ${RUNISLE_UI_DISPOSABLE_FIXTURE:?} =~ ^/tmp/ri-console-[A-Za-z0-9_-]+/fixture$ ]]
  [[ -d "$RUNISLE_UI_DISPOSABLE_FIXTURE" && ! -L "$RUNISLE_UI_DISPOSABLE_FIXTURE" ]]
  browser_home=$(mktemp -d /dev/shm/runisle-browser.XXXXXXXX)
  echo "$browser_home"
  trap 'touch "$RUNISLE_UI_DISPOSABLE_FIXTURE/stop"' EXIT
  env -i HOME="$browser_home" TMPDIR="$browser_home" PATH="$PATH" LANG=C.UTF-8 \
    XDG_CONFIG_HOME="$browser_home/config" XDG_CACHE_HOME="$browser_home/cache" \
    PLAYWRIGHT_BROWSERS_PATH="${PLAYWRIGHT_BROWSERS_PATH:?}" \
    RUNISLE_UI_DISPOSABLE_FIXTURE="${RUNISLE_UI_DISPOSABLE_FIXTURE:?}" \
    node tests/console-https.cjs
)
```

等待第一终端完成回收并退出，确认本轮临时浏览器目录已不再使用后清理。夹具用独立 PostgreSQL 库及本地 TLS，经真实 API 生成资源。仅在隔离测试中用回环服务提供 E2B 指标和本地构建检查响应，未启用实际 worker、外部提供方或 VM 构建。测试代理以本地 API 进程替代 SSH 对端。无真实 Host 的隔离环境使用不存在的 ID 验证错误反馈，不能据此证明真实主机详情。未运行全量 E2E。
