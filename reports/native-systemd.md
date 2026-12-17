# Rocky 10.3 上的 Native Host Agent 服务验收

2026 年 12 月 14 日，北京时间 01:07:32 至 01:10:03。使用 0060 第二版候选源码，在授权的 KVM 节点上为本次测试单独启动 Rocky Linux 10.3。只在这台临时虚拟机中安装、启动和卸载随包提供的 systemd 单元。原宿主的服务、cgroup 设置和系统配置保持不变。

## 受测版本与资产

| 项目 | SHA-256 |
| --- | --- |
| 受测源码 ZIP | `ee14a64bc3269c1fbcf7bdb38865d028e00bd7f05109e0e68afcb8412e8b00c2` |
| Rocky GenericCloud 10.3 基盘 | `68eae06d402c8b19e7dca06e85bdc43a3476089afa3ee20d93d0d43cf9871e9e` |
| `deploy/runisle-native-host.service` | `6342f7b1b51f95fe1c68c459a77ddd89ccfe0efe94bd1e84091c36abd072ef61` |
| `versions.lock.json` | `52323de565ac83652906c73b5726dd1b2430cfb021d85908382120a0344ad31c` |
| `scripts/test-native-jailer.sh` | `c8fee35b7d62c1d43a56bcfdf5df776034c7dce867ea8b3676d6da9da0887a80` |
| Host Agent 二进制 | `240f057605188da0bb927c1d7bf01751d306bc8ec5aacf5f551ff205468445f2` |
| 从根镜像提取的 Guest Agent | `ed211971f1764e5536375b6c596995a17936e07338e355ed21baf2bb776c1c68` |
| 测试根镜像 | `e3739221f69c85e63bf820401a9c94f55aaf1ee7b34042b38ec08f9dafb92500` |
| 根镜像内的构建标记 | `bf7b094a3f9310ea41147e57aeb3ecea6d26957e82b2685d043f86ca5bd4ffef` |

候选 ZIP 摘要用于追溯本次试验，后续含说明或测试变更的包须核对实际构建输入和单元。新建 ext4 镜像的文件系统元数据可能不同，使用各次实际产物的清单校验。

## 方法与实际结果

1. 在独立目录核验 ZIP 和 `DELIVERY_SHA256SUMS`，对照版本锁和原始服务单元。构建机采用本地已锁定缓存、`GOPROXY=off` 与 `GOTOOLCHAIN=local`，执行 `bash scripts/test-native-jailer.sh --prepare "$bundle/assets"`。01:07:36 至 01:07:40 离线构建与清单复核完成。用[安装手册](../docs/NATIVE_SYSTEMD.md)中的只读 `debugfs` 步骤提取 Guest Agent，比较内外构建标记文件。
2. 外部试验控制器首次以 root 解压控制脚本时恢复了构建账号的属主。01:07:49 启动前权限检查正确拒绝。确认没有子盘、运行状态和 QEMU，逐项核对本次传输的清单、目录和文件身份后回收未启动的临时目录。另建 root 私有空目录，以 `tar --no-same-owner -xzf -` 接收同一归档，核对属主、模式和所有摘要。该修正只作用于传输环节，受测源码、服务单元与制品均未改变。
3. 01:08:35 从只读基盘的独立副本创建 25 GiB 新子层，配置 2 个 vCPU、4 GiB 内存，禁止外部转发，仅在回环地址开放一个临时 SSH 入口。验证固定主机公钥、密钥登录及独立强随机口令登录，口令验证后即移除临时凭据文件。01:09:01 确认实验实例 ID、Rocky Linux 10.3、内核 `6.12.0-264.16.1.el10_3.x86_64`、SELinux Enforcing、嵌套 KVM API 12 和三项 cgroup v2 控制器可用。
4. 01:09:09 至 01:09:22，在来宾中按安装手册所列路径、权限和清单新建专用 cgroup，设置独占且未用的 Jailer 用户与组编号。使用 `systemd-analyze verify`、`systemctl daemon-reload` 和 `systemctl enable --now runisle-native-host.service` 后，确认单元处于激活和启用状态，控制 socket 属主为 root、组为授权客户端所在组、权限 `0660`，状态目录 `0700`、身份文件 `0600`。试验器第二次逐项验证相同安装输入，未覆盖文件，主进程 PID 和配置、单元、二进制及 `host.id` 摘要保持不变。
5. 在没有活动 Guest 时执行 `systemctl restart runisle-native-host.service`。PID 已更换，既有 Host 身份及描述摘要保持不变。未获授权的本机 UID 请求私有 socket 返回 HTTP 403。专用客户端 UID 1442 用 Host RPC 核对能力并发起创建、探测、执行、终止和回收查询。Firecracker 与 Jailer 均为 v1.16.2，容量为 1，实际活跃 Guest 为 `0 → 1 → 0`。Guest Agent 就绪、镜像标记匹配，执行 `/bin/busybox id -u` 得到 `1000`，终止后实查状态 `stopped`。SELinux 保持 Enforcing，服务无意外重启。
6. 核验服务文件、配置及程序归属后执行 `systemctl disable --now runisle-native-host.service`，检查不再活动和 socket 消失，专用父组 `populated 0`，卸下该单元并重新加载 systemd。复查 `LoadState=not-found`、专属 cgroup 目录消失、Firecracker 和 Jailer 均无进程，`host.id` 仍在。`lsblk` 确认来宾只识别一块磁盘，根、身份文件、Firecracker、根镜像及工作盘五处的 `st_dev` 均为 64516。
7. 01:09:53 发出受控关机，01:09:55 QEMU 句柄退出 0。再次核对用户基盘和独立副本的完整摘要相等且与表中记录一致，检查无运行进程、PID 文件、挂载与回环转发监听。仅针对本轮实例和经核实的控制清单回收临时子盘、基盘副本、实例目录与临时认证数据。01:10:03 复查目录及监听均不存在。

## 适用边界

- 证据覆盖 Host Agent 的 systemd 安装、无活跃 Guest 的服务重启、独立 Guest 执行和服务卸载。未实测整机重启、跨版本数据回退、既有生产服务升级或旧 Guest 在场的无损迁移。开机后仍须由宿主先恢复盘和专用 cgroup。
- 本次使用私有 Unix socket 发起真实 Guest 操作。控制面分进程见[电源与快照](native-power-jailer.md)。本次没有在此 Rocky 子层部署数据库、前端、E2B 或整个控制面。
- 首轮测试镜像的 `/bin` 和 `/etc` 权限为 `0700`，属主 UID 1000，与构建用户和 Guest 执行用户一致。使用旧版脚本时，构建账号应为 UID 1000。

## 最小测试镜像的目录权限复验

2026 年 12 月 14 日 01:22:02 至 01:23:10，单独验证脚本修订。先核对上表候选 ZIP 和原始文件清单。准备测试镜像时，仅替换 `scripts/test-native-jailer.sh`，其余输入逐项保持一致。脚本继续使用 `umask 077` 和私有临时根，仅在这棵树中新建 `bin`、`etc` 两个权限为 `0755` 的目录，不改已有镜像、Host、用户目录或服务权限。

| 复验资产 | SHA-256 |
| --- | --- |
| `scripts/test-native-jailer.sh` | `f5acc3231bebe9f67d2056ff1fa3c3d4530a83a290f93c5bd86f61570fac9e34` |
| 新建测试根镜像 | `37685196495f15d670afa9e294c949dd52db8cf8d29834b91054e579aefd9d07` |
| 新建测试工作盘 | `24a87b422fb1b92f955ec48181830d69247d8f5c6b433070a9024c3f1655c9c4` |
| 镜像中的静态 BusyBox | `df12634c17fcdca839ae5dc47d7627b7558511f7645de7c99ccf097a0f28ed5b` |

1. 用同一构建账号 UID 1000 运行 [Host 制品准备命令](../docs/NATIVE_SYSTEMD.md#在受信构建机准备制品)。Host Agent、Guest Agent 与标记摘要和首轮一致。以 `debugfs -R 'stat /bin' assets/root.ext4` 等命令检查 `/`、`/bin`、`/etc`，三处均为 `0755`。`/bin/busybox` 的权限为 `0555`。
2. 在私有空目录内新建 `uid-check`，以 `debugfs -R 'rdump /bin uid-check' assets/root.ext4` 只读提取。核实仅有 `bin` 和 `bin/busybox`，校验权限、类型及文件摘要。把这份副本随试验器送入另一台临时 Rocky 10.3 虚拟机，用 `tar --no-same-owner` 解包。实查副本目录归 root 且权限为 `0755`，BusyBox 归 root、权限为 `0555`、链接数为 1，文件摘要相同。进入 `uid-check`，使用已验证的临时账号 UID 1442 和该账号主组，清除附加组、禁止新增权限，执行 `./bin/busybox id -u` 返回 `1442`。该步骤验证不同属主下的目录访问和执行权限。没有换用第二个构建账号，也未验证账户名解析。
3. 01:22:44 至 01:22:55，使用原始新建 ext4 在上述临时节点重做服务安装、重启和真实 Firecracker 执行，独立于提取副本。SELinux 保持 Enforcing，两次安装成功，服务重启后身份一致，未授权 UID 被拒绝并返回 403。Guest 就绪且标记匹配，`/bin/busybox id -u` 返回 `1000`，活跃 Guest 计数为 `0 → 1 → 0`。
4. 卸载单元后复核 Firecracker、Jailer、私有 socket、专属 cgroup 和已安装的服务单元均已退出或移除，Host 身份文件仍在。来宾只识别一块磁盘，五处 `st_dev` 都是 64516。01:23:00 请求关机，01:23:03 QEMU 退出 0，01:23:10 确认原始 Rocky 基盘 SHA-256 与上表一致，实例目录、临时认证数据、PID 和转发监听均已回收。
