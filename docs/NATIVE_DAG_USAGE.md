> **V4** 跨 VM 服务路由已停用。所有历史绑定仅供回收和审计，V4 首期仅运行同一 VM 的服务与测试。以下配置不得用于 V4 的新建、重试或复跑。

# Native 多镜像浏览器测试

## 准备 Runtime 和镜像

把应用服务与浏览器 runner 分别登记到同一租户的 Native 镜像目录。应用和依赖镜像需要 Node 和支持私有测试端口的 Guest Agent。runner 镜像还需要锁定版 Playwright、本次使用的浏览器及 `/opt/runisle-browser/run.cjs`。在每个相关 Host Agent 配置的 `Host` 对象中设置 `PrivateTestPorts: true`，按组件请求核对 `MaxVMs`、`MaxCPUCount` 和 `MaxMemoryMB`。给 API 和 worker 加载相同的 `RUNISLE_NATIVE_CATALOG_FILE`，并在相关条目中声明同一个 `playwright_policy_id`。 [Native 部署步骤](NATIVE_RUNTIME.md)

为镜像启动隔离探测 Sandbox，调用 `POST /api/v1/sandboxes/{id}/image-probe` 后等待操作成功，再销毁探测实例。目录需记录 Guest Agent 摘要、私有端口能力和 Node 版本，runner 需提供匹配请求版本的真实浏览器探测证据。用独立的 EnvironmentProfile 固定服务和 runner 的模板 revision 与资源。

## 创建测试计划

先固定包含应用、依赖和测试套件的 Project revision。目标类型使用 `sandbox_service`。配置唯一的回环 origin，如 `http://127.0.0.1:3197`，令 `service_component_key` 指向应用组件。`network_policy_id` 使用目录登记的策略 ID。目标和组件不携带凭证。

| 组件角色 | 配置 |
| --- | --- |
| `dependency` | 选择服务 Profile，配置 `start_command` 和一个非特权 `expose_ports`。可对该端口配置 TCP 或相对路径 HTTP 就绪探测。 |
| `app_under_test` | 选择服务 Profile，声明应用端口和 `start_command`。若依赖其他组件，在 `depends_on` 中引用它，并在 `service_bindings` 中绑定声明的端口。 |
| `test_runner` | 选择浏览器 Profile，在 `depends_on` 中声明应用，提供固定浏览器请求和 `test_command`。如套件读取环境变量，可用 `target_binding` 将 URL 映射到独立变量。 |

服务命令使用 `/usr/bin/node /workspace/<入口文件>`，工作目录是 `/workspace`。应用和依赖进程在各自的 `HOST` 和 `PORT` 上监听。以下配置把 `origin` 组件的 `4197` 端口映射给消费组件。消费组件读到的是其自身 Guest 内的回环地址。

```json
{
  "env_name": "DEPENDENCY_URL",
  "component_key": "origin",
  "port": 4197,
  "scheme": "http",
  "value_kind": "uri",
  "path": "/value"
}
```

runner 使用 `/usr/bin/node /opt/runisle-browser/run.cjs /workspace/<suite.cjs>`。CommonJS 套件导出接收 `{page, assert, baseURL}` 的异步函数。为 TestPlan 配置 `test_data_isolation.mode=per_attempt_namespace`、浏览器轴、总时限及 `environment_proof` 和可选的 `screenshot`。当前入口接受两个到四个组件和 HTTP 服务绑定。平台重试沿用固定组件计划，逐次创建独立工作副本、计算实例和路由。 [重试配置](../reports/native-test-run.md#平台自动重试)

在控制台新建测试计划，选择已保存的沙箱服务目标和「独立应用和运行器镜像」。分别设置应用、运行器和可选依赖的环境配置与入口。依赖的端口和路径会绑定到填写的应用环境变量。也可选中「编辑完整计划 JSON」，录入包含其他依赖关系的 TestPlan `spec`。打开已保存的多组件计划创建修订时，表单保留完整原规范。

勾选「首次失败后停止派发新组合」可把 `fail_fast` 保存到该修订。有固定浏览器上下文、非标准命令或 `include_only` 组合的计划会直接打开保存的完整 JSON。只改计划名称会产生新修订，执行规范和摘要保持一致。可视化编辑单 Guest 计划时，原先固定的目标版本和环境修订会保留。发现更新后，可在表单中选择采用新版本。

## 分片与框架重试

给 runner 镜像安装本项目的 `scripts/native-playwright-run.cjs`、重新探测镜像，并在完整计划 JSON 中修改 `test_command.args`。第一个参数仍为 `/opt/runisle-browser/run.cjs`，第二个参数指向固定来源里的 JSON 清单，如 `/workspace/suite/cases.json`。

```json
{"cases":[{"id":"account","file":"account.cjs"},{"id":"checkout","file":"checkout.cjs"}]}
```

清单可包含至多 32 个用例，至少为每个分片提供一个用例，文件与清单位于同一目录。平台校验固定字节与摘要，按用例 ID 排序后轮流分给分片。给 `matrix.axes` 增加 `shard` 轴，每个 `values` 条目指定 `kind="shard"`、运行器的 `component_key` 和 `shard: {"index":1,"count":2}`，从 1 开始配置每个必测分片。`parallelism_limit` 同时约束运行中的组合数量，多个组合分配各自的工作区、实例和路由。

通过 `retry_policy.max_framework_retries` 配置首次用例失败后可以重试的次数。每次重试创建新的浏览器上下文。套件函数可以从 `{page, assert, baseURL, retry}` 读取从 0 开始的重试序号。应用和依赖在该平台 attempt 内复用。如果需要新业务实例与测试数据，通过平台 attempt 重试。运行记录和环境证据分别保存 `framework_retry_count`、用例结果序列、固定清单 SHA-256 和分片索引。

运行详情、REST 列表和 `microvm://test-runs/{id}` 资源显示 `coverage_complete`。全分片实际执行可得到完整覆盖，即使有断言失败。遗漏分片、缺少用例记录或必测未运行时覆盖不完整。MCP `test_run_get` 的原有 `summary` 和各 attempt 的 `coverage` 继续提供结果与证据。

## 预览、运行和核对

1. 使用 `test_matrix_preview` 或 `POST /api/v1/test-plans/{id}/matrix-previews` 固定预览。核对每个 `environment_plans` 条目的模板 revision、资源和 `service_bindings`，以及 `target_route.kind=managed_tunnel`。容量不足时预览返回 `MATRIX_TOO_LARGE`。
2. 使用 `test_run_start` 或 `POST /api/v1/test-runs` 提交预览 ID、摘要和计划版本。每个组件从固定版本派生独立可写副本。依赖的就绪探测通过后再启动应用，runner 在应用就绪后运行。
3. 通过 `test_run_get` 或 `GET /api/v1/test-runs/{id}` 核对结果、实际浏览器、组件镜像、工作区及回收状态。依赖就绪失败记录对应组件的环境证据。用最新版本调用 `test_run_cancel` 可取消运行。回收确认后列出销毁操作、工作区租约释放和已关闭的路由。
4. 使用 `test_artifact_list` 或 REST 查询产物，再读取受项目权限保护的附件。组件间流量经各自 Guest 回环与 Host Agent 的私有 Vsock 转发，绑定在 attempt、组件和端口上。到达硬期限或 Guest 销毁时停用私有转发。

在 `artifact_policy.kinds` 中选择 `junit`、`html_report` 或 `coverage`，从该 attempt 已校验的结果生成 JUnit XML、静态 HTML 或用例覆盖 JSON。JSON 记录实际执行的用例和重试，不能衡量应用的代码行覆盖率。报告展示浏览器及框架版本、分片、清单摘要、结论和框架重试序列。控制台新建计划默认采集 JUnit 和 HTML，可另选「用例覆盖（JSON）」。已保存的计划继续按其固定策略执行。使用 `collect_on: "failure"` 可保留断言失败及框架重试的报告。失败前尚无已验证用例结果时，运行详情保留错误及就绪或回收证据。

全分片都运行后，在测试运行页找到「分片汇总」。每种报告上限 64 KiB。汇总挂在同组第 1 个分片的最终 attempt 上，采用本组最早的到期时间。展开报告可核对每个来源的项目版本、测试计划修订、预览摘要、cell、任务、attempt、环境证据和退出码。存在断言失败时仍可得到完整覆盖，最终结论保留失败。只复跑失败组合的运行不能跨运行补齐旧结果。框架重试的每次结果保留在用例记录中，平台重试仅取同一组合最后一次已核验的 attempt。用例清单不全、输入版本不符、进程未回收、运行取消或收尾时已丢失权限，均不发布这组汇总。

当前固定运行器使用 Playwright 库执行 CommonJS 套件。它没有产生 Playwright Test 的 blob 归档，不能用于 `playwright merge-reports`。需要逐个检查时可下载各分片原有的受限产物。

在「浏览器诊断产物」选择控制台、追踪和录像。也可在 `artifact_policy.kinds` 指定 `stdout`、`stderr`、`trace` 和 `video`。Native runner 镜像需要把 `scripts/native-playwright-artifacts.cjs` 安装为 `/opt/runisle-browser/artifacts.cjs`，与新版 `run.cjs` 一起固定到镜像，并重新完成镜像探测。平台要求选中的固定镜像具备对应采集能力。

控制台产物使用浏览器日志事件，警告和页面异常进入 `stderr`。每种日志上限为 128 KiB，识别出的凭证会脱敏。每个 attempt 单独保留一份诊断追踪和录像，优先保留首次失败或失败重试的上下文。追踪和录像每份上限为 1 MiB。发布的追踪保留动作、时序和失败标记，服务端移除参数、网络请求与响应、用户内容、源码和二进制资源。无法验证的归档记录 `REDACTION_UNAVAILABLE`。无输出、采集失败或超限的原因写入环境证据。录像记录选中页面的可见内容，适用于已批准、无凭证注入的隔离目标。

在测试运行页点「采集状态」检查缺少的日志及原因。点「查看追踪」浏览已脱敏的操作、耗时和状态。浏览器按登记长度和 SHA-256 校验附件，追踪只接受单一时间线文件，解压上限 8 MiB、最多 4,096 个动作。HTML 和动作表放在禁用脚本的隔离框架中，关闭窗口后清理预览缓存。保留期到达时关闭预览并停止下载，已下载副本由保管人自行保护。可在授权期内下载 `trace.zip`，本机用 Playwright 打开。 [Playwright Trace Viewer](https://playwright.dev/docs/trace-viewer)

运行详情可在独立浏览器沙箱中预览 HTML，或下载 `.html` 和 `.xml`。REST 与 MCP 的读取均校验项目权限、保留期和字节摘要。生成的报告只包含结构化结果，可交给 JUnit 消费工具或另存查阅。

在具备 Docker、Go 和 KVM 的非 root Linux x86_64 测试环境运行 `bash scripts/test-native-playwright.sh dag`。脚本构建两份不同的固定 ext4 制品，调用 PostgreSQL、MCP 与 REST 真实入口验证三 Guest 数据链，并模拟依赖未就绪及取消。 [实机测试](../reports/native-dag.md)

使用 `dag-engines` 复验 Chromium、Playwright Firefox 和 WebKit，使用 `dag-shards` 复验两个并发分片与遗漏分片的结果。分片测试 runner 的上限为 6 GiB 内存，默认选择两个逻辑 CPU。

使用 `bash scripts/test-native-playwright.sh captures` 实测 Chromium、Firefox 和 WebKit 的浏览器诊断采集、保留策略和下载。 [诊断产物验收](../reports/browser-capture.md)
