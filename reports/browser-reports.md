# 浏览器测试报告验收

JUnit XML 和静态 HTML 从已验证的测试结果生成。每份报告绑定一个 attempt，保留浏览器、框架、分片与用例清单摘要。断言失败与后续通过的框架重试分别可见。测试预览只解析当前支持的产物种类。缺少已验证用例结果的运行保留原始失败或受阻状态。

## 实测

- 真实 PostgreSQL 控制面使用 Native Guest 协议夹具作失败与通过的对照。`failure` 保留断言失败的 JUnit 和 HTML。通过且无重试时只保留环境证据。同一失败运行的 `coverage_complete=true` 和 `ASSERTION_FAILED` 保持独立。
- REST 与 MCP 从同一记录读回报告，二者的字节和元数据 SHA-256 一致。跨租户、到期和校验失败的读取均被拒。JUnit 用 XML 解析确认用例和失败计数。
- 分片报告单元测试校验 `2/3` 分片、固定清单、引擎版本和失败后通过的重试序列。
- WebDriver 产品集成测试用协议夹具核对请求的 JUnit、HTML 和截图均保存，会话结束和取消继续通过。
- 控制台 Chromium 对同一次 PostgreSQL 运行读取真正生成的 HTML。在 390 px 下预览用例结果，父页面读不到 iframe 的文档。下载文件的 SHA-256 与授权列表一致。 [手机截图](assets/management-console/browser-report-mobile.png)
- Chromium 从该失败运行点击「预览失败复跑」并启动新运行。新预览保留原 cell 与固定项目修订，新 attempt 和工作区有独立 ID。运行详情能返回原运行，原版本和报告仍可读取。此用例的失败套件再次失败，控制台和 REST 都保留失败结果。下列竞态测试于 2026-12-12 通过，其中浏览器用例耗时 4.1 秒。
- OpenAPI 指定 `application/xml` 和 `text/html` 附件，149 个操作通过 3.1 官方 Schema 校验。原 MCP 工具合同 SHA-256 为 `bfa5ad2c970aa53d7a0eb082a8dc711b2130bd08d5d76c512a298b8ef536ac52`。

## 复验

在已有隔离 PostgreSQL 和 Chromium 的开发环境使用下列命令。`RUNISLE_TEST_DATABASE_URL` 指向测试库。Go 测试会启动控制台静态页面和真实 HTTP/MCP 服务，浏览器证明使用同个测试运行。

```bash
(cd frontend && pnpm build)
RUNISLE_REPORT_UI=1 go test -race -count=1 -v ./internal/httpapi \
  -run '^TestPostgresNativeMatrixProduct$'
```

HTML 展示结构化结果。Native Guest 采集的浏览器 console、trace 和 WebM 有独立实测证据。Playwright blob/HTML 合并继续验收。 [诊断产物验收](browser-capture.md)
