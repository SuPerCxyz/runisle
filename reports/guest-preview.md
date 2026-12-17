# 网络与私有预览定向验收

## 测试边界

在隔离副本上验证迁移 0039、五个既有 MCP 合同、六条控制面 API 和独立预览监听器。未提交或推送源码。未将凭据、票据或宿主日志写进报告。

| 场景 | 结果 | 核验内容 |
|---|---|---|
| PostgreSQL，TestPostgresMCPSharedOperations、TestPostgresPreviewAuthorization | 2 项通过，4.620 秒 | REST 和 MCP 复用操作，策略代次、版本冲突、跨租户和异密钥拒绝、受限端口、响应头、重定向、静态子路径、单次票据、并发撤销、到期和进程退出 |
| Native Jailer，guest-preview.spec.ts | Chromium 1 项通过，7.8 秒 | kvm2 真机，Guest BusyBox HTTP 服务、Vsock、独立回环主机、390px、脚本禁止、匿名请求拒绝、创建撤销、重放、取消后失效，确认 cgroup 与临时目录回收 |
| E2B Embed，TestPostgresLiveE2BWorkspaceLifecycle | 1 项通过，13.498 秒 | kvm2 专用测试 VM，2 vCPU、512 MiB 沙箱和 envd 0.10.0。真实 E2B 代理从 Python HTTP 服务读取首页及静态资源，Guest 检查未收到平台凭据和浏览器头。验证重放、撤销、正常退出、目录、工作区、完整休眠恢复和检查点 |
| TestPreviewBounds、TestPreviewOrigins、TestOpenAPIRegisteredRoutes | 通过 | 地址隔离、协议端口、文件类型、路径、响应限额和接口注册 |
| 前端 typecheck、build | 通过 | 既有入口大于 500 kB 及 environment-profiles 无法独立分块警告仍在 |

首次 E2B 试验中强制取消执行返回 `EXECUTION_CANCELLATION_UNVERIFIED`。当前运行时无法确认整棵 E2B 进程树被回收，未将该项计为通过。后续验收改为真实 HTTP 服务完成请求后自然退出，并确认旧票据和列表均失效。各轮均复核专属环境无残余沙箱。

只验证了受控 HTTP 读取。公网 HTTPS 域名及证书部署、E2B 独立 worker 跨进程预览、任意 DNS 和 IPv6 出口策略、动态页面和其他协议未验证。复验时使用独立数据库，E2B 工作区实测另设 `RUNISLE_TEST_E2B_PREVIEW=1`，Native 控制台另设 `RUNISLE_UI_TEST_NATIVE_PREVIEW_TEMPLATE` 和独立回环预览源。部署及使用见 [Guest 预览文档](../docs/GUEST_PREVIEW.md)。


## 分进程限制核验

固定版 E2B Runtime 的 [公开 GET 定义](https://github.com/e2b-dev/runtime/blob/08b89af151af03fd58f215de5f776412a35684e8/spec/openapi.yml#L5725-L5750) 返回 `SandboxDetail`。该响应可包含 envd 身份凭证，未定义代理所需的 `trafficAccessToken`。内部服务 `SandboxesService.Get` 会另行计算代理凭证，[公开 HTTP 处理器](https://github.com/e2b-dev/runtime/blob/08b89af151af03fd58f215de5f776412a35684e8/packages/api/internal/handlers/sandbox_get.go#L129-L141) 未调用此内部流程。已检查锁版公开 API，未发现按团队授权为单端口签发只读凭证的入口。

默认 API 与 worker 分进程，且未启用独立预览监听器。单独开启预览没有使两个进程共享流量凭证。仅当当前处理进程持有该实例有效凭证时才可访问。缺失时返回 `PREVIEW_AUTH_UNAVAILABLE`，不隐式连接、延长时限或唤醒。未用数据库连接串或团队 API Key 充当加密密钥，未将凭证写进表、报告或浏览器。
