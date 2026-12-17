# Native 双节点隔离、回联和恢复

2026-12-12 在 `kvm2` 进行了三次隔离运行。第 3 次通过。控制面、Worker、PostgreSQL 和项目对象只运行一套，恢复点为 `host_local`。节点 A 是宿主上的专用 Jailer 实例，节点 B 是同一物理宿主上的独立 Rocky 10.3 GenericCloud 来宾。B 启用了嵌套 KVM，API 12，SELinux Enforcing。两个节点独立维护自己的 Jailer 根、UID、cgroup 和 Guest 可写盘。B 的私有 Unix 套接字由受主机密钥校验的回环 SSH 隧道连接。没有共享可写盘或开放管理端口。

两端运行 0049 验收版本，每个 Host 限 1 个 Guest、1 个 vCPU 和 192 MiB Guest 内存。两份模板修订 `native-same-a` 和 `native-same-b` 的构建相同。两次 `POST /hosts/{id}/probe` 取得 online 及相同的 `build_ref`。

```text
sha256:cd2617c1bb6a71e8dff22d15843e30abda0b0ec046347bad713df97ae16e5432
```

## 操作与回执

1. 在租户内创建项目和工作区，明确指定 A 的模板，写入文件 `marker`。通过 `/workspaces/{id}/checkpoints` 请求本地保存，重放相同幂等键取得同一操作。存储复核接口 `/workspaces/{id}/storage?checkpoint_id=…` 返回 `verified`。
2. A 的在用槽为 1。按版本将调度切到 `draining`，对显式 A 的创建返回 409 和 `NATIVE_HOST_UNSCHEDULABLE`。在测试专用目录中临时隔离控制套接字，保持原虚拟机运行。再次探测得到 `unknown`，占用仍为 1，沙箱为 `UNKNOWN`，工作区不可就绪。
3. 请求在 B 直接重挂 A 的原工作区，返回 409 和 `WORKSPACE_BUSY`。异租户读取原工作区或 Host 均为 404。以原工作区当前版本和已确认检查点调用 `/workspaces/{id}/restore`，得到独立工作区。明确指定 B 的模板启动，文件摘要等于 A 保存时的摘要。用旧摘要作为写入前置条件，在 B 改写文件并保存。
4. 复查 A 的最新检查点不变。恢复测试套接字，探测 A 后再次收到 `RUNNING` 和工作区就绪。读取 A 的实际内容确认原字节仍在，B 的修改独立存在。
5. 删除两个 Guest，恢复 A 调度，两个节点预留均归零。再次从同一原始检查点建立第 3 个工作区，在 A 新建 Guest 后核对原字节。这一步在原 Guest 删除后完成，不依赖它的工作盘。删除新 Guest 后两端 cgroup、临时运行根和测试数据库已回收。

| 场景 | Guest | 工作区 | 恢复来源或保存点 |
|---|---|---|---|
| A 原盘 | `sandbox_ep3emptkt2ajnqm5lf7w6cidxu` | `ws_dhwmhonnsbyc5vm66bt2evmyfq` | 保存 `cp_ykachcanwqaq454n5fezupd5vr` |
| B 新盘 | `sandbox_o5njt7nupsw7lr252x7h2izavf` | `ws_3eo6jus33wyav6zai7fwhcldnc` | 从 A 保存点恢复，再保存 `cp_e4duocnrodcci77c6ft3jbcozy` |
| A 重建盘 | `sandbox_caybe6el5iibyjezc45bbly4d6` | `ws_i2ftqle66zolmrnmbu2rpaevc2` | 从 `cp_ykachcanwqaq454n5fezupd5vr` 恢复 |

| 内容 | SHA-256 |
|---|---|
| A 已复核清单 | `6135705570ae3056e2bfc655a0f97a954192a600258a10bb8685b8a2bf52cdff` |
| B 已复核清单 | `b4a905b0218c573d1a68261d9e33ad70ee29830bd8af4bc79baf3d3ed12bbc77` |
| A 原值、B 还原值和 A 重建值 | `2bc4f849a36eebc8459bd8e4f408fd55b75b991277520d6b6bdc5c327f3e561c` |
| B 修改值 | `f071e04c23404f21ee8f384944df4a3d8b2de3d9a13ff8272e27c63216c35be2` |

## 故障复盘和边界

首轮测试目录内的运行目录清单权限不符合服务身份，修正为测试服务私有文件后可正常读取。第二次创建省略了模板、计划和环境请求，按公开合同返回 400 和 `INVALID_ARGUMENT`。第三次按固定模板通过。该轮没有通过省略必填字段来触发自动调度。并发争用及调度规则另见[节点验证](native-hosts.md)。

本次证明同一控制面可从已确认的本地保存点向另一运行节点交付独立副本。节点失联期间原 Guest 仍可能写旧盘，因此禁止重新挂载原盘。实测未覆盖两台物理服务器、控制面磁盘损坏、跨节点强制撤销写盘权限或多个控制面共用外部存储。

临时 Rocky 使用独立 25 GiB 覆盖盘、一次性 SSH 密钥和独立随机密码，已验证两种登录方式。测试后正常关机，QEMU 退出码为 0，并确认临时 PID、监听、密钥、种子镜像和本次专用磁盘目录均已移除。原有虚拟机和源镜像未改写。

## 0053 公开入口自动选择与锁定计划

2026-12-12，第二组 KVM 试验重新建立独立的 Rocky 覆盖盘和 Jailer 目录，核验一次性密码与 SSH 登录。控制面启动前检查模板文件、API 和 Host Agent 摘要。最终通过，退出码为 0。此次选择基于公开 `POST /api/v1/sandboxes` 的 `environment_request`。两端模板构建摘要同上，分别通过独立的真实 Guest 执行 `POST /api/v1/sandboxes/{id}/image-probe`，再删除探测沙箱并确认没有剩余预留。

| 实测输入 | 结果 |
|---|---|
| 项目开发环境、`mode=auto`、1 vCPU、192 MiB、累计运行 120 秒 | 自动选择 A，检查读取到的运行预算。先保留固定项目计划，再使用自动选择以独立工作区启动 A。 |
| A 排空，指定 A 模板、固定 `plan_id`、`mode=locked_plan` | 三次均返回 409 和 `NATIVE_HOST_UNSCHEDULABLE`。新自动请求选择 B，其后删除这个沙箱并复核槽位归零。 |
| 隔离 A 的控制通道，原 Guest 仍然活跃 | 状态 `UNKNOWN`、原槽保留、就绪为假。新键要求 A 原计划时返回 503 和 `NATIVE_HOST_UNKNOWN`。以第一笔自动请求的幂等键和原输入重放，只取回原操作。 |
| B 请求复用 A 工作区、异租户尝试读取 | 原工作区受写入保护，返回 `WORKSPACE_BUSY`，异租户读取为 404。以第一个检查点新建独立工作区，自动选择 B，核验原文件后再按上一摘要改写并保存。 |
| A 回联并恢复接收分配 | 原 A 文件仍为初值。清理两个 Guest 后以旧计划 `env-plan_rary27m3cx23s4au3khecni33c` 再次启动，原节点和计划 ID 未变。清理后从第一个检查点在 A 重建第三份盘，确认原字节。 |

下表中的设备号和 inode 来自运行时隔离根下唯一的 `work.ext4`。每台 Host 的文件系统编号独立，仅在对应节点内比较。本次没有对正在写入的块设备执行离线文件系统检查。

| 节点与工作盘 | 设备号 | inode | 字节数 | 沙箱 | 工作区 |
|---|---|---|---|---|---|
| A 原盘 | 2049 | 3082814420 | 33554432 | `sandbox_dzo6qgat3qpexbkxhb67euxi3a` | `ws_xt6fsyokkczw5nb3o4jvumqdaz` |
| B 从保存点恢复 | 64516 | 41943238 | 33554432 | `sandbox_fwmv4w4vkzzbc4j34sllsklcbf` | `ws_eq5xqov7cmm6ooq7vrv642uyhu` |
| A 从保存点重建 | 2049 | 16777384 | 33554432 | `sandbox_astnsv24pse666bfxvqmmgaip4` | `ws_di5y2obd4l76dlkuop6eufweb5` |

| 锁定及保存凭据 | SHA-256 |
|---|---|
| A 计划 `env-plan_pzwwq3q6ttikgnwmhejld4istj` | `775d7ed19683d96fb72ace8203146586565f182b8d51a42f6e5fb67957c939f8` |
| B 计划 `env-plan_j6qtfi3n6fyncku3s2r2evl4qg` | `3da978b34a9e1b391acad2d8dd7a12d8847d7353e9f5dc2de2f8496b21c8b718` |
| A 原始检查点 `cp_cha3rywespqfsxh57vce5lzrui` | `6135705570ae3056e2bfc655a0f97a954192a600258a10bb8685b8a2bf52cdff` |
| B 后续检查点 `cp_xv7vzmxtlabgja3tnysqzsedej` | `b4a905b0218c573d1a68261d9e33ad70ee29830bd8af4bc79baf3d3ed12bbc77` |
| 本轮控制面程序 | `0f72770e1c6335626a8133076305ef8375c976e273ec9ea6558988a209fe5b68` |
| 本轮 Host Agent | `6c47c08945f3862a786230d45a575ac87fc705d49bd221e21fadc88ee74a25e7` |

文件初值为 `Confirmed on A` 后接换行，B 的修改值为 `Independent B edits` 后接换行，摘要分别与第一组一致。核实三个工作区均未复用旧 ID，旧节点上原沙箱删除后第三个 Guest 仍可读取相同的确认字节。两台 Host 的槽位和 cgroup 均已回收。关闭 Rocky 时 SSH 因远端关闭退出 255，另行核对 QEMU 正常退出 0、PID 和监听消失后才清理本次私有种子、临时凭据、磁盘和运行目录。

### 复验入口

授权的两节点实机需要满足[Native 部署步骤](../docs/NATIVE_RUNTIME.md)，两个 Host 分别使用独占本地根、受保护的私有套接字、唯一的运行实例和模板修订。在同一租户登记后，按上表顺序使用[固定与自动请求示例](../docs/DEPLOYMENT.md#自动选择与固定环境)。仅在专用实验环境隔离测试代理的控制通道，保持源 Guest 运行并保留恢复通道。不要在生产节点注入故障。最终复核两端预留、实际 Guest、测试身份、工作盘及控制连接都已回收。

协议回归使用真实 PostgreSQL、隔离的两节点协议夹具、正式 REST、MCP 和控制台。运行前准备可回收的独立 PostgreSQL 数据库，安全设置 `RUNISLE_TEST_DATABASE_URL`，浏览器模式需要现有的前端锁定依赖与 Chromium。

```bash
pnpm --dir frontend typecheck
pnpm --dir frontend build
RUNISLE_TEST_PLACEMENT_UI=1 go test -race -count=1 -p 1 -v ./internal/httpapi \
  -run '^TestPostgres(SandboxEnvironmentPlacement|NativeHostsPlacement|NativeCatalogRouting|EnvironmentHistoryRanksVerifiedBuilds)$'
```

首轮夹具与旧用例复用模拟管理者身份，触发唯一约束。第二轮夹具未开启 MCP，初始化收到 404。为每个 Host 生成独立身份并装配 MCP 测试服务后，串行回归通过。390 像素 Chromium 验证被排空的固定计划明确拒绝、表单保留、自动选择另一节点、计划与预算展示、实际资源释放。加入数据库时钟核对后，自动分配与控制台用例通过，用时 10.16 秒，环境历史用例通过，用时 8.17 秒。构建有入口体积和环境页面重复导入告警。

### 固定计划等待行锁

0053 集成版增加空目录项目未发布修订的明确拒绝、Profile 修订锁定，以及固定 `plan_id` 在等待 Host 预留行锁期间探测过期的回归。测试用独立数据库连接观察到实际行锁争用，再使原探测证据到期并释放行锁。服务器在同一事务内复查探测 ID、数据库当前时间、Build、标记、镜像版本与宿主归属。首次请求和原键重放均返回 HTTP 409 `PLAN_STALE`，操作、沙箱、环境历史、计划及幂等记录数量不变，宿主预留 0。

首次加锁测试误在持锁事务内轮询 PostgreSQL 统计快照，看不到新等待者，导致超时。改用独立观察连接后，上述四个定向用例全部通过。环境历史耗时 7.94 秒，Host 争用与回联耗时 8.94 秒，手选镜像路由耗时 6.91 秒，自动与锁定请求含 390 像素控制台耗时 10.53 秒。两节点实机先于这次时钟复核，行锁故障仅注入隔离 PostgreSQL 与 Host 协议夹具。
