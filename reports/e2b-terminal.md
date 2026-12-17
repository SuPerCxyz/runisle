# 固定版 E2B 终端和命令回收验收

2026-12-12，独立 KVM 来宾中运行自托管 E2B Embed。固定 [runtime 版本](https://github.com/e2b-dev/runtime/tree/08b89af151af03fd58f215de5f776412a35684e8)、envd 0.10.0、SDK 2.46.0。以新名称注册构建，保留旧模板。测试在独立 PostgreSQL、专属租户与项目中执行。E2B API 与代理通过受限回环转发访问。

| 证据 | 结果 |
| --- | --- |
| helper SHA-256 | `38af9b1f6c1d05749ab91db06a705eafed187295e84f6a50bd2d57f3e13aa2f3` |
| build_ref 字符串 SHA-256 | `45bf5eb4cd8116e22fd6252a5f129c78e2f95d59c6751107a0494ba67059d61f` |
| 构建标记 SHA-256 | `4edd262f41cc6295f97fd31681ef0f553e2b838df1d725455262ef09706fde17` |
| TestPostgresLiveE2BEmbed，新模板 | 14.23 秒通过，含 Chromium |
| 同一测试，0041 模板 | 4.39 秒通过，保留命令执行，未开放 PTY |
| TestPostgresLiveE2BWorkspaceLifecycle，新模板 | 12.92 秒通过，含上传下载、目录、暂停恢复与业务检查点 |
| TestPostgresEnvdTerminalInputLoss，受控 HTTP 服务 | PostgreSQL 竞态检测 9.08 秒，追加换密钥调整窗口时拒绝且不消耗序号后 8.89 秒通过 |
| 其他 PostgreSQL 竞态回归 | MCP 共享操作 5.93 秒、Runtime HTTP 6.78 秒、预算与 worker 重启 0.31 秒通过 |
| 非 root Linux 本机 | 监督进程、用户退出与取消竞争、回执解析、来源和代次隔离单测通过 |
| 清退 | 两轮均实查 Embed 沙箱 0、Compose 容器 0、QEMU 与关机脚本正常退出，SSH 转发随关机断开，PID 和三个监听端口释放 |

真实业务路径通过 REST 与两版 MCP HTTP 访问同一服务。沙箱创建后检查 envd、构建和非 root 实际执行。PTY 验证 26×90 到 33×112、UTF-8 输入、二进制输出、按字节推进、同键重放、换序号拒绝、跨租户和同租户他人拒绝。新 API 实例以同一数据库和新建 Provider 对象续接，缺口显式显示，输入未重复。撤销原 Key 后，新 API 拒绝原密钥和同用户另一把密钥读取，原用户仍能有权关闭。关闭后检查 EOF 和分离子进程消失。

首次候选虽在实机通过正常取消，复核发现主动发出 HUP 或 TERM 也可能取得取消回执。该版本不作为支持依据。最终候选使用独立输入管道、非 root 且禁止转储与提权的监督进程，保留用户退出码 221，实际触发 HUP、TERM 均得到失败。主动取消及超时分别核对执行状态与操作终态，检查分离子进程已消失。单测另覆盖正常退出与取消并发、信号归属不明、保留退出码转义及截断。

Chromium 使用真实 E2B Guest。测试丢弃一次 API 已确认的输入响应，浏览器用原键重试，重新登录续接、390px 下实时改尺寸，关闭成功，REST 读取实际 Guest 文件且仅有一行预期内容。另在浏览器拦截一次响应检验 HTTP 409 提示与禁用重试。提供方收到输入后断线的验证使用专门 HTTP 夹具，跨 API 及新旧幂等键的发送总次数为 1，数据库只见待确认标记，未保存明文输入。最终将 UI 提示限定为 HTTP 409，保留 Native 的 503 重试语义，同时补强尺寸授权与输入重放检查。此小改动后复验了类型、构建与定向 PostgreSQL，未重新开机复跑 Chromium。

## 复现

按[部署手册](../docs/DEPLOYMENT.md)准备专用数据库和隔离 Embed，设置其中的 `RUNISLE_TEST_DATABASE_URL` 及 `RUNISLE_TEST_E2B_*`。实际机密从安全文件读取。模板注册、升级和限制见[使用说明](../docs/E2B_TERMINAL.md)。浏览器需已安装锁定版 Chromium，模板、运行实例与测试用户都须是可回收的专用对象。

~~~bash
go test -count=1 -run '^Test(Envd|E2B|NativeStateProjection|Supervisor)' ./internal/runtime ./internal/platform ./cmd/runisle-workspace
go test -race -count=1 -run '^TestPostgresEnvdTerminalInputLoss$' ./internal/httpapi
pnpm --dir frontend install --frozen-lockfile
pnpm --dir frontend typecheck
pnpm --dir frontend build
RUNISLE_TEST_E2B_PTY=1 RUNISLE_TEST_E2B_PTY_UI=1 \
  go test -v -count=1 -timeout 5m -run '^TestPostgresLiveE2BEmbed$' ./internal/httpapi
RUNISLE_TEST_E2B_TRANSFER=1 RUNISLE_TEST_E2B_DIRECTORY=1 RUNISLE_TEST_E2B_CHECKPOINT=1 \
  go test -v -count=1 -timeout 5m -run '^TestPostgresLiveE2BWorkspaceLifecycle$' ./internal/httpapi
~~~

使用另一套空白测试数据库，切换到旧模板并同步它自己的标记和 helper 摘要，再以 `RUNISLE_TEST_E2B_PTY=legacy` 运行第一项实机用例。旧版缺少监督协议应被识别，不能替换旧摘要或测试凭据。

## 覆盖边界

测试覆盖特定固定构建、受信非 root Guest 用户和 Linux 子进程收养。未验证其他 envd 版本、托管云、任意自定义镜像或用户自带的特权进程。没有公开 envd 管理凭据。Guest 命令须由有权的主体显式执行，其绝对路径可执行权限由 Guest 用户权限和镜像决定。用户代码共享 Guest，不能将信号和子进程回收机制作为不同项目的安全隔离层。无法验证进程归属或退出结果时需要核对沙箱并按策略回收。撤权可阻断终端访问，已执行命令的外部副作用不会撤销。API 内存缓存不保证分布式无损回放，MCP 仍沿用原合同，连续输出读取使用 REST。未验证 PTY 注入 Secret 或双 API 进程长期负载均衡。
