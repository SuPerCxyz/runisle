# 开发与验收环境

2026-12-11 在 `microvm-studio-v3` 运行 `bash scripts/check-environment.sh`。工程由规格包展开，当前目录没有 Git 元数据。原始 ZIP 的 CRC 和内含 39 个文件的 SHA-256 均通过。当前源码中的 README 与部署手册已随实现更新，原包的校验清单用于校验原始资料。

| 检查项 | 开发机 | `kvm2` |
| --- | --- | --- |
| 系统与 CPU | Linux `7.0.0-42-generic`，x86_64，8 个逻辑 CPU，4 KiB 页，cgroup v2 | 裸机 Linux `5.14.0-687.10.1.el9_8.0.1.x86_64`，4 个逻辑 CPU |
| 内存与磁盘 | 观测到约 9.4 GiB 可用内存和 94 GiB 空盘 | SSH 复查时约 11.2 GiB 可用内存，临时目录所在盘约 563 GiB 可用 |
| 工具 | Go 1.26.8、Node 24.18.0、pnpm 11.25.0、Docker 29.6.1、Compose 5.3.1 | 已确认 QEMU、qemu-img 和 xorriso 可用 |
| KVM 与网络 | 当前账号打开 `/dev/kvm` 返回 `EACCES`，TUN 可打开。通过指定设备和补充组的临时容器已完成实机测试。当前账号无 `CAP_NET_ADMIN`。 | KVM/TUN 设备存在，Intel 嵌套虚拟化为 `Y`。曾通过实际 KVM ioctl、Native 冷启动和 v1.16.2 同进程暂停恢复。 |
| 工作盘复制 | 在同一文件系统核验了完整复制及字节一致性，`cp --reflink=always` 返回失败。产品按已验证的复制路径运行。 | 存储克隆、跨节点复制与物理 fencing 待对应部署实测。 |

制品来源、容器摘要、安装候选及协议版本由 [版本锁](versions.lock.json) 记录。Go 与 PostgreSQL 和前端已完成隔离 Compose 验收。MCP 使用 Go SDK v1.9.1，真实客户端验证了 HTTP 和 stdio 上的两个协议版本。界面模板的源修订和 MIT 许可已保留。 [部署报告](reports/deployment.md) · [协议报告](reports/mcp.md) · [前端制品来源](frontend/NOTICE.md)

Native 固定至 Firecracker/Jailer v1.16.2 和 Guest Linux 6.1.155。真实 KVM 测试覆盖非 root 执行、Vsock、工作盘读写、资源清理及恢复。测试脚本会核验制品摘要，开发机的 PATH 中目前没有全局 Firecracker 或 Jailer。锁定版 Playwright 的三种浏览器均在 Native Guest 内实际启动，报告分别列出二进制版本及截图 SHA-256。[生产 Jailer 的并行任务](reports/native-agent-git.md)和[独立 Rocky 10.3 的 systemd 启停](reports/native-systemd.md)另有实测。浏览器运行仅限受控环境，[PE-036 页面跳转约束](reports/native-test-run.md#0060-跳转约束未通过)未通过。 [Native 报告](reports/native-runtime.md) · [浏览器制品报告](reports/native-playwright.md)

E2B Embed v0.32.0 已部署到 `kvm2` 的独立 Ubuntu 24.04.5 来宾，内核 `6.8.0-147-generic`，实际通过来宾内 KVM 创建验证。官方冒烟、固定 build A/B、SDK 暂停恢复及 RunIsle REST/MCP 与 envd 0.10.0 的真实连接通过。Safari/macOS 与 Windows 实机验收依赖获授权的 WebDriver 端点。 [E2B 实机报告](reports/e2b-runtime.md) · [上游要求](https://github.com/e2b-dev/runtime/blob/08b89af151af03fd58f215de5f776412a35684e8/embed/compose/README.md#requirements)

## 单机验收追加环境

2026-12-13 至 14 日，本机 Docker 的控制面专项使用普通部署用户、单个本地 ext4 文件系统和独立命名卷。预检对状态、对象、数据库和 Docker 路径逐一登记节点实际可见的磁盘与文件系统。复核使用持久标识、原目录及 PostgreSQL 集群身份，内核设备号只描述本次启动。容量不足用提高测试水位模拟，错误路径用另外的 tmpfs 和受控临时状态复现。限定在测试主机可见的块设备，不能据此推断云盘底层有多少物理副本。详见[单机验收](reports/single-disk.md)和[受限恢复](docs/ISOLATED_RESTORE.md)。

同机 Embed 采用独立 Ubuntu 测试来宾、Docker 29.10.2、overlayfs 与 containerd。构建端和目标端可能分别返回镜像配置摘要和 OCI manifest 摘要。离线装载先验证来源清单、受信归档、平台和每一层，再核对运行中的 API、worker 与数据库镜像。运行日志、镜像归档和实例凭据独立保管，源码包不包含这些主机数据。[部署步骤](docs/SINGLE_NODE_EMBED.md) · [实机恢复与清理](reports/e2b-single-node.md)
