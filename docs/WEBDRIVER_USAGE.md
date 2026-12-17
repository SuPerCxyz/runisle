# 远程 WebDriver 使用手册

管理员为其有权使用的 Project 登记独立 HTTPS WebDriver 或 Selenium Grid。适配器将浏览器管理连接与 TestTarget 分开，按配置中的租户、项目、目标凭证引用规则、所有权证明、网络策略和允许的 origin 核验运行授权。WebDriver 节点由管理员部署在出口受限的网络中。出口策略应覆盖 DNS、IPv4/IPv6、重定向和页面子资源，将实际浏览器通信限制在相应测试网；控制面也校验导航后的页面 origin。每次启动使用 Provider 的独立浏览器会话和独立的 Native 工作区。登记的测试目标应使用独立测试数据。

在 API、worker 和需要使用浏览器资源的 MCP stdio 进程，设置 `RUNISLE_BROWSER_PROVIDERS_FILE`。该文件及每个引用的凭证文件应用运行用户所有的 `0600` 权限。在容器部署中把注册表、CA 与凭证文件只读挂载到进程可读的路径。HTTPS 默认使用系统信任库，可配置专用 CA 文件。端点 URL、凭证文件内容和路径保留在服务器端。

```json
{
  "providers": [{
    "driver": {
      "provider_id": "firefox-test",
      "provider_revision_id": "firefox-test-v1",
      "endpoint": "https://webdriver.internal.example/wd/hub",
      "credential_ref": "grid-bearer"
    },
    "tenant_id": "replace-with-tenant-id",
    "project_id": "replace-with-project-id",
    "display_name": "Firefox test grid",
    "endpoint_ref": "firefox-test-endpoint",
    "network_policy_id": "staging-browser",
    "ownership_proof_ref": "approved-staging-site",
    "allowed_origins": ["https://app.staging.example"],
    "engine": "firefox",
    "brand": "mozilla_firefox",
    "browser_version": "162.0",
    "os_family": "linux"
  }],
  "credential_files": {"grid-bearer": "/run/secrets/grid-bearer"}
}
```

`driver.credential_ref` 可省略。支持可选 `driver.ca_file` 和精确 `os_version`。供应方的 `New Session` 必须回报实际 `browserName`、`browserVersion`、`platformName` 及操作系统版本。Firefox 使用 `moz:platformVersion`，其他受信部署可提供 `runisle:platformVersion`。能力探测确认精确结果，同时确认会话关闭。[W3C WebDriver](https://www.w3.org/TR/webdriver2/) · [Mozilla Firefox 能力字段](https://bugzilla.mozilla.org/show_bug.cgi?id=1771760)

1. 以管理员打开“浏览器提供方”页面并点击“探测能力”。也可用 `POST /api/v1/browser-providers/{id}/probe`，携带 `Idempotency-Key`。探测失败会返回诊断，且对应组合在矩阵中不可执行。已验证记录有效期 30 分钟。
2. 创建 `external_url` TestTarget，令来源、网络策略 ID、所有权证明引用与登记相符。当前执行路径要求目标不使用额外的项目凭证。
3. 把 JSON 套件保存到固定项目版本，并在 TestPlan 选择该项目源。单一 `test_runner` 使用一个有真实环境证据的 Native 模板。该模板需具备 `/usr/bin/sha256sum` 和工作区物化能力。命令形状采用 `/usr/bin/sha256sum /workspace/<mount>/<suite>.json`，工作目录为 `/workspace`。Guest 退出回执和实际读回的文件摘要用于核验套件。
4. 设置 `browser_execution.location=remote`、`protocol=webdriver`、`framework=webdriver` 或 `selenium`，给出登记的 `provider_id`、engine、brand、精确 browser version 和 OS。可选指定 Provider revision。通过 REST 或 MCP 执行矩阵预检并用返回的固定 ID 和摘要启动。
5. 运行结果记录实际浏览器、OS、Provider revision、会话、截图和清理证据。截图按现有项目 ACL 与保留期作为附件下载。截图可能包含敏感画面，需使用隔离账号和无敏感信息的数据。

若计划在 `artifact_policy.kinds` 启用 `stdout` 或 `stderr`，采集时先确认驱动的 Selenium 日志扩展声明了 `browser`。只有此时才读取浏览器控制台。采集时间限制为 3 秒，每次最多 512 条，后端在保存前脱敏。日志扩展不是所有 WebDriver 节点的标准能力。展开运行详情的「采集状态」区分 `WEBDRIVER_LOGS_UNAVAILABLE`（驱动未提供）、`NO_BROWSER_OUTPUT`（没有对应输出）、`ARTIFACT_SIZE_LIMIT`（超限）。本路径不读取其他类型的驱动日志，也不代为生成 Playwright 追踪或录像。

示例套件在固定目标页面点击并断言一段可见文字。支持 `click` 和 `assert_text`，每份套件最多 24 步。此路径执行声明式套件，已有 Selenium 或 Playwright 脚本需改用相应受支持的套件形式。

```json
{
  "steps": [
    {"action": "click", "css": "button[type=submit]"},
    {"action": "assert_text", "css": "output", "text": "saved"}
  ]
}
```

失败诊断可从运行详情或 `microvm://browser-providers/{provider_id}` 查询。已知浏览器会话 ID 在 PostgreSQL 持久化，取消后有界关闭。进程接手时由相同 Provider revision 对账；如果连接丢失且远端未返回 ID，则将清理标记为未确认，依赖管理员部署的浏览器会话回收期限。部署端需明确远端浏览器的数据策略。

Safari 需要具有授权、开启 Remote Automation 的 macOS Safari 节点和该节点的实际 OS 证据。Windows 需要授权的 Windows WebDriver 节点、对应浏览器精确版本和实际 OS 证据。[Safari Remote Automation](https://developer.apple.com/documentation/safari-developer-tools/macos-enabling-webdriver) · [Selenium Remote WebDriver](https://www.selenium.dev/documentation/webdriver/drivers/remote_webdriver/)
