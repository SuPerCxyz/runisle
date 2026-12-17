# Native Runtime 实机测试

2026-12-10，本机 x86_64 Linux 7.0.0-42-generic、Docker 29.6.1，在无网络、无宿主 bind mount、无额外 capability 的临时容器内显式映射 `/dev/kvm:rw`。宿主用户通过容器补充组 991 使用设备。KVM 探针返回 API 12，创建并关闭空 VM 句柄。

首轮 `bash scripts/test-native-kvm.sh` 以 Firecracker v1.16.0 和 Linux Guest 6.1.155 启动一个 1 vCPU、192 MiB 的真实 Guest。下表保留首轮证据。

| 观察 | 结果 |
| --- | --- |
| Host Agent 私有 Unix socket → Firecracker MMIO/Vsock → Go Guest Agent | 通过。对端 UID 不匹配和错误实例所有权被拒绝。Guest Agent 身份为 `runisle-guest/1`，执行 UID 为 1000，Guest PID 非零。 |
| 可写 ext4 和文件安全边界 | 通过。Guest 命令读回与 RPC 写入相同的字节与摘要 `b8bbd636992145ab2b029849ad603c5ba746776b1441ea9563c5f4364585c3e2`。重复同请求重放，冲突写入及越界路径被拒绝。 |
| Guest 超时与回收 | 通过。即使子进程创建新 session，Guest cgroup 清理后 `/proc` 已找不到该进程。 |
| VMM 回收 | 通过。PID 17 已回收，临时盘与私有 API/Vsock socket 已删除，终态为 `stopped`。收尾复验的容器 `442f674f46fc8172bb6e98cc1ee3aa30b4bbde5521a07c7ad75d348a9d4e6794` 已自动移除，退出码 0。 |
| PostgreSQL 与控制面回归 | `bash scripts/test-control-plane.sh` 退出码 0。两次迁移、既有 REST/MCP、E2B 报文夹具、Native 的状态转换/超时/取消投影、外国资源登记拒绝、非 cgroup 目录拒绝及特权路径检查通过。Native 投影测试使用内存夹具。 |

最初 Guest 以 `noapic` 启动时 MMIO IRQ 探测失败，删除该参数后 rootfs、Vsock 与读写通过。两次 resident pause 试验确认 VMM 及 `Paused` 状态，恢复后发生 `KVM_EXIT_FAIL_ENTRY`。一次与 PostgreSQL 回归同时运行的冷启动也出现同一信号，随后独立复跑通过。当前嵌套 KVM 环境仍有不稳定性，resident pause 默认关闭。

随后在 `kvm2` 的 x86_64 裸机内核 `5.14.0-687.10.1.el9_8.0.1.x86_64` 上使用同一个无网络临时容器做 A/B 对照。v1.16.0 的冷启动、文件读写通过，Pause/Resume 返回 204 后 Vsock 重连超时。v1.16.2 的冷启动和同进程 Pause/Resume 都以退出码 0 结束，恢复前后为 PID 58、相同文件摘要。VMM 和临时容器均已回收。上游修复涉及快照格式，v1.16.2 与 v1.16.0、v1.16.1 的内存快照无法相互加载。 [上游发行说明](https://github.com/firecracker-microvm/firecracker/releases/tag/v1.16.2)

将版本锁和 Host Agent 更新为 v1.16.2 后，以 `RUNISLE_NATIVE_SMOKE_PAUSE=1 bash scripts/test-native-kvm.sh` 在本机复验。发行包、两个二进制、Guest 内核和配置的摘要均通过校验。测试通过 Host Agent socket 暂停和恢复，恢复后重新探测 Guest、执行 `cat hello` 并读得原文件摘要。VMM PID 17 保持到测试主动 Kill，随后 PID、临时盘和私有 socket 均已回收。测试退出码 0，容器 `946f4884b3f2549afb24d2dbe3cca65aeb19696e52507aa16367db7e17ae17cd` 已自动移除。

这轮实机测试直接运行 VMM。发行 Jailer 通过摘要和版本核验，systemd unit 通过静态校验。Jailer 的 chroot、专用 UID/GID、cgroup 启动与重启回收，以及 fork、PTY 和多机调度仍待对应验收。

## 完整快照与工作进程恢复

2026-12-11，本机以 `RUNISLE_NATIVE_SMOKE_SNAPSHOT=1 bash scripts/test-native-kvm.sh` 实跑 Firecracker v1.16.2，退出码为 0。通过 Host Agent 保存 192 MiB Guest 内存、VM state 和 32 MiB 独立 ext4 工作盘。源 VMM PID 17 退出，恢复进程为 PID 22。恢复后读到原 tmpfs 数据和工作盘文件，修改恢复实例的盘后，原快照制品摘要保持一致。移走工作盘制品能复现拒绝，归还后恢复成功。同创建键重复调用取回原成功回执，另一创建键二次恢复被拒。旧执行回执不会附到新实例。临时容器 `22f4446470588145a02128e227c619aa3cc84dff7c4cde6c041258ac419f7559` 已自动移除。

真实 PostgreSQL 验证迁移 `0013`、REST 和 MCP 共用的显式恢复、管理员权限、项目写入者无法用自填令牌取得授权、旧版本拒绝和跨租户查询拒绝。故障夹具模拟 Provider 已生效却丢失回执，验证 worker 重新领取时使用同一资源标识、拒绝旧 worker、只发布一次并更新 Sandbox incarnation。测试入口为 `TestPostgresSnapshotRESTMCP` 和 `TestNativeLifecycleReclaimAndIncarnationFence`。同主机实测经 Host Agent 完成，REST/MCP 回归使用协议夹具。

## Workspace checkpoint 物化

- 本机 Firecracker v1.16.2 的隔离 Guest 经 Host Agent Unix socket 和 Vsock 导入 2,101,760 字节归档，非 root 进程实际读到工作盘内容。导出哈希为 `6d699aed50366b8160d70702ff23195b8d13b5bc3a913a1002a43581bb714a46`，与输入归档一致。错误的 lease epoch 被拒绝。同一次测试的 resident pause、恢复和清理均通过。
- PostgreSQL 测试使用真实控制面、持久化对象与隔离 Guest 夹具，覆盖固定 checkpoint、单写租约、Guest 命令读取、终止后保留 checkpoint，以及租约在导入后失效时禁止发布 `workspace_ready`。
- E2B 同时通过 envd multipart 协议夹具和真实 Embed 的 Workspace 物化及导出测试。Guest 归档自动发布为新业务 checkpoint 的能力仍待接续。 [E2B 实机证据](e2b-runtime.md)

## 两个镜像与两个运行实例

2026-12-11 在 `kvm2` 的 5.14.0-687.10.1.el9_8.0.1.x86_64 内核、Docker 29.8.0 和 Firecracker v1.16.2 上运行 `RUNISLE_NATIVE_SMOKE_CATALOG=1 bash scripts/test-native-kvm.sh`。测试容器和 PostgreSQL 在内部 Docker 网络中运行，两个 Firecracker Guest 无网络设备。脚本退出码为 0，`TestNativeRuntimeCatalogKVM` 耗时 12.33 秒。容器和临时网络已回收。

两套 Host Agent 使用独立 socket 和状态根，加载不同 ext4 制品并分别发布验证证据。A 的根盘摘要为 `cfb6ac41e7586dbdb4f02c6250fc902c3b2602265ba751585af5e0c9eb8533b1`，B 为 `1a008fb64b1c2b1f3a8c897a5f12d7d0d59874483fe4aa8ed5ad30ab33fbc287`。REST 枚举两个运行实例，MCP 分页可逐个读取，另一租户得到空列表。同级候选返回 `needs_selection`，带 BusyBox 工具要求的 Profile 选中已测得该工具的 B 镜像。MCP 根据两个计划分别启动实际 Guest，再经 REST 执行 `cat` 读回各自构建标记并回收。提交冲突的模板和计划被拒。多组件矩阵将应用和 runner 固定到不同运行实例和 revision。该组合需要验证私有 Guest 路由，预检保留为不可执行。

这轮实机测试使用 direct VMM 隔离装置。完整 Jailer 生产拓扑、跨 Guest 网络及多组件应用联调还需要对应实测。 [配置和复验步骤](../docs/NATIVE_RUNTIME.md)

## Native Git Workspace 复验

`TestNativeGitWorkspaceKVM` 在 `kvm2` 同时启动两台 Firecracker v1.16.2 Guest，通过同一隔离控制面和 PostgreSQL 查询状态。Git 来源通过真实 Connector 暂存和发布，Guest 通过 REST `exec` 使用 Git 读取固定 HEAD、暂存内容和 `MM` 状态。第一台 Guest 重命名本地分支后，第二台保留原分支及未提交文件摘要。两台 Guest 通过 REST 终止并确认 VMM 回收。定向测试 8.52 秒退出 0，测试容器、内部网络、VMM 进程与远端临时目录均为 0。测试使用固定 Firecracker 和内核，以及从锁定 Playwright 镜像提取的 Git 及其运行库。`TestWorkspaceGitMetadataIsUsableByGit` 在本机同时验证 SHA-1/SHA-256 的重建、`git verify-pack` 和 `git fsck --strict`。

本次验证固定来源的 Git 元数据恢复。Guest 内后续 commit 的持久化、E2B Git 元数据恢复及远端发布仍待单独验收。

## Jailer 专用 Host 启动与恢复

2026-12-11，`kvm2` 裸机 Linux `5.14.0-687.10.1.el9_8.0.1.x86_64` 上，使用生产 `runisle-native-host` 入口、锁定的 Firecracker/Jailer v1.16.2 与独立 cgroup v2 子树运行 `scripts/test-native-jailer.sh`，退出码为 0。控制 socket 拒绝非配置 UID，Host Agent 通过 Vsock 核验 Guest Agent 和固定制品标记。Guest 的实际执行 UID 为 1000。VMM 使用本次分配的专用 UID/GID，挂载命名空间与宿主不同，`/proc/<pid>/root` 的设备和 inode 与该实例的 jail 根一致。实际 Host 限额为 `cpu.max=100000 100000`、`memory.max=402653184`、`pids.max=68`。实例 API 和 Vsock socket 位于 jail 内，另一创建标记无法查询实例。 [复验入口](../docs/NATIVE_RUNTIME.md#专用-host-agent)

向本次测试启动的 Host Agent 发送 SIGKILL 后，使用同一身份和状态根启动新进程。旧实例通过私有持久 claim 对账为 `stopped`，原工作盘、VM 目录、socket 和实例 cgroup 已清理。SSH 复查确认活动 Firecracker 数量为 0，专用父 cgroup、临时状态目录与制品传输目录均已清理。Guest 无网络设备，测试使用私有 Unix socket。宿主服务的 systemd 安装、跨节点 Host registry、容量心跳、drain 和网络隔离部署继续跟踪。

初始脚本假定实例 cgroup 只列一个 PID，随后又将隔离命名空间里的根路径文字当作宿主路径。将验收改为匹配 VMM 进程、根 inode 与 mount namespace 后，完整链路通过。前几次测试已核验回收。 [锁定版本的 Jailer 工作方式](https://github.com/firecracker-microvm/firecracker/blob/v1.16.2/docs/jailer.md)
