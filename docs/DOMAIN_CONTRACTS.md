# 统一对象、状态与字段合同

本文件消除设计文档中的不同措辞；实现和测试使用下列wire语义。MCP逐工具字段由contracts/mcp-tools.json定义；REST复用同一业务模型，HTTP封装可以不同。UI中文翻译不改变wire值。

## 1. 仓库与项目

`provider_instances`保存产品类型、规范API origin（含非默认端口）、已验证的SSH/HTTPS aliases。Repository稳定键在授权security scope内是`provider_instance_id + provider_repo_id`；未知自托管URL不能仅删协议/端口就视为同库。

Git来源经`project_repositories`关联Project；非Git来源使用`project_sources`。概念上的project inputs覆盖这两类。`source_revisions`保存单来源版本；`project_revision_manifests.items`固定每个来源及挂载、subdirectory scope、dirty/index overlay。Workspace base_revision指这个项目聚合manifest；不能用一个commit解释多库项目。

## 2. 三个独立判断

| 字段 | 枚举/语义 |
| --- | --- |
| resolution.status | matched / ambiguous / not_found / binding_conflict / unknown；只描述调用者可见的Project匹配 |
| remote_check_status | accessible_with_refs / accessible_empty / ref_not_found / auth_required_or_not_found / forbidden / unreachable / unknown / not_checked |
| sync状态 | independent plan/apply operation；远端可访问或Project命中均不意味着已同步当前dirty内容 |

MCP顶层`status=needs_selection`可以伴随`data.resolution.status=ambiguous`；前者是客户端下一步，后者是业务解析结果，层级不同不应互相替代。not_found仅表示授权搜索范围没有命中，不证明其他用户没有导入。

## 3. 四组保存字段

| 字段 | 取值 | 含义 |
| --- | --- | --- |
| dirty_state | clean / dirty / unknown | 当前工作副本相对记录基线是否有变化 |
| save_state | idle / saving / replicating / failed | 当前保存流程 |
| durability | none / saved_local / durable | 已完成检查点的耐久等级 |
| durability_scope | host_local / replicated / object_backup_verified | 耐久证据覆盖范围 |

并列保存current_generation、checkpoint_generation、last_checkpoint_id、last_durable_checkpoint_id/at。示例：durability=durable但current_generation大于checkpoint_generation且dirty_state=dirty，表示旧版本已备份、当前又有新修改，不能显示“全部已保存”。

`target_durability`是checkpoint请求目标（host_local / replicated / object_backup_verified），不是结果保证。`remote_synced`或last_pushed_commit独立于平台保存，自动checkpoint不自动Git commit/merge/push。

## 4. Session与ready

业务映射：已认证tenant/principal + 注册client_namespace + external_session_ref → platform session_id。没有外部ref时返回平台ID供调用方保留。MCP transport session与业务ID分开。

session_open：显式 project、hints、resume_mode、baseline、environment_context/environment_request 及资源请求。旧 template_id 与 environment_request 互斥。continue_workspace 必须 workspace_id；new_from_saved_revision 必须固定项目manifest/revision/checkpoint/test_suite_revision/empty_project_manifest；new_from_remote_ref 必须 remote_ref 或 source_refs。多候选先返回选项；显式 Project 与旧绑定不一致先 BINDING_CONFLICT，独立受控切换。

Guest Agent ready、Workspace挂载和版本ready分别记录布尔条件；`WORKSPACE_READY`不是Sandbox计算状态。只有二者核验成功才能返回编排stage=ready。

## 5. 时间与错误

max_runtime_seconds默认是累计RUNNING时长；hard_expires_at为硬计算期限；delete_at为计算资源回收期限。0不隐式表示无限；null/disabled明确关闭。旧expires_at仅兼容别名并验证冲突。

统一错误：BINDING_CONFLICT（包含旧SESSION_REPOSITORY_CONFLICT）；STALE_VERSION；SYNC_CONFLICT；MERGE_CONFLICT；WORKSPACE_BUSY；NEEDS_SYNC；NEEDS_SELECTION；PERSISTENCE_FAILED；EXPIRED；UNSUPPORTED_CAPABILITY；REQUIRES_STOP_RECONFIGURE。未知Host是真实状态UNKNOWN，不是STOPPED。

## 6. 名称兼容

- workspace_snapshot表示代码保存时规范工具名为workspace_checkpoint；VM使用sandbox_snapshot_create。
- UI的project_sync调用repository_sync_plan/apply；不维护第二套同步引擎。
- sandbox_resume(mode=auto|resident|snapshot)可统一入口；sandbox_unhibernate明确表示snapshot恢复。
- AgentTask是业务开发任务，Operation是异步平台动作；两种状态机独立。

## 7. 项目身份与非 Git

project_kind = git | directory | archive | artifact | target_only | empty | mixed。kind 描述来源结构，不充当 ACL。稳定 project_id 由平台生成；Git/非 Git 来源都是可选输入。

ProjectIdentity.kind = git_repository | local_connector | platform_manifest | test_suite | external_application；记录 issuer/namespace、instance、经验证 key fingerprint、evidence、verified_at/revoked_at，查询先按 tenant/principal ACL 过滤。URL、名称、路径、内容相似只是弱线索。平台签发的标记也不代替访问授权；同 repo 多项目仍可 ambiguous。

TestTarget 属于项目，target_id 不等于 URL。target_only 可无产品源码，有受版本管理的 suite/测试步骤和目标配置；empty 使用平台空 manifest。仅目标 URL 不能创建“全局唯一项目”或自动合并已有项目。

## 8. 环境统一 wire

| 字段 | 合同 |
| --- | --- |
| runtime_instance_id | 某个已配置运行时部署；不是 provider 类型 |
| provider_kind | e2b_runtime / native_firecracker；Mock 仅显式开发测试 |
| template_revision_id | 我方不可变镜像/模板能力 revision |
| profile_id / profile_revision_id | 可复用环境配置及不可变版本 |
| plan_id | 不可变 ResolvedEnvironmentPlan，固定本次执行全部输入 |
| environment_context | scope、task_kind、role、可选 target_id |
| scope | {kind:project\|source\|path, source_id?, path?}；source/path 须 source_id，path 须合法相对路径 |
| task_kind | develop / debug / build / unit_test / integration_test / e2e / analysis |
| role | workspace / app_under_test / test_runner / dependency |
| environment_request | {mode:auto\|profile\|locked_plan, profile_id?, profile_revision_id?, plan_id?}，模式参数互斥；profile_revision_id可省略但解析结果必须固定 |
| environment_resolution.status | resolved / needs_selection / needs_revalidation / incompatible / blocked |
| capability status | supported / unsupported / unverified；必须有 evidence/version/time |

Project resolution、environment resolution、capability、execution state 分开。一个成功项目匹配可以同时伴随环境 blocked。auto 缺省上下文仅兼容旧 project/develop/workspace，不把任意最后使用记录当全项目默认。

EnvironmentTemplateRevision 记录镜像 digest/provider build、安装清单与探测，EnvironmentProfile revision 固定工具激活及运行配置；同版本组合的 verification 单独记录。Profile 更新不原地修改 revision。Binding 按 project/scope/task_kind/role/target 固定 profile revision，可多条并存；重叠同优先级返回歧义。

EnvironmentUsageHistory 由服务端 append-only 写入 requested 与 observed 配置、输入基线、profile/plan、版本、结果/产物/保存证据。last_used 不是默认；客户端不能上传 success 宣称已验证。模型也不可以直接更新历史事实。

## 9. 环境计划、能力和 Provider

ResolvedEnvironmentPlan 固定 tenant/project 授权范围、source manifest 或 suite revision、profile revision、template_revision_id、runtime_instance_id、provider artifact build/digest、selected installations、资源与网络策略、target revision、environment_fingerprint、验证记录与有效期。执行前对权限/撤销状态再检验；同一 plan 不能偷偷跟随 latest/tag。

环境指纹覆盖约束/锁文件/运行配置等相关输入；源码 revision 另保存。凭证 secret ref 的存在不保证尚有效，需运行时校验。continue_workspace 的内存恢复不能任意换 rootfs/kernel/profile；不兼容时从已保存数据创建新实例。

Provider 原始状态保留 provider_state；语义转换由 Adapter 返回。E2B pause→HIBERNATED，Native resident pause→PAUSED；unsupported resident pause 显式失败。provider_paused_expires_at 与平台 hard_expires_at/delete_at 独立，禁止复用同名 expiresAt 误改硬期限。Provider 不具备保留内部盘能力时，不承诺 kill 后可找回未提交内部 rootfs。

## 10. E2E 覆盖与执行

TestPlan revisions 保存 test suite、target revision、framework、environments/components、matrix axes、required、include/exclude、max_cells/parallelism_limit、timeout/retry、预算和产物策略。BrowserExecutionProvider（local Playwright/remote WebDriver）的 endpoint 与 RuntimeProvider、TestTarget 分开。

matrix preview 固定覆盖集和每 cell/component plan；每 cell capability=supported|unsupported|unverified，运行 state 另存。child/attempt 使用独立 workspace 与 browser profile。expected/observed engine/brand/version/OS/framework 分开，Linux WebKit 不能填写 Safari，设备模拟不能填写真机。

test_run_id/cell_id/attempt_id/artifact_id 稳定追踪。coverage_complete 独立于结果；必测 blocked/unsupported/cancelled/skipped 不能汇总 all passed。重试不抹去原失败，flaky 独立展示；不能通过减少矩阵伪造完成。具体返回外壳以 MCP schema 为准。

新增错误至少包括 ENVIRONMENT_CONFLICT、ENVIRONMENT_REVALIDATION_REQUIRED、TEMPLATE_REVOKED、PLAN_EXPIRED、MATRIX_TOO_LARGE、TARGET_NOT_AUTHORIZED、FRAMEWORK_BROWSER_MISMATCH；不要把业务可恢复状态统一吞成 HTTP 500。

## 11. 测试资产登记与浏览器协议

测试资产不能只靠手工填写不可创建的suite ID。project_import 支持授权archive/artifact/local connector，以及source_type=workspace_checkpoint+checkpoint_id；suite_registration={name,test_suite_id?,expected_suite_version?}登记新suite或CAS更新已有suite。Operation.result_source_import返回project/source/revision/project manifest与可选suite/revision IDs，后续TestPlan只能引用同权限范围内的固定版本。SourceRevision.source_type允许git/directory/archive/artifact/test_suite/empty；这些不等于project_kind，也不等于import传输方式。

BrowserExecutionRequest独立于runner平台：location=local|remote，framework=playwright|selenium|webdriver，protocol=playwright|webdriver，远端provider_id/provider_revision_id，browser的engine/brand/version/channel/os，以及context的viewport/device/locale/timezone_id等。ProfileSpec.browser_execution可设默认，TestComponent.browser_execution可显式选择；最终cell/component计划固定全部解析结果。

远端Safari采用macOS浏览器与WebDriver能力；runner仍可Linux。provider引用指向管理员登记端点，普通请求不能传任意管理URL/凭证。Playwright正式Safari、非法OS/品牌组合在schema或服务端capability校验被拒，具体分工见MCP_SPEC。实际browser/session/版本/OS/框架与attempt/清理结果结构化返回，不只埋在日志中。

组件service_bindings只引用本次run中的component/port与允许变量，解析为受控服务地址；不接受通过环境变量绕过网络范围连接Host管理接口。该DAG的就绪、取消与引用按每次run隔离。
