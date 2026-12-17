> 本页保留 V3 的基准记录。V4 以 [0061 试用验收](v4-single-0061.md) 和 [44 项实施状态](../checklists/v4/implementation-status.csv) 为准。

# RunIsle v3 验收记录

每行对应原规格的一个必做需求。结果按实际执行的入口与环境记录。各专项报告保留命令、断言、失败和版本。OpenSpec 清单记录未完成的实施任务。 [原始需求清单](../checklists/requirements.csv) · [实施清单](../openspec/changes/build-microvm-studio-v3/tasks.md)

32 个 Git 场景和 48 个项目环境场景按原编号记录覆盖情况、缺少的断言和专项证据。 [逐项验收结果](acceptance-vectors.md)

## 0060 之后的定向验证

[目录同步](connector-stale.md)覆盖本机与已发布版本同时修改时的计数、拒绝发布、保留两侧内容和读取期间撤权。客户端只在能核实同一普通目录来源时比较。Git 暂存时仍需人工核实来源、分支、HEAD 和索引。两个已保存工作区可用[文件合并计划](mixed-sync.md)核对同一基线、两侧文件与冲突。

[环境诊断](browser-environment-vectors.md)使用临时 PostgreSQL 和合成 Guest，验证同址项目的身份边界、没有 Safari 端点、浏览器与执行器版本不符，以及矩阵失败后停止。另在[独立 Rocky 节点](native-systemd.md)验证修订的最小测试镜像。主机构建账号和 Guest 用户均为 UID 1000，提取副本另用 UID 1442 验证执行权限。

下面的部署、恢复和 E2B 实机记录均保留各自的受验版本。变更后的控制面镜像与执行器须按实际输入另行核验。

## 0058、0060 和单节点存储

[0060 独立源码复验](deployment.md#0060-独立源码复验)逐项列出单盘安装、0053 与 0057 升级回退、旧无标签卷在独立目录恢复、TLS、业务备份和控制面回归。首次 0057 构建的缓存混淆、测试匿名卷残留、修正和重新核验均单独列出。原始 v2 备份尚未取得。控制面备份不包含 Native 宿主工作盘或已导入的外部凭据。

0060 基准保留原始 132 项 MCP 工具合同和部署入口，未收录后续的客户端目录三方比较。浏览器测试账户注入和新增自动唤醒策略仍未纳入。**PE-036 未通过。** Native 浏览器执行器在同机隔离实测中向未经授权的另一个测试端口发送了 8 个请求。仅允许受信的隔离实验。请勿用于不受信页面、未批准的跳转或一般互联网导航。[实测范围](native-test-run.md#0060-跳转约束未通过)

[单节点 E2B 实机验收](e2b-single-node.md)于 2026-12-14 通过。专属 Ubuntu 24.04.5 来宾在同一 ext4 根盘核对 25 条路径、源站与恢复站的数据库、两份检查点和两个先后启动的沙箱。新沙箱读回相同的更新字节，异租户访问被拒。演练结束后七套临时部署均已清理，原始系统盘、父覆盖层及种子摘要保持不变。该次使用已有的固定版 Embed 离线启动，手册见[受控连接](../docs/SINGLE_NODE_EMBED.md)。

[项目权限变更](project-access.md)验证同租户和跨租户权限、旧会话、等待中的撤权、密钥与幂等回执、390 px 控制台和隔离恢复。浏览器测试账号的受控注入单列验证。

[首次导入和真实会话](remote-import.md)在同机 XFS 运行五个真实 Native 会话，验证远端增量、关闭 HTTPS 来源后重新打开工作区和检查点、索引与工作树、四项就绪以及客户端源码零重传。HTTPS 使用独立 TLS 仓库。另验[逻辑对象接口与本地目录](object-storage.md)和[控制面单盘安装及恢复](single-disk.md)。本机备份和受控重新打开不承诺整盘丢失后的恢复。请独立保管备份及可用凭据。

[混合项目同步](mixed-sync.md)实测目录和 Git 各自增量、重复提交时内容零上传，以及两个冲突版本仍可独立读取。工作区文件冲突预览与 Connector 客户端对陈旧基线的三方比较分别跟踪。

在 0058 项目授权版本运行 `pnpm --dir frontend typecheck` 与 `pnpm --dir frontend build`。编译和构建通过。Chromium 使用两个独立会话，覆盖授予只读、升为编辑、撤销及原页面停显，单例耗时 16.9 秒。0060 新增首次远端来源后再次执行 `tsc --noEmit && vite build`，通过类型检查与构建。该版本的 `frontend/src` 与本次单机包逐文件一致。390 px 的 `TestPostgresRemoteImportConsole` 在真实 Chromium 中通过，耗时 6.85 秒。保留两项构建告警，主入口经压缩后的分块超过 500 kB，`environment-profiles.tsx` 同时被静态和动态导入，无法独立分块。

上述两次早期 UI 日志没有记录浏览器二进制。复查时发现默认缓存的 1234 路径实际链接到 1243。2026-12-14 在单独的 0060 源码解压目录复验，使用 `pnpm --dir frontend install --offline --frozen-lockfile`、`pnpm --dir frontend typecheck` 并按锁定 OCI 制品指定独立的 `PLAYWRIGHT_BROWSERS_PATH`。两次都对实际子进程的可执行文件核对 SHA-256 `e11fc9ce65c96313476f7ee9844b6fb6a9220fb048693cfe9eee00acf4170a9f`，Headless Shell 1234 报告 151.0.7922.34。未更改共享浏览器缓存。

| 定向复验 | 实际结果 |
| --- | --- |
| `bash scripts/test-console.sh tests/project-access.spec.ts --workers=1` | 控制面启动、前端构建、两种角色的真实会话与撤权清理通过，单项 17.3 秒，浏览器执行共 17.8 秒。 |
| `RUNISLE_TEST_FETCH_UI=1 go test -race -count=1 -v ./internal/platform -run '^TestPostgresRemoteImportConsole$'` | 在独立的临时 PostgreSQL 上验证 390 px 取消、明确授权首次导入和文件清单回读，单项 7.26 秒。 |

两轮分别检查临时 PostgreSQL 容器及其匿名卷已经退出并回收。只执行这两个针对修改路径的控制台用例。

### 源码与校验清单

以下为 0060 独立基准的验证记录。测试脚本清理修正后，[控制面复验](deployment.md#0060-清理修正后的验证)历时 304 秒，18 个包有 224 个顶层用例通过、17 个环境专用用例跳过、0 个失败，Go vet 通过。PE-036 的独立失败不在该命令的用例范围。

源码包包含 [OpenAPI 导出入口](../scripts/package-source.py)、OpenAPI 3.1.0 的 245 个实际操作和原始的 [132 个 MCP 工具](../contracts/mcp-tools.json)及[旧版合同](../contracts/mcp-legacy-tools.json)。打包时导出 `contracts/openapi.json`。外部 OpenAPI 文件来自这个 ZIP，同目录两个 SHA-256 文件分别校验源码和导出件。保留 [组件来源及许可证](../frontend/NOTICE.md)、[镜像配方与许可要求](../docs/IMAGE_BUILDS.md)、[环境报告](../ENVIRONMENT_REPORT.md)和 11 张验收截图。源码包不分发上游系统镜像、浏览器二进制、数据库、离线 Docker 归档、用户工作盘、测试凭据或未脱敏运行日志。

表内按原始 36 个必做需求逐项记录已实现路径和未覆盖事项。[向量表](acceptance-vectors.md)另列 32 个 Git 场景、48 个项目环境场景。交付资料的校验只反映下列内容是否可复核，不代表产品全部验收通过。

## 项目环境增量验收

3.2 已补[同一 Embed 模板移动别名](e2b-alias.md)，专属实机产品测试 31.80 秒，七个离线安全检查通过。3.11 已验联合工具探测、撤权与依赖重验，[同一 Git 项目双任务](native-agent-git.md)实测通过。两台来宾分别使用 Go 1.24.0、1.25.0 并写入同名文件，控制面与宿主同时核对执行重叠、不同工作盘和独立租约。

当前 32 个 Git 向量均有对应执行证据。SSH 地址与别名验证和真实 SSH 仓库传输是不同范围。本轮的真实传输限于受控 HTTPS。48 个环境向量已验 39 个、仅验合同 2 个、部分验证 5 个、未通过 1 个、待验 1 个。新增[环境选择与会话授权](environment-vectors.md)和[非 Git 套件增量、到期恢复](native-suite-retention.md)。同一个检查点仍为单机保存，不作为跨节点持久化证明。后文按历史批次保留当时统计。

## 0057 组合验收

2026-12-12，[独立部署与恢复复验](deployment.md#0057-单机恢复和原目录升级)覆盖从 0053 原目录升级、备份升级和回退、受限业务恢复、TLS 及控制面回归，各命令退出 0。13 个 Go 包、202 个顶层测试和静态检查通过，另有 11 个专属环境用例跳过。OpenAPI 包含 242 个操作，原 132 项 MCP 工具合同保持不变。

主目录已整合[受限的跨进程预览](e2b-preview-worker.md)、[项目与套件身份签章](project-signatures.md)、[按受控远端分支建立会话基线](remote-fetch.md)、[浏览器诊断文件](browser-capture.md)和[分片报告](native-dag.md#分片报告实测)。0056 与 0057 合并版 15 项 Go 定向回归通过，含 PostgreSQL 竞态、授权撤销、分片报告、多来源真实 Git 协议夹具、390 像素控制台用例和 OpenAPI。类型检查和构建通过，保留入口分块和环境配置动态导入警告。

**备份后发生的撤权需在恢复目标重新执行。** [单机恢复验收](business-recovery.md)验证同一 PostgreSQL 快照下的检查点清单、普通成员 Git、保留和逾期产物、旧授权恢复与重施撤权、审批前不启动 worker、损坏回执拒绝，以及原始对象目录和数据库卷缺失时的启动保护。此结果只适用于本机控制面数据。 [运维步骤](../docs/ISOLATED_RESTORE.md)

## 0053 组合验收

2026-12-12，[独立源码安装、升级和回退](deployment.md#0053-从-0049-升级与回退)均退出 0。控制面验证 13 个 Go 包、186 个顶层测试和静态检查通过，另有 9 个专用环境用例跳过。测试包带有 236 个 OpenAPI 操作，132 个 MCP 工具的原合同保持不变。运行和受理证据仍按[逐工具验收](mcp-acceptance.md)分别记录。

本阶段整合[目录授权和断点续传](connector-transfers.md)、[外部身份](application-identities.md)、[E2B 终端及命令取消](e2b-terminal.md)以及[双节点调度和独立工作盘恢复](native-two-hosts.md)。定向回归验证过期探测在宿主机锁等待后不会发布新请求。[卷租约](local-volumes.md)与[工作副本](workspace-attachments.md)在旧写者未确认退出时保持隔离。定向 390 像素 Chromium 用例验证排空后的固定请求、自动选择和资源释放。前端类型检查与构建通过，入口体积及重复导入告警保留。

0053 当时的 32 个 Git 向量中 31 个已验，剩余的并行 AgentTask 由[双来宾实机](native-agent-git.md)在后续版本补验。48 个项目环境向量中 26 个已验，2 个仅验合同，19 个部分验证，1 个待验。新旧标记以[向量明细](acceptance-vectors.md)和对应场景报告为准。双运行节点均在同一物理宿主上，控制面使用单节点本地存储。未验证外部共享存储容灾。

## 0049 组合验收

[隔离包部署与恢复](deployment.md#0049-从-0045-升级与回退)全部退出 0。新目录 TLS 安装、恢复、从 0045 的四项迁移升级与回退已验证。12 个 Go 包通过 171 个顶层测试，9 个专用环境场景跳过，vet 通过。真实 Firefox 的 `TestPostgresLiveWebDriverProduct` 耗时 9.01 秒。控制面备份恢复只核对普通上传文件，不覆盖 Git、私有项目普通成员、受保留测试产物、内容拒绝标记和 Native 卷。

2026-12-12。工作区回收前保存、E2B 独立周期、前一确认点、失败时的恢复盘与未知代次见[自动保存验收](automatic-checkpoint.md)。0048 引入[受信仓库地址映射](repository-aliases.md)和受权限约束的仓库 ID 证据。合并后 4 项定向 Chromium 测试耗时 13.3 秒，包含撤权与旧对象不可见。

[132 个工具](mcp-matrix.md)均有非错误业务回执。103 项观测到 `ok`，另 29 项只有 `accepted`，相应操作结论须独立查看。39 项 PostgreSQL 测试重跑产生 1,301 个去重事件，与基线一致。双协议、权限、真实来宾和检验方法见[验收报告](mcp-acceptance.md)。

## 0045 组合验收

2026-12-12，组合源码覆盖 36 个必做需求的逐行状态，原合同 132 项工具中注册 131 项。交付清单有 650 个包内文件和证据，OpenAPI 3.1.0 含 213 个操作。结合原需求清单核对 ID，36 个无遗漏或重复。以下仅列已执行范围，详见[部署、升级和回退](deployment.md#0045-从已交付的-0041-升级与回退)。

- 主目录前端类型与生产构建通过。仍有入口包超过 500 KiB 以及环境档案同时使用静态与动态导入的构建警告。模板桌面和 390 像素截图、手册及脚本已核对包内字节和相对链接。
- 两个后端包的 16 个定向顶层测试在隔离 PostgreSQL 和 `go test -race` 下通过。覆盖[镜像校验、构建及重领](image-builds.md)、[项目审批及回收](project-retention.md)、[卷、挂载及项目删除阻断](local-volumes.md)、环境撤权、旧写者、操作租约、两代 MCP 的 HTTP 与 stdio、共享操作和 OpenAPI。
- 独立包的 150 个测试通过，8 个环境专用用例跳过，分别为 3 个 E2B、3 个 KVM、1 个镜像构建槽及 1 个不同属主的私有目录。对应实机或权限专项证据另列，未计入这次组合脚本的通过数。真实 GeckoDriver 0.37.1 与 Firefox 162.0 分别通过 `TestPostgresLiveWebDriverProduct`（8.01 秒）和 `TestLiveGeckoDriver`（4.98 秒）。
- 独立包中的 `TestPostgresNativeVolumes` 为 3.67 秒，`TestNativeVolumeLifecycle` 为 1.07 秒，`TestPostgresImageBuildRESTMCP` 为 1.87 秒，`TestPostgresProjectDeletion` 为 2.66 秒。实际 Native 挂盘、E2B 和 Native 真实模板构建、单机卷离线恢复及浏览器定向验收的环境和限制见各专项报告。

## 0041 组合验收

2026-12-12，独立源码包完成 [TLS 部署、备份恢复、从 0037 和 0040 分别升级并回退](deployment.md#0041-从两个已交付版本升级)。控制面脚本退出 0，12 个包的 139 个顶层测试通过。3 个独立 E2B 用例和 3 个 KVM 用例因该次运行未接入对应环境而跳过。真实 Firefox 162.0 的产品路径 `TestPostgresLiveWebDriverProduct` 用时 7.64 秒，驱动层 `TestLiveGeckoDriver` 用时 4.72 秒。

- [文件传输](guest-transfers.md)的 PostgreSQL 用例 `TestPostgresGuestTransfer` 用时 1.27 秒。用 MCP 和 REST 交叉操作 1,310,720 字节并比对下载字节、摘要和原操作 ID。拒绝冲突重写、超限、异租户、不同身份、损坏及过期产物。该轮使用测试 Guest。真实 Native 和 E2B 的独立证据及旧模板限制见专项报告。
- [单机存储](workspace-storage.md)复核了私有权限、对象校验、损坏 Git 归档和撤权。定向 Chromium `checkpoint-history.spec.ts` 2 项通过。校验仅针对当前本地检查点。没有据此声明外部副本或跨节点恢复可用。
- 本版包含 [矩阵预算](matrix-preflight.md)的锁等待过期和复跑最短有效期修正。先前交付的 0040 包未包含这两项修正。MCP 合同保持 132 项，0041 [已注册 120 项](mcp.md)，实际发现结果取决于权限和运行时能力。

## 复验入口

| 验证 | 命令 | 环境 |
| --- | --- | --- |
| 数据库、REST、MCP 与 Connector | `bash scripts/test-control-plane.sh` | 固定 PostgreSQL。包含冷迁移、迁移重放、真实协议客户端和故障夹具 |
| 管理台 | `bash scripts/test-console.sh` | 真实控制面、PostgreSQL 和固定 Chromium |
| 私有部署与恢复 | `python3 scripts/test-deployment.py --browser --tls` | 隔离 Compose、HTTPS、独立 worker、数据库和对象备份 |
| 跨节点恢复 | `python3 scripts/test-cross-node.py prepare …` / `verify …` | 独立源和目标，备份与凭据经私有通道传输 |
| Firecracker | `RUNISLE_NATIVE_SMOKE_SNAPSHOT=1 bash scripts/test-native-kvm.sh` | Linux x86_64 KVM，Native Host Agent 和 Guest |
| 生产 Jailer | 构建端 `bash scripts/test-native-jailer.sh --prepare "$new_dir"`，测试宿主 `bash scripts/test-native-jailer.sh --isolated-host "$trusted_assets"` | 授权 Linux x86_64 KVM 宿主、私有 cgroup v2 子树、受控 UID/GID。先核对[资产与权限](../docs/NATIVE_RUNTIME.md) |
| 双任务与完整快照 | `bash scripts/test-native-agent-git.sh` 的 [Git 两任务](native-agent-git.md) 或 [Power 路径](native-power-jailer.md)所列成对参数 | 构建端离线准备，两次均须在隔离测试宿主复核生产 Jailer 和同机盘 |
| 混合项目 | [混合来源同步](mixed-sync.md)所列 `bash scripts/test-mixed-sync.sh --loopback` | 本机临时 PostgreSQL 和专用 Git 基线 |
| Native 浏览器产品路径 | `bash scripts/test-native-playwright.sh product` | 受控 KVM，固定镜像和浏览器 |
| Native 多镜像产品路径 | `bash scripts/test-native-playwright.sh dag` | 受控 KVM，两张固定镜像、应用/依赖/运行器和独立路由 |
| 同镜像双 Go 版本 | `RUNISLE_NATIVE_SMOKE_TOOLCHAINS=1 bash scripts/test-native-kvm.sh` | 受控 KVM，两台 Guest、不同 PATH、独立工作区及检查点 |
| Git 来源同步管理台 | `bash scripts/test-console.sh tests/repository-sync.spec.ts` | 真实 Connector、PostgreSQL 和 Chromium，读回发布的工作树与 index |
| 工作区保存历史 | `bash scripts/test-console.sh tests/checkpoint-history.spec.ts` | 真实 PostgreSQL、对象存储和 Chromium，从较早检查点恢复到独立副本 |
| E2B 实机 | `go test -count=1 -timeout 5m -run '^TestPostgresLiveE2B(Embed\|WorkspaceLifecycle)$' -v ./internal/httpapi` | 专用 Embed 和固定模板，按部署手册配置验收环境 |
| 规格完整性 | `openspec validate build-microvm-studio-v3 --strict` | OpenSpec 1.16.1 |
| 已注册 REST 接口 | `go run ./cmd/runisle openapi` | 从实际路由生成 OpenAPI 3.1，不需要数据库连接 |

2026-12-12，含迁移 `0029` 与 `0031` 的基线执行 `bash scripts/test-control-plane.sh`，退出 0。按一级测试计数，85 项通过，7 项因该次运行未配置对应实机端点或专用 KVM 入口而跳过。Native 终端与定时删除另在专用 KVM 入口通过实测。前端类型检查和生产构建通过。 [终端实机](native-pty.md) · [定时删除](scheduled-deletion.md)

同日加入 JUnit、HTML 和项目身份证明后，浏览器报告的 5 项 Go 定向测试及 1 项 Chromium 测试通过。身份合入后的 11 项 Go 定向测试通过，包含真实 PostgreSQL 下的权限与幂等，以及官方 MCP 客户端的双协议双传输。此时导出的 OpenAPI 3.1 有 150 个操作，已通过官方 Schema 校验。 [浏览器产物](browser-reports.md) · [项目身份](environments.md) · [验收向量](acceptance-vectors.md)

2026-12-12，合入 Native 调试与调度、IAM、MCP 订阅、目录及进程、工作副本 Git 提交后的主目录。设置 `RUNISLE_TEST_GECKODRIVER=/snap/bin/geckodriver` 和 `RUNISLE_TEST_FIREFOX_VERSION=162.0` 后运行 `bash scripts/test-control-plane.sh`，退出 0。隔离 PostgreSQL 两次迁移、11 个 Go 测试包和 `go vet ./...` 通过。顶层用例 120 通过，6 跳过。Firefox WebDriver 产品链路 8.32 秒，驱动直连 4.33 秒。未为此脚本注入实机参数的 6 项为 E2B Workspace、Embed、空闲预算，Native KVM、Playwright 夹具和完整快照。另见 [生产 Jailer 三项联验](native-hosts.md#单槽位连续使用)、[9 项 PostgreSQL 竞态检测](mcp.md#资源订阅与撤权验证) 和 [工作副本提交](workspace-commit.md)。这些记录没有包含本修订重建 Compose 后的部署验收。

2026-12-12，从 `0035` ZIP 进行隔离 Compose 验收。可信 TLS、REST 租户边界和 MCP Origin 通过，Chromium 13 项通过、8 项因实机环境未配置而跳过，用时 34.4 秒。恢复到新栈后复核访问策略和检查点字节，损坏归档触发预期拒绝且阻止 API 与 worker 启动。该日志没有保留完整命令退出码。之后从同一包创建旧库，合入 `0034` 后二次迁移、租户保留和原 `0035` 摘要通过。合入 `0036` 后在 `kvm2` 使用生产 Jailer 完成两种语言调试和 Host 调度控制台用例。 [调试](native-debug.md) · [Host](native-hosts.md)

### 启停、授权预览和租户预算集成

2026-12-12，合并启停、预览和租户预算后的独立 PostgreSQL 竞态测试通过 12 项，用时 84.011 秒。覆盖双协议 MCP、撤权、运行时启停、预算、私有预览、矩阵、Host 和 OpenAPI。进一步加强启动预留检查后，旧库升级、Host 最后一个盘位和失联、旧计划重建、启停和撤权 5 项复测通过。前端类型检查和生产构建通过，仍有首包超过 500 kB 和环境配置页分块警告。各模块的实机验收环境与未覆盖项分别见下表。

2026-12-12，含 `0040` 的独立源码包完成 TLS 部署、API 和 worker 重启、备份恢复、损坏备份拒绝、从 `0037` 升级和使用升级前备份回滚，退出码均为 0。该包执行 `bash scripts/test-control-plane.sh` 退出 0，12 包 130 个顶层用例通过。6 项实机专用测试因本轮未传入 E2B 或 KVM 环境跳过。`TestPostgresBrowserProviderProduct` 用时 4.00 秒。Firefox 162.0 的 `TestPostgresLiveWebDriverProduct` 用时 7.79 秒，`TestLiveGeckoDriver` 用时 4.82 秒。OpenAPI 3.1.0 共 182 个操作。[部署复验](deployment.md#0040-独立源码包复验)

## 必做需求

表内的**实测结论**来自各行链接的专项报告。执行版本、命令、证据和限制以相应批次为准。最后一列只提供复验入口，列出入口不表示本轮已经运行，也不表示一个用例覆盖整行。请同时核对[版本锁](../versions.lock.json)、[环境记录](../ENVIRONMENT_REPORT.md)、[原始需求](../checklists/requirements.csv)和[第三方组件许可](../frontend/NOTICE.md)。

- Go 链接指向测试源码。使用专项报告要求的独立环境和临时数据库，在源码根目录以 `go test -count=1 -v -run '^TestPostgresProjectAccess$' ./internal/httpapi` 为例，替换函数名和所属包路径。前置条件缺失时的 `SKIP` 不作为成功。[控制面脚本](../scripts/test-control-plane.sh)仅为本机后端用例准备临时 PostgreSQL。独立 Guest、外部浏览器和官方运行时另有前置条件。
- 浏览器链接中的选择器接在 `bash scripts/test-console.sh tests/management-console.spec.ts` 后。使用专用账号与临时环境。单盘、恢复和升级的实际命令见[单盘手册](../docs/SINGLE_DISK.md)与[部署报告](deployment.md)。

| ID | 实现与验证面 | 当前证据和待验范围 | 定向复验入口 |
| --- | --- | --- | --- |
| INF-01 | Native Host Agent KVM 和设备探测、私有 socket、隔离资源 | 单机实测 KVM、版本、容量、探测、排空、维护、恢复和拒绝新分配。同一物理机上两个独立 Jailer 节点实测断联、拒绝重挂、检查点副本恢复、回联和独立写入。容量争用由 PostgreSQL 协议夹具验证。[双节点](native-two-hosts.md)  [Host](native-hosts.md) [Native 报告](native-runtime.md) | [`TestPostgresNativeHostsPlacement`](../internal/httpapi/native_hosts_integration_test.go) |
| VM-01 | E2B 和 Native Provider、Guest 命令、文件与 readiness | PostgreSQL/REST/MCP 及两个后端的实机路径有证据。Jailer 的专用 UID/GID、进程隔离、限额和重启回收通过。其余管理页面继续验收。 [E2B](e2b-runtime.md) · [Native](native-runtime.md) | [`TestPostgresRuntimeHTTP`](../internal/httpapi/runtime_integration_test.go) |
| VM-02 | 启停、Native resident pause 和完整快照、E2B 内存休眠 | 两种暂停恢复均有实机证据。[独立进程与 Jailer](native-power-jailer.md)核对驻留内存、进程回收、恢复身份、不兼容副本拒绝、盘与内存字节。Native 从冻结工作盘冷启动独立副本，父机内存仅随原实例恢复，已验证换写不影响父盘。E2B 目前拒绝显式 fork，独立快照能力待验。[克隆范围](sandbox-fork.md) [E2B](e2b-runtime.md) · [Native](native-runtime.md) | [`TestPostgresSandboxFork`](../internal/httpapi/runtime_fork_integration_test.go) |
| LIFE-01 | 硬期限、定时删除、累计预算、空闲动作与 Provider 保留 | PostgreSQL 多 worker 调度去重和丢回执恢复通过。生产 Jailer 实测到期回收并保留未保存盘，Chromium 实测空闲暂停、恢复和正常关机。固定版 Embed 实测空闲休眠、恢复及剩余预算。两个 Provider 均已核对启停、重启、预算续期与工作文件。[临期与周期保存](automatic-checkpoint.md)通过。自动恢复和独立保留期仍待交付。 [启停](sandbox-power.md) · [硬期限](hard-expiry.md) · [定时删除](scheduled-deletion.md) · [累计预算和空闲策略](runtime-budget.md) | [`TestPostgresAutomaticCheckpointRecovery`](../internal/httpapi/automatic_checkpoint_integration_test.go) |
| PROJ-01 | 项目、归档、对象、备份恢复 | 已验证[成员授权的 CAS、撤销与重放拒绝](project-access.md)，计算清理后恢复项目对象和工作副本，跨节点恢复核对字节和 ACL。项目删除需先归档和审批，保留期内可取消，既有共享对象受保护。 [存储](workspace-storage.md) · [Rocky 恢复](rocky-cross-node.md) · [保留与回收](project-retention.md) | [`TestPostgresProjectDeletion`](../internal/httpapi/project_deletion_integration_test.go) |
| REPO-01 | Git URL、GitHub Cloud alias、本地仓库来源和授权关联 | 本地多 remote、[受信 SSH 映射与身份变更](repository-aliases.md)和公开探测已验证。受控回环 TLS 验证私有 HTTPS 凭据探测、轮换与审批推送。自托管与别名身份使用受控 HTTPS 服务。未验证第三方真实账户或 SSH 实际仓库传输。[凭据](repository-secrets.md) · [推送](repository-push.md) [仓库测试](repository-sync.md) | [`TestPostgresRepositoryAliasesHTTPMCP`](../internal/httpapi/repository_aliases_integration_test.go) |
| REPO-02 | 访问状态与项目匹配分开 | 真实 Git 与回环 TLS 验证空仓库、拒绝、ref 缺失和网络错误。已核对别名登记、权限隔离及连接失败后的恢复点打开。SSH 传输和真实自托管实例待验。 [仓库测试](repository-sync.md) | [`TestGitRepositoryProbeAgainstLocalGit`](../internal/platform/repository_probe_test.go) |
| SYNC-01 | 目录分块、Git 对象增量和业务版本发布 | [登记与跨会话恢复](connector-identity.md)已验，[同版本零上传、相邻提交传输 612 字节、断点续传和改动拒绝](connector-transfers.md)，Native 会话 Guest 恢复。[受控 HTTPS 远端抓取](remote-fetch.md)实测相同分支零重复传包、增量和缺包恢复。[首次导入与增量](remote-import.md)经跨会话真实运行验证。 [Connector](connector.md) · [Git](git-connector-source.md) · [会话](sessions.md) | [`TestPostgresRemoteImportFirstSync`](../internal/platform/repository_import_integration_test.go) |
| SYNC-02 | Git HEAD/index/dirty、工作区三方合并 | `kvm2` 的 Native Guest 创建提交后，跨会话恢复了分支、HEAD、暂存区和工作树。离线 Git 校验导出 bundle，PostgreSQL 验证冲突保护。[目录旧基线](connector-stale.md)和[混合来源](mixed-sync.md)分别保留修改双方及原始基线。[受控读取](remote-fetch.md)遇到未解析的 LFS 指针和子模块时拒绝发布。递归下载和 Git 暂存时自动对比两个远端修订未覆盖。 [会话](sessions.md) · [Git 检查点](guest-workspace-checkpoint.md) · [合并](workspace-merge-knowledge.md) | [`TestPostgresGitConnectorSourceRoundTrip`](../internal/httpapi/git_connector_integration_test.go) |
| SES-01 | 业务会话 ID、外部会话映射、项目绑定、解绑和关闭 | REST/MCP 重连和 Chromium 验证同副本继续、绑定冲突、撤绑、关闭和租户隔离。 [会话](sessions.md) | [`TestPostgresSessionRESTMCP`](../internal/httpapi/sessions_integration_test.go) |
| SES-02 | 解析、固定 Workspace、同步计划和环境待选状态 | 整合到 Native/E2B 实机就绪和恢复，Chromium 验证从保存版本启动和直接重访会话。[授权远端 ref](remote-fetch.md)与[首次导入后的五个真实 Guest 会话](remote-import.md)核验同一来源就绪、继续副本、创建新版本和检查点恢复。 [会话](sessions.md) | [`TestPostgresSessionOpenLaunchesAndContinuesWorkspace`](../internal/httpapi/session_runtime_integration_test.go) |
| WS-01 | Workspace 版本、独占租约、本地保存和归档物化 | 两后端已实机验证 Guest 文件保存和恢复。已验证稳定逻辑存储引用、写入者与 Guest 关联及按所选检查点读取文件和 Git 的本机校验。 [本机证据](workspace-storage.md)、[逐检查点恢复](business-recovery.md)、[对象发布和条件回收](object-storage.md)与[同盘重启及新栈恢复](single-disk.md)已验。Native 还通过 Git 元数据回传、幂等重放、离线 bundle 和 0033→0035 数据库升级。REST/MCP 和 Chromium 已核对授权导出。跨节点物理 fencing、E2B 的 Git 元数据恢复仍有缺口。 [Guest 检查点](guest-workspace-checkpoint.md) · [工作区工具](workspace-tools.md) | [`TestPostgresWorkspaceStorageHTTP`](../internal/httpapi/storage_integration_test.go) |
| TASK-01 | AgentTask、AgentRun、私有副本、取消、重试和三方合并 | PostgreSQL、REST、MCP 和 Chromium 验证独立副本及重试。已验证 [工作副本提交](workspace-commit.md) 的 HEAD、index、指定路径和导出重放。已核验[受控远端审批推送](repository-push.md)。[真实并行任务](native-agent-git.md)验证两个分支、两个独立工作盘和写租约、日志、差异与审计。 [任务](agent-tasks.md) · [合并](workspace-merge-knowledge.md) | [`TestNativeAgentGitKVM`](../scripts/nativeagent/agents_test.go) · [`TestPostgresAgentTaskIsolationAndCancellation`](../internal/httpapi/agent_tasks_integration_test.go) |
| DEBUG-01 | Guest argv、文件及执行记录 | Native/E2B 执行和字节读写已实测，E2B 管理台验证文本编辑。Native PTY 已通过 Chromium、REST/MCP、真实 Guest 和生产 Jailer，实测输入回执丢失重放、终端续接及回收。[Guest 目录](guest-files.md) 已核验新旧 E2B 模板和 Native，实测 Native 进程、取消、采样和执行日志。[E2B PTY](e2b-terminal.md) 已用固定新版模板、真实 Guest 和 Chromium 核验。[独立 API 与 worker 的 E2B 预览](e2b-preview-worker.md)已通过隔离 Compose 和真实 Embed，完整历史指标仍待验。 [Native](native-runtime.md) · [终端](native-pty.md) · [E2B](e2b-runtime.md) | [`TestPostgresGuestTransfer`](../internal/httpapi/runtime_transfer_integration_test.go) |
| DEBUG-02 | Go/Delve 和 Python/debugpy DAP | 生产 Jailer 验证 Go 和 Python 的授权启动、断点、单步、调用栈、局部变量、进程回收。待验既有进程 attach、源码变动、日志和实机超时回收。 [实测](native-debug.md) [实施清单](../openspec/changes/build-microvm-studio-v3/tasks.md) | [`TestPostgresDebugRESTMCP`](../internal/httpapi/runtime_debug_integration_test.go) |
| KB-01 | 固定版本、正文、Go 符号、依赖、任务与测试状态索引 | PostgreSQL、REST、MCP 及 Chromium 验证来源和权限，覆盖 stale 和删除。两个独立项目、私有工作副本、敏感内容过滤、旧版本重建及访问收回均已验证。 [知识库](project-knowledge.md) · [索引](workspace-merge-knowledge.md) | [`TestPostgresProjectKnowledgeRevisionsAndRevocation`](../internal/httpapi/project_knowledge_integration_test.go) |
| TPL-01 | 隔离构建、模板发布、兼容矩阵、日志 | [两种模板实测](image-builds.md)涵盖固定 Native 制品与 E2B Embed build、安装版本与默认路径、许可声明、验证失败、发布、启动与退役。兼容性证据仅覆盖记录中的工具组合。 | [`TestPostgresImageBuildVerificationAndRelease`](../internal/platform/image_builds_integration_test.go) |
| STORE-01 | 项目对象、Native ext4 工作盘、检查点物化 | 两后端实测物化与[工作区换绑](workspace-attachments.md)，单机两个 worker 并发重挂只有一个成功，Host 重启后拒绝旧纪元。[单机 Native 卷](local-volumes.md)实测独占、离线扩容、整盘备份及同机空卷目录恢复。E2B 原生卷和跨节点 fencing 未验。 | [`TestPostgresNativeVolumes`](../internal/httpapi/runtime_volume_integration_test.go) |
| NET-01 | Native 无 NIC 基线、Embed 代理与 Native 私有路由 | Embed 代理和多 Guest 的定向 Vsock 路由实测，含退出后路由关停。Native 和同进程 E2B 已验证受限端口、一次性票据和撤销。[独立 API 和单 worker 的委托预览](e2b-preview-worker.md)通过，缺少凭证时拒绝。通用双栈出站策略待验。 [授权预览](guest-preview.md) · [E2B](e2b-runtime.md) · [Native 多镜像](native-dag.md) | [`TestPostgresPreviewDelegation`](../internal/httpapi/preview_integration_test.go) |
| MCP-01 | 官方 SDK，stdio、Streamable HTTP，两个协议 | 真实客户端验证双协议双传输、访问范围、业务会话重连及全部 10 个 Prompt 的发现。已验证现代双传输与旧版 stdio 的资源更新及撤权，跨租户相同 URI 隔离与 16 个订阅位断连回收通过。旧 HTTP 未声明订阅。 [MCP](mcp.md) | [`TestPostgresMCPResourceSubscriptions`](../internal/httpapi/mcp_subscriptions_integration_test.go) |
| UI-01 | shadcn 控制台、项目、工作区、会话、任务、知识、沙箱与操作 | Chromium 已从生命周期总览修改沙箱策略，读回期限和回收操作，也核验了 390 px 布局。实测 Host 管理、排空以及两语言调试控制台。其余路由继续验收。 [控制台](management-console.md) · [会话](sessions.md) · [生命周期](scheduled-deletion.md) | [`-g 'manage a project and restore persisted bytes'`](../frontend/tests/management-console.spec.ts) |
| IAM-01 | 租户与角色、API key、ACL、版本、配额和审计 | 已验证真实 PostgreSQL 隔离、撤销、并发配额和审计。已验证成员与密钥管理界面及降权后收起回执。已验证[私有仓库凭据](repository-secrets.md)和[操作撤权、审计与恢复](control-plane.md#0047-组合复验与丢失回执后的恢复)。[项目成员管理和隔离撤权](project-access.md)通过。浏览器测试账号的注入随测试运行验证。[成员与密钥](access-management.md)  [控制面](control-plane.md) | [`TestPostgresProjectAccess`](../internal/httpapi/project_access_integration_test.go) |
| OPS-01 | Compose、健康端点、备份恢复、systemd 示例和固定制品 | 已验证 HTTPS、空栈安装、卸载重装、重启恢复、损坏归档拒绝、v3 回退和生产 Jailer。[Rocky 专属来宾](native-systemd.md)验证了 systemd 安装、服务重启与卸载。Rocky 跨节点恢复、[成员和测试产物恢复](business-recovery.md)通过。[单盘检查与重启恢复](single-disk.md)和[同机 E2B](e2b-single-node.md)通过。原生模式另有[独立 API 和 Worker](native-power-jailer.md)重启和旧回执实测。真实 v2 升级需旧部署或备份。 [部署](deployment.md) · [Rocky](rocky-cross-node.md) · [Native](native-runtime.md) | [`test-single-disk.py`](../scripts/test-single-disk.py) · [`test-deployment.py`](../scripts/test-deployment.py) |
| RUNTIME-01 | E2B 与 Native 的独立所有权、能力检查和观测 | kvm2 专用 Embed、[同盘部署与恢复](e2b-single-node.md)、Native 双实例和两张镜像选择已实测。[双节点恢复](native-two-hosts.md) 验证同一物理机的两个独立运行节点、等价镜像放置、排空、失联、拒绝重挂及回联回收。[显式开发模拟器](devmock.md)独立验证失回执重查和生产入口拒绝。跨物理宿主容灾与共享盘接管未验。 [E2B](e2b-runtime.md) · [Native](native-runtime.md) | [`TestE2BOwnershipProofAndProviderTransport`](../internal/runtime/envd_test.go) |
| ENV-01 | 发布固定镜像、组合属性和 Guest 证据 | [模板构建](image-builds.md)记录同机多个工具版本、默认路径和具体探针组合，按实际构建标识与摘要固定，退役后拒绝新分配。 [环境](environments.md) | [`TestVerifiedToolCombinations`](../internal/platform/environment_combination_test.go) |
| ENV-02 | Profile revision、项目环境绑定和版本 CAS | REST/MCP 验证不可变计划和并行更新，完整套件场景待验。 [环境](environments.md) | [`TestPostgresEnvironmentSelectionVectors`](../internal/httpapi/environment_vectors_integration_test.go) |
| ENV-03 | 绑定选择、环境历史和跨会话计划 | PostgreSQL、REST 与 MCP 验证兼容镜像的跨会话历史、绑定优先、归档阻塞、显式锁定的独立来源和原计划保留。公开请求在[独立双节点](native-two-hosts.md)验证同构建自动选址与锁定计划拒绝。完整组合向量继续验收。 [环境](environments.md) | [`TestPostgresSandboxEnvironmentPlacement`](../internal/httpapi/sandbox_placement_integration_test.go) |
| ENV-04 | 环境指纹、工具版本与失效证据 | 固定来源和探测失效后的复核已验。在同一根镜像上，两台 Guest 分别激活 Go 1.24.0 与 1.25.0，实际测试进程重叠 19.02 秒，独立写盘与检查点字节通过复核。此双版本用例使用目录来源。[同项目 Git 双任务](native-agent-git.md)另验控制面连续观察两项执行均运行、Git 状态和工作盘隔离、全局配置不变。 [环境](environments.md) · [同镜像双 Go](native-toolchains.md) | [`TestPostgresEnvironmentDirectoryExecutionAndRevocation`](../internal/httpapi/environments_integration_test.go) |
| PROJ-02 | 非 Git 项目、资产、稳定 ID 和测试目标 | 已实测平台发布的 manifest、套件证明的登记与跨会话解析、撤销重绑、跨租户隔离，以及导入文件自报套件 ID 时拒绝绑定。[本机凭据](connector-identity.md)及[签发应用身份](application-identities.md)已验。[平台清单签章和受信套件](project-signatures.md)已核对签发、撤权和错误证明。 [身份](environments.md) · [矩阵](test-matrix.md) | [`TestPostgresSignedProjectIdentities`](../internal/httpapi/project_issuance_integration_test.go) |
| E2E-01 | 测试目标、套件、固定版本和 TestPlan | 无 Git 测试资产、计划与预检有真实服务证据。目标凭证和完整授权策略待验。 [矩阵](test-matrix.md) | [`TestPostgresNonGitTestMatrix`](../internal/httpapi/test_matrix_integration_test.go) |
| E2E-02 | 矩阵预览、覆盖集合、限额、固定组件计划和独占工作区 | PostgreSQL 验证受限展开、预览失效、每个 attempt 的所有者与租约。`0033` 通过旧版本在途记录恢复、歧义归属整批回滚、撤权和重复分配回归。`kvm2` 验证超过 Host 容量时拒绝预检。`0040` 已核验租户预算、超额、预览过期、必测集合、能力复查和旧输入复跑。 [矩阵预算](matrix-preflight.md) · [矩阵](test-matrix.md) · [多镜像](native-dag.md) · [工作区归属](test-run-allocation.md) | [`TestPostgresMatrixQuotas`](../internal/httpapi/test_matrix_quota_integration_test.go) |
| E2E-03 | 单镜像三引擎、多镜像 DAG 和独立 cell | `kvm2` 上单镜像和多镜像均通过 Chromium、Playwright Firefox 与 WebKit。多镜像还实测了依赖未就绪、取消和两个 Chromium cell 的执行重叠，核对独立写副本、租约与路由回收。测试账户隔离仍待验。页面跳转约束 PE-036 未通过。 [单镜像](native-test-run.md) · [多镜像](native-dag.md) | [`TestPostgresNativeMatrixProduct`](../internal/httpapi/native_matrix_integration_test.go) |
| E2E-04 | 锁定 Linux 浏览器与远端能力校验 | 实测 Chromium、Playwright Firefox、Playwright WebKit 和经 HTTPS WebDriver 接入的 Mozilla Firefox 162.0。[环境诊断](browser-environment-vectors.md)已核验缺失 Safari 端点与执行器不匹配时的拒绝。Safari/macOS、Windows 和外部 Selenium Grid 实机需要获授权端点。 [Native 浏览器](native-playwright.md) · [WebDriver](webdriver.md) | [`TestPostgresBrowserProviderProduct`](../internal/httpapi/browser_provider_integration_test.go) |
| E2E-05 | TestRun、attempt、分片、覆盖、产物与保留 | `kvm2` 已验证框架重试、完整和遗漏分片、失败断言、资源回收、截图，以及按 attempt 采集的 Chromium 录像、脱敏追踪和日志。REST/MCP 下载摘要一致，JUnit 与 HTML 已验证。Playwright Firefox、WebKit 的捕获、站内受限时间线、完整分片汇总与缺片禁止汇总已验。Playwright blob 原格式和固定失败复跑实机仍待验。 [TestRun](native-test-run.md) · [分片](native-dag.md#并发分片与框架重试) · [报告](browser-reports.md) · [浏览器诊断产物](browser-capture.md) | [`TestPostgresShardReportFinalization`](../internal/platform/test_report_access_integration_test.go) |
| MCP-02 | 保留 132 个工具输入输出合同，按主体和运行时能力枚举 | 2026-12-12，`TestRegisteredToolCoverage` 核对实际加载的 132 个处理器，含 4 个启停和续期、5 个网络与端口、2 个[文件传输](guest-transfers.md)工具。另含 [工作副本换绑](workspace-attachments.md)和[独立克隆](sandbox-fork.md)。本版还接入[本地卷](local-volumes.md)、[镜像构建](image-builds.md)、[项目删除](project-retention.md)。经授权的管理员可发现[远端 Git 推送](repository-push.md)，测试仅使用隔离端点。[逐项业务回执](mcp-matrix.md)按同步结果和异步受理分开记录。每个角色实际可发现的工具数另由双协议测试核对。 [注册表](../internal/mcpapi/tools.go) · [协议验收](mcp.md) · [原合同](../contracts/mcp-tools.json) | [`TestPostgresMCPContractMatrix`](../internal/httpapi/mcp_matrix_integration_test.go) |
| UI-02 | 环境目录、绑定、历史与 TestPlan / TestRun 管理 | Chromium 实测三种固定制品登记、查看和禁用、成员权限，以及镜像拓扑的保存、绑定、预检、矩阵限额和受阻结果。从失败运行派生预览并启动独立 attempt 的控制台路径通过。远程浏览器配置编辑、其他平台和多角色组合仍待验。 [制品登记](environment-console.md) · [失败复跑](browser-reports.md) · [WebDriver](webdriver.md) | [`-g 'save a test target and keep a blocked matrix distinct from success'`](../frontend/tests/management-console.spec.ts) |

## 环境依赖

真实 Safari、macOS 与 Windows 浏览器需要获授权的远端节点。v2 实例及旧客户端升级需实际基线。对象保留、数据面隔离和公开入口见对应 OpenSpec 项。

## 端到端验收 A–K

| 原验收组 | 已执行的业务路径 | 仍缺的整链证据 |
| --- | --- | --- |
| A 跨会话 | Connector 首传和增量、保存版本启动、新会话恢复及两台 Guest 的 Git 隔离。 [会话](sessions.md) · [Guest 工作区](guest-workspace-checkpoint.md) | [上游关闭、撤权与零重传](remote-import.md)在真实 Native 完成。远程高耐久点仍需独立证明。 |
| B 仓库 | 真实 Git upload-pack、固定 HEAD 与 index、本地 URL rewrite、目录与文件边界。 [32 个 Git 场景](acceptance-vectors.md#git工作区与持久化) | [按权限和固定 ref 的读取](remote-fetch.md)使用受控 HTTPS，本轮未覆盖真实第三方账号或 SSH 传输。 |
| C 并行任务 | 独立任务工作区、同文件改动与冲突、撤销、重试、目标 generation CAS。 [任务](agent-tasks.md) · [合并](workspace-merge-knowledge.md) | [真实双 Guest](native-agent-git.md)、[本地提交](workspace-commit.md)和[审批发布](repository-push.md)分别通过，未在同一轮将双来宾改动直接发布至外部托管平台。 |
| D 生命周期 | 后台硬期限、独立删除时间、恢复盘、Host Agent 重启、E2B 暂停保留、对象备份恢复，以及真实 Native/E2B 空闲动作与累计预算。 [硬期限](hard-expiry.md) · [定时删除](scheduled-deletion.md) · [空闲与预算](runtime-budget.md) | [保存失败与期限交错](automatic-checkpoint.md)已验。独立保留到期、跨节点物理 fencing 待验。 |
| E VM/Guest/网络 | 私有 Jailer、Vsock、非 root Guest、进程树回收和定向多 Guest 服务路由。 [Native](native-runtime.md) · [多镜像](native-dag.md) | [分进程预览](e2b-preview-worker.md)和[原生卷停机重配置](local-volumes.md)已验。双栈出口策略、完整 Host/Guest 指标待验。 |
| F MCP | SDK 双协议双传输、授权与隔离、样例输入输出、会话和项目恢复。 [MCP](mcp.md) · [工作区工具](workspace-tools.md) | [逐工具矩阵](mcp-acceptance.md)覆盖 132 项。受控临时端点不代表真实托管账号已验。 |
| G 管理台、调试与知识 | 真实 Chromium 操作项目、工作区、会话、任务和知识索引。Native PTY 支持重连、输入重试和尺寸变化。两语言断点、堆栈、单步及变量已验证。 [调试](native-debug.md) [管理台](management-console.md) · [终端](native-pty.md) | 源码版本变化、调试日志、既有进程 attach 与管理台资源页全覆盖。 |
| H 交付 | 从源码 ZIP 构建、校验归档 SHA-256、HTTPS 登录、备份和新栈恢复。 [部署](deployment.md) | 最终交付时仍需全体 Must 有可定位状态，并复核最新制品。 |
| I 项目多环境档案 | 跨会话历史、固定计划、源码与依赖指纹、绑定歧义、归档保护、显式锁定及同镜像并行激活 Go 1.24 和 1.25。 [环境](environments.md) · [双版本实机](native-toolchains.md) | [双 Go 携带 Git 来源](native-agent-git.md)已验。全部凭证类型和组合仍需分别核对。 |
| J 非 Git 浏览器 | 非 Git 套件、真实三引擎、三 Guest 路由、分片并发、缺片与断言失败分开记录。 [矩阵](test-matrix.md) · [多镜像](native-dag.md) | [三引擎录制与日志](browser-capture.md)及分片报告已验。Playwright blob、真实 macOS/Windows、账号与测试数据隔离待验。 |
| K 双 Provider | 真实 Embed 创建、文件、执行、休眠恢复和终止。Native 独立管理 Guest 和[完整快照](native-power-jailer.md)，支持[冻结工作盘独立克隆](sandbox-fork.md)。两端均已验证[启停和预算续期](sandbox-power.md)，E2B 当前不提供独立克隆。 [E2B](e2b-runtime.md) · [Native](native-runtime.md) | [E2B PTY](e2b-terminal.md)与限定范围的 Native 冷克隆通过。E2B 显式 snapshot/fork 和卷数据面待验。 |
