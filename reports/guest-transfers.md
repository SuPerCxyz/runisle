# 沙箱文件传输验收

2026-12-12 在包含 0038、0039、0040 的隔离副本上验证 0041。使用真实 PostgreSQL、HTTP 和 MCP。Native 与 E2B 试验均在授权的 `kvm2` 专用测试资源中执行。

| 验收范围 | 结果 |
| --- | --- |
| 控制面 | PostgreSQL 的 `TestPostgresGuestTransfer` 和 `TestPostgresMCPSharedOperations` 通过，合计 3.532 秒。验证 1,310,720 字节二进制传输，REST/MCP 同键复用持久操作、不同请求冲突、条件替换、大小限制、项目成员和异租户隔离、同用户另一凭据拒绝、摘要损坏、过期、租户配额和回收。 |
| Native | Firecracker 与生产 Jailer，Chromium 运行 `guest-transfer.spec.ts`，1 项通过，10.0 秒。8,388,608 字节经浏览器上传和回读，SHA-256 为 `f18c8775088762e3f4892f53f837ccc9cb478673c1e93db5c8e7be5b109dfd52`。验证超限禁用、390px 窗口、条件替换、MCP 与 REST 操作重放和实际硬链接拒绝。已回收测试 cgroup、VM 与临时目录。 |
| E2B 旧模板 | 保留原固定摘要，实测 5.98 秒。旧 helper 对受保护的普通读取和两项传输工具均返回 `UNSUPPORTED_CAPABILITY`，未回退到旧文件动词。 |
| E2B 独立新模板 | `TestPostgresLiveE2BWorkspaceLifecycle` 通过，15.78 秒。1,310,720 字节经 MCP 上传、REST 下载，摘要为 `bf318b747a964b57794cbfcf327734b883bb9150213ee4c9e66fb4f8869baa92`。验证非内联回执、CAS、超限、异租户拒绝和小文件资源读取。联验目录、HTTP 私有预览、完整休眠恢复与检查点回读。结束时确认 E2B 沙箱为零。 |
| Go 边界 | 目录 FD、父级和末段符号链接、硬链接、多次替换、8 MiB 及超限文件、Native 帧短读和摘要损坏的定向用例通过。 |
| 前端 | TypeScript 检查和生产构建通过。仍有原入口大于 500 kB 及 `environment-profiles.tsx` 同时静态与动态导入提示。 |

## 复验

已配置隔离 PostgreSQL 和测试二进制路径时执行以下命令。

```bash
go test -count=1 -run '^Test(ProtectedFile|NativeFile|.*Directory)' ./internal/guestarchive ./internal/nativeguest ./internal/runtime
go test -count=1 -run '^TestPostgres(GuestTransfer|MCPSharedOperations)$' ./internal/httpapi
pnpm --dir frontend typecheck
pnpm --dir frontend build
```

Native UI 使用独立 Host、已授权测试模板、私有管理员及异租户凭据文件，设置 `RUNISLE_UI_TEST_NATIVE_TRANSFER_TEMPLATE` 后运行 `pnpm --dir frontend test:ui tests/guest-transfer.spec.ts --workers=1`。

E2B 使用独立模板和工作副本的实机配置。旧模板设置 `RUNISLE_TEST_E2B_TRANSFER=legacy`。新模板设置 `RUNISLE_TEST_E2B_TRANSFER=1`，本轮同时启用了 `RUNISLE_TEST_E2B_DIRECTORY`、`RUNISLE_TEST_E2B_PREVIEW`、`RUNISLE_TEST_E2B_CHECKPOINT`。两者均执行 `go test -count=1 -run '^TestPostgresLiveE2BWorkspaceLifecycle$' ./internal/httpapi`。本轮新 helper 的 SHA-256 为 `4ed0d6ace11dae5debdfcbcc553e2c00f53ad373317f4af6c019694d7a6ba990`。

完整 8 MiB 边界在 Native 和 Go 路径实测。E2B 实机本轮最大文件为 1.25 MiB，未覆盖其 8 MiB 上限。未对第三方存储后端或独立公网环境做验证。详见[使用与限制](../docs/GUEST_TRANSFERS.md)。
