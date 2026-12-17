# Rocky 10.3 跨节点恢复验收

2026-12-11，从南京大学镜像站下载 Rocky Linux 10.3 GenericCloud Base `20261112.0`，`.qcow2` 文件为 568,000,512 字节。按 Rocky Linux 10 签名指纹 `FC226859C0860BF0DDB95B085B106C736FEDFC85` 核对官方校验文件签名。开发机和 `kvm2` 校验同一镜像 SHA-256 `68eae06d402c8b19e7dca06e85bdc43a3476089afa3ee20d93d0d43cf9871e9e`。 [官方签名密钥](https://rockylinux.org/resources/gpg-key-info) · [发行目录](https://downloads.rockylinux.org/pub/rocky/10.3/images/x86_64/)

| 验收 | 实际结果 |
| --- | --- |
| 独立来宾 | `kvm2` 运行 QEMU 10.1.0，2 vCPU、4 GiB RAM 和 25 GiB qcow2 覆盖盘，实际 XFS 根卷 24 GiB。非 root 账号的 SSH 密钥和随机密码登录均通过。SSH 转发只监听宿主回环。来宾 KVM ioctl 返回 API 12。 |
| Docker 启动 | 镜像初始内核缺 `xt_addrtype`，首次 Docker 网络初始化失败。使用官方 RPM 安装依赖并重启到 `6.12.0-264.24.1.el10_3.x86_64` 后，Docker 29.10.2 和 Compose 5.8.1 正常。SELinux 保持 Enforcing。 [Docker 的 Rocky 安装说明](https://docs.docker.com/engine/install/rockylinux/) |
| 备份传输 | 开发机运行 PostgreSQL 17.12，已应用 24 项迁移，最高为 `0026_native_test_routes.sql`。通过真实 REST 创建项目、工作区与 generation 1 检查点。备份点为 `2026-12-11T14:31:34.766352Z`。经 SSH 在目标核对 `backup.json`、`database.dump` 和 `objects.tar`。 |
| 独立恢复 | 在 Rocky 从相同固定源码独立构建 API、worker 和 Web，运行 `bash scripts/control-plane.sh restore recovered-state backup 8080`。恢复后原 API Key、项目与聚合版本、检查点、迁移账本和 MCP 2025-11-25 握手均通过。另一租户查询项目及工作区返回 404。备份后新增项目不可见，目标可正常新建项目。 |
| 字节校验 | 两节点读回相同的 `fixture.txt`。manifest SHA-256 `bc016be115f6b6cdadb15be40d3b4f49789fd155a3788698dfdf2a716dd0c11d`，tar SHA-256 `78ac110e1097b992f33defbf0bcdeb73eea5ebacd3a4318afee968b7c6582dc8`。程序退出 `0`。 |
| 关闭 | 停止测试 Compose 后来宾正常 poweroff，QEMU 退出 `0`，监听关闭。只读父盘摘要复核通过，独立覆盖盘保留。 |

该次恢复点由手工备份确定。运行时故障切换、跨节点共享盘 fencing 和持续复制是另外的验收条件。 [复验步骤](../docs/DEPLOYMENT.md#离线备份与恢复演练)
