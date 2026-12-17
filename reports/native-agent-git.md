# 单机双任务 Git 隔离验收

对应 GIT-025、PE-028。验收入口限定一台已授权的 Linux amd64 测试宿主。两项 AgentTask 通过同一个会话，从同一项目、同一修订和同一镜像启动。测试只在临时目录新建本地 Git 仓库，无远端。每台来宾使用独立的 Jailer 用户、cgroup、挂载命名空间和工作盘。执行期不调整生产来宾的进程、内存、网络或设备限额。

## 复验条件

1. 在源码根目录离线准备构建环境。使用仓库锁定的 Go 版本与已备好的模块缓存，提供 Linux amd64 的 `mkfs.ext4`、`readelf`、`tar`、`sha256sum` 和 Python 3。
2. 指定与 `versions.lock.json` 匹配的 `firecracker.tgz`、`vmlinux`、`kernel.config` 的目录。另备已授权的静态 BusyBox、Go 官方 `go1.24.0.linux-amd64.tar.gz` 与 `go1.25.0.linux-amd64.tar.gz`，以及用于来宾的 `usr/bin/git` 和 `lib/x86_64-linux-gnu/{ld-linux-x86-64.so.2,libc.so.6,libpcre2-8.so.0,libz.so.1}`。脚本内固定以上文件摘要。缺件、版本或摘要不符会停止，脚本不下载这些资产。
3. 测试宿主需要 root、KVM、TUN、cgroup v2 的 cpu、memory 和 pids 控制器、`setpriv`、`/usr/bin/git`、本地 Docker 和 Python 3。生产单盘预检脚本还要用 `tomllib` 与 `hashlib.file_digest`。本验收可指定已校验的独立 CPython 3.11 或以上的绝对路径 `RUNISLE_AGENT_DISK_PYTHON` 供该脚本单独使用。解释器与路径由 root 控制，不能无约束地允许他人写入。部署宿主版本要求仍按 [部署手册](../docs/DEPLOYMENT.md) 执行。预先备好 `versions.lock.json` 的 PostgreSQL 镜像，脚本禁止拉取。请确保 `/opt`、本机 Docker 新建的 PostgreSQL 匿名卷和工作数据处于同一设备，磁盘至少留有 8 GiB 可用空间。测试会临时分配两个各 1 vCPU、256 MiB 的生产 Firecracker 来宾，工作盘各 128 MiB。
4. 环境变量中的路径均应是绝对路径。测试客户端由脚本降权后启动，密码自动生成，仅用于本轮回环数据库。禁止开启命令回显、导出控制面密钥或复用业务数据库。

在构建机执行下列命令。`cache` 和 `git_root` 按照上面的文件清单准备。目标目录必须尚不存在。

```bash
umask 077
export RUNISLE_NATIVE_SMOKE_CACHE="$cache/release"
export RUNISLE_NATIVE_SMOKE_BUSYBOX="$cache/busybox"
export RUNISLE_NATIVE_SMOKE_GO_CACHE="$cache/official"
export RUNISLE_NATIVE_SMOKE_GIT_ROOT="$git_root"
assets="$(mktemp -d)/assets"
GOPROXY=off bash scripts/test-native-agent-git.sh --prepare "$assets"
sha256sum "$assets/SHA256SUMS" scripts/test-native-agent-git.sh
```

把本轮 `assets` 目录通过已授权的受控通道送到测试节点上新建的 root 私有目录，权限为 0700。独立保存构建机输出的两个摘要。以下命令在测试节点上以 root 执行。`manifest_sha` 和 `script_sha` 取构建机核实的摘要，`assets` 指测试节点的该目录。

```bash
cd -- "$assets"
printf '%s  test-native-agent-git.sh\n' "$script_sha" | sha256sum -c
RUNISLE_AGENT_HOST_CONFIRM=isolated-kvm \
RUNISLE_AGENT_MANIFEST_SHA256="$manifest_sha" \
bash test-native-agent-git.sh --isolated-host "$assets"
```

脚本会释放本轮分配的控制面、Host、工作盘、cgroup、临时容器和匿名卷。传入的素材保留给操作者复验。若清理失败，应检查保留的本轮 cgroup 与实例归属后再处理。

## 判据与边界

- 在业务测试前后分别运行 `single_disk.py preflight`。比对本机 Docker、已初始化的 Host 身份、原生根目录、五项资产、物理盘与挂载情况。使用独立错误配置副本验证错误 Kernel 摘要会被拒绝。任何一项预检失败都终止本轮。这是新装前预检，没有登记或改变已有部署。
- 使用真实 Connector 导入新建仓库，探测前禁止调度，完整探测两个 Go 程序后以 MCP 创建独立任务与沙箱。核对每个任务的计划、实际工具路径、镜像摘要、四项就绪、禁网状态、工作区写租约与绑定，异租户读取返回 404。
- 宿主从 VMM 活动文件描述符验证两块 ext4 文件位于同一设备且 inode、属主、Jailer 根、PID 和挂载命名空间彼此独立。两个只读根盘都必须匹配固定镜像摘要。
- 两个进程在同一控制面交替观测为运行中。分别测量 `go version`、`go env GOROOT`、`PATH`、`GOTOOLCHAIN`、UID 和 Git HEAD。拒绝直接选用对方的可执行文件。两个来宾都变更同名文件、分支、暂存区和工作树，交叉验证内容未被改写。前后核对全局配置与工具摘要。
- 逐个保存并销毁。核对差异、已保存字节摘要、分支与检查点、租约释放、运行回执、任务成功状态和审计。销毁第一台后第二台仍持有有效租约。最终主机活跃和预留来宾数均应为零。
- 该验收运行真实生产 Host、Guest 和 Jailer，使用同一宿主的临时控制面和回环 REST/MCP。测试程序和脚本由源码包提供，均不参与生产 Docker 镜像构建。额外的编译型测试证据见 [Native 双 Go 工具链](native-toolchains.md)。检查点使用 `host_local`，未验证外部存储或跨节点容灾。

## 2026-12-14 实测

北京时间 00:41:39 到 00:42:58，专属测试宿主上 `TestNativeAgentGitKVM` 通过，测试程序用时 35.84 秒。首轮宿主观察程序误认 cgroup 只有一个成员，未完成验收。按现有 Jailer 检查方式定位唯一名为 `firecracker` 的成员后，对其 UID、GID、根目录和实际工作盘文件描述符重新验证，整轮重跑通过。

| 实测项 | 结果 |
| --- | --- |
| 本地盘 | PostgreSQL、对象目录与 Host 设备号均为 2049，两个活动 ext4 文件 inode 分别为 2097152821 和 2126513981 |
| 同一只读 RootFS 的 SHA-256 | `6479586d0baba4b1dad5eb1f2fbd8263001fe4b0e97426121040beab2d7b4244` |
| Go 1.24.0 | `/usr/local/go/bin/go`，工作区 `ws_ycmfhpm3rz56h6nxk6epevuhac`，分支 `agent-go1.24.0`，工作树 `same.txt` 保存摘要 `2aeaa3fb7c698b440b49eb686008016363107dc9bb715e0d300c137233ac9c1e` |
| Go 1.25.0 | `/usr/bin/go`，工作区 `ws_4ghxvwzencx4ovibozwyj7eae7`，分支 `agent-go1.25.0`，工作树 `same.txt` 保存摘要 `6f025509f955182eab797b03bf4e1afbd5ca079da06ea8ea071bc4414997a000` |
| 并发与终态 | 控制面分别观察 A、B、A 为运行中。来宾时钟显示 9 秒交集，仅作辅助。两个任务与运行记录均为 `succeeded`，保存点、差异和审计归属相符 |
| 回收 | 来宾、预留、写租约均归零。专属容器和匿名卷、运行目录、cgroup 与传输目录均清除，宿主运行中容器数恢复至先前的 3 个 |

宿主系统为 Rocky Linux 9.8，自带 Python 3.9.25。本次仅在私有目录使用独立 CPython 3.11.15 执行单盘预检及其负测，解释器与标准库在使用前按摘要复核，结束后随本轮临时目录清理。两次检查均证明同一块物理盘并拒绝了错误内核摘要。此项针对 Native 已有入口，未替代单机 Compose 部署验收。
