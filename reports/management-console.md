# 管理台浏览器验证

2026-12-10，本地 Linux x86_64。Node 24.18.0、pnpm 11.25.0、Playwright 1.62.0 Chromium。脚本生成临时测试租户、对象存储和隔离 PostgreSQL 17.12 容器，启动 Go 控制面、后台 worker 和生产构建的 Vite 预览。

运行命令为 **bash scripts/test-console.sh**。依赖 Docker、Go、Node、pnpm 和 Playwright Chromium。首次在环境中准备浏览器可在 frontend 运行 **pnpm exec playwright install chromium**。测试结束会清理临时凭证、进程、数据库和对象目录。复跑截图写入 frontend/test-results。 [桌面工作副本](assets/management-console/workspace-desktop.png) · [手机项目列表](assets/management-console/projects-mobile.png)

| 验收路径 | 实际结果 |
| --- | --- |
| 认证与直接打开项目页 | 无效 API Key 返回 AUTH_REQUIRED。用有效凭证登录后回到原路由。 |
| 无 Git 项目与名称版本校验 | 在 UI 创建 target_only 项目。另一客户端先改名，旧版本提交返回 STALE_VERSION。刷新版本保留输入，重新提交后 API 返回新名称。 |
| 工作副本与文件 | 在 UI 从固定项目版本创建。通过 API 上传一个文件并持租约编辑，页面显示真实文件路径、SHA-256 和基线差异。 |
| 节点本地检查点与恢复 | 保存后当前和检查点代数均为 1。恢复创建独立工作副本和检查点，页面显示相同文件 SHA-256。下载的 tar 含上传字节。 |
| 隔离和归档 | 另一租户读取项目及恢复后的工作副本均返回 404。归档从 UI 返回操作页，worker 完成后项目状态为 archived，原检查点仍可读取。 |
| Runtime 显示 | 控制面未配置 Runtime 时，运行提供方和沙箱列表显示真实空态。 |
| 布局与偏好 | 1440 px 桌面及 390 px 手机截图。手机视口无整页横向溢出，导航点击后关闭。语言与深色主题切换成功，流程内没有未捕获的页面异常。 |
| 业务会话 | 从项目版本开启、继续同工作副本、显式重绑、解绑、关闭和跨租户拒绝。 [会话报告](sessions.md) |
| Agent 任务 | 使用真实 PostgreSQL，从会话创建两个独立 Run，等取消完成后从确认的 checkpoint 重试，保留原 Run 和副本引用。 |
| 项目知识 | 上传固定 Go 文件，构建和搜索版本索引，打开对应来源清单。删除后验证检索条目消失、项目版本仍可读。 |

首轮浏览器测试定位到未登录重定向覆盖原路由，改用路由状态保存来路后复跑通过。Vite 仍报告入口 chunk 略高于 500 kB。

本轮覆盖管理台基础导航、项目生命周期和工作副本持久化调用。文件编辑由测试经现有 API 完成。真实 Runtime、Git 导入和同步入口、MCP 界面、环境目录与浏览器矩阵业务仍需各自服务和验收。

## 工作区导出与测试拓扑

2026-12-12，`save a test target and keep a blocked matrix distinct from success` 在真实 PostgreSQL、REST 和 Chromium 通过。界面保存了首次失败停止派发的设置，重新打开同一计划可读回勾选状态。测试另用 API 登记仅运行 Firefox 的 `include_only` 计划，固定语言和视口。管理台重命名后生成修订 2，执行规范逐字段和 SHA-256 均与修订 1 相同。

2026-12-12 在 390 px Chromium 上验证了「快照与检查点」的类型切换、实际工作区的两个保存点、按较早代数恢复及合并。Git 项目从 Connector 暂存清单发布版本后，界面读取固定来源文件清单、筛选中文路径并展示与工作树一致的 SHA-256。会话详情另以长项目名验证了绑定、恢复、关闭和 390 px 布局。复验命令为 `bash scripts/test-console.sh --grep 'open, continue, rebind|restore an older checkpoint|review a staged Git sync plan'`，3 项通过。 [历史和合并](../frontend/tests/checkpoint-history.spec.ts) · [Git 来源](../frontend/tests/repository-sync.spec.ts)

`bash scripts/test-console.sh --grep 'manage a project'` 退出 `0`。Chromium 从恢复副本下载 ZIP 和 TAR，文件名携带检查点 ID。测试对下载字节计算 SHA-256 并与实际响应比较，从 TAR 找到原文件内容，ZIP 的产物下载被另一租户拒绝。 [工作区操作](../docs/CONTROL_PLANE_USAGE.md#备份恢复与导出工作区)

同一路径在项目详情撤销已核验的平台清单身份。通过 REST 核对旧清单从 `matched` 变为 `not_found`，另一租户撤销被拒，原检查点仍可读。定向复验退出 `0`。

2026-12-12，扩展该 Chromium 用例，用从实际 checkpoint 发布的套件登记新的项目清单与套件身份。错误套件 ID 返回 `IDENTITY_UNVERIFIED`；修正后，页面读回的指纹等于独立计算的 SHA-256，REST 只用套件证明即可重新匹配原项目，另一租户获得空候选。运行 `bash scripts/test-console.sh tests/management-console.spec.ts -g 'manage a project and restore persisted bytes'`，1 项通过。Git 身份的服务端校验见 [项目身份验收](environments.md)。

`bash scripts/test-console.sh --grep 'save a test target'` 退出 `0`。在 390 px 的页面创建独立应用、运行器和依赖服务，读取服务器保存的组件、依赖端口和环境变量绑定。真实预检在未配置 Runtime 的租户中显示必测受阻。已配置环境的 Guest 数据流由独立实机测试覆盖。 [多镜像用法](../docs/NATIVE_DAG_USAGE.md) · [实机证据](native-dag.md)
