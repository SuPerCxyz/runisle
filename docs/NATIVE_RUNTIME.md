# Native Firecracker

Native 使用独立的 `runisle-native-host` 进程。控制面通过私有 Unix socket 请求计算操作。Host Agent 通过另两个私有 Unix socket 与 Firecracker API 和 Vsock 通信。Guest Agent 启动时挂载独立的 ext4 工作盘，并可从固定业务 checkpoint 填充文件。Guest 无网络设备，运行中的写入首先落到本次 Sandbox 的工作盘。

## 本机复验

```bash
bash scripts/test-native-kvm.sh
```

测试需要 x86_64 Linux、可用的 Docker 和 KVM、Go、e2fsprogs、curl、静态 BusyBox，以及已拉取的锁定 PostgreSQL 容器镜像。脚本按 `versions.lock.json` 下载和核对 Firecracker、Jailer 及 Guest 内核。运行容器仅传入测试制品和 KVM 设备。缓存目录可通过 `RUNISLE_NATIVE_SMOKE_CACHE` 提供 `firecracker.tgz`、`vmlinux` 和 `kernel.config`，文件依然检查摘要。

在目标节点运行 `RUNISLE_NATIVE_SMOKE_PAUSE=1 bash scripts/test-native-kvm.sh` 验证 resident pause。测试通过 Host Agent 的私有接口调用 Pause/Resume，确认同一个 VMM 仍在运行，Guest 可重连、重新执行命令并读到原文件。

运行 `RUNISLE_NATIVE_SMOKE_SNAPSHOT=1 bash scripts/test-native-kvm.sh` 验证完整快照。测试确认源 VMM 退出后，新 VMM 读回 Guest 的 tmpfs 数据和工作盘文件。缺少工作盘制品时，恢复会拒绝请求。

运行 `RUNISLE_NATIVE_SMOKE_CATALOG=1 bash scripts/test-native-kvm.sh` 验证多镜像目录。脚本构建两个不同的 ext4 产物，启动两套 Host Agent 和临时 PostgreSQL，通过 REST 和 MCP 选择、启动、读取标记及终止各自的 Sandbox。若 Docker 在授权的远端 KVM 节点，可设置 `DOCKER_HOST=ssh://kvm2`，并用 `RUNISLE_NATIVE_SMOKE_KVM_GID` 和 `RUNISLE_NATIVE_TEST_CPU` 指定该节点的 KVM 组和可用 CPU。

运行 `RUNISLE_NATIVE_SMOKE_TOOLCHAINS=1 bash scripts/test-native-kvm.sh` 复验同一 Native 镜像中的 Go 1.24.0 和 1.25.0。在获授权的 KVM 节点执行，Docker 守护进程需可读取脚本创建的只读制品挂载。脚本核对两份官方发行包的 SHA-256，生成只读根镜像，给两个任务各分配一块 256 MiB 工作盘。准备阶段可将两份官方 Linux amd64 归档放入 `RUNISLE_NATIVE_SMOKE_GO_CACHE` 指向的目录。运行容器最多使用 5 GiB 内存，需预先加载版本锁中的 PostgreSQL 镜像。测试让两个 Guest 离线并行执行 `go test`，经 MCP PTY 核对各自的 PATH 与 GOROOT，再保存各自的测试证据。 [Go 下载及校验和](https://go.dev/dl/)

运行 `bash scripts/test-native-playwright.sh git` 复验 Native Git 工作区。脚本使用带 Git 的固定 Linux 根镜像。测试经 Connector 导入含已暂存和未提交内容的来源，在独立 Guest 提交、暂存和删除文件，经 MCP 保存后从新 Session 恢复，核对 branch、HEAD、index、工作树和离线 bundle。

部署此功能时，为 Git 工作区使用带有 Git 和新版可信 Guest Agent 的只读模板，并登记新镜像摘要。Guest Agent 以工作区账号读取固定仓库的 HEAD、暂存区和对象，保存服务按当前写租约提交 checkpoint。每个保存点独立引用已验证的 Git pack，原项目来源保持不变。保存点可由 MCP 按最近 checkpoint 导出 Git bundle，或由 REST 指定 checkpoint 与仓库。bundle 提供已提交历史，暂存区和工作树由 Workspace checkpoint 恢复。

## 专用 Host Agent

修订后的脚本在私有测试根树中以 `0755` 新建 `/bin` 和 `/etc`，Guest 的 UID 1000 可执行权限为 `0555` 的静态 BusyBox。旧版脚本会保留构建目录独占权限，使用旧包时需先用 `test "$(id -u)" = 1000` 核对构建身份。使用 `bash scripts/test-native-jailer.sh --prepare NEW_ASSET_DIR` 构建复验制品。将该目录、脚本和 `versions.lock.json` 复制到获授权的 x86_64 KVM 测试节点，保留 `scripts/` 的相对路径。以 root 执行 `bash scripts/test-native-jailer.sh --isolated-host ASSET_DIR`。脚本核验发行制品，创建一次性 cgroup v2 子组和状态目录，以非 root 服务身份连接 Host Agent。复验覆盖 chroot、独立 UID/GID、cgroup CPU/内存/进程上限、非 root Guest 执行和 Host Agent 重启清理。重启实验向本次启动的 Host Agent 发送一次 SIGKILL，随后从同一持久配置恢复。测试节点的 cgroup 根需已开启 `cpu`、`memory`、`pids` 委派。 [Jailer v1.16.2](https://github.com/firecracker-microvm/firecracker/blob/v1.16.2/docs/jailer.md)

使用锁定的 Firecracker/Jailer v1.16.2，安装前核对发行包和两个二进制的 SHA-256，保留 LICENSE 和 NOTICE。v1.16.2 修复了同进程恢复后 Vsock 失联，并采用与 v1.16.0、v1.16.1 不兼容的快照格式。升级前安排维护窗口，停止旧 VMM 并保留已验证的 Workspace checkpoint。工作盘上的旧临时文件需在停止前另行导出。升级会生成新的 build digest，应为新镜像登记独立的模板 revision。 [Firecracker v1.16.2](https://github.com/firecracker-microvm/firecracker/releases/tag/v1.16.2)

在专用 Host 上预先分配由 root 管理的 cgroup v2 父组 `/sys/fs/cgroup/runisle-native`。父组自身无进程，`cgroup.subtree_control` 含 `cpu`、`memory`、`pids`，授权的宿主管理入口负责启动服务前配置。为 Jailer 分配互不重叠的专用 UID/GID 范围。二进制及其路径各级目录由 root 管理，禁止其他账号写入，且路径中没有软链接。Firecracker 可执行文件名为 `firecracker`。

构建三个程序。

```bash
CGO_ENABLED=0 go build -trimpath -o ./runisle-native-host ./cmd/runisle-native-host
CGO_ENABLED=0 go build -trimpath -o ./runisle-guest ./cmd/runisle-guest
go build -trimpath -o ./runisle ./cmd/runisle
```

通过 `mkfs.ext4 -d` 为可信 Guest 根树制作只读 rootfs。根树包含 `/sbin/runisle-guest`、`/usr/local/share/runisle-build`、`/proc`、`/sys/fs/cgroup`、`/dev`、`/tmp` 与 `/workspace`。另准备空白 ext4 工作盘。每次启动会校验并分别复制两张盘。外部制品登记和用户工作区物化见后续专项。

将下列配置中的路径、服务账号、资源上限与 SHA-256 换成实际值。JSON 键名对应 Host Agent 配置字段。

```json
{
  "Socket": "/run/runisle-native/control.sock",
  "ClientUID": 1200,
  "ClientGID": 1200,
  "Host": {
    "Root": "/var/lib/runisle-native",
    "Firecracker": {"Path": "/opt/runisle/firecracker", "SHA256": "<firecracker-sha256>"},
    "Jailer": {"Path": "/opt/runisle/jailer", "SHA256": "<jailer-sha256>"},
    "Kernel": {"Path": "/opt/runisle/vmlinux", "SHA256": "<kernel-sha256>"},
    "RootFS": {"Path": "/opt/runisle/root.ext4", "SHA256": "<rootfs-sha256>"},
    "Scratch": {"Path": "/opt/runisle/work.ext4", "SHA256": "<workfs-sha256>"},
    "MarkerSHA256": "<runisle-build-marker-sha256>",
    "ParentCgroup": "runisle-native",
    "FirstUID": 110000,
    "FirstGID": 110000,
    "MaxVMs": 1,
    "MaxCPUCount": 1,
    "MaxMemoryMB": 192,
    "ResidentPause": false,
    "GracefulStop": false,
    "FullSnapshot": false
  }
}
```

将 Host Agent 安装为 `/usr/local/bin/runisle-native-host`，将配置保存为 root 所有、权限 `0600` 的 `/etc/runisle/native-host.json`。将 [systemd unit](../deploy/runisle-native-host.service) 安装到 `/etc/systemd/system/`。确认专用父 cgroup 已配置、资产摘要与实际文件匹配后，在获授权的节点执行 `systemctl daemon-reload` 和 `systemctl start runisle-native-host.service`。服务创建私有状态目录和 `/run/runisle-native`，控制 socket 权限为 `0660`，并按对端 UID 鉴权。Host Agent 启动时用私有持久登记核验并清理上次仍活跃的所属 cgroup。

部署包含关闭协议的可信 Guest Agent 和匹配的只读 rootfs 后，可在 Host 配置中启用 `GracefulStop`。原生 x86_64 来宾完成进程清理和 Workspace 同步后，向 i8042 发送重置以使 Firecracker 退出。Host Agent 仅在确认退出和资源清理后记录正常关机结果。 [Firecracker v1.16.2 FAQ](https://github.com/firecracker-microvm/firecracker/blob/v1.16.2/FAQ.md#how-can-i-gracefully-reboot-the-guest-how-can-i-gracefully-poweroff-the-guest)

按[专用节点安装与恢复步骤](NATIVE_SYSTEMD.md)复核来宾二进制摘要、cgroup 和服务身份。启用 systemd 单元前，须确保宿主每次启动都能恢复父 cgroup。宿主无法保证启动顺序时，使用手动启动流程。

### 控制面接入与重启

同机 Native 使用[直接运行的控制面二进制](CONTROL_PLANE_USAGE.md)，以 Host Agent 配置中的客户端 UID 和 GID 访问私有 socket。Compose 控制面默认未挂载该 socket。单盘部署的 `RUNISLE_DISK_NATIVE_CONFIG` 只检查存储和资产，不能为容器创建 Native 连接。不要为复用现有数据库而开放 Docker、Host RPC 或 PostgreSQL 的公网端口。若选用单盘 Compose 和同机 Embed，请使用[受控连接步骤](SINGLE_NODE_EMBED.md)。

先恢复原盘，核对受信制品、Host 私有根和 `host.id`，确认 cgroup 父组已就绪、无冲突的 UID/GID 或旧写者，再启动 Host Agent。确认私有 socket 的持有者、客户端身份和权限。准备好同机可访问的 PostgreSQL、服务用户独占的 0600 数据库连接文件和受保护的对象目录。现有状态须使用原库和原对象根，不能把旧目录换成新建空目录。新租户按[控制面说明](CONTROL_PLANE_USAGE.md)初始化一次。

以下变量由受信服务配置提供。将 `GUEST_SHA256` 设为当前只读镜像中实际的 `/sbin/runisle-guest` 二进制的 64 位小写 SHA-256。登记目录和验证环境需要该值。域内保留独立实例 ID 和不可变的模板修订。

~~~bash
export RUNISLE_DATABASE_URL_FILE="$DATABASE_URL_FILE"
export RUNISLE_OBJECT_DIR="$OBJECT_DIR"
export RUNISLE_NATIVE_SOCKET=/run/runisle-native/control.sock
export RUNISLE_NATIVE_TENANT="$TENANT_ID"
export RUNISLE_NATIVE_INSTANCE="$RUNTIME_INSTANCE_ID"
export RUNISLE_NATIVE_TEMPLATE_REVISION="$TEMPLATE_REVISION_ID"
export RUNISLE_NATIVE_GUEST_AGENT_SHA256="$GUEST_SHA256"
export RUNISLE_WEB_ROOT="$CONSOLE_DIST"
export RUNISLE_LISTEN=127.0.0.1:8080
./runisle serve
~~~

单个 `serve` 默认运行 API 和 worker，不再另开一个 worker。若已经分开部署，API 设置 `RUNISLE_EXTERNAL_WORKER=1`，另一个进程以同一账号、数据库、对象目录和实例参数运行 `./runisle worker`。重新打开用户入口前，在「节点」页探测、核对构建与容量，再用授权模板实测 Guest 就绪。关闭时先停止接收新任务、排空 Host、保存和回收 Guest，再停 API 与 worker，确认无写入者后分别备份数据库、对象、Host 配置和独立工作盘。最后停止 Host 服务。不要让两个控制面共管同一 Host。独立运行的部署需要独立备份流程，Compose 脚本只操作其管理的部署。

多镜像改用 `RUNISLE_NATIVE_CATALOG_FILE`，指定进程用户独占的 `0600` JSON 文件。每个条目使用独立 Host Agent socket、运行时 ID 和模板 revision。各 Host Agent 使用独立状态根、cgroup 和 Jailer UID/GID 范围。API 与 worker 加载同一目录。

```json
[
  {
    "socket": "/run/runisle-native/linux-base.sock",
    "tenant_id": "my-tenant",
    "runtime_instance_id": "native-linux-base",
    "template_revision_id": "linux-base-v1",
    "guest_agent_sha256": "<guest-agent-sha256>"
  },
  {
    "socket": "/run/runisle-native/linux-browser.sock",
    "tenant_id": "my-tenant",
    "runtime_instance_id": "native-linux-browser",
    "template_revision_id": "linux-browser-v1",
    "guest_agent_sha256": "<guest-agent-sha256>",
    "playwright_policy_id": "test-native-loopback"
  }
]
```

配置 E2B 后可同时加载 Native 目录。直接创建且未指定模板时，按配置顺序选择同租户的默认实例，E2B 在先。环境解析使用符合 Profile、项目和运行时授权的验证证据，等价候选显示 `needs_selection`；选定的计划固定实例、模板、制品和证据版本。通过 `GET /api/v1/runtime-providers` 或 `runtime_provider_list` 查询授权实例。跨 Guest 矩阵保留各组件计划，私有网络未验证时保持阻塞。 [环境解析](CONTROL_PLANE_USAGE.md)

REST 的 Sandbox 创建、执行和终止沿用既有入口。临时文件通过 `GET /api/v1/sandboxes/{id}/files?path=...` 和 `PUT /api/v1/sandboxes/{id}/files` 访问，也可使用 `sandbox_read_file` 和 `sandbox_write_file`。写入时 `expected_sha256: null` 表示创建，已有文件要给出更新前的摘要。文件按 Base64 读取，工作盘随 Sandbox 的计算清理回收。

从含 Git 来源的业务 checkpoint 启动 Native Guest 时，控制面按 checkpoint 的固定项目版本恢复各挂载目录的私有 HEAD、Git index 和对象 pack，同时应用 checkpoint 的工作树文件。控制面和 Guest Agent 均需使用带 Git 物化的构建，Guest 内执行 Git 命令需模板提供 Git。通用文件读取和 checkpoint 归档继续屏蔽 `.git`。在 Guest 内更新的分支、commit 和 index 存放在该 Sandbox 的独立工作盘上。

通过实机复验后，可在专用 Host 分别启用 `ResidentPause` 和 `FullSnapshot`。完整快照适用于同主机、未附加业务 Workspace 的 Sandbox，受原硬期限约束。仅配置出站网络（默认公网、白名单或断网，以及已建立的网卡/网关）的独立 Native 沙箱也支持 `vm_full` 快照、休眠/恢复和取消休眠；受管 HOME 文件、变量仍阻止这些操作。恢复时按当前项目和账户出站策略及新租约重新下发到新网关，不固化快照中的旧策略或旧租约，管理网、宿主、元数据、保留地址及未获准私网边界保持；旧无网络快照继续兼容。克隆工作盘和另挂持久存储仍要求先清除包括出站网络在内的全部受管设置。REST 提供 `POST /api/v1/sandboxes/{id}/hibernate`、`POST /api/v1/sandboxes/{id}/unhibernate`、`GET /api/v1/sandboxes/{id}/snapshots`、`POST /api/v1/sandboxes/{id}/snapshot` 和 `POST /api/v1/sandboxes/{id}/restore`。MCP 提供对应的休眠、唤醒、快照列表、创建和恢复工具。写操作需要幂等键，REST 可用 `If-Match` 检查版本。显式覆盖式恢复要求租户管理员。响应中的 operation ID 表示已入队，轮询操作达到 `succeeded` 后，可通过 readiness 检查恢复后 Guest 和实例身份。

实机报告记录了固定 checkpoint 导入、Guest 读取、归档导出、完整快照恢复，以及专用 Host 上的 Jailer 启动和 Host Agent 崩溃回收。Guest PTY 已用真实 Firecracker、PostgreSQL 和 REST/MCP 验收。跨主机快照及跨主机克隆继续跟踪。 [Guest PTY 验收](../reports/native-pty.md) [Native 实机测试](../reports/native-runtime.md) · [Guest checkpoint 发布](../reports/guest-workspace-checkpoint.md)

### 到期与故障后的工作盘

从平台启动附带 Workspace 的新 Sandbox 时，Host Agent 将租户、项目、工作区、原 incarnation 和写租约代次写入私有所有权记录。达到硬期限、VMM 异常退出或 Host Agent 恢复时，Agent 确认计算资源停止，在同一私有状态根内把该工作盘移到 `recovery/<asset_id>.ext4`。恢复资产目录权限为 `0700`，盘权限为 `0600`。`hard_expiry.native_recovery` 提供与原附件对应的资产标识。受权运维人员可将盘的核验副本移入隔离恢复环境，使用只读工具检查其中的文件。跨节点保留依赖站点配置的独立备份。 [硬期限回收](LIFECYCLE.md#硬期限回收记录)

生产 Jailer 复验需在获授权的 KVM 节点准备 `debugfs`。测试会在自己的临时 cgroup 与 Guest 中写入标记并刷盘，随后分别验证 Host Agent 重启和本地硬期限后的磁盘字节。 [复验命令](#专用-host-agent)

提供 Delve 或 debugpy 的可信镜像可以在启动探测后开放 Guest 调试。 [调试制品、Host 设置和使用方式](GUEST_DEBUG.md)

## 节点注册、调度和回联

迁移 `0036_native_hosts.sql` 记录租户、Runtime 实例、Host 身份、模板修订、构建、调度版本及最近一次可信探测。升级时在维护窗口内停止旧版写入端，先按备份流程保护现有数据。Host Agent 与控制面需同时换用支持请求归属校验的版本。沿用受信任的 `RUNISLE_NATIVE_SOCKET` 配置或 `RUNISLE_NATIVE_CATALOG_FILE` 目录。单个 Host Agent 只登记一个租户、实例和固定构建。初次登记需要可达的私有 socket，普通 HTTP 客户端不能指定 socket 或管理端地址。已有登记在临时断连时可从数据库恢复绑定。替换身份或构建需使用独立实例和模板修订。

管理员进入 **Native Host** 查看节点，点击实例 ID 查看 KVM、内核、Firecracker、Jailer、Guest 能力和容量。**探测节点** 重新查询 Host Agent。服务从 Host 的 KVM API、cgroup 委派检查、操作系统与实例表采集状态。版本来自启动时通过固定摘要和版本校验的二进制。Worker 每 5 秒探测，单次探测超时 2 秒。失联或超过 20 秒没有有效心跳，健康状态变为未知。断联期间保留上次读数和时间，禁止新分配，已派发的在用沙箱显示 `UNKNOWN`。回联后按原身份、构建和创建标记逐个核对，观察到实际停止才释放资源。回联不会授权其他节点接管旧工作盘。

**编辑调度** 支持接收分配、排空中和维护中。排空阻止新建和从休眠重新占用槽位，既有预留可继续启动。维护还会拦截未派发的创建。已运行的 Guest 应通过原节点走保存、停止和回收流程。进入维护前先排空，核对平台预留、实测 Guest 和未决操作。调度切换本身不终止 Guest。维护后先探测，核对健康和容量，再切换回接收分配。

创建时由数据库锁定节点并核对调度版本、新鲜度、每台 Guest 的 CPU 与内存上限、空闲槽位、物理内存、可用内存和磁盘。每台 Guest 内存预算另加 192 MiB 的 VMM 开销。磁盘预算包括内核、根盘和工作盘，尚未体现在探测中的预留也计入预算。指标反映该 Host 上启动 VM 的资源，不代表外部项目存储的容量或持久性。固定计划和显式模板始终校验其原实例。内部未指定模板和计划的创建只允许在完全相同构建、marker、制品和策略的已配置副本中按实例 ID 依次尝试。公开 HTTP 和 MCP 创建必须在模板、计划、环境请求中明确选一个。

释放单槽位节点上的最后一个 Guest 后，平台预留可能已归零，节点的最近一次心跳仍报告一个活跃实例。调度按两者中的较大值判断槽位，可能暂时返回 `NATIVE_CAPACITY_UNAVAILABLE`。等待一次新心跳再提交即可。管理员也可以点 **探测节点**，核实“接收分配”、最近心跳、预留数和实测 Guest 数。若新心跳仍显示占用，检查未决操作、内存与磁盘。不要忽略容量检查或切换到不同构建。提交结果未知时，先用原幂等键核对请求是否已受理。

新建沙箱时，在模板修订中选择“自动匹配已验证环境”，或输入原始固定计划 ID。自动匹配使用当前授权的环境上下文、项目修订或工作区代次、依赖指纹和版本化配置。平台先核对每一项镜像的实际 Guest 探针、策略及允许的运行实例，再决定节点。只有 Host 实际构建、marker、内核、根盘、Guest Agent、Firecracker、平台、策略，以及探测到的路径、工具版本和默认激活状态一致时，才可以在副本间分配新计划。数据库按实例 ID 顺序获取 Host 锁，若历史明确指向仍健康的同一副本则优先使用它。不同构建都满足要求且历史不能消除歧义时，返回 `NEEDS_SELECTION`，由用户显式选择。查看详情页中的环境计划、运行提供方、模板修订和运行时限来核对最终结果。

排空或失联期间，显式固定的模板、配置修订中的固定模板、`plan_id` 和 `locked_plan` 不会自动改指另一节点。无有效心跳时会显示 `NATIVE_HOST_UNKNOWN`，排空及维护时显示 `NATIVE_HOST_UNSCHEDULABLE`。确认旧操作未成功后，可发起新的自动选择。若原沙箱的工作区仍在使用，先等待回联和核验；紧急恢复需从已确认的检查点新建独立工作区。恢复操作只复制已保存的内容。具体请求见[部署指南](DEPLOYMENT.md#自动选择与固定环境)，实测见[双节点恢复](../reports/native-two-hosts.md)。

管理员使用 `GET /api/v1/hosts` 分页、`GET /api/v1/hosts/{id}` 查看、`POST /api/v1/hosts/{id}/probe` 提交空对象探测，或 `PATCH /api/v1/hosts/{id}/scheduling` 提交 `{"scheduling":"draining"}`。可选值为 `active`、`draining`、`maintenance`。两种写入都带唯一的 `Idempotency-Key`。调度更新另传用引号包围的 `If-Match` 版本。出现 `STALE_VERSION` 先刷新并重新核对调度意图。未知状态和容量不足返回可重试错误，排空、维护及资源不兼容返回冲突。 [验证范围](../reports/native-hosts.md)

## 冷启动独立工作盘副本

使用带有 `DiskFork` 能力的 Host Agent，启用 `FullSnapshot`。从运行中的独立沙箱创建完整快照，使其保持暂停，或让该沙箱进入休眠。工作副本、业务会话和 TestRun 管理的沙箱不提供该操作。需要复制这些项目数据时，从已核验的业务检查点创建独立工作副本。

1. 在沙箱详情的「虚拟机快照」中选择「克隆工作盘」，填写新沙箱名称并确认「冷启动新沙箱」。页面打开子实例，通过最近操作确认 Guest 就绪。父实例和原快照保留。
2. REST 调用 `POST /api/v1/sandboxes/{id}/fork`，请求头使用新的 `Idempotency-Key`，建议在 `If-Match` 传入带引号的父沙箱版本号。JSON 请求体可用 `{}` 选择当前冻结快照，或传入 `snapshot_id` 和 `name`。可用快照 ID 来自父沙箱的 `GET /api/v1/sandboxes/{id}/readiness` 中的 `fork_snapshot_id`。响应头 `RunIsle-Fork-Mode` 为 `cold-disk`。
3. MCP 调用 `sandbox_fork`，传入 `sandbox_id`、`idempotency_key`，可选 `snapshot_id`、`name`、`expected_version`。成功响应的 `warnings` 会提示冷启动语义。REST 和 MCP 的 `resource_id` 指向新沙箱，`operation_id` 指向独立创建操作。遇到超时使用同一身份、凭据、请求内容和幂等键重新取回收据。

仅复制冻结工作盘。子实例从同一主机及同一构建冷启动，获得新的控制面 ID、Guest 身份和工作盘。不会继承内存、执行回执、PTY、网络预览或调试会话。保留原项目权限，核验可用算力和磁盘，期限上限取原始硬期限、定时删除期限、剩余运行预算及快照期限的最早值。复制后的父子实例可独立写入、释放。之后停止并重新启动独立沙箱仍遵守普通冷启动的数据策略。

挂起源尚未保存快照、快照已恢复、源版本变化、主机离线或处于排空状态时，请重新读取状态。请勿把状态未知的创建请求当作未执行。运行实例在创建期间失联时，服务仅查找该子实例的唯一创建键，不会改为启动空白工作盘。参考[实测范围与限制](../reports/sandbox-fork.md)。

### E2B 独立工作区恢复

当前锁定的 E2B 部署没有通过安全克隆检查。控制台显示恢复提示，REST 克隆返回 `UNSUPPORTED_CAPABILITY`，只有 E2B 的租户不会发现 MCP 的 `sandbox_fork`。在“项目与工作副本”中保存已绑定工作副本的业务检查点，核对 `workspace_get` 和检查点详情中的版本及持久化等级。用 `workspace_prepare` 的 `fork_checkpoint` 模式创建新的私有工作副本，再在“新建沙箱”中指定新工作副本 ID 和已验证模板。新实例只恢复已保存的工作区内容，无运行进程、临时目录或内存。未挂载工作副本的 E2B 沙箱必须先保存需要的数据。业务检查点恢复与整机克隆是两个不同的操作。
