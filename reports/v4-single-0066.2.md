# 0066.2 虚拟机镜像导入与任务匹配

[导入步骤](../docs/V4_VM_IMAGES.md#导入基础盘) · [MCP 参数](../docs/V4_VM_IMAGES.md#页面与-mcp-使用同一个计划) · [升级门禁](../docs/V4_SINGLE_NODE.md#升级到-00662) · [本轮范围](../openspec/changes/upgrade-runisle-v4/tasks.md#8-00662-镜像导入和任务选用)

仅记录本轮定向验收。本版已从 0066 直接升级并准入。历史版本的截图和操作说明不作为当前管理台入口。此前两份用户盘的封装拒绝情况未改变，本轮不清理、不试启动、不发布这些盘。独立运行验证使用专有洁净样本。

## 页面实测

[桌面导入](assets/v4-0066.2/import-desktop.png) · [移动端](assets/v4-0066.2/import-mobile.png) · [三种内核](assets/v4-0066.2/import-sources.png) · [填写示例](assets/v4-0066.2/import-example.png) · [声明与实测](assets/v4-0066.2/vm-declarations.png) · [按任务匹配](assets/v4-0066.2/vm-match.png)

截图来自隔离站。填写示例用合成数据作只读预览，后两图展示实际结果。Playwright 1.62.0 使用本机 Chromium 153.0.8010.12，测试启动时显式指定浏览器版本，未修改缓存。三种内核、声明差异、匹配和沙箱流程使用 48 MiB 洁净盘。首轮脚本在第二版提交前因文本域定位不准超时，修正后仅续跑该版上传、验证和回退，另验角色权限及表单。最终定向脚本 SHA-256 为 `2edc3b27ca328c2f3b839300779d1b501975f0dd509ba5690769d0d57173df74`。

## 接口与权限

- 导入、编辑、详情和推荐区分人工声明与实测证据。声明可以写同一语言多个版本，发行版版本需同时填写发行版。未提供新增字段的旧编辑请求保留其值。最小系统盘限制本次导入，任务按成品实测字节数匹配。容量预判和实际准入使用相同计算。
- 支持平台内核、复用已发布内核、自带内核。复用时仅接收根盘，限定同租户同 Host 的当前有效已发布基础修订，按来源标识、构建、大小和摘要核对，独立复制与重新验证，不能降级。已完成的独立修订不再依赖来源持续在线。
- 管理台通过 Cookie 或控制台模式的 Key 登录均无模板和派生构建入口。对已有自定义修订，控制台不显示包和继续构建操作，服务端拒绝提交、续传及重试构建。既有非控制台调用保留。

## 定向验证

首轮在独立 PostgreSQL 17.12 上用候选程序连续执行两次迁移入口，无新增 SQL。以 Go 1.26.8 和竞态检测运行 13 项测试。平台核与配套核生命周期分别耗时 27.56 秒和 41.83 秒，网页登录用例耗时 33.38 秒。测试使用真实 HTTP、数据库、身份、MCP 客户端和独立 Worker，Host 和 Guest 使用受控替身。覆盖用户类型、两种控制台认证、旧客户端编辑、声明与实测冲突、磁盘边界、来源隔离、停用与过期、旧计划、运行版本和重启恢复。独立测试库及其匿名卷已回收。

开发期首次注册表测试发现 MCP 目录摘要仍为旧值。逐条对照 153 项定义，仅 `vm_image_recommend` 有本轮扩展，更新摘要后通过。并行补测试时一次编译未包含新增的 HTTP 测试辅助文件，在源码稳定后重跑通过。首轮历史快照租约测试因平台测试进程未配置数据库而跳过，后在独立库补跑通过。未运行全量端到端套件。

```bash
go test -race -p 1 -count=1 -timeout=245s -v -run '^Test(PostgresVMImage(Lifecycle|Kernel)|PostgresWebLogin|ConsoleProjection|OpenAPIRegisteredRoutes)$' ./internal/httpapi
go test -race -p 1 -count=1 -timeout=70s -v -run '^Test(VMKernel.*|VMUploadDiskBudget|NativeFactoryDiskBudget|NativeCapacityIncludesUnobservedCopies|RegisteredToolCoverage)$' ./internal/platform ./internal/mcpapi
```

上述数据库用例要求独立临时库和本版可执行程序，使用 `RUNISLE_TEST_DATABASE_URL` 及 `RUNISLE_TEST_BINARY`。测试前确认没有指向在用环境。未配置时跳过的用例不能计为验证通过。

## 真实恢复问题和修复

首轮隔离站上，MCP 用 48 MiB、runisle 1.0 和 Python 3.12.16 选中复用镜像，创建、执行、重启、再次执行及休眠成功。恢复阶段的二次工具探测仍引用休眠前的实例创建标识，Host 拒绝并返回 `GUEST_TOOL_MISMATCH`，本次测试沙箱已销毁。该次运行不能证明恢复成功。

使用 `TestNativeRestoreEnvironmentRef` 复现自动和显式恢复异常。第二版只在 Native 恢复时核对当前操作生成的恢复标识、实际观察到的实例、构建与 Guest 就绪状态，一致后以新实例身份复核网络和语言工具。继续执行原修订、计划和权限复核。任何标识不一致均不放行。OpenAPI 与 Host、Web 未变。

第二版在独立 PostgreSQL 17.12 上重复迁移两次，以下 5 项通过，无跳过。按测试输出精度，历史租约与代次隔离用例 0.15 秒，恢复实例核验、内核启动范围两个用例各 0.00 秒，REST/MCP 快照用例 6.88 秒，双件镜像用例 41.76 秒。这组用例覆盖历史租约回收、错配拒绝、普通启动和恢复接口，使用可控运行时替身。

```bash
go test -race -count=1 -p 1 -timeout=180s -v -run '^Test(NativeLifecycleReclaimAndIncarnationFence|NativeRestoreEnvironmentRef|VMKernelLaunchScope|PostgresSnapshotRESTMCP|PostgresVMImageKernel)$' ./internal/platform ./internal/httpapi
```

## 隔离站复验

在独立的 4 GiB Rocky 测试站完成 0066 新装、直接升级、准入前回退、再升级。管理台文件数依次为 17、16、17、16。第二版只更新 API/Worker，沿用同一批测试样本和 Host，核对 28 项实物与 TLS 证书。

2026-12-15 北京时间，使用 MCP 2026-07-28 复验。项目与两份修订均为本轮独建。实测未读取任何用户磁盘。

| 时间 | 操作和结果 |
| --- | --- |
| 10:45:46 | `vm_image_recommend` 分别要求 48 MiB 加一字节、发行版版本 2.0、仅声明的 Python 3.10 和未实测的 unknownlang 7，四次均无候选和计划。使用 runisle 1.0、48 MiB、Python 3.12.16 和匹配偏好后得到两个候选，复用内核的 v1 得 6 分入选。核对计划中的内核、系统盘摘要与实测工具路径。 |
| 10:45:51 至 10:46:18 | `sandbox_create` 传入 `plan_id`，执行、重启、休眠到 `HIBERNATED` 后 `sandbox_unhibernate` 恢复。新建、重启和恢复三个时点均核对同一项目、计划、修订、Guest 就绪、`/usr/bin/python3 --version` 返回 3.12.16 以及 `uname -r` 与修订实测内核相同。显式快照恢复另有定向回归。 |
| 10:46:18 至 10:46:22 | `sandbox_destroy` 操作成功。临时测试脚本误用 `DESTROYED` 校验最终状态而退出 1。该临时脚本已纠正为 `DELETED`，未重跑或重复提交。只读核对该项目使用此修订的 3 条沙箱记录均为 `DELETED`，无活动实例。 |
| 10:46:25 | 先撤销本轮上传来源，来源立即从复用列表消失。独立成品仍能以自身身份匹配，为唯一候选，双摘要不变。再撤销该成品，两者均不可选，不再生成计划。保留成品及撤销记录。 |

若恢复操作失败，先核对操作状态、沙箱实例、Guest 就绪、实测工具和计划，不要仅凭运行状态认为可用，也不要立即重复创建。核或盘摘要、实测版本、操作归属不一致时应停止使用并交管理员复核。未经验证的声明不会解除硬性约束。

## 试用站升级

北京时间 2026-12-15 10:49:06.624 至 10:50:41.636，维护窗口 95.012 秒。单盘 0066 直接升级至 0066.2，数据库仍为 0066。准入前核准冷备、旧身份、业务记录与新资产，准入后不直接回退。原 SSH 隧道、CA 与服务器证书未更换。

- 两入口各 16 件静态资源逐件一致。登录页、镜像页、旧模板路径和环境详情路径的文档 GET、HEAD 均为 200。健康与就绪探测均为 204，未登录访问镜像、导入选项和 Host API 均为 401。文档响应仅证明路径可载入，实际登录与前端跳转在隔离站测试。
- Host 在线 1/1，KVM 使用 0/2。保留原 2 个项目、8 个工作区和 1 个历史模板，无写租约、无用户镜像。上线验收未进行生产身份登录、业务写入、导入或 MCP 调用。容量与限制见[站点实测](../docs/V4_SINGLE_NODE.md#本次试用站点的升级边界)。
- 旧候选 0066.1 的两份用户盘未在本轮清理、试启动或发布。OpenSpec 7.5 仍保留未完成范围。7.6 原升级路径已由本轮 8.6 替代，未另行部署。

## 重建与校验

从本批源码 ZIP 展开目录，以 Go 1.26.8、Linux amd64、`CGO_ENABLED=0`、`-mod=readonly -buildvcs=false -trimpath` 重建 API、Native Host 及[指定工作站代理](../docs/V4_WEB_LOGIN.md)，与受验文件逐字节相同。工作站代理还使用 `-ldflags '-X main.tunnel=runisle-v4-r2-check.service'`。代理不在来宾离线包内。

取 ZIP 内前端源码，核对锁文件后复用本机同版依赖，以 Node.js 24.18.0、pnpm 11.25.0 运行 `pnpm run typecheck` 和 `pnpm run build`。结果均通过，输出 16 件文件与正式清单下的 Web 目录逐字节相同。未从网络重新安装依赖。离线包使用已核准的 0066 同字节基础资产、Guest 与辅助程序，替换 API、Host 和整个管理台，28 件逐项验过。独立 OpenAPI 与源码包内版本相同。

本版报告及手册中的当前步骤和六张配图适用于 0066.2。历史报告保留当时的记录，旧版插图与章节锚点以各自历史交付包为准。

## 资产核对

| 文件 | SHA-256 |
| --- | --- |
| API 与 Worker | `a435864a6a2e9f882dce02d00dbe8336f1e76dde743c13ad954120d31f30d672` |
| Native Host | `6bcf9c0b93961b32b9d015457e8cc1c0ade4f1bfc3b8421dcb901dcb314b28c4` |
| OpenAPI | `9cfc3cca324fc7c20433c45520bf4ef4296b9bc76356f9019fa78f42dad929a5` |
| MCP 工具目录 | `d47ce6af794d50477259885361cd777cc77e8f7ed71d40a7ed8f29a39ace94a8` |
| 首轮演练清单（已替代） | `a866feb461b64630eb34fa751201650ea48e10cfac8697e93d5cd983648fe73c` |
| 第二版 28 件离线清单 | `24dcb184788579bce7f06fbd9d7a7e69b2cb2d243882dacc766a469e92baf2a2` |
