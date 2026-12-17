# 非 Git 测试套件增量与硬期限恢复

2026-12-12，`kvm2` 专属临时 Native Host，Firecracker 与生产 Jailer，单实例容量、1 vCPU 与 192 MiB。控制面使用隔离 PostgreSQL 和本地对象目录。通过 Playwright 请求接口调用实际 REST 服务，[测试入口](../frontend/tests/native-suite-retention.spec.ts)单项 28.6 秒，测试进程 29.1 秒。

| 核验 | 结果 |
| --- | --- |
| PE-030 首次登记 | 新建 `target_only` 项目，上传两份各 20 字节的测试源码。获取写入租约、编辑、保存检查点，再由 `project_import` 从检查点注册独立套件。 |
| PE-030 一处变化 | 将第一份测试改成 21 字节，第二份保持原摘要。上传预检仅缺 `test-a.spec.ts`，实际只 PUT 该文件的 21 字节，等于服务要求的传输量。提交前项目仍指向原清单。核对两个版本的路径、摘要、大小和同一来源，套件修订独立。 |
| PE-041 限期回收 | 同一来源有三条固定环境绑定，先后在两个会话启动真实来宾，观察到四条环境事实。第二个会话创建时指定 17 秒硬期限。`hard_expires_at` 回执为 `KILLED`，操作成功。再次探测 Host，活动和预留来宾均为零。 |
| PE-041 重新打开 | 三条绑定和此前四条历史逐条保留，项目与两份来源清单均可读取，草稿仍指向上次保存点。按套件修订开启新会话，生成独立计划、工作副本和沙箱。在真实来宾内逐文件读回与预期字节一致，恢复阶段客户端上传 0 字节。 |

字节计数只统计客户端上传块的 HTTP 请求体，不含协议开销和服务端向来宾物化工作副本的数据。演练结束已核对测试 cgroup 和临时目录清空。检查点为单机 `saved_local`，PE-041 的远程 `durable` 前提仍未验证。以上为未带目标的首轮记录，带目标的工作区复验见下文。

复验需要专属测试租户，启用工作区导入导出且空闲的 Native Host，以及仅供该测试使用的管理员凭据文件。设置 `RUNISLE_UI_API_ORIGIN`、`RUNISLE_UI_TEST_ADMIN_FILE`、`RUNISLE_UI_RETENTION_INSTANCE`、`RUNISLE_UI_RETENTION_TEMPLATE`，执行 `pnpm --dir frontend test:ui tests/native-suite-retention.spec.ts --workers=1`。不在生产实例执行。

## PE-019 已授权目标与环境复用

同日使用全新隔离租户和专属生产 Jailer 重跑，Playwright API 单项 29.0 秒，进程 29.4 秒。先按上述配置为普通镜像启用服务器端本地策略 `RUNISLE_NATIVE_PLAYWRIGHT_POLICY_ID`，测试的 `RUNISLE_UI_RETENTION_TARGET_POLICY` 使用相同策略名。采用测试创建的 `sandbox_service` 目标、单个回环地址和空凭据列表。该模式另需 [环境选择与工作区条件](../docs/ENVIRONMENT_CATALOG_AND_SELECTION.md)。

- 第一版双文件 40 字节，第二版增量 21 字节。按 `source + e2e + test_runner + target_id` 绑定固定配置。硬期限前和重新打开后的两个计划都命中同一绑定，依赖指纹一致，取回的 `profile_revision_id` 都等于明确固定的修订。业务会话、计划、沙箱、私有工作区各自不同。
- 重放均从控制面读回 `resolved` 和 `ready`，四项就绪值分别为真。网络为 `disabled`，两个工作区逐文件读取与预期相同。直接拿该计划创建沙箱均返回 409 `TEST_RUN_MANAGED`。客户端恢复阶段实际上传 0 字节。三条绑定、四条既有事实保留，Host 活动与预留归零。临时目录和 cgroup 已回收。
- 隔离 PostgreSQL 下 `go test -race` 运行 `TestTargetSessionUnaffectedByBrowserRunner`、`TestPostgresTargetSession`、`TestPostgresSessionOpenLaunchesAndContinuesWorkspace`、`TestPostgresEnvironmentSelectionVectors` 均通过。测试替身仅用于该组 API 的 Guest。负测含受管构建镜像、专用 Runner、外部未授权地址、非回环策略、受限端口、目标凭据、直接创建、开预览、跨会话旧计划、同内容升版和过期探测。原主体可按普通权限继续自己的私有源码并取得不含目标的新计划。
- 以上未执行目标程序、浏览器矩阵或远端访问。PE-041 仍仅验证单机 `saved_local`，外部持久存储的可恢复性需要独立证据。构建通过，Vite 保留分块大小和环境配置页静态引用提示。
