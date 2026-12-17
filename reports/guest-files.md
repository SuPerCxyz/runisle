# Guest 目录实测

以下为 2026-12-12 在 0037 控制面上的历史结果。0041 起文件读写与传输要求新版安全动词，旧模板拒绝结果和新模板实测见[文件传输报告](guest-transfers.md)。旧文件协议的成功记录仅适用于当次历史版本。

2026-12-12，kvm2 专属 Ubuntu 24.04.5 测试 Guest 中的 E2B Embed，envd 0.10.0。验证使用独立 PostgreSQL、真实 MCP 客户端和控制面 HTTP 服务。新模板单独构建，未改写原模板。

| 验证 | 结果 |
|---|---|
| 新模板，`RUNISLE_TEST_E2B_DIRECTORY=1` | 通过，10.80 秒。导入 checkpoint 中的文件可见，MCP 创建 Unicode 目录后 REST 同键重放，分页与变更游标可复验。拒绝重键异参、重名、路径穿越和跨租户读取。暂停并恢复后目录仍在，旧实例游标失效。 |
| 加固新模板，`RUNISLE_TEST_E2B_DIRECTORY=1` | 通过，10.22 秒。目录使用逐段绑定句柄后重新构建，使用全新模板修订，完整重跑以上流程。 |
| 旧模板，`RUNISLE_TEST_E2B_DIRECTORY=legacy` | 通过，10.13 秒。旧 helper 明确拒绝目录操作。原有文件读写、暂停恢复、checkpoint 保存与取回均通过。 |
| 回收 | 团队沙箱列表为空。Compose 容器数归零，保留卷、镜像和模板。测试 Guest 正常关机，宿主 SSH 转发和本地隧道端口关闭。 |
| 0036 源码基线重放 | `TestDirectoryBoundariesAndWatch` 和 `TestOpenAPIRegisteredRoutes` 通过。 |

加固后 helper SHA-256 为 `ca3d21241d3864ca015a30e3b5cd2941839c98302ce4db5fdc3dafc7401c210f`。加固前首次测试的 helper SHA-256 为 `ae7a559388bdd1d1a578f06ec9b54d779a327b72a436db0f60b91ad710d1c09f`。首轮新旧模板验证运行在独立开发副本，合入 0036 基线后使用加固模板再次进行实机验证。无外部托管 E2B 验收。

复验先按 E2B 运行报告配置独立测试数据库、团队 API Key 文件、API 和代理地址、不可变 build、Guest 用户、marker 与 helper 摘要。以下命令会在授权的测试租户创建和回收真实沙箱。

```bash
RUNISLE_TEST_E2B_CHECKPOINT=1 RUNISLE_TEST_E2B_DIRECTORY=1 \
  go test -count=1 -v -run '^TestPostgresLiveE2BWorkspaceLifecycle$' ./internal/httpapi
```

验证较早的模板时，切换完整的模板参数并把 `RUNISLE_TEST_E2B_DIRECTORY` 设为 `legacy`。

## Native 与控制台

2026-12-12，kvm2 的 Native Host Agent、Firecracker v1.16.2、Jailer、独立 PostgreSQL 与无头 Chromium。使用测试镜像中固定的 Guest Agent 和 BusyBox，未启动浏览器模拟后端。Guest Agent SHA-256 为 `43294b263ccf96654af3ea362b8b0204dfd051c54544ffb132c0c7b2e3ab0c7b`，根盘 SHA-256 为 `81adb49b25a81fca33793568266737e12d22ab954d1242f1d89277f3e914869a`。

- `frontend/tests/guest-files.spec.ts` 的真实联测通过 1 项，用例 12.7 秒，Playwright 运行 13.3 秒。前两次尝试暴露测试脚本遮蔽 Node 的 process 变量、首次创建文件未传空摘要的问题。修正测试后完整重跑。
- MCP 发现并调用目录列表、监听、创建、删除、进程列表、进程组终止、实时指标和状态日志共 8 项工具。实际验证 REST/MCP 回执重放、跨租户隐藏、只读角色拒绝危险操作、拒绝过期版本与路径穿越。
- 真实 Guest 拒绝未指定递归的非空目录删除和错误摘要，文件内容保持原样。控制台创建子目录、监听到变化、读取文件、删除已读取的文件及空目录。390 像素宽下无页面横向溢出。重放删除回执未删除已重新创建的同名目录。
- MCP 和 REST 获取 Guest 实时作业 PID、状态、内存和磁盘用量，控制台展示对应执行日志。拒绝 PID 1、错误执行 ID 和不支持的信号。根据实际 PID 和执行 ID 取消原作业，确认操作与执行都已取消、进程列表清空、幂等回执稳定，并成功执行下一条命令。实测终止请求从 MCP 发起，未点击控制台终止按钮。
- 运行结束核验测试沙箱已删除，专用 cgroup、临时目录和独立数据库已回收。
- 本地双协议 HTTP 与 stdio、权限和共享运行时操作 3 项 PostgreSQL 测试通过（6.337 秒）。目录边界、绑定文件描述符、删除重放和采样边界通过定向 Go 竞态测试。前端类型检查和构建通过。构建仍提示大于 500 kB 的入口分块及环境配置页的重复导入。

在已隔离的 Native 验收服务上设置 `RUNISLE_UI_TEST_NATIVE_FILES_TEMPLATE`、`RUNISLE_UI_TEST_ADMIN_FILE`、`RUNISLE_UI_TEST_OUTSIDER_FILE`、`RUNISLE_UI_API_ORIGIN` 和 `RUNISLE_UI_TEST_URL`。使用仅当前用户可读的短期验收凭证文件。该用例会在独立数据库中创建测试项目和只读成员，验收后按夹具流程销毁专用数据库。运行命令为 `pnpm --dir frontend test:ui tests/guest-files.spec.ts --workers=1`。具体边界见 [Guest 文件目录](../docs/GUEST_FILES.md)。

合入主目录后使用独占单槽位 Host 联合验证。控制台经普通心跳释放容量、选择项目与模板、新建沙箱。REST 和 MCP 修改同一沙箱后，页面如遇 `STALE_VERSION`，使用“刷新版本”保留原输入再创建。文件、目录、进程、日志、采样用例通过，耗时 15.5 秒。调度、版本冲突和首次失败见 [Host 验收](native-hosts.md#单槽位连续使用)。
