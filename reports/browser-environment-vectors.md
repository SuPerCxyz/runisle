# 测试项目、浏览器环境与矩阵验收

2026-12-14 通过 3 项定向 PostgreSQL 测试。测试使用独立数据库、正式 REST 和 MCP 处理器、控制面 worker 及合成 Guest。下表说明服务层的结果。真实引擎的二进制与产物验证见 [Native 浏览器探测](native-playwright.md) 和 [浏览器产物](browser-capture.md)。

| 验收项 | 业务结果 | 用例与耗时 |
| --- | --- | --- |
| PE-011 | 两个测试项目指向同一 URL，项目和目标 ID 各自独立。直接传 URL 作为 hint 返回 400。仅传 URL 指纹时，REST、MCP 和其他租户均未选中项目或暴露候选。按指纹打开会话返回 `IDENTITY_UNVERIFIED`。 | `TestPostgresNonGitTestMatrix` 4.48 秒 |
| PE-033 | 项目编辑者请求 Safari/macOS，系统只有 Linux WebKit。目标环境诊断返回 `blocked`，缺少 `BROWSER_ENDPOINT_NOT_CONFIGURED`，未发放计划，未宣称 Safari 已执行。 | `TestPostgresBrowserEnvironmentDiagnostics` 6.12 秒，含下一项 |
| PE-034 | Chromium 镜像探测由匹配的 Playwright 1.62.0 改为旧版 1.61.0 回执。同批 WebKit 证据仍在，Chromium 证据已被拒绝。诊断返回 `needs_revalidation`、`revalidate` 和确切探测记录。 | 同上 |
| PE-037 | 三个必测单元按固定顺序运行。Chromium 通过，Firefox 断言失败，WebKit 因 `FAIL_FAST` 跳过且尝试次数为 0。REST 和两种 MCP 协议均保留单元归属、失败原因和清理状态，结果为 `failed`，`all_passed=false`。 | `TestPostgresNativeMatrixProduct` 22.98 秒 |

## 实际操作与边界

以获授项目权限的身份调用 `POST /api/v1/environments/resolve` 或 MCP `environment_resolve`。指定当前项目和版本，在 `environment_context` 中传入 source 的范围、`task_kind=e2e`、`role=test_runner`、`target_id`，在 `environment_request` 中固定浏览器配置版本。诊断中的 `missing_capabilities` 说明缺失证据。Endpoint 未配置或不满足当前授权和需求时不披露其他主体的配置。证据完整后仍需通过 TestPlan 预览核验目标路由及运行授权。

上述两项诊断中，已解析计划、工作区、沙箱、TestRun 的行数均未增长。跨租户访问及项目权限撤销后原 REST 与 MCP 幂等键重放均返回未找到。未启动外部服务。Safari、Windows 或远端 Grid 的实际运行不在这项验证内。

## 复验

使用与 `scripts/test-control-plane.sh` 相同的独占临时 PostgreSQL、私有连接环境变量和当前源码构建的 `RUNISLE_TEST_BINARY` 后，可单独运行以下命令。确认三项均显示 PASS，缺少数据库或二进制导致的 SKIP 不计入结果。

~~~bash
go test -race -p 1 -count=1 -v -run '^TestPostgres(NonGitTestMatrix|BrowserEnvironmentDiagnostics|NativeMatrixProduct)$' ./internal/httpapi
~~~

首次检查中，清理请求缺少空 JSON 对象被拒，随后发现夹具引用了错误的沙箱表名。修正为显式空对象和 `runtime_sandboxes` 后，单独重跑环境诊断通过。其余两项取自同一业务代码的上轮实测。
