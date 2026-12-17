# 官方来源与核实边界

核实日期：2026-12-10（Asia/Shanghai）。以下为本次修订采用的官方资料。资料包中的状态机、Project模型、接口名称、存储策略和验收流程是本项目工程设计，不宣称由Git、Firecracker或竞品原生提供。

## Git与托管身份

- [git-remote](https://git-scm.com/docs/git-remote)：获取所有fetch/push URL、URL rewrite。
- [git-ls-remote](https://git-scm.com/docs/git-ls-remote)：远端refs、空结果和退出码边界。
- [git-status](https://git-scm.com/docs/git-status)：porcelain、index/worktree/untracked。
- [git-worktree](https://git-scm.com/docs/git-worktree)：共享refs/config/object结构；不能当安全隔离。
- [git-fetch](https://git-scm.com/docs/git-fetch)：远端URL与对象获取。
- [git-config](https://git-scm.com/docs/git-config)：协议/URL/配置行为。
- [git-bundle](https://git-scm.com/docs/git-bundle)：离线与增量对象传递。
- [git-diff](https://git-scm.com/docs/git-diff)：工作树/index/binary差异。
- [GitHub Repository REST](https://docs.github.com/en/rest/repos/repos#get-a-repository)：托管身份及仓库元数据。
- [GitHub REST故障排查](https://docs.github.com/en/rest/using-the-rest-api/troubleshooting-the-rest-api)：私有资源未授权404的边界。
- [GitLab Projects API](https://docs.gitlab.com/api/projects/)：project ID与不同clone URL。

## Firecracker与Linux

- [Firecracker官方仓库](https://github.com/firecracker-microvm/firecracker)
- [Releases](https://github.com/firecracker-microvm/firecracker/releases)
- [Snapshot support](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md)
- [Snapshot versioning](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/versioning.md)
- [Block devices](https://github.com/firecracker-microvm/firecracker/blob/main/docs/block.md)
- [Device hotplugging](https://github.com/firecracker-microvm/firecracker/blob/main/docs/device-hotplug.md)
- [Vsock](https://github.com/firecracker-microvm/firecracker/blob/main/docs/vsock.md)
- [Jailer](https://github.com/firecracker-microvm/firecracker/blob/main/docs/jailer.md)
- [Linux cgroup v2](https://docs.kernel.org/admin-guide/cgroup-v2.html)

main链接用于解释机制，实际实现必须固定所选release的对应源码/API和受测配置，不能把main能力当所有稳定部署能力。

## MCP与调试

- [MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk)
- [Go SDK release history](https://github.com/modelcontextprotocol/go-sdk/releases)
- [2026-07-28 versioning](https://modelcontextprotocol.io/specification/2026-07-28/basic/versioning)
- [2026-07-28 Streamable HTTP](https://modelcontextprotocol.io/specification/2026-07-28/basic/transports/streamable-http)
- [2025-11-25 transports](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports)
- [Roots](https://modelcontextprotocol.io/specification/2026-07-28/client/roots)
- [Authorization](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization)
- [Tools](https://modelcontextprotocol.io/specification/2026-07-28/server/tools)
- [Tasks extension](https://modelcontextprotocol.io/extensions/tasks/overview)
- [Debug Adapter Protocol](https://microsoft.github.io/debug-adapter-protocol/overview)
- [Go Delve](https://github.com/go-delve/delve)
- [Python debugpy](https://github.com/microsoft/debugpy)

本次核对确认协议已存在现代无状态profile；保留legacy互通测试，不强制所有客户端采用旧initialize流程。业务会话是本平台设计，不来自某个MCP session header。

## 产品与前端参考

- [Daytona Linux Sandboxes](https://www.daytona.io/docs/en/linux-sandboxes/)
- [Daytona Persistence](https://www.daytona.io/docs/en/persistence/)
- [E2B Runtime Architecture](https://github.com/e2b-dev/runtime/blob/main/docs/ARCHITECTURE.md)
- [Coder Workspace lifecycle](https://coder.com/docs/workspaces/workspace-lifecycle)
- [Replit Checkpoints and Rollbacks](https://docs.replit.com/features/version-control/checkpoints-and-rollbacks)
- [Modal Volumes](https://modal.com/docs/guide/volumes)
- [shadcn/ui Blocks](https://ui.shadcn.com/blocks)

竞品对照限定于所引用文档支持的能力。未验证商业套餐、许可证部署条款或性能数字不作为本项目承诺。前端需要在实现中真正引入模板源码、完成适配并保留许可证；本包提供设计/实现合同。

## v3 E2B复用与镜像能力

- [E2B Runtime README](https://github.com/e2b-dev/runtime/blob/main/README.md)：API、orchestrator、envd、proxy、template manager组成。
- [E2B Runtime License](https://github.com/e2b-dev/runtime/blob/main/LICENSE)：仓库许可原文；部署涉及的其它依赖仍各自核验。
- [E2B Embed README](https://github.com/e2b-dev/runtime/blob/main/embed/README.md)：单机部署单元。
- [Embed Compose](https://github.com/e2b-dev/runtime/blob/main/embed/compose/README.md)：宿主要求、初始化与部署。
- [Embed Reference](https://github.com/e2b-dev/runtime/blob/main/embed/docs/REFERENCE.md)：版本pin、接口、内部端口与管理边界。
- [Runtime OpenAPI](https://raw.githubusercontent.com/e2b-dev/runtime/main/spec/openapi.yml)：public/admin能力和参数；不要臆造create的nodeID字段。
- [E2B Template tags](https://docs.e2b.dev/template/tags)：模板tag与具体构建。
- [E2B Persistence](https://docs.e2b.dev/sandbox/persistence)：pause与paused retention；不是业务checkpoint保证。
- [E2B Volumes](https://docs.e2b.dev/volumes)：独立持久卷，当前private beta。
- [Volumes beta limitations](https://docs.e2b.dev/faq/volumes-beta-limitations.md)：锁、创建时挂载、权限、snapshot/copy/readonly边界。
- [Docker LABEL](https://docs.docker.com/reference/dockerfile/#label)：属性声明入口。
- [Docker base image pin](https://docs.docker.com/build/building/best-practices/#pin-base-image-versions)：固定产物参考。
- [DevPod devcontainer](https://devpod.sh/docs/developing-in-workspaces/devcontainer-json)：显式配置与检测思路。
- [Buildpacks Detect](https://buildpacks.io/docs/for-platform-operators/concepts/lifecycle/detect/)：确定性检测流程；不是现成VM镜像调度器。
- [Go toolchains](https://go.dev/doc/toolchain)：语言版本与toolchain选择规则。

多属性目录、EnvironmentProfile、ProjectEnvironmentBinding、历史、ResolvedEnvironmentPlan是我们的产品设计，不声称E2B SDK已内置这些对象。

## v3 浏览器矩阵

- [Playwright Browsers](https://playwright.dev/docs/browsers)：引擎、品牌、patch、OS与版本边界。
- [Playwright Docker](https://playwright.dev/docs/docker)：预装浏览器/系统依赖，项目package另装且应版本匹配。
- [Playwright Projects](https://playwright.dev/docs/test-projects)：同一套测试配置多个浏览器/目标。
- [Playwright Emulation](https://playwright.dev/docs/emulation)：模拟设备范围，不是真机证明。
- [Playwright Authentication](https://playwright.dev/docs/auth)：登录态保存与敏感信息。
- [Playwright Selenium Grid](https://playwright.dev/docs/selenium-grid)：其Grid集成受支持浏览器范围，不可据此声称Playwright能驱动正式Safari。
- [Selenium Safari](https://www.selenium.dev/documentation/webdriver/browsers/safari/)：Safari原生driver。
- [Apple Safari WebDriver](https://developer.apple.com/documentation/webkit/testing-with-webdriver-in-safari)：正式Safari测试通道。
- [Selenium Remote WebDriver](https://www.selenium.dev/documentation/webdriver/drivers/remote_webdriver/)：通用远端浏览器接口。

以上页面是核实机制的来源；本包没有固定某个演示版本为永远推荐版本。实施时将实际SDK/框架/镜像/浏览器版本写入versions.lock和运行证据。
