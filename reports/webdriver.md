# 远程 WebDriver 验证

- W3C HTTPS 客户端验证了浏览器版本和平台回执、目标导航、点击、文本断言、PNG，以及会话取消和关闭。协议测试也覆盖管理端点重定向拒绝、证书校验、错误脱敏和清理不明。
- `TestPostgresBrowserProviderProduct` 使用真实 PostgreSQL、REST/MCP 和受控协议替身验证了项目及租户隔离、端点凭证、错误版本阻塞、运行中取消、关闭状态入库、不可达诊断和不可执行预检。
- `TestPostgresLiveWebDriverProduct` 通过本机 TLS 网关对接 geckodriver 0.37.1 和 Mozilla Firefox 162.0，使用已授权的本机测试页面。真实点击和 DOM 断言通过，PNG 为 7684 字节，SHA-256 为 `540ba246d598baf2717bd7c98bdffcb2d2a3a318dcbfdd2f8a2c2921804627e8`。下载字节经摘要校验，另外一个租户读取被拒，关闭回执已入库。对应 Native Guest 使用协议替身。
- 管理台定向 Playwright 用例在真实 API 上验证管理员可从侧栏进入浏览器提供方页面，并正确展示未配置状态。

显式开启实机浏览器验证使用 `RUNISLE_TEST_GECKODRIVER=/snap/bin/geckodriver RUNISLE_TEST_FIREFOX_VERSION=162.0 bash scripts/test-control-plane.sh`。协议适配可单独运行 `go test ./internal/webdriver`。

Safari/macOS、Windows 和通用 Selenium Grid 第三方节点需实际获准的测试端点。真实远端网络出口、跨节点运行，以及远端未返回 ID 的回收由部署侧提供证据。[配置与运行说明](../docs/WEBDRIVER_USAGE.md)

## 可选浏览器控制台

2026-12-12 在独立 PostgreSQL 和竞态检测下联测。受控 TLS Selenium 协议夹具 `TestPostgresBrowserProviderProduct` 通过（12.11 秒），确认提供 browser 日志时能取回分级日志并校验脱敏。真实 geckodriver 0.37.1 与 Firefox 162.0 的 `TestPostgresLiveWebDriverProduct` 通过（12.79 秒），页面操作和截图正常，驱动没有提供该扩展，实际记录 `WEBDRIVER_LOGS_UNAVAILABLE`，没有生成空文件冒充采集成功。具备日志扩展的真实第三方 Grid 仍需另行验证。复验时只设置前述两个浏览器环境变量和独立的 `RUNISLE_TEST_DATABASE_URL`，然后执行以下命令。

```bash
go test -race -p 1 -count=1 ./internal/httpapi \
  -run '^TestPostgres(BrowserProviderProduct|LiveWebDriverProduct)$'
```
