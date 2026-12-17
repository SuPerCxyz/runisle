# Native Guest 终端验收

2026-12-11，`kvm2` 实际宿主内核 `5.14.0-687.10.1.el9_8.0.1.x86_64`。Firecracker `v1.16.2`、Guest Linux `6.1.155`，使用固定 SHA-256 校验的资产。控制面使用 PostgreSQL 17.12，迁移包含 `0029_runtime_ptys.sql`。

| 检查 | 实际结果 |
| --- | --- |
| 运行路径 | 独立 Host Agent Unix socket、Firecracker Vsock 握手、Guest devpts 探测和 REST readiness。MCP SDK 以 2025-11-25 profile 在真实 DB 创建 Sandbox 终端。 |
| Guest 执行 | `test -t 0`、UID 1000、初始 TTY 尺寸 26×90。经 REST 调为 33×112，Guest 的 `stty size` 确认生效。 |
| 字节与回执 | MCP 发送 UTF-8 字符串，Guest 返回终端输出与非 UTF-8 字节 `ff`，REST Base64 解码后核对内容与字节游标。相同创建标识重放返回相同 PTY ID。重复输入只执行一次，不同请求重用输入序号返回冲突。 |
| ACL 与回收 | 跨租户读取返回 404。MCP 关闭后等待 PostgreSQL 操作成功，REST 返回 closed、EOF、后续输入序号 1。普通 Guest 执行继续成功，终止 Sandbox 后 VMM 运行目录消失。 |
| 退出 | `TestNativePTYKVM` 历时 5.84 秒，退出 0。测试容器、数据库、网络和节点临时目录均已移除。 |

实机使用 `scripts/test-native-kvm.sh` 的 PTY 资产与隔离容器模式，在无 Go 工具链的节点上传本地构建的二进制。具备 Go 工具链与预装 PostgreSQL 镜像的专用测试机可运行 `RUNISLE_NATIVE_SMOKE_PTY=1 bash scripts/test-native-kvm.sh`。实机 rootfs SHA-256 为 `5455e5e9690c1716c4ec25b1b6fa6cab4c1feefd1a84d3142c5ef6f41a5df116`。 [使用文档](../docs/GUEST_TERMINAL.md)

随后在开发机 Linux `7.0.0-42-generic` 的专用 KVM 测试容器按上述脚本复验，退出 0，测试耗时 3.33 秒。另核验同租户管理员可读 Sandbox 但无法读取或关闭他人终端、worker 停止后排队的关闭由新 worker 执行，以及用独立会话运行的 Guest 子进程在关闭后已经消失。容器自动移除。

## 2026-12-12 Chromium 与生产 Jailer

开发机 Chromium 通过 SSH 回环转发连接 `kvm2` 的独立 RunIsle API、PostgreSQL 17.12、生产 Jailer 和 Firecracker v1.16.2。Guest 镜像含同一 PTY Agent 及受控的 BusyBox 命令，rootfs SHA-256 为 `17c3339b61c8859bc6cd4f6d8e27a9e1d95f36e27af533865b8b8c8121c389eb`。Chromium 以剪贴板粘贴和真实回车提交命令，拦截第一次已成功的输入回执，使用原幂等键重试。另一租户读取终端返回 404。刷新页面并重新登录，按同一 PTY URL 恢复输出和序号，继续执行命令。390 像素视口触发真实 Guest 尺寸收缩，无页面横向溢出。

关闭操作完成后，从 Guest 文件接口读到唯一的 `27\n`，确认带副作用的输入只执行一次。随后产品 API 终止沙箱并核对操作成功。定向 Chromium 用例退出 0，耗时 8.4 秒，临时 Host、数据库、cgroup、SSH 转发和目录已清理。 [移动端截图](assets/management-console/native-terminal-mobile.png)
