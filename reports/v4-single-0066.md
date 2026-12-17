# 0066 单机 Firecracker 制镜验收

[用户操作与 MCP 参数](../docs/V4_VM_IMAGES.md) · [已有站点迁移和恢复](../docs/V4_SINGLE_NODE.md#升级到-0066) · [OpenSpec 需求](../openspec/changes/upgrade-runisle-v4/specs/images-and-injection/spec.md) · [验收清单第 6 节](../openspec/changes/upgrade-runisle-v4/tasks.md#6-单盘-firecracker-镜像)

## 候选版本与隔离边界

- 0065.1 源码基线 SHA-256 为 `4a3c2cd39c65d771c7ae888bf5c2fa1003b9fc63b57942888487609bd9eb3df7`。原版交付目录保持不动。
- 0066 R4 控制面程序 SHA-256 为 `bc19376aa0c55186ee0df035579d0118796bd99e7a2f0ec3ba8a2dc4dfddb7fa`。同一程序通过 `runisle openapi` 导出 14 条制镜路径、15 个方法，OpenAPI 文件 SHA-256 为 `e3243042285268f1c8600c20a0c8fa8cfbbca7511e5b6024dafe4103ca162f72`。
- MCP 目录 SHA-256 为 `003367c58270143216e68d951bfab18bbb52cbafae16fe633c74c56e2dd18440`，合同 153 项。新增 `vm_image_recommend`，授权与真实可运行条件决定工具可见性和返回结果。管理端上传、安装脚本和离线包未向 MCP 开放。
- 交付不含上传区、用户镜像、数据库、原始日志、调试脚本、运行中虚拟机、站点配置或测试授权。隔离环境的制镜验收不代表任意第三方根盘都能使用。

## PostgreSQL 和 API

2026-12-14 使用独立临时 PostgreSQL 17.12，运行项目锁定的数据库镜像、服务端、HTTP 及 MCP。仅 Native 制镜与执行由受控测试替身提供，该组没有使用真实 KVM。

1. 在 0065.1 副本上运行 `TestPostgresImageBuildVerificationAndRelease` 与 `TestPostgresNativeCatalogRouting`，建立 2 条沙箱实测和 1 条原制镜实测。运行候选 `runisle migrate` 两次。原三条记录的租户、修订、沙箱、操作、构建关联、平台、工具、明细和时间按 ID 排序后的数据库聚合 MD5 均为 `355ca523a688ab80b216772244a08bcb`。该值只用于本次行对照，记录 ID 重新生成时会变化。升级后仍可写入三类证据。整组结束时沙箱、旧制镜、新制镜探针分别为 9、1、4。
2. HTTP 定向回归退出 0，共 9 个顶层用例，51.998 秒。包括项目历史、原镜像构建、MCP 角色与传输、Host 调度和重连、镜像路由、上下电及授权撤销、项目环境放置和新增制镜流程。MCP 以两个协议版本、HTTP 与 stdio、管理员与查看者交叉运行 8 个子项。无外部运行时的矩阵中管理员可见 81 项，查看者 43 项。
3. 其中 `TestPostgresVMImageLifecycle` 耗时 15.63 秒。覆盖跨租户不可见、查看者写入拒绝、重复创建、乱序分块、错误摘要、重发幂等、暂存清理、发布、私有派生、禁止链式派生、并列、容量不足和工具缺失。真实 MCP 工具生成计划，调用沙箱创建并确认派发修订。已停用的修订在带计划和直接指定模板两条启动路径均拒绝，重新验证、发布后原沙箱可按相同身份启动，旧计划仍不能创建新沙箱。另验证另存新版本、回退版本和取消上传后回收。仅对临时租户刚生成的探针模拟到期，验证按旧计划新建、带计划及无计划启动均被拒绝，定向推荐不再发放计划。模拟初始化失败，验证管理端仅见 `IMAGE_SCRIPT_FAILED` 且取消后私有暂存消失、预留归零。
4. 新建独立数据库，以 `-race` 复验容量临界值、未落盘实例预算、原矩阵预算、MCP 注册、OpenAPI 路由和制镜生命周期，均通过。制镜生命周期在该轮耗时 22.36 秒。容量用例覆盖新盘 5 GiB、待落盘的其他修订 16 MiB、已落盘不重复计费和上传空间严格下界。MCP 注册检查区分了 153 个契约项和 127 个已注册项，不保证所有运行环境均显示这些工具。早期测试发现原两类实测来源的数据库检查约束与新增来源冲突，0066 改为三类严格互斥并保留旧外键。另修复了仅有待分配数量时的容量下限，并在上述批次重验。未运行全量端到端测试。

复验时使用隔离数据和受信的本地工具链。以下过滤条件对应上述新版本的定向回归，需先由项目测试夹具提供临时数据库地址和同版 `RUNISLE_TEST_BINARY`。不要指向业务库。

```bash
go test -p 1 -count=1 -v -run '^TestPostgres(VMImageLifecycle|MCPContractMatrix|SandboxEnvironmentPlacement|NativeCatalogRouting|NativeHostsPlacement|SandboxPower|SandboxPowerRevocation|EnvironmentHistoryRanksVerifiedBuilds|ImageBuildRESTMCP)$' ./internal/httpapi

# 第二轮使用另一套全新临时数据库
go test -race -timeout=75s -p 1 -count=1 -v -run '^Test(NativeCapacityIncludesUnobservedCopies|NativeFactoryDiskBudget|VMUploadDiskBudget|MatrixPeakResourcesAndBudget|RegisteredToolCoverage|OpenAPIRegisteredRoutes|PostgresVMImageLifecycle)$' ./internal/platform ./internal/mcpapi ./internal/httpapi
```

## 构建对照

控制面与 Host 使用 Linux amd64、Go 1.26.8，使用全新私有输出目录。保留 0065.1 离线制品中的 `firecracker`、`jailer`、`guest-agent`、`root.ext4`、`work.ext4`、`marker`、`vmlinux`、`pg-root.tar.gz` 和 `versions.lock.json`。旧版工作站代理仍与原服务和证书绑定。

```bash
set -euo pipefail
umask 077
export CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOENV=off GOWORK=off GOFLAGS='' GOTOOLCHAIN=local GOPROXY=off
out=$(mktemp -d)
go build -mod=readonly -buildvcs=false -trimpath -o "$out/runisle" ./cmd/runisle
go build -mod=readonly -buildvcs=false -trimpath -o "$out/runisle-native-host" ./cmd/runisle-native-host
go build -mod=readonly -buildvcs=false -trimpath -o "$out/image-init" ./cmd/runisle-image-init
"$out/runisle" openapi > "$out/openapi.json"
sha256sum "$out"/*
```

## 独立 KVM 升级预演

- 独立 Rocky 站点保留 0065.1 基础资产。首轮升级到候选后，未执行准入即走回退，升级约 20.768 秒，回退约 10.739 秒，核对原根、身份与授权保持。该轮使用早期候选，仅作为回退路径证据。
- R2 控制面（`6156de866296a9820aceb51c6ca7fa9b9834827c14b54411d59617d74bd43fb5`）、Host 及新版制镜助手与 0065.1 其余资产合并为 29 件，清单摘要 `5a41d499f5516c65f60b8e7fac6d1ae942c8a69a1a69bff2368c18e91384a5d7`。升级约 18.754 秒，准入约 8.960 秒。站点核验了 17 件 Web 资源、TLS、匿名访问限制及受权用户、Host、制镜列表接口。该轮的时长和摘要仅适用于此候选。
- 同 Host 的定向隔离试验另覆盖两槽已满时拒绝第三个 Guest，在用修订拒绝释放、关机后回到空闲、重验身份不变，以及固定修订快照恢复。使用小型专用测试根盘，未对第三方镜像或大盘做兼容性保证。

## R3 隔离验证与问题定位

独立站点使用 0065.1 的 9 件基础资产、R3 控制面（`fd5342afd883ff2e2715302b3a235ffa7031a8af1c0d76472821aa244a71a452`）、Native Host、制镜助手和 17 件 Web 静态文件。按相对路径排序，逐文件计算 SHA-256 后写入清单。独立重算的清单摘要与隔离站封装及切换记录一致。

| 对象 | SHA-256 |
| --- | --- |
| 29 件资产的 `bundle/SHA256SUMS` | `21351de2251963c80f51f6b5f337374af60d1e5574c1be613ce0cf9d923d3fd9` |
| `runisle-native-host` | `c52b52ea88bf558c077e21a8d69a95fe6a4f1ad7b19ac4e433ce846f70a63b43` |
| `image-init` | `d20ff34e7f66791059263bc4ac0cd0a24c6645a5fcc1ea20334542e23d9c187d` |
| `web/index.html` | `244d89fcb074aae3c1fed4c467c37a989824e848915c1bd44472d7564c7c4df2` |
| `0066_vm_images.sql` | `c33b123e5c42f685775b7f225052a615ba4367cee862b171b2810e66bc93692b` |

- 在独立 PostgreSQL 17.12 上恢复隔离站 0065.1 冷备副本并用 R3 执行迁移，账号认证、密钥、成员、项目和工作副本摘要保持一致。临时实例停止，临时副本已回收，原冷备摘要及隔离站主数据库进程未变。
- 原隔离站保留已迁移的 0066 数据及 Host，更新 API、Worker 和管理台，重启前后均为 2 条发布、1 条撤销、1 条取消。核对 TLS、全部 17 件静态文件和匿名访问拒绝，受权身份、Host 和镜像列表查询成功，Host 连接正常。两次检查分开进行，未以切换控制面代替旧库迁移验收。

- 使用 MCP 2026-07-28 在隔离站发现 122 个可用工具。R2 和 R3 浏览器装入样本时直接复制了 root 私有的离线输入，普通用户读取被拒绝。独立修订将公开测试副本设为 0644 后，MCP 推荐、创建及重启后均读取到相同的 9 字节，销毁后撤销。此案例没有放宽输入目录或其他文件权限。
- R3 发布后的第一个推荐只看到两个候选，重发原幂等请求结果保持不变，新请求才出现第三项。独立 API 与 Worker 各用一个服务实例、关闭 API 轮询后，原实现可稳定复现遗漏。R4 在同一事务内按需取已提交的修订回执、核对 Host 和不可变身份。重复上述无轮询回归，通过即时推荐、首请求新版本、回退、撤销及旧计划拒绝。

## R4 独立 KVM 与真实浏览器

R4 单机清单 `c827c217193151daba446128d35dd72533543867db6d615ce3c605ec81a9d7f3` 经独立逐项比对，共 29 件。相对 R3 仅更换 `runisle`，API 与 Worker 运行同一程序。Host、制镜助手、17 件 Web 资源和 9 件基础资产保持。原隔离站 PostgreSQL 和 Host 保留，复核静态文件、TLS 与 API。切换时 KVM 空闲，7 个历史成品已撤销、2 条取消记录无成品，暂存和待清理均为零。

### Web 操作

使用 Chromium 151.0.7922.34、[定向浏览器脚本](../frontend/tests/vm-images-https.cjs) 和隔离 HTTPS 入口。受验脚本 SHA-256 为 `4d1623e358f93cdc269be3723bfe6d2b3b8fcb83b5ca5eeb664f4b62e0864f5f`。查看者与成员的浏览器权限专项沿用 R3 的隔离结果，R4 另以数据库、API、MCP 验证角色边界，未重复浏览器角色专项。核对登录、新建空项目、非法盘失败与重试、取消、分块、暂停、错误文件拒绝和续传，接着导入 48 MiB 测试根盘并发布。该盘使用[操作手册中的 BusyBox 来源与目录布局](../docs/V4_VM_IMAGES.md#从零制作最小示例盘)，不含授权资料，平台补装 Guest Agent。独立复核时，将 `CACHE` 设为 `/usr/bin`，从手册原样提取 Bash 示例，在私有临时目录运行成功。静态 BusyBox 摘要与项目锁定值一致，生成 50,331,648 字节的 0600 整盘和 9 字节样本，`dumpe2fs` 检出 extents、4096 字节块，`e2fsck -fn` 五阶段检查成功。本地复核生成的盘没有再次上传，实机冷启动证据来自隔离站原始测试盘。

- 以发布的基础盘制镜，离线文件副本在初始化时设为 0644。修改用途，核对移动端、暗色与英语。17 个不同分块请求通过脚本核对。发布至首个匹配请求间隔 937 毫秒，先得到并列并手选，再按用途与偏好自动选择，得分 6 比 0。
- 按计划创建真实沙箱，核对运行状态与固定修订，删除后确认操作成功。完成禁用、重新验证、再发布、派生同系列 v2、回退 v1、撤销 v2 和退出。截图只来自这次专用测试，灰色区域为隐私遮罩。名称中的随机字符仅为测试样本标记。

[导入基础盘](assets/v4-0066/vm-import.png) · [移动端暗色属性](assets/v4-0066/vm-attributes-dark-mobile.png) · [候选与理由](assets/v4-0066/vm-match.png) · [回退与实测工具](assets/v4-0066/vm-rollback.png)

### 发布后首请求与 MCP

2026-12-14，北京时间，独立回环服务，Streamable HTTP MCP 2026-07-28。先校验隔离站首页和 OpenAPI 摘要，核对管理员的工具列表和测试资源归属。该环境可见 122 项工具。仅在内存中比较固定样本，不留存真实授权、请求体或原始执行输出。

1. 13:19:19 启动首轮，`vm_image_recommend` 从两项中自动选中浏览器已回退的自定义 v1。`sandbox_create` 按返回的计划启动实际 Firecracker 实例，`operation_get` 核对成功，检查项目、修订、Guest Agent 与构建就绪。用 `sandbox_exec` 和 `sandbox_exec_get` 核对 9 字节公开测试文件。`sandbox_reboot` 后再次核对身份、就绪和内容，最后 `sandbox_destroy` 成功。
2. 在同项目用同一授权基础盘另派一个独立 0644 样本。预先建立 MCP 会话，在 13:19:52.231404290 收到发布响应。下一条请求直接调用推荐，客户端计时从收到响应至开始调用不足 1 微秒，无等待、无重试，至取得结果共 36.532 毫秒。三项候选中首位 6 分，次位 2 分，首位绑定刚刚发布的修订。按返回计划创建、读取、重启、再次读取、销毁均成功。
3. 撤销测试专用新修订、浏览器自定义 v1 和本轮基础盘，保留已有撤销记录。新推荐候选为零，沿用旧计划创建收到 `PLAN_STALE`，13:20:07.057291262 结束。

**范围与限制。** 本轮覆盖单节点、单盘以及本次直接影响的定向链路。未重新验证整套 V4、全量端到端、全新机器安装、多主机或任意第三方镜像。已验证成品即使未发布或已撤销，也长期占用磁盘与 32 GiB 租户额度。当前没有受支持的物理删除成品入口。撤销测试镜像保留其历史记录与成品。

隔离站结束前，运维只读核对 11 条已撤销修订与 11 份回执，计入 553,648,128 字节。成品盘归 root，权限 0400，Host 目录为 0700。3 条已取消记录均没有回执，预留为零。服务账号上传根为 0700。待清理项、暂存输入文件、隐藏构建目录、未结操作、运行沙箱、来宾 cgroup 和工作副本写租约均为零。该计数包含前几轮留存的测试版本。

## 0066 R4 正式单机升级

- 2026-12-14 北京时间 13:23:08.712 至 13:24:44.922，维护入口关闭至恢复共 96.210 秒。预检、切换及准入的离线清单摘要均为 `c827c217193151daba446128d35dd72533543867db6d615ce3c605ec81a9d7f3`。原单盘、数据根、Host 身份、回环 SSH 隧道和 TLS 证书保留。冷备清单 1,867 项，备份目录约 6.57 GB，与业务同盘。已写入准入标志，禁止自动覆盖回退。
- 数据迁移至 `0066_vm_images.sql`，迁移记录共 52 项。准入前核对原账号认证、密钥、成员、项目、工作副本及对象。恢复后两入口均核对 17 件静态文件。工作站 HTTPS 两个访问地址就绪检查均为 204。Host 1/1 在线，2 个项目、8 个工作副本，无活跃计算、预留及工作副本写租约，制镜记录为空。
- 站点操作者使用原管理密钥做了一次只读浏览器复核，查看实际总览、菜单、虚拟机镜像空列表、导入与匹配入口。未在正式站改密码或创建制镜资源。未留存浏览器日志、截图、身份材料或业务内容。真实制镜、发布、撤销、按计划开机和样本读取均在前述隔离站完成。
- 13:25:06 可用 14,243,115,008 字节。当时无其他待结算预留时，单份无包 raw 盘须严格小于约 3.92 GiB。[试用站点实际限制](../docs/V4_SINGLE_NODE.md#本次试用站点的升级边界)随磁盘写入与租户用量变化。

## 从交付源码重建核对

在工作站解压 0066 源码后，按上述受信工具链和[本站代理参数](../docs/V4_WEB_LOGIN.md)重建 `runisle`、`runisle-native-host`、`image-init` 和工作站代理。四件程序与受验资产逐字节相同，OpenAPI 导出物也相同。使用 Node 24.18.0 和 pnpm 11.25.0 在独立副本执行 `pnpm install --offline --frozen-lockfile`、`pnpm build` 成功，锁文件不变，17 件 Web 资源完全相同。Vite 提示压缩前的主 JS 文件 861.46 kB，gzip 后约 260.26 kB。本次保留原构建切分方式。9 件原有非变更资产直接取自校验通过的 0065.1 离线包。新包逐件反读 29 项和清单均通过。复核后的增补只涉及说明、证据和任务状态。

## 验收边界

本次仅收口单机镜像增量及直接受影响部分，不归档完整 V4。原 44 项追踪表保留原核验状态，不将本次专项通过计作其他能力的全量验收。交付根 `SHA256SUMS` 校验外部文件，源码内 `DELIVERY_SHA256SUMS` 校验源码与证据，`CHECKSUMS.sha256` 仅记录历史输入。离线包与运行资产核对使用 `bundle/SHA256SUMS`，不含站点数据和测试镜像。
