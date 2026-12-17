# Native 浏览器诊断产物验收

2026-12-12 在 `kvm2` 验证 Firecracker 1.16.2、Linux Guest、PostgreSQL 17.12、Playwright 1.62.0、Chromium 151.0.7922.34、Playwright Firefox 153.0 和 WebKit 26.5。通过 REST 启动并查询 TestRun，通过 REST 与 MCP 读取同一份已校验追踪。实机选择器 `TestNativeBrowserCapturesKVM` 通过 5 个场景，用时 193.33 秒，包含探测和清理。核对临时目录、内部网络、数据库、测试容器和 VMM 均已回收。

| 实测场景 | 结果 |
| --- | --- |
| 每次采集 | Chromium 产生 631 B 的 Playwright 追踪 ZIP、7,214 B 的 WebM、27 B 的浏览器输出和 33 B 的诊断日志。四类附件均匹配当前 attempt、摘要和下载头。外租户下载返回 404。 |
| 成功且仅保留失败 | 通过用例，仅保留环境和清理证据。浏览器日志、录像和追踪的附件数为零。 |
| Chromium 断言失败 | 715 B 脱敏追踪，7,597 B WebM，38 B 标准输出，22 B 诊断日志。 |
| Firefox 断言失败 | 710 B 脱敏追踪，15,206 B WebM，38 B 标准输出，22 B 诊断日志。 |
| WebKit 断言失败 | 707 B 脱敏追踪，3,005 B WebM，38 B 标准输出，22 B 诊断日志。 |

每个失败场景用独立浏览器发送认证头、自定义头、Cookie 和查询参数，输出含多值 Cookie 和带查询参数 URL 的合成日志。追踪 ZIP 仅含动作时间线，校验了对应引擎和点击动作，REST 与 MCP 返回相同字节。日志整行隐藏敏感记录，下载内容不含夹具标记。

首轮复验中首项通过，其余四项预检被拒。此前实例虽已退出，最近一次 Host 心跳仍显示唯一名额被占用。改为每次通过管理员 Host 探测接口读取实际状态，实测五次活动实例数均从 1 更新至 0，预留为 0 后通过原计划预检。

本地 PostgreSQL 产品回归核对原 JUnit、HTML、测试重试与工作区隔离。Chromium 实测管理台显示日志、下载摘要一致，并以隔离 iframe 打开 HTML。保留期过后，REST 和 MCP 均拒绝读取。Go 单测核验脱敏规则和追踪归档的大小与格式限制。Playwright 1.62.0 Trace Viewer 实际打开同版本生成并经服务端脱敏的 ZIP，显示 `newPage`、`goto` 和 `click`。

```bash
bash scripts/test-native-playwright.sh captures
go test ./internal/platform -run '^TestBrowser(Trace|Log|Reports)'
RUNISLE_REPORT_UI=1 go test -race -v ./internal/httpapi \
  -run '^TestPostgres(NativeMatrixProduct|BrowserProviderProduct|OpenAPIWire)$'
```

Go 集成入口需要独立的 `RUNISLE_TEST_DATABASE_URL` 和已经构建的 `frontend/dist`，来宾协议由夹具提供。初次实机测试的探测清理请求返回 400，已补齐请求体并重验。首版审查发现 Playwright 结构化网络数据可能保留凭证，修订后服务端按固定版格式重新生成动作时间线，并以合成凭证完成下载复验。

追踪通过鉴权下载和本机 Trace Viewer 查看。录像限用于隔离且不包含敏感信息的目标，画面不具备像素级脱敏。站内可查看服务端重建的脱敏时间线。可选远程日志与分片报告范围见下文。 [Native 用法](../docs/NATIVE_DAG_USAGE.md#预览运行和核对) · [Playwright Trace Viewer](https://playwright.dev/docs/trace-viewer) · [Playwright 录像](https://playwright.dev/docs/videos)

## 受控预览、撤权与分片结果

2026-12-12 在独立 PostgreSQL 下运行 `TestPostgresNativeMatrixProduct`。控制台两项 Chromium 定向用例均通过（12.4 秒），包含 390 px 视口、隔离框架、已知摘要追踪、校验不匹配、解压超限、打开时失权和到期。可读取的示例分别为 HTML 1,401、JUnit 731、用例覆盖 JSON 407、控制台 47 和追踪 397 字节。撤销项目成员权限后原 MCP 会话与 REST 均拒绝读取。浏览器对恶意文件和过期时钟使用受控响应，真实数据库同时覆盖了摘要损坏、过期和跨租户拒绝。Guest 协议来自夹具。跨引擎实机证据见上文。

服务端发布汇总前在终态事务再次读取成员、密钥和项目权限。执行中撤销 API key 后，已认领的任务不产生新报告，运行转为 `failed/incomplete`，保留已完成的回收，操作记录 `AUTH_REQUIRED`，数据库中仅一条对应的失败审计。定向回归依次通过 `TestPostgresShardReportAuthority`、`TestPostgresShardReportFinalization`、`TestPostgresTestRunLeaseExhaustionAndFencing`。该权限检查在 kvm2 分片测试之后增加，之后仅复测 PostgreSQL 和前端。

```bash
go test ./internal/platform -run '^TestShardReports'
go test -race -p 1 -count=1 ./internal/platform \
  -run '^TestPostgres(ShardReportAuthority|ShardReportFinalization|TestRunLeaseExhaustionAndFencing)$'
```

完整的分片结果及当前未产生的 blob 格式见 [分片验收](native-dag.md)。受控 Selenium 响应和本机 Firefox 不同的日志能力见 [WebDriver 记录](webdriver.md)。
