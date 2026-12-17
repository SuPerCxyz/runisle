# RunIsle V4 首批单机验收记录

本记录对应 0061，限单节点单盘。V3 验收及对照合同保留作迁移证据，旧端口映射、独立预览域和多 VM 服务拓扑不再提供。多节点与外置存储留待后续评审。此记录不能替代 44 项总验收。

## 服务与合同

- V4 来源 ZIP 的 SHA-256 为 `791f450236426343f9c0b44524915d1b00f28df258902a2a2bac122f00c2d78f`。24 个条目通过 CRC 核对，23 条文件摘要均匹配。未执行包内代码。MCP 合同摘要为 `2753df28c7cf4308053bb655e0e6166d496c58f6d0b973f986132c6e9c0552ee`。
- 152 个输入与 152 个输出 schema 通过 Draft 2020-12 检查，输入引用 138、输出引用 499 均可解析。两个配置 schema 的 7 和 5 个引用及对应 YAML 样例通过独立校验。
- 0061 注册 **126** 个业务工具。V3 的 132 项删去 sandbox_port_expose、sandbox_port_list、sandbox_port_revoke 和 image_catalog_register 后还剩 128 项。新合同将 image_build_start 改为已保存配方，将 image_catalog_set_status 限定为用户产物，原 V3 管理员固定制品处理器不再符合这两项。两项及新增 24 项均未进入本批发现。旧登记和固定制品管理仅保留管理员 REST。
- 官方客户端 2026-07-28 和 2025-11-25 分别通过 HTTP 与 stdio 检查全部 152 个工具的不可越权输入，共 1,216 种组合。未配置 Provider 的管理员可见 80 个、只读用户可见 43 个，受控 E2B 接口夹具管理员可见 94 个。拒绝矩阵不表示每项已执行成功。旧调用、未实现工具和权限不符分别核对 FEATURE_DISABLED、UNSUPPORTED_CAPABILITY 与 FORBIDDEN。
- OpenAPI 3.1.0 标记版本 4.0.0，203 个路径、241 个操作。退役路径返回 410 并不再出现在接口清单中。停用历史预览域和独立代理后方可升级。

## 复验范围

2026-12-14 本地时间 07:22:06 至 07:22:46，独立 PostgreSQL 运行两次 migrate。TestPostgresGuestIngressUpgrade 在该库的回滚事务中用真实表列建立临时表，插入 V3 有效票据和撤销记录，直接执行 0061 SQL，核对撤销、哈希和路径清空、原记录与审计保留、隔离策略及代次、旧测试路由 unverified、四类非法恢复均被约束拒绝。该用例没有还原整套 V3 生产库。重跑必须使用专用临时库。

TestPostgresPreviewRetirement 经 REST 和 MCP 双协议实测旧入口拒绝及成员、只读用户无权登记。TestPostgresEnvironmentDirectoryExecutionAndRevocation、TestPostgresImageBuildRESTMCP、TestPostgresMCPAuthorization、TestPostgresMCPContractMatrix 和 TestPostgresNativeBrowserGuard 通过。最后一项使用受控 Guest 接口夹具，三个引擎拒绝越界后均未重试，不能作为本版真实三引擎 KVM 证据。

首次运行有三项测试失败。发现数量断言把原本已按能力隐藏的构建操作又减了一次，旧跨 VM 用例将同一文件摘要两次提交给上传接口。校准断言、给第二份测试文件增加独立换行后，07:22:58 至 07:23:10 在新库重跑 TestPostgresMCPTransports、TestPostgresMCPSharedOperations、TestPostgresRetiredBrowserTopology 全部通过。两次临时库均已按实例 ID 核销。

## 证据指纹

|文件或检验|SHA-256|
|---|---|
|0061 SQL|061e3774ecba284ef3199aeab4e7e2267dc5ee71ae7aa6f370680be9bd0d928b|
|首轮 PostgreSQL 日志 pg1.log|18da7a2cca81ddcae45c17713b5900ec4c56fdb3e5bccc980018310c6e374411|
|三项复验日志 affected.log|67ce24093a208afec17dae28ea85b25cd8e0739683e3c6ec60873383ef055a7e|
|首版 API 与 Worker，同一个可执行文件|e7c32e0d35f59b6f0c53f4b2f90fefbc6e862857bced9c11e71ffba3e40e05ce|
|Native Host|cc7ba1ba67c879e5171488452066334733a108302044fdfb4bdd9472d3c3d1d3|
|Guest Agent|a515fbdde7a451764a4db2ad1f9b2ec7f82e285d8243fc1164bde9fd065509d9|
|首版静态文件逐项摘要清单|5bd80b4d5ac4bb9c500f9dccbd5682a738eeec3cc59c7c39c862caf3172acf1b|
|首版 OpenAPI|14aa28827178ecf6939c70e465d564795e44727684bbb5e9f252459e7c8ffc79|

首版构建先发现网络页使用失效的身份属性和缓存变量，修正后 pnpm --dir frontend build 及独立 typecheck 均通过。Vite 对入口大包和环境配置模块的混合加载方式保留警告。首版测试计划编辑器含历史跨 VM 选项，V4 服务端不会派发，后续页面将隐藏此类新建选项。此处不把镜像启用、Guest 就绪或工具发现当作成功编译、可用注入或模板发布证明。

## 同版试用与恢复

2026-12-14 07:27:02 至 07:27:08 完成控制台第二版 `pnpm --dir frontend build`，含 `tsc --noEmit`。前端文件清单 SHA-256 为 `7b13209ea3befb0c26ae456bc2e472a07b7977d1269f55816c86e3a558d72cbc`。对照第一版仅变更六个前端页面和一份前端测试，已收起新建跨 VM 测试路径，新增项目、工作副本及沙箱操作指引。控制面与两个代理的摘要沿用本报告中的三行。07:28:14 新版在同一节点使用独立回环入口和既有 Worker 提供服务，原入口保持运行，未要求用户重新部署。试用说明见 [V4 控制台操作](../docs/V4_TRIAL.md)。

- 设备为专属 Rocky 10.3，Linux amd64，2 vCPU、4 GiB 内存、25 GiB 单个 qcow2 盘，SELinux Enforcing。PostgreSQL 17.12 Alpine amd64 镜像 config 摘要 `7ca836c067afa3803fd1bdfe759372265d0b1918a1cae475a16f4490034b3408`，离线提取后以 systemd RootDirectory 和非特权用户运行。这是本次试验的手工部署记录，未在本包复验离线安装器。
- Native 固定模板 `go-git-v4-local` 的 root.ext4 摘要为 `d54a8258c52b056157e6d993c51bd71c8c436e8bfd1fd223f356c6dc0b169634`，work.ext4 摘要为 `e47d8279202663cc02514a77d2aac5b578a8a610016b4bcee21084d5db45220d`。管理员探测确认 Go 1.24.0 和 1.25.0，BusyBox 1.37.0。同机运行时记录 process-proof.log 观察到独立 VMM PID 6756、非特权 UID/GID、NoNewPrivs=1、独立 mount namespace，宿主网络命名空间相同。实际 Guest 为 Linux 6.1.155+、Git 2.43.0、UID 1000、工作目录 /workspace，只有回环网卡。
- 07:23:43 至 07:27:57 在独立管理员项目中创建两个不同会话和运行计划。两次均为 1 vCPU、1024 MiB，前一实例释放后从本地检查点恢复。变更仅涉及 main.go，变更摘要为 `043fff7a7324c526f86ae2f39a45518d2ae71211bca277a4389126f06af9b40d`。README.md 与 go.mod 保持原字节，缓存目录未纳入。检查点状态为 `saved_local`，未证明跨盘容灾或 Git 索引恢复。
- 新版页面实际通过登录、读取状态、新建工作副本、启动沙箱、执行 UID 1000 的命令及写入。浏览器专属案例首次停止返回 `PROVIDER_TERMINATION_UNVERIFIED`，终止证据仍需核对。本项不计成功。另一个会话的恢复成功无法代替该次终止证据。
- 冷编译未通过。512 MiB Guest 先到达 30 秒时限，120 秒重试过程中编译器被终止。1024 MiB Guest 单核运行且设置 `GOMEMLIMIT=80MiB` 后在 180 秒达到时限。普通命令另有 128 MiB 进程组上限。没有直接证据确认 Guest 内核发生内存耗尽。截图中的失败记录来自真实操作，未清空。

[桌面浅色](assets/v4-0061/01-overview.png) · [桌面深色](assets/v4-0061/06-dark.png) · [390px 深色](assets/v4-0061/07-phone.png) · [390px 浅色](assets/v4-0061/08-phone-light.png) · [迁移和 PG 脱敏摘要](verification/pg-0061.txt)

以下 SHA-256 仅用于对照访问受限的原始测试记录。公开包不含本次登录材料、数据库、磁盘、临时部署目录或含身份信息的响应。

|实测记录|SHA-256|
|---|---|
|process-proof.log，运行环境|0d4427434e6ea27afad21b5777a8785c6297f0d891f9d2d63f4ef7efb3a1b141|
|Guest 命令|14bf94568e189eb3bb8d850e1193ecdabbc9ea46450f3567d7f131256ae2a411|
|UI2 探活|66bb39f7f903da8a3718ac97d7f6de7060a043c704fcdfa1d8cfd047cd169aa1|
|保存回执|ace8a42eb5bb669dc09053856ca65096bb78f6ed30f62628da211352efb4045c|
|检查点|24bf5dca946af4178104766a78dfd266846aaf51f43aea072416ec3a3d1c481d|
|恢复回读|a268437c0b839ec423a4c2e48c2f69477f917bf5ebd00bf90bf53bc369baf7f3|
