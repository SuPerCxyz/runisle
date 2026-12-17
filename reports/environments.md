# 镜像目录与环境选择测试报告

2026-12-10 使用 PostgreSQL 17.12、对象存储、REST、官方 MCP Go SDK 和 E2B HTTP/envd 协议夹具验证。控制面测试可用 `bash scripts/test-control-plane.sh` 复验。真实的部署和 Guest 测试另有记录。 [E2B](e2b-runtime.md) · [Native](native-runtime.md)

| 验证 | 实际证据 |
| --- | --- |
| 声明、观察与固定构建 | 配置的 `namespace/template:build UUID` 注册为未验证。管理员在已归属的 Sandbox 发起探测，核验 Guest、构建标记、架构及 Go 版本。MCP 返回平台侧 template ID，真实构建传给 Provider。 |
| 固定 Profile 和绑定 | 修改 Profile 产生新 revision，旧名称、配置及引用仍能读取。路径绑定按所属固定来源解析，`api2` 无法匹配 `api`。绑定使用项目集合 CAS，解绑使用自己的版本。 |
| 分析与计划 | 从已上传的 `go.mod` 提取 Go 约束，选择已探测的版本和可执行路径。计划固定来源、Profile、绑定、模板、Runtime、资源和证据。旧计划仍可读取。 |
| 运行复核 | REST 与 MCP 使用同一计划入口。资源和工作目录覆盖被拒，构建与工具核验分别记录。实际观察版本变更时，启动失败并保留 observed history。新探测使原证据绑定的计划失效。 |
| 受控变更与会话 | 证据与计划跨租户读取均被拒。镜像进入隔离状态后阻止新建 Sandbox。Session 保存环境计划，重开时沿用已存 task/role/scope，Guest 工作区继续等待物化。 |

## 2026-12-12 跨会话和归档回归

| 测试 | 实际证据 |
| --- | --- |
| `TestPostgresEnvironmentHistoryRanksVerifiedBuilds` | 通过 REST 启动并观察两个兼容镜像。MCP 与新 Session 按项目、任务、作用域和依赖指纹复用已就绪的自动选择，产生新的固定计划。显式镜像的运行记录可查。有效绑定优先，同级绑定保留歧义，`api` 与 `api-old` 的路径边界生效。 |
| 版本和归档 | 同一用例改普通 `.go` 文件时固定新项目版本并保留绑定与依赖指纹。修改 `go.mod` 后返回 `needs_revalidation`。全部匹配 Profile 归档时返回 `blocked`，既有历史继续可读。变更探测证据后需要重新选择。 |
| 历史权限 | 同一用例验证重复提交沿用原 Sandbox，直接写历史被拒。`TestPostgresEnvironmentHistoryPrivateScopeAndTie` 验证私有历史仅进入同一成员的私有计划，两个证据时间相同的候选保留歧义。 |
| 显式锁定 | MCP 锁定已有自动计划时生成 `selection_origin=locked_plan` 的新记录，REST 重放确认相同记录，原计划与证据仍可按原 ID 读取。已锁定运行保留自己的历史。依赖或探测变化后复用返回 `needs_revalidation`。`TestPostgresAgentTaskPinnedGuestAndLiveCancellation` 验证任务克隆记录锁定来源，并拒绝旧 Workspace 代次的源计划。 |
| `TestPostgresManifestIdentityRevocation` | REST 和 MCP 能识别已登记的 manifest，错误指纹、未登记证明、撤销证明及跨租户查询均无候选。撤销校验项目版本，保留原有项目和基线。两个同名且内容为空的项目拥有独立 ID。 |
| `TestPostgresProjectIdentityBindProofs` | REST 与 MCP 登记平台发布的 manifest 和套件证明，核验项目版本、跨传输幂等与无重复身份。撤销后旧证明不匹配，新证明可登记。上传文件的自报 suite ID 无法打开项目、创建副本或派发计算。 |
| `TestPostgresProjectIdentityRequiresVerifiedGitRepository` | GitHub API 夹具验证稳定仓库 ID 后才允许登记。PostgreSQL 核对两个授权项目保留独立身份并返回歧义。撤销一方后，另一项目的证明仍可独立解析。 |

多 Runtime 的固定制品与目录路由另在 `kvm2` 完成过真实双实例验证。同镜像多版本的并行激活、完整组合及五类身份验收继续跟踪。 [Native 双实例](native-runtime.md) · [OpenSpec 任务](../openspec/changes/build-microvm-studio-v3/tasks.md)
