# Guest Workspace checkpoint 测试报告

## Native Git 实机

2026-12-12，`TestNativeGitWorkspaceKVM` 在 `kvm2` 通过，耗时 18.02 秒。使用 Firecracker v1.16.2、Linux 6.1.155 来宾内核及 PostgreSQL 17.12。真实 Connector 导入 SHA-256 Git 来源，两个 Guest 各自物化相同原始状态。

- 第一台 Guest 重命名分支并创建新提交，另行暂存修改与新增文件，同时保留未暂存修改、新文件及暂存的删除。第二台 Guest 保持原始 HEAD 和工作树摘要。
- MCP checkpoint 保存到 generation 1。重复提交相同的幂等请求返回原操作。新 Session 打开保存点后核对分支、HEAD、index、工作树内容和 `git status --short`。删除文件、Git 忽略项和 `.env` 返回 404。
- REST 按仓库和 checkpoint 生成的 Git bundle 与 MCP 默认保存点引用相同。未经授权的外租户下载返回 404。恢复 Guest 中的真实 Git 离线执行 `bundle list-heads` 与 `bundle verify` 均通过，提交和分支与保存点一致。bundle SHA-256 为 `2100a543cbf2670e1ac2281e465ed33965f06b74dfedda822f23fb73f074a17e`。
- 实测根镜像 SHA-256 为 `e239635dd00f0f75f96701824d81db240d7072a3fee7f0d343ae6fe6fa91310c`，来自锁定 Playwright 镜像的 Git 与动态库、现行 Guest Agent 和独立 ext4 文件系统。测试结束时 Firecracker 进程、测试容器、临时数据库、网络和暂存目录均为零。

实测用精简根镜像执行了与 `bash scripts/test-native-playwright.sh git` 相同的用例，后者从锁定的完整镜像构建复验环境。 [复验入口](../docs/NATIVE_RUNTIME.md)

## 旧库升级

从实际 `0033` 数据库运行 Git Connector 和 Workspace 产品用例，生成 5 条工作区、7 条 checkpoint、3 条来源版本和 4 条导出记录。使用新版本连续迁移两次到 `0035`，旧记录规范化 SHA-256 保持 `4f8bc248f89026255157dfb8fec0a3fb90e19ddfe56e2b529aebbb54414009ed`，新增 Git 状态为空数组。损坏、缺失、重复、错误对象格式、跨挂载及附带配置的 Git 归档均由定向测试拒绝。

## PostgreSQL 与 E2B 传输

- `TestPostgresGuestCheckpointPersistsAndFences` 覆盖已有文件更新、删除、仅已有路径保存、完整允许文件保存、跨租户请求拒绝、幂等重放、归档读回、取消保存保留旧 checkpoint、运行 incarnation 变化拒绝和租约超时拒绝。新实例读回最后确认字节。
- `TestPostgresAgentTaskPinnedGuestAndLiveCancellation` 使用实际 Linux 子进程验证取消先完成进程回收，再保存独立 Guest 的修改并发布任务恢复点。
- `TestE2BWorkspaceCheckpointTransfer` 使用 envd 协议夹具验证固定选择、授权范围、SHA-256、归档尾部拒绝和临时文件清理。真实 Embed v0.32.0、envd 0.10.0 上，`TestPostgresLiveE2BWorkspaceLifecycle` 退出 0，耗时 5.98 秒。Guest 完成暂停和恢复后，用 REST 创建 generation 1、经 MCP 取得 `saved_local`，实际读回 19 字节，SHA-256 为 `bdcf3d52a049aaf1124928236aa5126091bc3402cc8a9966cf60f666f2741240`。Provider 已确认该测试 Sandbox 删除。固定 build 为 `q1al72p8y4xrh9zr5bzj:d4811867-5e6d-4d2b-a654-bd073d091ed0`，helper SHA-256 为 `d6c4498f6ddf1701f82f20ab4def7dab7c95a96d9fad2f948b0f5088c5c6061a`。同类部署可先用 `scripts/e2b-embed.py build-template` 构建新版 helper，再带 `RUNISLE_TEST_E2B_CHECKPOINT=1` 运行此用例。 [受保护的 E2B 构建](../docs/DEPLOYMENT.md)
- `bash scripts/test-control-plane.sh` 退出 0，覆盖 REST、两版 MCP、PostgreSQL 与既有 Runtime 夹具。Native KVM 和 E2B Embed 使用独立实机入口。

Native Git 保存仅接收当前项目来源中的仓库与挂载。已有历史需与固定来源共享已知提交。控制面校验 Git pack 的格式、内容摘要与可达对象，在工作区版本和写租约同一事务中推进保存点。原始仓库版本仍可作为独立基线使用。E2B 的实机证据覆盖工作树字节。已保存 Native Git 状态在 E2B 上恢复会返回能力不支持。
