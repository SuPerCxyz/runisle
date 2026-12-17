# E2E 测试、浏览器矩阵与项目环境恢复

版本：v3；核查：2026-12-10（Asia/Shanghai）。本文件要求实现真正可运行的 E2E 编排、页面和 MCP；示例与规划均不是已通过的测试报告。统一 wire 以 [DOMAIN_CONTRACTS.md](DOMAIN_CONTRACTS.md) 和 contracts 为准。

**0060 受验基准的浏览器限制**

锁定版 Native Playwright 测试执行器在检查页面时，未能阻止跳转到未授权的另一个回环端口。只在隔离、受信且无敏感凭据的合成测试环境中使用，所有可达服务均须获得明确授权。涉及不受信页面、未经许可的跳转或一般互联网导航时，请停用这条执行路径。旧镜像需要换成已复验的新构建并重新探测。详见[PE-036 执行结果](../reports/native-test-run.md#0060-跳转约束未通过)。

## 1. 用户目标与对象关系

一个 Project 可以配置多个 EnvironmentProfile：开发调试、构建、单元测试、E2E runner 等可分别固定依赖及版本。同一镜像也可以同时包含 Go、Node、Python、多种浏览器，不按“一个项目只能一种语言/一个镜像”建模。profile_id 标识配置，profile_revision_id 标识不可变版本。

TestPlan 属于 Project，并有不可变 revision；它引用测试代码 revision、一个或多个 target_id、可用的 profile_revision_id、矩阵轴、必测规则、重试/并行/时间预算与产物策略。运行时固定 test_plan_id 与 revision，之后编辑计划不会改写已有 TestRun。

TestPlan.environments 可包含多条 component_key + role + environment_request，并以依赖 DAG 表示应用、测试 runner 和依赖服务的启动顺序。role 固定为 workspace|app_under_test|test_runner|dependency；task_kind 单独标 e2e。单个 cell 可以解析出多个 component 的 plan_id，保留其关系，不能把数据库、应用和浏览器硬塞进一个镜像才能运行。依赖环在预览时拒绝，节点分别记录 readiness、deadline、访问与清理。

| 对象 | 必须保存 |
| --- | --- |
| TestTarget | 稳定 target_id、所属 Project、类型、URL/服务引用、网络/认证引用、readiness、是否允许修改数据 |
| TestPlan revision | 测试来源与运行命令、profile/target 引用、矩阵、预算、必测与跳过规则 |
| Matrix preview | 固定输入、所有 cell、每 cell 的环境解析结果与能力、预算、阻塞和排除原因 |
| ResolvedEnvironmentPlan | plan_id、profile_revision_id、template_revision_id、runtime_instance_id、真实 Provider 与能力证据 |
| TestRun / cell / attempt | 锁定的预览与版本、执行状态、独立 Workspace、实际环境、结果、产物、清理状态 |

scope 使用闭合对象 {kind: project|source|path, source_id?, path?}；source/path 必须有 source_id。Project revision 是固定所有来源的聚合 manifest。测试来源可以是 Git、目录、上传归档、artifact 或平台已保存的测试套件。target_only Project 不要求虚构一个 Git 地址，但运行测试仍要固定测试代码/脚本来源；只有 URL 不能重现测试。

新业务会话通过 tenant/principal + client namespace + external session ref 及已授权 Project 绑定恢复默认 profile、TestPlan 和 target。URL 是 target 的可变访问属性，不是唯一 Project 身份；同 URL 的不同租户、不同应用/环境不能自动合并。默认配置已被编辑时，继续原运行使用原 revision；新运行按显式策略解析新 revision并展示差异。

## 2. 三个环境位置必须分开

E2E 可能同时有应用、测试 runner、浏览器三处执行位置：

- 应用在某个 Sandbox 内从 Workspace 启动，或者 target 是已有测试站点。
- runner 通常在 E2BProvider/NativeFirecrackerProvider 的 Linux Sandbox 运行。
- 浏览器可以在同一 Sandbox 本地，也可以在外部浏览器节点运行。

provider_kind=e2b_runtime|native_firecracker 只描述 Sandbox runtime。外部浏览器使用单独的 browser execution provider 及其身份，不添加一个“Safari Firecracker Provider”冒充 Linux VM 能运行 macOS。

报告并列记录 application_os、runner_os、browser_os 及 browser engine/brand/channel/version。Linux runner 通过远端 WebDriver 操作 macOS Safari 时，浏览器 OS 是 macOS，runner OS 仍是 Linux。修改 user agent 或使用设备模拟不改变真实 OS。

## 3. 浏览器支持范围与可验证证据

Playwright 默认浏览器与真实品牌、真实操作系统的覆盖要求必须区分。[P1]

| 测试目标 | 本平台执行路径 | 报告名称与要求 |
| --- | --- | --- |
| Chromium / Linux | Linux Sandbox 中 Playwright | Chromium；记录实际版本及 headless 模式，不能自动叫 Google Chrome |
| Playwright Firefox / Linux | Linux Sandbox 中 Playwright | Playwright Firefox；其构建带补丁，不能冒充未经修改的品牌 Firefox |
| WebKit / Linux | Linux Sandbox 中 Playwright | WebKit on Linux；不能标“真实 Safari/macOS 已通过” |
| Google Chrome 或 Microsoft Edge / Linux | 安装真实品牌二进制、固定 channel，并真实启动验证 | 记录 brand/channel/version；基础镜像声明不足以证明已安装 |
| Chrome/Edge/Firefox on Windows 或 macOS | 对应 OS 的外部浏览器节点/已验证服务 | OS/二进制/driver 都以实际 session 返回值核验 |
| 真实 Safari / macOS | 已启用 safaridriver 的 macOS 节点，经 Generic WebDriver/Selenium adapter | Safari + 实际 macOS/browser version；没有节点则 blocked |
| iPhone/Android 视口模拟 | Playwright device/viewport 模拟 | 明确 emulated；不能称真机/iOS Safari 端到端验证 |
| 真实 iOS/Android 设备 | 经验证的设备 provider 与相应测试协议 | 本次未提供设备时 unverified/blocked，不用模拟替代必测真机 |

Playwright 文档说明其 Firefox/WebKit 使用特定构建，WebKit 不等于品牌 Safari；真实 Chrome/Edge 可按 channel 使用，但不是默认安装。[P1] 设备配置模拟 viewport、UA、touch 等行为，不创造真实手机或真实操作系统。[P2] Apple 官方的 Safari 自动化路径是 safaridriver/WebDriver，macOS 节点须启用 Remote Automation。[A1]

**强制交付基线**：同一固定测试套件在 Linux 上完成 Chromium、Playwright Firefox、WebKit 三个必测 cell 的真实运行，产生可打开的报告与各 cell 结果。只验证 Chromium、只显示三行静态 UI 或用三个 Chromium 实例冒充三引擎都不合格。真实 Safari 属于有条件实机验证：adapter 必须实现，缺 macOS endpoint 时明确 blocked；有 endpoint 后必须跑真实 Safari，不得悄悄改成 WebKit。

### 按固定环境和目标核查浏览器

在同一项目中选择已发布的来源、测试目标和浏览器环境档案版本。授权用户可以调用 `POST /api/v1/environments/resolve` 并设置新的 `Idempotency-Key`。将下方示例的六个 ID 换成实际值。使用 MCP `environment_resolve` 时，在参数对象内补充 `idempotency_key`。

```json
{
  "project_id": "my-project",
  "project_revision_manifest_id": "my-revision",
  "environment_context": {
    "task_kind": "e2e",
    "role": "test_runner",
    "scope": {"kind": "source", "source_id": "my-suite-source"},
    "target_id": "my-target"
  },
  "environment_request": {
    "mode": "profile",
    "profile_id": "my-browser-profile",
    "profile_revision_id": "my-profile-revision"
  }
}
```

这是对固定测试目标的诊断请求。它不创建沙箱或可执行计划。按 `environment_resolution.status` 和 `missing_capabilities` 选择下一步。

| 结果 | 处理方式 |
| --- | --- |
| `blocked`，缺少 `BROWSER_ENDPOINT_NOT_CONFIGURED` | 核对远端浏览器节点、授权目标、品牌、系统和版本。缺少 Safari 环境时保留阻塞状态。 |
| `needs_revalidation`，缺少 `BROWSER_RUNNER_COMPATIBILITY` | 查看探测记录，核对浏览器二进制与 Playwright 版本。修正后对固定镜像重新执行探测。 |
| 提示需要 TestPlan 预览 | 打开对应测试计划，核对固定环境、目标路由、必测集合与预算。通过预览后再明确发起运行。 |

目标 URL 只提供访问地址。没有受认可的身份记录时，不得根据同一 URL 自动合并项目或复用认证状态。服务端诊断与矩阵汇总的实测范围见[浏览器环境验收](../reports/browser-environment-vectors.md)。

## 4. Playwright 模板构建与版本锁定

采用官方 Playwright Docker 镜像作为输入时，构建流程仍需通过所选 Runtime 的模板构建器。Docker 镜像不是可直接提交给 Firecracker 的 Guest rootfs。

官方镜像含浏览器及系统依赖，不含项目的 Playwright npm package；项目安装的 @playwright/test/Playwright 版本必须与镜像内浏览器版本匹配，否则可能找不到对应 browser executable。[P3] 发布模板前应完成：

1. 从项目 lockfile 得到 runner/package 版本，选择对应、明确版本的基础镜像；记录 OCI digest 与目标 CPU 架构，禁止执行时漂移到 latest。
2. 按 lockfile 安装测试依赖，记录 Playwright package、实际 browser revision、Guest OS/libc 和 Guest Agent 版本。默认 glibc Linux 基线；不把 Alpine/musl 当作三引擎等价基础。[P3]
3. 在真实生成的 Sandbox 中分别启动三个引擎，加载本地受控测试页面并断言 DOM/截图；只有三个实测通过后才发布对应 supported 能力。
4. 浏览器以受控非特权账户运行；评估 browser sandbox、Guest 资源、共享内存和进程限制。不能把 Docker 的 --ipc=host 等参数原样当作 Firecracker 设置。
5. 若使用外部 Playwright server，锁定协议/包版本并测试连接；不把不匹配错误伪装成目标应用测试失败。

模板可预装多种语言/多个版本；选中的默认可执行路径必须记录。仅 capabilities 声称 node=22、python=3.12 或 browser=webkit，不足以通过验收。构建与包安装属于不可信代码执行，在隔离 Builder/Guest 进行。

## 5. TestPlan 矩阵与 matrix_preview

矩阵轴可包含 browser engine/brand/channel/version、browser OS、viewport/device、locale、timezone、color scheme、权限、环境 profile、target 与 shard。默认不把所有配置自动做无界笛卡尔积。

预览过程必须：

1. 固定 Project/测试来源 revision、TestPlan revision、target 配置版本与显式 environment_request。environment_request 的 mode 为 auto|profile|locked_plan；旧 template_id 与其互斥。
2. 计算请求组合数，在分配 VM 之前执行 max_cells、parallelism_limit、max_attempts、总时长与资源预算。建议初始默认 max_cells=24、parallelism_limit=4、每 cell 最多 2 次平台 attempt；管理员可配置，更改要可审计。
3. 使用 include/exclude 与必须覆盖清单生成确定的 cell_id。显示原始组合数、排除项与原因、最终 cell 数；不得为凑预算静默删掉浏览器或 target。
4. 每个 cell 都返回 capability=supported|unsupported|unverified，required、environment resolution、原因和所有 component 对应的 plan_id；未解析成功时返回明确阻塞详情，不伪造一个可执行 plan。
5. environment resolution 独立采用 resolved|needs_selection|needs_revalidation|incompatible|blocked；它不是 cell 的执行结果。
6. 检查实际 browser OS、协议、目标连通性、测试套件协议适配、认证引用、可用容量及所有硬要求。软偏好排序不能覆盖硬约束。
7. 预览绑定输入哈希、解析器/目录/能力版本和有效期。开始运行前重验证；过期配置或不再可用的版本返回 needs_revalidation，而不是换成另一镜像。

每 cell 的 component plans 至少明确 component_key、role、plan_id、runtime_instance_id、profile_revision_id、template_revision_id、外部 browser provider（如有）、实际匹配到的浏览器能力、资源、目标路由与证据。plan_id 引用不可变 ResolvedEnvironmentPlan，cell 的主 runner plan 也要明确。给用户展示“为何选中”“未满足什么”“将运行哪些组合”。

required cell 不支持/被阻塞时，默认不启动整套运行，返回完整矩阵与缺项；可配置执行已支持 cell以收集诊断，但总体只能标 incomplete/blocked，不能显示全部通过。显式排除和运行时 skipped 都必须保留理由；必测 cell 被 test.skip 跳过也不视作覆盖完成。

### 租户矩阵预算

管理员打开「租户设置」中的「测试矩阵预算」，可以降低每次运行的限制，或将其恢复至服务端上限。默认值和上限相同。

| 预算 | 默认值 | 计算方式 |
| --- | ---: | --- |
| 组合 | 24 | 矩阵展开后应用排除规则，再检查计划和租户限额。未验证、受阻、可选组合仍计入数量。原始展开另有 4096 组合保护。 |
| 并行 | 4 | 按计划请求值检查。实际并行数最多为所选组合数。不同节点分别累计同一波次的 Guest 槽位、内存、VMM 开销和磁盘。 |
| 每组合平台尝试 | 2 | 包含首次尝试。未指定重试时每组合仅执行一次。默认上限下单次运行最多 48 次平台尝试，框架内重试另按固定策略核验。 |
| 总时长 | 86400 秒 | 以运行创建时间计算截止时间。排队、并行波次和重试共享此期限，清理独立收尾。 |

保存时按版本检查并写入 `tenant.matrix_quota` 审计。REST、MCP 和控制台创建预览采用同一限制。超额预览返回 `MATRIX_TOO_LARGE`。预览有固定输入和到期时间，创建成功不占用 Guest。开始运行前复核原始组合、必测集合、组件、路由、目标和配额。Host 的心跳、排空及容量在预检和开始前检查，首次派发和重试按当前组合复核，实际预留仍由 Host 分配事务裁决。

降低预算会使超出新限制的预览在开始时返回 `ENVIRONMENT_REVALIDATION_REQUIRED`。正在执行的命令保留已有记录，后续派发和新尝试须重新满足限额。增加预算不会扩大已固定的覆盖范围。失败复跑生成独立预览，仅选择上次可执行且失败的组合，并行数最多为该子集大小。复跑保留原始必测总数，因此部分复跑成功也不能把原始覆盖缺口计作通过。

预览有效期最多 15 分钟。失败复跑也受选中组件原环境计划、镜像探测、远程浏览器探测和专用路由最早到期时间约束。等待配额锁或验证执行环境期间如果已过期，启动返回 `PLAN_EXPIRED`。请重新预览。已接收的运行仍可凭相同幂等键查回，重复请求不会增加运行或申请资源。

### 从旧版解析器升级

升级到 `0040` 前先停止接收新测试，让旧 worker 处理完所有运行及其子操作，再停止旧控制面和 worker。仍有在途测试时，迁移会报出 `Drain active TestRuns` 并回滚。此时继续使用旧版本排空队列，然后重新迁移并启动新版控制面。旧租户自动使用默认上限，历史运行、预览和产物仍可查阅。

- 旧版未使用的预览不能直接派发。遇到 `ENVIRONMENT_REVALIDATION_REQUIRED` 时，在测试计划中重新预览，或使用新幂等键对当前计划和项目修订请求 `POST /api/v1/test-plans/{id}/matrix-previews`，复核预算后使用新的预览 ID 和摘要。
- 对 `runisle-matrix/1` 历史记录，可在运行详情发起失败组合复跑，或带原运行版本请求 `POST /api/v1/test-runs/{id}/retry-previews`。服务重建原固定组件和环境，按 `runisle-matrix/2` 重新校验配额、版本、能力和容量。原计划已变更或原环境无法重现时，请重新预览完整计划。失败组合复跑始终保留原始覆盖总数。

详见[迁移验证记录](../reports/matrix-preflight.md)。

## 6. 并行、重试与隔离

每个并行 cell/平台 attempt 从同一个固定项目/测试 revision 创建独立 Workspace 写副本；不得共享可写 Git 工作树、node_modules、SQLite、浏览器 profile、报告目录或测试账户状态。只读缓存可按 tenant、依赖锁与模板版本复用。

应用若由测试启动，默认每 cell/attempt 独立应用进程、端口与数据命名空间；多个 cell 共用已有 target 时，要求计划声明测试数据隔离方案。无法保证的写入型用例串行执行或 blocked，不假定浏览器 context 能隔离服务器数据库。

状态独立于 capability，至少包括 queued、provisioning、running、collecting_artifacts、passed、failed、skipped、blocked、cancelled、timed_out。具体 wire 由统一合同确定。每次 attempt 追加记录，不覆盖前次错误和产物。框架内部 test retry 与平台重新建环境的 attempt 分开计数；重试成功仍保留 flaky 事实。[P4]

分片与并行必须有可核验的覆盖：记录 shard index/count、测试清单摘要、分片工具版本和所有分片返回值。合并 Playwright blob/HTML 报告时检查数量、输入 revision 与 cell 身份，缺 shard 不能当完整结果。[P5] 不承诺并行数量与加速比例线性。

Agent 修复代码后生成新 Workspace checkpoint 与新的 TestRun 输入；不能把前一个运行的 source revision 改成修复后的版本。取消、期限和失败停止策略作用于任务与子进程；仍需收集有限日志并清理浏览器会话。

控制台可从已结束的运行选择“预览失败复跑”。服务端保留出现断言失败、执行错误或超时的可执行组合，固定原项目、测试计划、目标和组件环境，并重新检查权限和能力有效期。确认预览后启动新的运行。结果页提供原运行链接和原计划必测数量。

## 7. 外部浏览器 Provider 的最低实现

必须实现 **Generic WebDriver/Selenium adapter** 对已有受权 endpoint 的对接，支持：能力探测/配置校验、创建 remote session、返回实际 capabilities、执行对应 WebDriver 测试、截图/基本日志、取消、quit 与失联清理。凭证使用 secret reference；endpoint 通过管理员 allowlist 配置，不由任意项目内容指定管理网地址。[S1]

Safari 用 WebDriver 测试 suite/共享用例适配层。现有 Playwright 测试文件不能仅换一个 URL 就自动变成 Safari WebDriver 测试；runner protocol 必须匹配。Playwright 的 Selenium Grid 集成目前为实验功能，并限定 Chrome/Edge 路径，不能拿它为 Safari/Firefox 兼容背书。[P6]

缺 endpoint/凭证/节点时仍须交付 adapter 代码、配置 schema、错误、页面、MCP 与合同测试，并把真实连通验证标 blocked。真实测试须记录 provider session capabilities 与可校验的浏览器/OS证据；只相信配置中写着 safari 不够。

外部浏览器需能访问 target；Sandbox 内 localhost 对远端机器不可达。通过授权 preview/隧道建立受限连通，记录映射和到期时刻；传凭证、Cookie或测试数据给第三方服务前遵循已配置的数据策略。遥测采集不会自动续期；有效测试任务的活动租约可以防 idle pause，但不越过 hard_expires_at。

当前远程 WebDriver 的部署、目标授权和声明式套件见 [远程浏览器使用手册](WEBDRIVER_USAGE.md)。

## 8. 产物、页面与 MCP

每个 TestRun/cell/attempt 保存：开始结束时间、应用/测试来源 revision、profile/plan/template/runtime IDs、实际浏览器/OS、测试计数、退出码、错误分类、原始与脱敏日志、截图、视频/trace（能力允许时）、机器可读报告、HTML 报告、下载/附件引用。缺少某类 artifact 要标 unavailable 及原因，不伪造空文件。

artifact storage key 包含 tenant/project/test_run/cell/attempt；上传校验完成后才标保存成功。默认失败时保留产物，大小/数量/期限有预算。HTML/trace 在隔离 origin 下展示，禁止作为平台同源可信脚本执行；日志和截图可能含 token/个人数据，访问遵守 Project ACL、脱敏与保留策略。业务 checkpoint 与测试产物保留相互独立。

前端必须有 Project 的“环境配置”“测试计划”“目标”“测试运行”入口；矩阵页展示引擎/品牌/OS/viewport、支持状态、resolved plan、预算、排除项和阻塞。运行页同时有总览、每 cell/attempt 时间线、日志、截图/trace/报告及失败环境重建入口。Linux WebKit、Safari macOS 和 mobile emulation 必须名称可区分。

MCP 与 REST 复用相同服务，覆盖 profile 管理、TestPlan/target 管理、矩阵预览、启动/取消/重试、状态/日志/产物读取、复用失败环境。逐工具名称、输入 schema、权限与审批以 contracts/mcp-tools.json 为准，不另造不一致接口。工具返回 plan_id 和不可变版本供下次会话复用。

## 9. 必须验收

- 一个 Project 保存开发与 E2E 两个 profile；新会话正确恢复默认配置，不重新上传全量代码。
- 多语言属性按版本与证据匹配，生成固定模板版本；tag 相似但缺浏览器的镜像不能通过。
- Linux Chromium/Firefox/WebKit 三个必测 cell 全部真实运行，分别有实际环境、结果和 artifact。
- 添加 Safari/macOS cell：无 endpoint 明确 blocked 且总体不绿；有受权 macOS Provider 后跑 WebDriver 真浏览器并保存实际 capabilities。
- 同 URL 的不同 Project/租户不混淆；target URL 更新不改变旧 TestRun 记录。
- 组合超过 max_cells 在创建资源前拒绝；排除清单可见，required cell 不静默跳过。
- 并行 cell 写同名文件/报告互不覆盖，失败重试保留全部 attempt。
- 预览后模板/target/凭证权限变化，启动要求重验证；不偷换新版本。
- 测试进程活跃防 idle，hard expiry 仍终止；远端浏览器 session 关闭、产物保留。
- 环境启动失败、目标不可达、断言失败、artifact 保存失败分类正确；未执行不伪装 passed。

## 官方来源

- [P1] [Playwright browsers：引擎、品牌与 OS 边界](https://playwright.dev/docs/browsers)
- [P2] [Playwright emulation](https://playwright.dev/docs/emulation)
- [P3] [Playwright Docker：版本匹配、包与系统依赖](https://playwright.dev/docs/docker)
- [P4] [Playwright retries](https://playwright.dev/docs/test-retries)
- [P5] [Playwright sharding 与报告合并](https://playwright.dev/docs/test-sharding)
- [P6] [Playwright Selenium Grid 实验支持](https://playwright.dev/docs/selenium-grid)
- [P7] [Playwright projects](https://playwright.dev/docs/test-projects)
- [A1] [Apple：Testing with WebDriver in Safari](https://developer.apple.com/documentation/webkit/testing-with-webdriver-in-safari)
- [A2] [Apple：Enable WebDriver on macOS](https://developer.apple.com/documentation/safari-developer-tools/macos-enabling-webdriver)
- [S1] [Selenium Remote WebDriver](https://www.selenium.dev/documentation/webdriver/drivers/remote_webdriver/)
- [S2] [Selenium Safari](https://www.selenium.dev/documentation/webdriver/browsers/safari/)
