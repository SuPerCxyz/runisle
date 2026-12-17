# 已授权 Git 远端会话验收

覆盖既有 `session_open` 的 `new_from_remote_ref` 模式。见[操作说明](../docs/REMOTE_FETCH.md)、[集成用例](../internal/platform/repository_fetch_integration_test.go)、[隔离夹具](../internal/platform/repository_fetch_fixture_test.go)、[浏览器断言](../frontend/tests/session-fetch.spec.ts)和[协议单测](../internal/platform/repository_fetch_test.go)。

## 实测

PostgreSQL 17.12 独立容器、真实 HTTP API、两版 MCP SDK、临时授权的 HTTPS 回环服务和真实 Git `upload-pack --stateless-rpc`。每次新建 SHA-256 仓库、账户及权限。只读访问该临时服务，不接触外部仓库。最终一轮 `go test -race` 包含下表五项，共 37.738 秒。构建和 TypeScript 检查通过。入口分块过大和 `environment-profiles.tsx` 动静态导入重叠警告仍在。

| 用例 | 实测结果 |
|---|---|
| Transport | 首次 Git 对象响应 498 字节。相同授权的会话重放未重新请求上游。新请求分支不变、仅缺文件时对象响应均增加 0 字节。丢失 pack 后重新获取，修复既有项目聚合版本。分支更新后带已验证远端提交协商，增量响应 373 字节。离线恢复保存检查点时上游请求增加 0 次。 |
| Interrupted | 两来源缺项、重复、单个分支误用于多源在联网前拒绝。第二来源依次返回 401、403、404、307 和损坏的包。每次均未发布半成品，首来源已验包可复用。已知摘要的授权项目用户仍需自行上传私有暂存内容。分支变更后旧键拒绝，重新选择后两个 HEAD 同时固定。 |
| RejectsUnsafeSources | 四个单独仓库中分别拒绝敏感路径、越界软链接、Git LFS 指针和子模块。旧会话工作区内容、暂存区 OID、未提交文件和项目当前版本保留。 |
| Console | Chromium 390 × 844。未选完整来源时不能提交，未授权分支返回 `CREDENTIAL_UNAVAILABLE` 并保留上一项。修正后提交两个来源，合计 996 字节对象响应。工作副本包含两个期望的 HEAD，进入选择环境阶段。 |
| Boundaries | 租户额度耗尽时拒绝传包。传输后复核发现分支移动，清单未发布。过期对象遭遇硬链接时单独退避，其他对象、缓存及独立预留继续回收。排除异常后重试成功。收包后撤权及同键重试都未生成副本。 |

上述字节数为实际 `git-upload-pack` 响应体，包含确认包，未计分支广告、HTTP 头和 TLS。未变的新请求仍需复验广告。测试核对凭据和私有路径不进入审计、幂等回执和缓存，未产生沙箱及残留上传预留。测试夹具只将可信回环传输注入测试客户端。生产路径另用已编译的非 root 子进程确认回环被拒绝。单测还验证 SHA-1 与 SHA-256 广告匹配、重复分支拒绝、增量复制与插入、损坏增量、传输和缓存展开预算。

首次跨租户测试期望 HTTP 404。实际会话解析沿用公共约定，返回 HTTP 200 及 `resolution.status=not_found`。用例调整为断言无目标项目、无候选、无上游请求后通过。首次类型检查发现筛选器误用了另一表单的状态更新，已将清空分支逻辑移至实际项目选择器。

## 复验和边界

在独立私有环境设置 `RUNISLE_TEST_DATABASE_URL` 指向可丢弃的 PostgreSQL，`RUNISLE_TEST_BINARY` 指向本版已构建的绝对路径，准备项目锁定依赖和 Chromium，再执行以下定向命令。测试以非 root 身份运行。

```bash
pnpm --dir frontend typecheck
pnpm --dir frontend build
go test -count=1 ./internal/platform -run '^TestRemoteFetch'
RUNISLE_TEST_FETCH_UI=1 go test -race -count=1 -timeout 120s ./internal/platform -run '^TestPostgresRepositoryFetch(Interrupted|Transport|RejectsUnsafeSources|Boundaries|Console)$'
```

本轮从已有 Connector 登记的 Git 基线开始。未执行公网私库或生产 GitHub 访问、SSH、首次无登记克隆、SHA-1 端到端传输、LFS 数据及子模块递归下载、远端新副本进入真实 Provider 的联合验收。不同运行时的既有物化证据另见各自报告，不能据本轮推断。
