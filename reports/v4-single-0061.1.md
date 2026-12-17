# V4 单节点单盘 0061.1 验收

本次交付沿用 0061 数据库版本，未加入后续 0062、0063、0064 候选。单机的控制面、真实 Native Host、专用 PostgreSQL、对象、模板和工作盘位于同一块本地系统盘。完整 V4 的 44 条状态见[验收清单](../checklists/v4/implementation-status.csv)。以下记录按 2026 年 12 月 14 日北京时间分阶段列出，旧版失败不会被后续通过覆盖。

## 构建及单机环境

- 07:44:57 至 07:45:20，部署、Guest、Host 三包 9 项定向测试通过，覆盖旧预览和测试端口拒绝、Guest 内存预算、Exec 和 PTY 互斥以及关机回执。前端类型检查和生产构建通过，Vite 报告已有的动态导入未拆包和体积提醒。Go 1.26.8，Linux amd64，不启用测试构建标签。
- 专用 Rocky Linux 10.3 x86_64 虚拟机，2 vCPU、4 GiB 内存、25 GiB 系统盘，SELinux Enforcing。根分区 `/dev/vda4`。PostgreSQL 17.12 使用独立系统用户和 RootDirectory，API 及单独 Worker 使用相同程序，API 仅监听 `127.0.0.1:8080`，数据库仅监听 `127.0.0.1:5432` 和私有套接字。SSH 管理隧道的本地端口 18898 限于受信工作站。Guest 无入站通道。
- Firecracker 1.16.2 经 Jailer 降权运行，实测 VMM 非 root、独立挂载命名空间、`no_new_privs=1`，cgroup 记录 CPU 限额 `100000 100000`。Guest 的根盘与临时工作盘来自独立空白模板，不携带真实项目。08:16 真实 Guest 回显 `Linux 6.1.155+ x86_64`、UID 1000、`/workspace`。对应进程 `comm=firecracker`，运行映像 inode 与 Jailer 内二进制一致，进程和内核字节与受信制品一致。运行时工作盘 FD 为独立副本，与系统盘位于同一设备。
- 旧的 [0061 UI2 报告](v4-single-0061.md)有独立 PostgreSQL 上的 0061 迁移、旧授权拒绝和双协议权限矩阵。本版正式安装在新库执行迁移，未回滚旧试用机或还原生产库。V4 已停用入站端口、Guest 预览、旧测试通道和普通用户原始模板登记。

## 安装与维护的实测过程

| 阶段 | 结果与范围 |
| --- | --- |
| 预检与首轮安装 | 初版拒绝 Rocky 的 mke2fs 四个系统名称。修订版仅允许单链接或已核同一 inode 的精确四个系统名。单机校验 9 项通过。随后发现 systemd-analyze 在外层根目录寻找 PostgreSQL 可执行文件，导致安装在业务迁移前停止。 |
| v3b 新装 | 07:53:22 新机安装退出 0。检查真实 PG 进程可执行文件与根目录 inode、服务加载状态和附加配置集合，并比对离线与 SQL 系统标识。其余单元单独检查。07:53:34 状态及前端首页逐字节通过。 |
| 首次冷启动 | 07:56:18 服务启动时 Host 校验盘约 7 秒，首轮 API 和 Worker 提前检查套接字失败。07:56:29 系统自动重试后恢复。 |
| 受控维护 | 08:02:00 至 08:02:08，在无活动和预留 Guest 时只替换 API 与 Worker 共用程序和启动身份脚本。四服务首次正常启动，自动重试均为 0，旧工作副本、差异和检查点未变。新脚本最多等待 30 秒，测试夹具替换 UID 并缩短等待时间，延迟出现、错误类型或模式、软硬链接、缺失、数据库和对象权限、目录 inode 漂移等 10 项通过。该轮是服务有序停止后重开，未宣称整机重启或整盘恢复。 |

最终现场代码沿用 v3b 已完成的新装步骤，经上述受控维护加载修订。没有在另一台空机从头重跑最终归档的全部步骤。一次性安装入口不支持直接覆盖升级。若首装中途失败保留现场，隔离处置后用全新的专机重试。

## 计算、文件与证据

1. 旧试用版中 Go 冷编译出现超时与进程被终止。新 Guest 对普通 Exec 和 PTY 使用单作业互斥，按实际可用总内存扣除 25% 或至少 96 MiB 的预留，配置范围 128 至 768 MiB。单个普通作业仍限制 64 个进程，Host、内部维护与调试、浏览器预算没有随之扩大。实测 1 vCPU、1024 MiB Guest，工作目录 `/workspace`，UID 1000，Go 1.25.0，Git 2.43.0。
2. v3b 冷编译通过，但首次多出 6 个 Go 遥测文件，隔离用户级 XDG 目录后仍多出 3 个。已定位到平台自动探测 Go 版本。修订只为 Native 自动探针指定只读系统目录下的 HOME 和 XDG，并禁止 Go 读取用户持久配置和工作区文件。没有放宽忽略规则，用户 `.config` 按正常内容处理。07:58:31 的 4 项定向测试中，原版 Go 1.24.0 与 1.25.0 各产生 3 个额外文件，修订后均为 0，原有文件未变。
3. 08:02:17 至 08:02:27，修订后的真实新工作副本冷编译耗时 10 秒，退出码 0。只修改 `main.go` 后，独立会话以同一工作副本、新计划和新实例恢复，唯一差异的 SHA-256 为 `043fff7a7324c526f86ae2f39a45518d2ae71211bca277a4389126f06af9b40d`。`go.mod` 和 `README.md` 未改，缓存未纳入，基线未改，项目任务数为 0。两次停机均正常，写租约已释放，cgroup 和 Jailer 目录已回收，活跃与预留均回到 0。
4. 08:05 的“Go 开发示例”以空缓存执行 `/bin/sh`、`["run.sh"]`、240 秒单命令超时，真实冷编译用时 12.28 秒，输出 `Hello from RunIsle!`，退出码 0。保存并关机后，工作副本与初始项目版本没有文件差异。这次专用验证实例使用约 10 分钟的期限。单独提供的用户演示实例使用新申请的期限。正式试用示例按显式模板和 1 GiB、约 60 分钟硬期限创建，编译实测 12.73 秒、退出码 0，读取到 `Hello from RunIsle!`。Guest、构建、工作副本均确认，无工具计划时 `tools_ready=false`。前一轮 `sessions/open` 有计划的恢复另行核过四项就绪。此例不代表大型依赖、其他模板或其他资源规格已验证。

## Web、API 和 MCP

08:03:15，REST 同源身份请求返回 200。MCP 默认拒绝带浏览器 Origin 的请求，实际返回 403。同一版官方 Go SDK 分别采用两种协议版本 以原生 Streamable HTTP 连接到工作站回环的 `/mcp`，分别成功执行 `project_list`、`workspace_get`、`sandbox_get`，核实授权可见、`saved_local`、写者释放、STOPPED。

| 协议与运行条件 | 发现和实测 |
| --- | --- |
| 2025-11-25 与 2026-07-28，单机管理员 | 各发现 121 个工具，各完成上列 3 个真实只读业务调用 |
| 当前业务处理器 | 126 个，权限或运行能力可进一步缩减实际发现集合 |
| 冻结的 V4 机器合同 | 152 个，剩余 26 项不以占位方式注册。旧权限矩阵不代表全部正向操作成功 |

UI3 在真实 Chromium 151 用时 25.982 秒，验证项目到工作副本、启动、UID 1000、专用标记写入、停止后检查点代次 1、写者释放、新实例启动并核对标记、再次关机与回收，独立恢复副本保留相同内容。标记通过 REST 写入。此轮的脱敏用例摘要为 `87ea011def7937d253642d38f001832e6fdf129cc9ceb18c7589bf73c146e3a1`。UI3 的源码和离线摘要只作历史对照，不能用于校验后续 UI4 的静态文件。

### UI4 规格选择与恢复

08:06:46 至 08:06:53，在独立目录以同一套锁定前端依赖完成类型检查与构建。08:13:20 至 08:13:22 仅重启 API 以载入新索引，保留旧哈希资源。经过工作站 18898 读取的 25 个静态文件均与新构建逐字节一致。后端及 Host、Guest、PostgreSQL、VMM、内核与模板沿用受验字节。原管理员权限和检查点保留。新装包只收录 UI4 当前文件。

真实浏览器试验分三段完成。第一段因截图定位器错误中止，尚未创建沙箱。修正定位器后，第二段在专用副本验证受控输入、切换模板和计划清空选项，创建接口与页面均显示 1 vCPU、1024 MiB。实际 Guest 显示 1 个处理器、MemTotal 1009080 KiB、UID 1000。刷新测试脚本因局部变量重命名在首次关机前中断。第三段复核原写者、纪元、回执与标记后原地继续，关机检查点代次 1、写租约释放、冷启动新实例和相同标记、再次停止、删除专用沙箱、恢复独立副本与保留原检查点均通过。没有在失败后重复创建 Guest。该结果来自受控的单机浏览器脚本。仓库中新增的通用 `sandbox-resources.spec.ts` 尚无独立运行结果。

08:17 使用 Chromium 151.0.7922.34 对已登录的真实示例作只读核对。桌面 1440 × 1000，窄屏 390 × 844，未发现横向溢出。首页“继续在沙箱中工作”对应 Go 开发示例。11 条沙箱是历史及当前记录总数，节点显示 1 台运行、总容量 2 台。沙箱详情已遮盖内部标识。归档摘要覆盖每个截图。

[桌面总览](assets/v4-0061.1/01-overview.png) · [沙箱详情](assets/v4-0061.1/04-sandbox.png) · [桌面深色](assets/v4-0061.1/06-dark.png) · [手机深色](assets/v4-0061.1/07-phone.png) · [手机浅色](assets/v4-0061.1/08-phone-light.png) · [手机规格选择截图](assets/v4-0061.1/compute.png) · [复现操作](../docs/V4_QUICKSTART.md)

## 制品核验与适用范围

源包的 `DELIVERY_SHA256SUMS` 校验源文件和实际导出的 OpenAPI。安装制品的 `bundle/SHA256SUMS` 逐项锁定部署文件，其内容与离线目录的 manifest 一致。摘要见下表。用户凭据、试验机磁盘及私有试验配置不在交付物内。

| 文件 | SHA-256 |
| --- | --- |
| API 与 Worker，`runisle` | `02f7af26b16d644c5832bafd63610c8cdbb8c41c35ace8115e667f4d9c9fa20b` |
| `runisle-native-host` | `7494dcab295a94659d11b15f04a61c415494b56bebbd798c3f8384b6d2e66dbf` |
| `guest-agent` | `bd19a2e8a9208832c5dc0e317e69f99d9f3a56a8a45984c72fe7f111628727be` |
| `root.ext4` | `6208bcc95e4b6b50912a57e24d24adce06c6005d4d3cb28eaa34eb18ad8f0d70` |
| `work.ext4` | `fda16b0c8f80894fb5a04a41428fb71db224f8ce3a6ef6606f3e8f0de5f0ee85` |
| `deploy/single-node/identity.sh` | `6417a41cfb04fedde4d172c40452c5e91cde047d6abf39366019057763344abc` |
| UI4 首页 | `f780ff7d00fe453dee37d31988e344ee355616fdb8ea5ba3fd850238969dca49` |
| 离线制品清单 | `ec67ecb6aa575fb5a4ba6bf868ea4741c3b2bd7208b6344ec09c14212f7ff520` |
| 离线 tar.gz | `5fbfea918452399769f29c177b6a14e4aa056fd03c0aa986e0ce38e9427dfcd8` |
| OpenAPI，203 个路径、241 个操作 | `14aa28827178ecf6939c70e465d564795e44727684bbb5e9f252459e7c8ffc79` |

只能据此认定上述单节点能力。`saved_local` 不提供异机或异盘容灾。未完成 152 工具全业务正向验收、长任务断线恢复、用户配方与凭据注入、完整模板发布、所有生命周期和故障路径、外部存储与多节点验收。

### 可复现的本地定向检查

在已验证的 Linux amd64 开发机上解压源码，按[安装说明](../docs/V4_SINGLE_NODE.md)准备依赖。`RUNISLE_TEST_GO_ROOTS` 指向含 `go1.24.0/bin/go` 及 `go1.25.0/bin/go` 的可信解压目录。缺少该变量时真实工具对照会跳过。请区分本地测试和上面的实际 KVM 试验。

```bash
sha256sum --quiet -c DELIVERY_SHA256SUMS
python3 -IB scripts/single-node/test_node.py
export CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=off GOWORK=off GOENV=off GOFLAGS=''
go test -mod=readonly -count=1 -p 1 -run '^Test(Retired.*|ExecutionBudget.*|Shutdown.*|NativeShutdown.*|NativeGracefulStop.*)$' ./cmd/runisle ./internal/nativeguest ./internal/runtime
: "${RUNISLE_TEST_GO_ROOTS:?set the absolute path to the verified Go tool directories}"
export RUNISLE_TEST_GO_ROOTS
go test -mod=readonly -count=1 -p 1 -run '^Test(NativeProbeIsolation|NativeGoProbeCleanWorkspace|VerifiedToolCombinations|SameNativeEnvironment)$' ./internal/platform
pnpm --dir frontend build
```
