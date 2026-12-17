# Native 多镜像产品 TestRun 验收

## 实测入口

在 Linux x86_64 KVM 主机运行 `bash scripts/test-native-playwright.sh dag`。`dag` 模式从锁定的 OCI 和 npm 制品构建两块独立 ext4 根盘，分别登记应用与依赖服务镜像、Playwright runner 镜像。测试启动独立 PostgreSQL、两个 Host Agent 和三个 Guest。使用真实 MCP 预览与读取产物，使用 REST 启动、查询及取消运行。 [部署与使用](../docs/NATIVE_DAG_USAGE.md)

`kvm2` 缺 Go 工具链，实测在开发机用 Go 1.26.8 编译 `runisle-guest` 和 `TestNativeServiceDAGKVM`，生成两块根盘后通过 SSH 传送。远端以非 root 容器和 `/dev/kvm` 运行测试二进制。远端内核为 `5.14.0-687.10.1.el9_8.0.1.x86_64`，VMM 为 Firecracker v1.16.2，数据库为 PostgreSQL 17.12。

## 诊断与回收

- 首轮三台 Guest 启动后，路线登记返回 `TEST_ROUTE_UNAUTHORIZED`。实际数据库记录的硬截止时间为微秒精度，运行 JSON 中的创建时间还保留纳秒。修复使用同一微秒级截止时间确认 Sandbox 与路由的生命周期。首轮停止了本轮 runner，临时容器、网络和目录均确认回收。
- 修复后首次完整运行退出 `0`，用时 249.54 秒。Chromium 151.0.7922.34 经应用读到依赖 Guest 的响应。就绪失败和业务取消同样分别释放三份工作区租约并关闭两条私有路由。
- 候选随后增加每条路由与 TestRun/cell/attempt/component 创建回执、Guest incarnation 及端口的核对。一次容量测试夹具遗漏计划 revision，接口正确返回 `INVALID_ARGUMENT`。补齐后过量请求得到 `MATRIX_TOO_LARGE`，库内没有因此新建 Guest 或路由。该轮依赖失败和取消通过，成功子例的一台 Guest 在就绪前一次性退出，完整过程退出 `1`。三个故障阶段的临时运行资源均回收。

本机将改动叠加至带 `0024` 的控制面基线，使用真实 PostgreSQL 运行 Native 单镜像产品路径、镜像目录和租约故障相关六项测试，退出 `0`。当前分支的 MCP 合同 SHA-256 仍为 `bfa5ad2c970aa53d7a0eb082a8dc711b2130bd08d5d76c512a298b8ef536ac52`。

## 通过记录

最后一轮使用 CPU 2、3，测试套件退出 `0`，共 245.03 秒。浏览器根盘摘要为 `60d6667850293312db379768ffa35f626c1e83285d906eff65d3f3eb589361c1`，服务根盘摘要为 `c3123ad5f3b7f75f3dbbb8d256dbc53ab72e6f9e8ad280cc7dd6c78dfb682460`。

| 场景 | 实际结果 |
| --- | --- |
| 容量超限 | 两个并行 cell 超出已配置 Host Agent 槽位，MCP 预览返回 `MATRIX_TOO_LARGE`。测试数据库中产品 Guest 和私有路由的新增计数均为 0。 |
| 浏览器 → 应用 → 依赖 | `test-run_4lnb6lnrptfad6bwy4233mwoix` 返回 `all_passed`。Chromium 151.0.7922.34 验证应用和依赖返回各自镜像中的标记，三个写副本中同名文件互不干扰。REST 与 MCP 取得同一张 10,074 字节的截图，SHA-256 为 `7a91ea7677ba24c9d2f24b726ec0017f1ecfc1ba477628ed75b70122be9fb237`，异租户下载拒绝。 |
| 依赖未就绪 | `test-run_ikzrfau326uixhxtq2qybttuyt` 返回 `failed`，附带失败组件及 `APP_READINESS_FAILED` 的证据。 |
| 私有路由建立后取消 | `test-run_lpkjqbiitd4pk3suifrkw3aud2` 返回 `cancelled` 和 `CANCELLED`。 |

三个运行各保留独立的三份 Workspace 和检查点，Sandbox 均为 `DELETED`，所有作业的写入租约均释放，每次运行的两条路由均为 `closed`。远端 runner、PostgreSQL、内部网络和测试暂存目录的剩余计数均为 0。随后发现组件的本地监听端口可能与转发端口冲突，修复后定向单测覆盖本地服务端口、应用端口和多个绑定端口的碰撞。实机测试的端口取值未命中该冲突。

## 三引擎多镜像矩阵

2026-12-11 在 `kvm2` 通过 SSH 运行 `TestNativeServiceDAGThreeBrowsersKVM`，退出 `0`，用时 248.05 秒。可在具备 KVM 的非 root Linux 测试环境使用 `bash scripts/test-native-playwright.sh dag-engines` 复验。实机使用 Firecracker v1.16.2、CPU 2 和 3，以及锁定的 PostgreSQL 17.12。浏览器 ext4 摘要为 `5538d7d2a9ee19520f7cb1f0fd58bebd65b91c33c2da9e1b6215bbc05e5fd44c`，服务 ext4 摘要为 `7861973441d629cb154d0d35e8af3e192e24c50a305fbde72f527bb3a36cdc34`。

固定运行 `test-run_fqudqvxkfluiyrjf4wb5mdsrcc` 返回 `all_passed`。每个浏览器在不同 Guest 上通过应用读取依赖的标记。三张截图逐字节核对 REST 与 MCP 的读取结果，跨租户访问被拒。

| 浏览器 | PNG 字节 | SHA-256 |
| --- | --- | --- |
| Chromium 151.0.7922.34 | 10,074 | `7a91ea7677ba24c9d2f24b726ec0017f1ecfc1ba477628ed75b70122be9fb237` |
| Playwright Firefox 153.0 | 12,226 | `cc9a71a050266d74f7d59bcc12f64b131456ca9e368db2e264d70214dd8bcd1d` |
| WebKit on Linux 26.5 | 13,764 | `99abea11df8cacc8ac677ffeb3fe9ab316f47625d04b45136cc0e3cb85bcfebb` |

数据库核对九份 Workspace 各用一份独立的写副本和检查点，九台 Guest 全部为 `DELETED` 且写租约均已释放。三个 attempt 各有两条 `closed` 路由。runner、临时数据库、内部网络和远端暂存目录剩余计数均为 0。

## 并发分片与框架重试

2026-12-11 在 `kvm2` 通过 SSH 运行 `TestNativeServiceDAGShardsKVM`，退出 `0`，用时 212.11 秒。以 Go 1.26.8 构建，运行使用 Firecracker v1.16.2、PostgreSQL 17.12、Playwright 1.62.0 和 Chromium 151.0.7922.34。浏览器和服务根盘的 SHA-256 分别为 `5ba5967b163d9f4882ddd847c6dbdb933774f6d3f6800ff409f618cf95416700` 和 `c9f738e252bee54443000cee7bb02735f8bd5dd302b30301e4b079a4c5c8e1f8`。复验使用 `bash scripts/test-native-playwright.sh dag-shards`。 [分片配置](../docs/NATIVE_DAG_USAGE.md#分片与框架重试)

| 用例 | 结果 |
| --- | --- |
| 两个分片同时执行 | `test-run_uiyxa6fry6cmtcot7irzfvsbvi` 的两个浏览器执行窗口在 PostgreSQL 操作记录中重叠。两个分片都执行了固定用例。分片 1 新建浏览器上下文后重试通过，保留 `flaky=true` 和一次框架重试。分片 2 重试后仍保留 `ASSERTION_FAILED`。`outcome=failed` 且 `coverage_complete=true`。 |
| 只选择分片 1 | `test-run_kn6d356b2pneazdznuc7aynqrj` 的唯一用例重试后通过。平台保留预期分片数 2，返回 `outcome=incomplete` 和 `coverage_complete=false`。 |

两轮都观察到同一用例清单 SHA-256 `dab7ec280a7a9866cd4f7575ee1caf7b2f1f7664d411d4f81b6dd89ddbba811e`。REST 列表、详情及获授权 MCP 资源的覆盖状态一致。三个 attempt 的截图均能通过 REST 和 MCP 读回一致字节，跨租户请求被拒。九份写工作区、九 Guest 及六条私有路由均完成对账。runner、临时数据库、内部网络及测试目录剩余计数为 0。非 root runner 的 CPU 峰值 199.36%，采样内存峰值约 3.91 GiB。

开发机的首次硬件试跑遇到 `KVM_EXIT_FAIL_ENTRY` 并退出 `1`，测试容器已回收。使用 `kvm2` 复验通过。另以真实 PostgreSQL 在竞态检测下通过基础矩阵、取消和自动重试、操作租约、镜像路由及 OpenAPI 定向测试。控制台 Chromium 核对未配置 Runtime 时受阻运行显示覆盖未完成，并在 390 px 下正常布局。

2026-12-12 将分片与框架重试合入含 `0031` 的主目录。空 PostgreSQL 完成两次迁移调用，竞态检测下 11 项定向测试通过，覆盖分片结果、矩阵业务、租约、镜像、远端浏览器、MCP 双协议和传输、OpenAPI 与定时回收。Chromium 定向用例通过，从页面提交受阻矩阵并对照 REST 的 `coverage_complete=false`。当前 OpenAPI 的 149 个操作通过 3.1 官方 Schema 校验。132 个工具原合同 SHA-256 为 `bfa5ad2c970aa53d7a0eb082a8dc711b2130bd08d5d76c512a298b8ef536ac52`。

## 验收范围

实机使用无网卡的独立 Guest 和受保护的 Vsock 控制路径。产品路径提供固定 Node 服务命令、两个到四个组件的 HTTP 绑定、分片与框架重试。额外服务协议、完整组件日志归档、Playwright Test blob 合并及生产 Jailer 下的多 Guest 路由仍待验收。正式 Safari/macOS 与 Windows 依赖对应的获授权 WebDriver 端点。

## 分片报告实测

2026-12-12 在 kvm2 使用离线固定的 Playwright 1.62.0 和 Guest 资产，按 `scripts/test-native-playwright.sh dag-shards` 对应的目标重建两份 ext4，运行 `TestNativeServiceDAGShardsKVM`，218.21 秒通过。测试容器限制为两个逻辑 CPU、6 GiB。首次探测耗时包括浏览器与服务镜像的能力探测。测试结束后数据库、runner、临时网络和上传目录均已核对清理。

| 运行 | 实际结果 | 单独报告 | 汇总报告 |
| --- | --- | --- | --- |
| 两分片并发，6 个 Guest，65.25 秒 | 首个分片重试通过，另一个仍断言失败，覆盖完整且结论失败 | 6 | 3 |
| 省略一片，3 个 Guest，58.53 秒 | 覆盖不完整，结论 incomplete | 3 | 0 |

三种报告是 JUnit XML、静态 HTML 和用例覆盖 JSON。已核对分片与固定输入的对应关系、截图摘要、REST 与 MCP 下载一致性、跨租户拒绝和过期拒绝。混合版本、重复或错误顺序、用例清单与实际结果不符由 `TestShardReportsRequireCompleteOrderedEvidence` 补充验证。后续增加的终态授权复核及其独立数据库证据见 [预览与撤权](browser-capture.md)。上述实测没有生成 Playwright Test blob，不能作为该格式合并的验证。
