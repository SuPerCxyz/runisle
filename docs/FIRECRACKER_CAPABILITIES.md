# Firecracker 能力边界与运行契约

版本：规格包 v3；核查：2026-12-10（Asia/Shanghai）。这是待实现系统的约束，不是已经通过实机测试的声明。

默认 E2BProvider 通过独立 E2B Runtime API/envd 复用 VMM 管理；NativeFirecrackerProvider 作为完整可选实现保留自研 Go Host/Guest/Vsock。下文涉及原生 API、raw 盘、TAP、cgroup 与 Vsock 的具体动作均由 Native Provider 执行；E2B 所属 VM 不能再由我们的 Host Agent操作。接口及所有权见 [RUNTIME_PROVIDERS.md](RUNTIME_PROVIDERS.md)。

## 1. 版本策略

实现者必须记录 Firecracker/Jailer 的 release tag 与校验值、Guest kernel/config、Host kernel、CPU model/template、设备传输方式，以及在该组合上完成的测试。官方 `main` 可能含尚未进入所选 release 的行为；不得仅按最新版网页生成所有 API 请求。能力表使用 `supported`、`unsupported`、`unverified`，其中 unverified 不能当作支持；Host 失联的 UNKNOWN 则属于可达性/观测状态。

支持基线：Linux + KVM、raw block backing、启动前设备配置、Virtio Vsock、基础快照。MMIO 与 PCI 作为两个测试配置；初始可先交付 MMIO 路径，但所承诺的完整产品功能必须给出可靠的停机重建/恢复路径。硬件相关特性缺失时返回明确的 capability 错误并继续处理其他任务，不能伪造成功。

### 1.1 kernel、rootfs、模板与 snapshot

| 对象 | 原生语义 | 本平台的约束 |
| --- | --- | --- |
| OCI/Docker image | 容器文件层和执行元数据 | 构建输入；不直接交给 Firecracker 启动 |
| Guest kernel | Linux 启动代码及驱动 | 固定架构/config/digest，与块设备/网络/文件系统匹配 |
| Guest rootfs | init、系统用户态、工具和 Guest Agent | 制成所选受支持块后端中的文件系统；真实启动验收 |
| Template revision | 平台固定的 kernel/rootfs/Agent/设备/资源组合 | template_revision_id 不可变；多属性能力必须实测 |
| VM Snapshot | 已运行内存与设备状态 | 与相应磁盘 revision、CPU/版本条件一起恢复 |

OCI 层展开要处理删除语义并补齐 Guest init、挂载与 Agent；Docker ENTRYPOINT 不自动等于 VM 的 init。Firecracker 官方 rootfs 指南展示从用户态材料构建可启动文件系统的路径。[F7][O1] 对 E2BProvider，该转换由其模板构建系统完成，平台只提交受支持构建请求并验证结果。

冷启动兼容与 snapshot 恢复兼容分开。相同 CPU 架构不保证快照可恢复；CPU 暴露特征、VMM snapshot format、设备配置、盘版本均需匹配，Intel/AMD 互相恢复不受支持。[F2] 恢复时不能直接换成“更新的”kernel/rootfs 却声称保留同一运行态；可在明确策略下从业务 checkpoint 冷启动，记录内存状态已丢弃。

## 2. 暂停、休眠与停止

官方 snapshot 文档中，原生 Paused 暂停 vCPU 与设备处理，Firecracker API 进程仍存在；它不等同释放 VM 内存。快照恢复跨进程时，还需要重新建立可能中断的 Vsock 与网络会话。[F1]

本项目采用下列产品契约：

| 操作/状态 | VMM 进程 | Guest 内存 | 项目与工作区 | 恢复路径 |
|---|---|---|---|---|
| Pause / PAUSED | 保留 | 仍占用；不得计为释放 | 保留 | 同进程 Resume |
| Hibernate / HIBERNATED | VM Snapshot manifest 提交后退出 | 不再由该 VMM 占用；Host 缓存按 OS 管理 | 保留 | 新 VMM 加载 VM Snapshot |
| Graceful Stop / STOPPED | Guest 关机后退出 | 不保留执行状态 | 保留 | 新 VMM 冷启动 |
| Kill / KILLED | 强制退出 | 不保留执行状态 | 原盘保留待恢复 | 检查盘后冷启动/重建 |
| Delete / DELETED | 已验证退出 | 不保留 | Project、持久 Workspace/Volume 默认保留 | 后续从项目创建新 Sandbox |

不要用“Pause”一个按钮同时表示冻结和释放内存。UI 应同时显示计算状态、数据保存状态、内存驻留状态。停止后的 Firecracker 实例不能假定可再次 `InstanceStart`；平台负责创建新进程并更新 incarnation。Guest reboot 也应按实际能力实现 Guest 请求+受控重新拉起，而非猜测不存在的 VMM reboot API。

E2BProvider 的 pause 映射为本平台 HIBERNATED，而非表中的原生 PAUSED；其 resident_pause 默认不假设支持。Provider 返回 paused 不等于底层快照已达到本项目声明的跨节点耐久等级。分别记录 provider_state、观测计算状态与 artifact 持久化证据。

## 3. VM Snapshot 与磁盘必须形成完整运行态保存对象

Firecracker 创建 memory 与 vmstate 文件；磁盘 backing file 的保留由调用者负责。Snapshot 格式、CPU 特征和外部设备资源会限制恢复条件。[F1][F2]

本项目把 Workspace 代码保存对象称为 Checkpoint；VM 运行态保存对象称为 VM Snapshot。二者可以相互引用，但不能互相替代。统一字段见 [DOMAIN_CONTRACTS.md](DOMAIN_CONTRACTS.md)。

平台定义 `VMCheckpointManifest` 组织一个完整 VM Snapshot。以下原始 artifact 清单适用于 Native Provider；E2BProvider 记录 Provider snapshot/build 引用、关联的业务 checkpoint、兼容信息与实际可验证的耐久证据，不捏造不可见的内存文件路径、checksum，也不私自管理 Provider 内部块设备。Native 清单包含：

- `snapshot_id`、tenant/project/workspace、来源 Sandbox incarnation；引用 `workspace_checkpoint_refs` 和 `project_revision_manifest_id`。项目 revision 是固定所有 Git/非 Git source、mount、subdirectory scope 与 overlay 的聚合 manifest，不能用一个 commit 表示多仓库基线。
- memory artifact、vmstate artifact、所有 block device artifact 的 immutable revision、大小、校验值。
- Firecracker release、snapshot format、CPU template/features、架构、Host/Guest kernel 信息。
- machine/device config、内存与 vCPU 配置、Guest Agent 版本。
- 一致性级别：`crash_consistent`、`filesystem_consistent`、`application_consistent`，不得自动推定最后一种。
- `durability_scope`：`host_local`、`replicated` 或 `object_backup_verified`；以及明确的 durable_at、验证状态。Workspace 继续分别记录 `dirty_state`、`save_state`、`durability`、`durability_scope`，及 `current_generation`、`checkpoint_generation`、最后完成的 checkpoint 引用。VM Snapshot 完成不能覆盖之后产生的 Workspace dirty 状态。
- 凭证/Guest identity 的刷新策略、需要重建的 Vsock/端口/网络映射。

设计流程：限制新写入 → 受控 flush/quiesce → pause → snapshot → 保存各磁盘一致版本 → 校验 artifact → 原子发布 manifest → 退出 VMM（仅 Hibernate）→ 回收计算资源。失败必须解冻可继续运行的 Guest 或保留原盘和错误任务；不可先删盘再试图完成快照。

恢复先验证全部 artifact 和兼容条件，创建独立可写盘、隔离网络及新执行身份，再启动 VMM、重连 Guest Agent、恢复业务服务。不能承诺旧 TCP、PTY 或 MCP transport 会话延续。

## 4. 磁盘连接与热插拔

官方 release notes 记载 v1.16.0 将 PCI virtio 热插拔作为 Developer Preview；当前 main 的 hotplug 文档要求 PCI transport、预留 PCIe hot-plug ports 与 Guest 驱动，明确 MMIO 不支持该热插拔机制。[F3][F4]

因此：

1. 基线的 Project Workspace/Data Volume 在 VM 启动前通过 drive 配置连接，Guest 启动后按 UUID/受控标识挂到 `/workspace`，不要依赖所有情况下恰好叫 `/dev/vdb`。
2. 用户为运行中 VM 添加 Volume 时，若无经验证的 hotplug 能力，返回 `REQUIRES_STOP_RECONFIGURE`，由授权操作执行保存→停止→重配→启动。不能“API 记录已挂载”却没有真实设备。
3. 可选 PCI 在线连接必须检查二进制版本、transport、reserved ports、Guest driver、设备状态和实测结果。不同 release 的手工 rescan 与自动发现行为分别测试。
4. 更新一个已存在 drive 的 backing path 不等于新增设备，不能将正在挂载的文件系统任意换底层盘来模拟 hotplug。
5. Detach 先停止相关写入、Guest unmount、撤销访问，再执行已支持的设备解绑或停止后重配。超时不得直接宣称安全卸载。

## 5. raw、ext4 与 COW 的不同层次

Firecracker block device 的 Host 后端可以是文件或块设备，Guest 接收块设备语义；官方示例使用 ext4 文件系统镜像。[F5]

本项目必须明确选择一种可工作的方案：

| 机制 | 层次与用途 | 约束 |
|---|---|---|
| raw 文件 + ext4 | VM 可写磁盘与工作区 | 单独 ownership；不同时在 Host 与 Guest 读写挂载 |
| reflink raw clone | 支持 reflink 的 Host FS 上快速克隆 | 探测支持；不支持时真实复制并报告耗时，不伪称 COW |
| LVM thin snapshot / 受控块后端 | 可选的块级克隆 | 后端有自己的配额、持久化和回收契约 |
| Guest 内 OverlayFS | Guest 文件层组合 | 由 Guest init 管理上下层和保存；不等于 Host block snapshot |
| qcow2 | 另一镜像格式 | 不能直接交给默认 raw backend；先转换或引入已验证的独立后端 |

同一个 ext4 backing volume 不能同时交给不同 Guest 读写；Host 侧只读挂载也不能被当作与 Guest 并发修改天然一致的备份方式。解析用户可控文件系统、仓库或归档应由受限 worker/Guest 执行，不能让特权控制面直接处理不可信挂载内容。

## 6. Vsock 通信

Firecracker 的 Host→Guest 通道为：Host 连接 `uds_path`，发送 `CONNECT <guest_port>\n`，验证 `OK <host_port>\n` 后传输业务协议；Guest 端监听 AF_VSOCK 端口。[F6]

实现要求：Firecracker HTTP API UDS 与 Vsock UDS 分开；握手超时和响应大小受限；连接/会话与 Sandbox incarnation 关联；恢复后重连并刷新认证；不直接把 CID 当成通用 Host TCP 地址。Guest Agent readiness 必须是业务协议握手成功，不能只用 UDS 文件存在判断。

## 7. Host 与 Guest 的资源限制边界

Linux cgroup 的 `pids` 控制器统计本内核 task/TID。[K1] 因而本项目在 Host 的 `pids.max` 管理 VMM/辅助线程，Guest 进程限额另由 Guest 内 cgroup、执行账户和 rlimit 施加。Guest fork 的进程不会一对一成为 Host 进程。

Host memory.max 为 VMM、Guest backing、必要设备/IO开销留余量；不能把 1 GiB Guest 机械限制为 1 GiB Host 上限。分别记录 guest used、configured MiB、Host RSS/cgroup memory、存储配额和磁盘实际分配，不把 unavailable 画成零。

## 8. 能力接口与验收

Host capabilities 至少包含：版本、transport、preboot block、hotplug block、snapshot full/diff、memory resize、vsock、jailer、Guest quiesce、storage clone backend、数据冗余层级。能力并不由用户输入声明；来自探测与测试注册。

必须验证：Pause 后内存仍记账；Hibernate 后 VMM 退出且 checkpoint 可恢复；缺磁盘 revision 的恢复被拒绝；MMIO 在线 attach 返回可读错误；恢复后 Vsock 重连；强杀保留持久工作盘；Guest PID 限额有独立测试。

能力证据绑定 runtime_instance_id、provider_kind、模板/版本及测试记录。Native 的实测不能自动证明 E2B 的公开接口具备同能力；E2B 的接口存在也不等于 Native 已实现。不同 Provider 的独立 VM/Workspace 不共享底层可写盘。

## 9. GPU、浏览器和操作系统边界

当前 Firecracker main 的 VFIO passthrough 文档标为 Developer Preview，不能绝对写“永不支持 GPU”，也不能当作所选稳定 release 已支持。其宿主机需要匹配的 KVM、PCI、IOMMU/VFIO 配置；附加 VFIO 设备时禁止 snapshot，Guest 内存会 pin，balloon/virtio-mem 组合受限。[F8] 本平台 GPU 能力默认 unverified，只有指定硬件、driver、runtime、版本和测试组合通过后才 supported；CUDA 镜像标签本身不提供 GPU。

本规格的 Firecracker 基线是 Linux Guest。Linux Playwright 可以完成 Chromium/Firefox/WebKit 基线，但 WebKit/Linux 不等于 Safari/macOS，改变 UA 不等于切换操作系统，手机 viewport 不等于真机。[P1][P2] 真实 Safari 由外部 macOS WebDriver/Selenium browser provider 执行，runner 仍可在 Linux Sandbox；两个执行位置分别记录。完整矩阵与验收见 [E2E_TESTING.md](E2E_TESTING.md)。

## 官方来源

- [F1] [Firecracker snapshot support](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/snapshot-support.md)
- [F2] [Snapshot versioning](https://github.com/firecracker-microvm/firecracker/blob/main/docs/snapshotting/versioning.md)
- [F3] [Device hotplugging](https://github.com/firecracker-microvm/firecracker/blob/main/docs/device-hotplug.md)
- [F4] [Firecracker release notes](https://github.com/firecracker-microvm/firecracker/releases)
- [F5] [Virtio block](https://github.com/firecracker-microvm/firecracker/blob/main/docs/block.md)
- [F6] [Virtio Vsock](https://github.com/firecracker-microvm/firecracker/blob/main/docs/vsock.md)
- [K1] [Linux cgroup v2](https://docs.kernel.org/admin-guide/cgroup-v2.html)
- [F7] [Firecracker rootfs/kernel setup](https://github.com/firecracker-microvm/firecracker/blob/main/docs/rootfs-and-kernel-setup.md)
- [F8] [Firecracker device passthrough](https://github.com/firecracker-microvm/firecracker/blob/main/docs/device-passthrough.md)
- [O1] [OCI image configuration](https://github.com/opencontainers/image-spec/blob/main/config.md)
- [P1] [Playwright browsers](https://playwright.dev/docs/browsers)
- [P2] [Playwright emulation](https://playwright.dev/docs/emulation)
- [E1] [E2B Runtime architecture](https://github.com/e2b-dev/runtime/blob/main/docs/ARCHITECTURE.md)
