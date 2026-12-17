# RunIsle V4：技术依据与版本核查记录

核对日期：2026-12-13（北京时间）。用途：为开发合同中的协议、运行时和数据语义提供官方一手依据。

本文件不是部署验证报告。已核对的是公开官方文档；没有据此宣称 RunIsle、某个 Provider 或存储驱动已经实现。`main`、`master`、`latest` 页面是可变资料，开发 Agent 必须在选定 release/commit 上复核，并记录实际依赖版本。用户需求、产品默认方案与第三方软件事实须分别表述。

## S1. MCP 新版版本与兼容模型

- 来源：[Versioning and Compatibility — MCP 2026-07-28](https://modelcontextprotocol.io/specification/2026-07-28/basic/versioning)
- 辅助来源：[The 2026-07-28 Specification — MCP 官方博客](https://blog.modelcontextprotocol.io/posts/2026-07-28/)
- 核实内容：2026-07-28 的现代协议使用每请求元数据，没有旧式 initialize 握手和协议级会话；服务端实现 `server/discover`。2025-11-25 及以前属于旧握手模型。
- 对 RunIsle 的约束：业务 Session、Workspace、Sandbox、Operation 必须使用显式业务 ID，不依赖 MCP 连接寿命。保留 V3 已有的版本区分，不倒退为旧式统一握手假设。
- 实施验证：固定官方 SDK 版本，对目标客户端分别测试版本声明、发现、工具枚举、调用、不兼容响应和认证身份传播。

## S2. Streamable HTTP 与请求取消

- 来源：[Streamable HTTP — MCP 2026-07-28](https://modelcontextprotocol.io/specification/2026-07-28/basic/transports/streamable-http)
- 补充：[Cancellation — MCP 2026-07-28](https://modelcontextprotocol.io/specification/2026-07-28/basic/patterns/cancellation)
- 旧版对照：[Transports — MCP 2025-11-25](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports)
- 核实内容：新版单一 HTTP POST 端点返回 JSON 或请求范围 SSE；移除旧版独立 GET stream 和协议会话。关闭请求的 SSE 响应流是该请求的取消信号。必须根据所采用版本处理请求元数据、内容类型和 Origin。
- 对 RunIsle 的约束：不能把“任何断线都不取消请求”写成跨版本承诺。已接受的后台 Operation 与原请求分离；等待请求取消和后台任务取消各自定义。
- 实施验证：模拟网络断线、客户端超时、重复提交、异步任务查询、显式取消。幂等键和业务任务持久化由 RunIsle 实现，MCP 不会自动提供。

## S3. 官方 MCP Go SDK

- 来源：[Go SDK protocol.md](https://github.com/modelcontextprotocol/go-sdk/blob/main/docs/protocol.md)
- 发布记录：[Go SDK Releases](https://github.com/modelcontextprotocol/go-sdk/releases)
- 核实内容：官方 SDK 区分新旧生命周期；所核对文档要求 2026-07-28 的 Streamable HTTP 使用 `Stateless = true`，旧事件恢复机制保留用于旧版兼容。
- 对 RunIsle 的约束：使用官方 SDK 并固定版本；不要手写近似 MCP 的 HTTP RPC。SDK 的“logical session”类型名不能被误当成新版线上协议仍有 `Mcp-Session-Id`。
- 实施验证：服务端实现、生成 schema 与客户端配置必须对应同一个版本锁。若升级 SDK，补做兼容回归。

## S4. MCP Tasks 扩展

- 来源：[Tasks Extension 2026-07-28](https://tasks.extensions.modelcontextprotocol.io/specification/2026-07-28/tasks)
- 核实内容：Tasks 是可协商扩展，可让请求返回异步任务句柄并通过轮询取得状态/结果；未声明能力的客户端不能被强行返回扩展任务响应。
- 对 RunIsle 的约束：通用业务 `operation_get`、exec 查询与取消工具仍应可用。是否适配 Tasks 扩展不改变内部持久任务模型。
- 实施验证：对支持与不支持该扩展的客户端分别验证，不能把未协商的扩展格式当标准通用输出。

## S5. Linux tmpfs

- 来源：[Tmpfs — Linux Kernel Documentation](https://docs.kernel.org/filesystems/tmpfs.html)
- 核实内容：tmpfs 文件位于虚拟内存，页面可能进入 swap；文档描述了 `noswap`，但是否可用需检查目标 Guest 内核。
- 对 RunIsle 的约束：临时凭据目录有助于生命周期清理，不构成“秘密绝不落盘”的保证。部署还需明确 Guest/宿主 swap、core dump、休眠和快照策略。
- 实施验证：目标模板启动后检查实际挂载选项和内核能力，测试凭据清理和重新注入；无法保证的行为如实说明。

## S6. Firecracker vsock

- 来源：[Using the Firecracker Virtio-vsock Device](https://github.com/firecracker-microvm/firecracker/blob/main/docs/vsock.md)
- 核实内容：Firecracker 连接宿主端 AF_UNIX 和 Guest 端 AF_VSOCK；宿主连接具有规定的 CONNECT 握手，Guest 可发起相反方向连接。
- 对 RunIsle 的约束：vsock 是本机 Host/Guest 通道，不是多节点网络。其传输机制不替代 RunIsle 的实例身份、授权和凭据目标校验；Firecracker 管理 API socket 与 vsock socket 分开。
- 实施验证：无 Guest IP 仍可执行控制操作；错误 CID/实例 generation 拒绝；宿主 socket 权限正确；断线后恢复不误连旧实例。

## S7. Firecracker 快照、设备与启动

- 来源：[Snapshot support](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md)
- 补充：[Firecracker README](https://github.com/firecracker-microvm/firecracker)
- 补充：[Getting started](https://github.com/firecracker-microvm/firecracker/blob/main/docs/getting-started.md)
- 核实内容：运行态快照涉及 Guest 内存和设备状态，磁盘资产由集成方配套管理；恢复可能丢失现有网络/vsock 连接。文档要求集成方管理快照资产的认证、加密与生命周期。当前主分支的部分设备能力含 Developer Preview，不能从旧版本结论推断全部新版本。
- 对 RunIsle 的约束：内存快照可能携带凭据；使用联合 manifest 固定磁盘、内核、版本和身份；恢复后重建控制通道。热插拔、CPU 兼容和快照形式按固定版本能力声明。
- 实施验证：真实创建/恢复、连接重建、磁盘一致性、错误版本拒绝和资源回收；不可只测试 API 返回 200。

## S8. E2B Runtime 架构

- 来源：[E2B Runtime ARCHITECTURE.md](https://github.com/e2b-dev/runtime/blob/main/docs/ARCHITECTURE.md)
- 核实内容：官方架构描述了控制 API、Firecracker 编排、Guest Agent、边缘路由和模板构建的职责；不是一个可以直接当稳定嵌入库调用的单一 VMM 管理函数。
- 对 RunIsle 的约束：保留 V3 E2BProvider 接口与已经完成的实现；以实际公开 API 和经验证 adapter 接入。Provider 负责自己的资源，不能由额外 Native Node Agent 直接争用其磁盘/进程。
- 尚需实施复核：当前选定版本的 Admin 上传模板导入、单机和多节点部署、host affinity、运行卷、PTY、环境注入、pause/fork/恢复行为。本文不把架构文档存在等同于这些 RunIsle 集成已经可用。

## S9. QEMU 系统调试

- 来源：[GDB usage — QEMU](https://www.qemu.org/docs/master/system/gdb.html)
- 补充：[Invocation — QEMU](https://www.qemu.org/docs/master/system/invocation.html)
- 核实内容：QEMU 提供 Guest 系统级 GDB stub，可以使用 Unix socket；GDB socket 自身没有认证、授权或加密，调用者负责限制访问。机器类型和加速器影响实际能力。
- 对 RunIsle 的约束：系统级调试如果实现，走 Node Agent 管理的内部通道；不能因调试需求重新开放外部 TCP/GDB 端口。用户态 GDB 与完整 Guest 系统调试分别建模。
- 实施验证：固定 QEMU/机器类型/内核，验证断点、暂停/继续和清理；不承诺所有 Guest 和设备组合通用。

## S10. libvirt VM 设备模型

- 来源：[Domain XML format — libvirt](https://www.libvirt.org/formatdomain.html)
- 核实内容：Domain 配置描述磁盘、网络、控制台、vsock 等设备；vsock CID 可由 libvirt 分配，设备属性和版本支持需按实际部署检查。
- 对 RunIsle 的约束：如果选择 libvirt，就由该 Provider 与 libvirt 维护 VM 生命周期和设备，不能再用独立进程管理器操作同一实例。模板固件、启动方式和设备兼容性需要进入镜像元数据。
- 实施验证：创建/停止/重启、卷连接、vsock、磁盘扩容和销毁均需真实观测并对账。

## S11. systemd 与进程环境

- 来源：[systemd.exec](https://www.freedesktop.org/software/systemd/man/latest/systemd.exec.html)
- 补充：[environment.d](https://www.freedesktop.org/software/systemd/man/latest/environment.d.html)
- 核实内容：环境配置决定新启动进程的执行环境；环境文件影响范围受进程启动路径影响。systemd 文档提醒环境变量可能沿进程树传播。
- 对 RunIsle 的约束：Guest Agent 显式为新 exec 合成环境；更新配置不等于热修改既有进程。秘密与普通变量分开授权，必要时使用凭据文件；展示应用 revision 和需要重启的状态。
- 实施验证：非登录 shell、PTY、后台进程和 systemd 服务分别测试；不能只在交互 shell 中执行 echo 验证。

## S12. Ceph RBD 排他锁与 fencing

- 来源：[RBD Exclusive Locks — Ceph](https://docs.ceph.com/en/latest/rbd/rbd-exclusive-locks/)
- 核实内容：`exclusive-lock` feature 默认允许客户端间合作移交锁，不能单独阻止多个运行中的客户端交替写同一 image；文档描述排他模式与失联客户端 blocklist。blocklist 是存储层 fencing 的一种实现。
- 对 RunIsle 的约束：平台卷租约、运行 epoch、后端排他占用和失效节点隔离要共同维护单写者。单纯 DB 超时或启用 feature 不能证明安全接管。
- 实施验证：正常交接、网络分区、旧进程恢复、强制终止、blocklist 权限不足、目标节点映射失败。不得在测试中默默关掉锁后将失败变为成功。
- 版本注意：`latest` 是开发文档，具体参数/模式必须在选定 Ceph 发行版和客户端上复核。

## S13. 对象存储与在线运行卷

- 来源：[What is Amazon S3? — AWS](https://docs.aws.amazon.com/AmazonS3/latest/userguide/Welcome.html)
- 核实内容：S3 的原生数据模型是对象存储。
- 对 RunIsle 的约束：镜像产物、归档、备份和测试产物可以使用 S3 兼容存储；这不自动提供在线 VM 块卷语义。若构建按需加载块层，需要把它作为独立数据面实现和验收。
- 实施验证：校验上传、manifest 原子可见性、下载 hash、断点恢复、依赖引用与回收。对象上传完成不等同于 Guest 已成功挂载在线卷。

## S14. Playwright 本地 E2E

- 来源：[Web server — Playwright](https://playwright.dev/docs/test-webserver)
- 核实内容：Playwright 可在测试前启动本地开发服务，并通过 localhost URL 使用。
- 对 RunIsle 的约束：同 Guest 内应用、浏览器与测试运行器即可完成常见 Web E2E，无需外部端口映射。多组件同 VM 与多 Sandbox 私网不能混为一种实现。
- 实施验证：服务就绪、测试退出码、浏览器与框架版本、截图/trace、进程组清理、产物回传。对失败和未覆盖浏览器保留真实状态。

## 参考资料使用规则

1. 先读取当前仓库代码、版本锁和实现状态，再选引用资料，不照搬主分支配置覆盖已有受测实现。
2. 所有外部依赖记录版本、下载来源和必要 digest；不使用未固定的 latest 作为可复现验收依据。
3. SDK 文档说明协议行为；RunIsle 任务持久化、授权、存储对账和资源回收仍需要自己实现。
4. 组件支持某功能，不意味着平台组合已验证。例如共享盘不自动等于 VM HA，内存快照不自动等于 live migration，Guest root 不等于凭据对 Agent 不可读。
5. 交付报告为每个能力记录 `implemented/tested/environment-blocked/not-implemented`，官方链接只能提供技术依据，不能替代真实测试证据。
6. 截至本次核查，不把竞品宣传、未经核实的仓库名称、历史星标数或前面对话中的比较表写入实现合同。
