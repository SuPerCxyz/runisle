# Native Playwright 产品 TestRun

## 0060 跳转约束未通过

2026-12-14 在 Linux 上的隔离测试使用固定的 Playwright 1.62.0 和 Chromium Headless Shell 151.0.7922.34（revision 1234）。两个受控 HTTP 服务分别绑定新的回环端口。测试通过本机夹具调用该版 [执行函数](../scripts/native-playwright-run.cjs)，核对 `executeCase` 字节与归档一致，SHA-256 为 `ca97d75716a8d0919d9877d114f8ec9083b48c529dafc301a361e52fad547391`。该负例使用浏览器实测，不是新一轮 Guest 验收。最初的默认缓存启动了另一版本，被版本断言拦截。下述数据只计经核验的锁定版本。

同一已批准来源的表单请求成功 1 次。目标范围测试要求另一个端口收到 0 个请求，并记录范围拒绝。实际收到 8 个请求，范围拒绝标识为 0，测试未通过。管理端 WebDriver 的跳转拒绝与被测页面的网络约束是两个不同检查。以最终页面地址或断言结果判断，无法保证浏览器此前没有发出未授权的请求。

**此版仅限受控实验。** 必须保证所有可达服务均属于已授权的隔离试验，测试数据不含生产凭据，应用和套件可信。需要访问未知页面、未经批准的跳转目标或公共互联网时不要启用该执行器。仅重新启动旧根盘不会使其获得新能力。后续修正须更新受信构建、校验能力、重新探测和复验实际目标请求数。此前的浏览器通过记录只适用于各自的固定测试应用。

## 使用方式

1. 准备锁定的 Native Playwright 镜像。`scripts/test-native-playwright.sh product` 可在 x86_64 Linux Docker/KVM 主机验证镜像和产品流程。它固定 Firecracker、Guest 内核、基础 OCI 镜像、npm 包完整性和 PostgreSQL 镜像。测试容器通过 Unix socket 调用隔离的 Host Agent，Guest 仅启用回环，无 NIC。脚本不配置生产 Jailer。
2. 按 Native Host 部署方式配置该镜像，设置 `RUNISLE_NATIVE_GUEST_AGENT_SHA256` 和 `RUNISLE_NATIVE_PLAYWRIGHT_POLICY_ID`，用同一 `RUNISLE_NATIVE_TEMPLATE_REVISION` 配置 API 与 worker。使用 1 vCPU、至少 1024 MiB。创建专用沙箱探测镜像，再销毁探测沙箱。
3. 导入一个固定项目版本，版本需包含可运行的 Node 应用和 CommonJS 测试入口。应用应在 `HOST` / `PORT` 指定的 Guest 回环地址监听。suite 导出异步函数，接收 `{page, assert, baseURL}`。测试超时和保留期在 TestPlan 中配置。
4. 创建 `sandbox_service` 目标，将 `network_policy_id` 设置为运行时配置的 ID，`allowed_origins` 设置为唯一的 `http://127.0.0.1:<port>`，`service_component_key` 指向 `test_runner`。在对应组件声明端口，`start_command` 使用 `/usr/bin/node /workspace/<app.cjs>`，`test_command` 使用 `/usr/bin/node /opt/runisle-browser/run.cjs /workspace/<suite.cjs>`。两者的工作目录为 `/workspace`。
5. 创建单组件矩阵，选择本地 Linux 上已观测的 Playwright Chromium、Playwright Firefox 或 Playwright WebKit 版本。使用 `per_attempt_namespace`，保留 `screenshot` 与 `environment_proof`。通过 REST 或 MCP 生成预览，再用该 `preview_id`、`preview_sha256` 和 TestPlan `expected_version` 启动。运行中用 `test_run_get` 查看进度，用最新 TestRun 版本调用 `test_run_cancel`。
6. REST 用 `GET /api/v1/test-runs/{id}/artifacts/{artifact}` 下载。MCP 调用 `test_artifact_list` 取得 `resource_uri`，再读取资源。字节经摘要检查并遵守项目 ACL 和保留期。环境证据包含 Guest 文件摘要、工作区物化摘要、镜像构建标识和浏览器版本。清理证据包含 Native 销毁 Operation 和 Workspace 租约释放结果。

单镜像路径将应用和 runner 放在同一个无外部网络的 Guest 内，持久化保留 Workspace 与 checkpoint。截图以附件提供并遵守项目 ACL。多镜像和远程浏览器另有独立配置。 [多镜像](native-dag.md) · [远程浏览器](webdriver.md)

## 平台自动重试

在 TestPlan 的 `retry_policy` 设置 `max_platform_attempts: 2`、`max_framework_retries: 0`、`retry_on: ["assertion_failed"]` 和 `preserve_failed_attempts: true`，允许一次新的平台尝试。可将策略设置为断言失败、环境故障、浏览器连接中断、命令超时或截图校验失败。尝试总数包括首次运行。服务端确认上一实例、写租约、私有路由和已知远程浏览器会话均已清理后，重新检查权限、环境证据和总时限，再创建独立的副本和实例。原尝试、产物和断言错误仍可查询。断言失败后通过的组合标为 `flaky`。

`0027` 在锁定的 PostgreSQL 17.12 上通过 `TestPostgresNativeMatrixProduct`。该测试使用 Native 协议夹具控制故障时序，经过 REST 和官方 MCP 客户端验证两次尝试的 ID、退出结果与六个产物引用。数据库确认第一次销毁成功的时间早于第二次创建，且两次尝试有不同的 Workspace、Sandbox、计划和检查点。销毁期间取消，以及 Host 明确拒绝销毁时，数据库均只保留一次尝试，并保留原断言错误。未确认清理场景保留写租约。`TestPostgresTestRunLeaseExhaustionAndFencing` 核对期限到达后拒绝新分配，以及旧 worker 无法写入。旧数据库运行单镜像测试后执行 `runisle migrate`，23 个原有子操作均重新关联至原 attempt。该轮自动重试使用协议夹具，三引擎真实 Guest 结果见下文。

## 实测证据

2026-12-11 在 kvm2 x86_64 物理节点（EL9 内核 `5.14.0-687.10.1.el9_8.0.1.x86_64`）上运行了 PostgreSQL 17.12 和 Firecracker v1.16.2。Guest 内核摘要 `e20e46d0c36c55c0d1014eb20576171b3f3d922260d9f792017aeff53af3d4f2`，该轮根盘摘要 `d50c2041d454b40a8061806fe42187d0c07931a3cdb0a2dff813e3fd4140727a`。MCP 预览固定三个必测 cell，REST 启动固定项目版本。运行 `test-run_o64zeml3ctkel2uypw3y27p5ba` 返回 `all_passed`，三个 cell 各实际启动了独立 MicroVM，物化各自的 checkpoint，运行同一 DOM 点击断言，返回各自浏览器版本并释放 Workspace 租约。

| 引擎 | 实际版本 | Workspace |
| --- | --- | --- |
| Chromium | `151.0.7922.34` | `ws_omqo2i5bequaqzzkdijq7u5qbo` |
| Playwright Firefox | `153.0` | `ws_qqzs2x6yygjdzqu5nbau3xobgt` |
| Playwright WebKit | `26.5` | `ws_juqscsqif7x53i7pjpjvizrugl` |

三个截图的 REST 和 MCP 字节相同，文件大小为 3298、3188、2381 字节。完整 SHA-256 保存在产物元数据和试验日志中。异租户下载及到期读取均被拒绝。同预览重提交返回原 TestRun。

该次 kvm2 外层测试在三引擎和产物断言之后到达整体时限，退出 `1`。退出前的阶段日志不足以判定后续断言失败、取消或目标版本子步骤中的精确位置。测试资源最后全部回收，runner 容器、临时 PostgreSQL、隔离网络和节点临时目录计数均为 `0`。本机两次重现出现 `KVM_EXIT_FAIL_ENTRY`，另一次 Firefox 通过，其他浏览器在 Guest 可用前失败。[Firecracker 嵌套虚拟化 issue 668](https://github.com/firecracker-microvm/firecracker/issues/668)

隔离 PostgreSQL 的 REST/MCP 测试同时覆盖断言失败与产物保存、创建中取消与销毁确认、预检目标变更、重复提交和产物访问边界。该组使用协议替身控制故障时序。额外测试验证 worker 领取耗尽后 run 收敛，过期 worker 无法替换 attempt 或追加产物。实机取消和真实外设依然需要下一轮完成证据。

### 主目录复验

2026-12-11 用主目录重新编译 `TestNativeMatrixKVM`，在 `kvm2` 以相同内核及 Firecracker v1.16.2 执行。根盘摘要 `adfeed43f14f6154058b93cd10f36190908b8d710e5db7935bcb46f465086f0e`。Chromium 通过并保存产物，后两项以 `CANCELLED` 结束，平台返回 `completed` 和 `incomplete`。测试尚未进入取消子用例。外层测试 117.17 秒退出 `1`，runner、PostgreSQL、内部网络和节点临时目录均确认已回收。故障原因继续跟踪。

随后用真实 PostgreSQL 持锁测试复现控制面缺陷。一次短暂续租失败会中止 TestRun，子场景被记成取消。修复在最后一次确认的租约截止前有界重试，并通过数据库锁和 epoch 核验续租归属。回归验证了瞬时锁等待、过期拒绝、旧 worker 替换和用户取消。

修复后 `TestNativeMatrixKVM` 在 `kvm2` 全程退出 `0`，用时 184.60 秒。根盘摘要 `a8a6efffc561fa10fc1ca52288378071622c47d25ab87ef83861e53e2ef143cd`。三引擎使用不同工作副本，结果为 `all_passed`。断言失败和产物、创建中取消、VMM 与租约回收、目标版本变更拒绝均通过。截图的 REST 与 MCP 内容一致。

| 引擎 | 大小 | SHA-256 |
| --- | --- | --- |
| Chromium 151.0.7922.34 | 3298 | `c493ca3bb4416cef40ec09df8cfc3a5370e22c8c9d7cb39a5cef19fc3db13761` |
| Playwright Firefox 153.0 | 3188 | `dcac068682f33681419289db5635f4ab6b03a90c66330f3874d52dec55946e99` |
| Playwright WebKit 26.5 | 2381 | `9b594476bbdec7681d86926c96ff90de61668c10f368648644635eb7945be07c` |

已确认清理 runner、临时数据库、内部网络和暂存目录。固定失败子集复跑使用 PostgreSQL 协议夹具验证。该次实机执行为单镜像矩阵。
