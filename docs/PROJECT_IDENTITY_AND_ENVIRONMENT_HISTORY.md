# 项目身份、跨会话环境复用与浏览器测试历史规范

版本：v3；设计基准日期：2026-12-10。本文是必须完整实现的产品与工程规格，不是功能完成声明。示例 ID、制品、测试站点及结果均为合成数据。接口字段最终与 DOMAIN_CONTRACTS.md、API_SPEC.md 和 contracts/mcp-tools.json 保持一致；实现者不得自行保留第二套同义状态机。

## 1. 必须交付的用户结果

用户第一次登记项目、导入必要文件并配置环境后，服务端长期保存项目身份、所有任务环境绑定、参数版本、真实使用历史和测试证据。新会话先识别项目，再按任务、来源范围、执行角色和目标选择可复用环境。有效绑定可以自动复用，无须反复上传全量代码或重复选择镜像；发现歧义、配置失效或权限变化时返回明确状态。

Project 独立于 Git。无 Git 的目录、压缩包、构建产物、测试用例集及只关联外部测试目标的项目，都有稳定 project_id。一个 Project 可以同时使用 Go 构建环境、Node 前端环境、Python 分析环境以及不同浏览器的 E2E 环境。任何一次 last_used 或成功测试都不能把整个项目改成单一默认镜像。

“复用环境配置”“恢复代码工作区”“恢复原 Sandbox 进程”分别处理。复用已验证配置可以创建新的 Sandbox；代码可来自持久化 checkpoint；继续运行原实例还需要独立的生命周期、租约和兼容性检查。

## 2. 对象及存储职责

| 对象 | 必须保存的内容 | 约束 |
| --- | --- | --- |
| Project | project_id、tenant、ACL、project_kind、名称、保留策略、归档状态 | project_id 是平台稳定主键，名称和 URL 不作为主键 |
| ProjectIdentity / alias | kind、issuer namespace/instance、key fingerprint、project_id、验证出处、撤销/有效期、适用范围 | 仅帮助身份解析；不授予项目访问权 |
| ProjectRepository / ProjectSource | Git 多对多关联或非 Git 来源、mount 与 scope | Git 只进入 project_repositories；非 Git 来源只进入 project_sources |
| ProjectRevisionManifest | 所有选定 project input 的 source_revision、overlay、mount、版本证据 | 不可变；可包含测试脚本与资产，不能要求每个 item 都有 commit |
| EnvironmentTemplateRevision | template_revision_id、具体镜像产物、探测后的多语言多版本属性、验证证据、provider build 绑定 | 描述构建产物；新构建产生新 revision |
| EnvironmentProfile | profile_id、名称、active/archived、不可变 profile_revision_id 集合 | 描述可复用任务配置，revision 不原地修改 |
| ProjectEnvironmentBinding | project_id、scope、task_kind、role、可选 target_id、profile_id、profile_revision_id、policy、并发版本 | 一个 Project 可以有多条；修改默认是一项显式配置变更 |
| EnvironmentUsageHistory | actor、Session/Task/attempt、binding、plan、实际版本、开始结束时间、结果及证据 | 服务端追加审计；客户端不能手工写 success |
| ResolvedEnvironmentPlan | plan_id、固定 profile revision、template revision、image digest、provider build、工具链、依赖指纹、策略和目标版本 | 一次执行的不可变计划；启动前再次检查资格 |
| TestTarget | target_id、project_id、版本化 endpoint/环境、测试授权范围、auth secretrefs、连接及数据清理策略 | 目标 URL 可变且可重复，不等于项目身份 |
| TestPlan / TestRun | test_plan_id、版本化套件/矩阵定义；test_run_id、每单元 attempt 和产物 | 测试定义与一次实际执行分离 |

project_kind 使用 git / directory / archive / artifact / target_only / empty / mixed。它描述业务项目类型，不替代身份解析或 ACL。target_only 表示没有被测应用源码，也可以保存项目自有的测试脚本、测试配置和资产。empty 项目可以先登记，但执行测试前必须有可固定的测试定义或产物。

数据库保存引用与元数据；代码、suite、资产、截图、视频、trace 和报告正文保存在受 ACL 保护的对象/持久存储。秘密正文及认证浏览器状态不进入普通 profile JSON、history、项目知识索引或导出包。

## 3. 可验证的项目线索与候选证据

### 3.1 五类 ProjectIdentity

| kind | 可用于精确匹配的键 | 必需验证 |
| --- | --- | --- |
| git_repository | security scope + provider_instance_id + provider_repo_id，经 project_repositories 关联 | Provider 或已登记可信 connector 验证仓库身份；同仓库仍可能关联多个 Project |
| local_connector | 已登记 connector_instance_id + 平台签发的 opaque workspace token | 本次调用来自该 connector、目录仍在用户授权根内、token 未撤销且在当前主体范围内有效 |
| platform_manifest | 平台签发的 project binding ID 与签名/登记记录 | 发行者、签名、tenant/project 归属、有效期及撤销状态；内容 manifest 的 hash 本身不够 |
| test_suite | 平台或受信测试注册表登记的 suite UUID | 发行 namespace、suite 与 Project 的登记关联、调用者权限；用户文件随意写一个 UUID 无效 |
| external_application | 已登记应用集成 namespace + 稳定外部 app ID | 受信集成来源及注册关联；网页 URL、标题和页面内容不替代登记凭据 |

Git 稳定仓库 ID 及外部 app ID 不天然保证“一个键只有一个 Project”。一对多关系返回候选，必须结合明确 scope/登记关系或显式选择。平台签发的直接 Project binding 在其发行命名空间中只能指向一个 Project；若记录冲突，禁止静默选其中之一。

opaque token 只用于身份映射，不作为 bearer access token。服务端存储其安全指纹，UI/MCP 日志只显示短的非敏感引用。目录移动可以在同一授权 connector 下更新位置而保持身份；复制目录到新的授权根或复制签发文件，不能自动获得原项目权限或自动把新工作副本当成原来的唯一可写 Workspace。

身份记录支持注册、校验、列出、撤销和显式重绑，均需对应 Project 权限与审计。Git rename、目录 rename、suite 改名和 target URL 改动不改变 Project 主键。撤销 identity 不删除项目内容，也不影响其他有效身份线索。

### 3.2 只能形成候选的证据

文件/目录 hash、压缩包 hash、项目名、路径 basename、语言组合、package 名称、依赖相似度、共同 commit、网页 target URL、LLM 推断、过去同名会话，只能用于授权集合内的建议排序。它们不能跨 tenant 查找私有对象，不能自动合并 Project，也不能单独触发代码执行。

相同内容 hash 可用于授权存储范围内的字节去重；它不代表两个项目的 ACL、环境配置或用户意图相同。未认证的本地路径字符串也不赋予远程 MCP 读取该目录的能力。

## 4. 身份解析和受控会话切换

先验证调用者、tenant、注册 client_namespace 和外部会话映射，再查询其有权发现的项目。resolution.status 只使用 matched / ambiguous / not_found / binding_conflict / unknown；远端访问和环境选择有各自的状态字段。

顺序如下：

1. 校验 explicit_project_id、指定 Workspace/revision 与当前 Session 绑定是否一致。显式项目与已有绑定冲突时返回 binding_conflict；不自动替换绑定，也不启动新旧任一项目的命令。
2. 无冲突时，明确 project_id 优先；其次使用有效 Session 绑定。绑定中存在多个 Project 而请求不能确定本次目标时返回候选。
3. 验证 identity hints，仅在授权集合中匹配精确登记关系。唯一匹配返回 matched；多个匹配返回 ambiguous。
4. 弱证据仅返回候选，不足以确认身份时不返回可自动运行的匹配。没有候选返回 not_found，无法完成验证但也无有效绑定时返回 unknown。
5. 用户或已授权工作流选择一次后，通过独立 session bind/switch 操作保存结果。此操作携带预期绑定版本并再次鉴权，原子更新并追加审计。展示旧项目、旧 Workspace 的 dirty/save/durability、新项目及后续执行后果。
6. 显式切换保留旧工作区。已有保存授权足以触发 checkpoint/保留操作，无需重复确认；只有改变原指令的破坏性动作才走既有授权策略。

~~~text
resolve_project(auth, request):
  visible = projects.allowed(auth, action="discover")
  session = sessions.lookup_verified_business_context(auth, request)
  explicit = visible.require(request.explicit_project_id) if supplied
  evidence = identity_registry.verify_allowed_hints(auth, request.hints)
  if explicit contradicts session.current_binding:
    return binding_conflict_without_mutation
  if verified evidence contradicts explicit or the selected session binding:
    return binding_conflict_without_mutation
  if explicit:
    return matched(explicit)
  if session has one valid selected binding:
    return matched(session.project)
  candidates = visible.exact_identity_matches(evidence, request.scope)
  if one candidate:
    return matched(candidate)
  if multiple candidates:
    return ambiguous(sanitized_candidates)
  if verification_incomplete:
    return unknown(nonexecuting_suggestions)
  return not_found(nonexecuting_suggestions)
~~~

仅声明“没有 Git”不算验证失败，remote_check_status 返回 not_checked。Project 匹配成功也不表示新会话已经获得本地未上传的修改；内容同步继续遵循 GIT_IDENTITY_AND_SYNC.md。

## 5. 一项目多环境绑定

scope 是闭合对象，只允许：

~~~json
{"kind":"project"}
{"kind":"source","source_id":"synthetic-source-tests"}
{"kind":"path","source_id":"synthetic-source-app","path":"services/api"}
~~~

source/path 必须含 source_id；source_id 由服务端解析为该 Project 的合法 input 关联，不能传入其他项目的 source。path 必须是该 input 内规范化的相对路径，按路径片段比较，禁止把 services/api2 当作 services/api 的子目录。scope 不增加 browser、suite_id、target 或秘密字段；这些分别由 profile、TestPlan、target_id 和 secretrefs 表达。

绑定查找维度为 project_id + scope + task_kind + role + 可选 target_id。task_kind 使用 develop / debug / build / unit_test / integration_test / e2e / analysis；role 使用 workspace / app_under_test / test_runner / dependency。示例：同一个项目的后端 build、前端 develop、Chromium E2E、Firefox E2E 可以绑定不同 profile/revision。task_kind 相同的多个角色也可以同时存在，例如 app_under_test 和 test_runner。

默认选择规则：

1. 显式指定 profile 或已锁定 plan 必须通过当前 ACL、任务范围和策略检查；不能绕过限制。
2. 自动模式只查询当前任务/角色的有效 ProjectEnvironmentBinding。按已声明的继承策略匹配 source/path，先选择最具体的 scope；同一 scope 内，目标限定绑定优先于目标无关绑定。
3. 精确度相同的多个默认候选返回 needs_selection。跨 task_kind 或 role 不使用 last_used 作为兜底；没有声明继承时，项目级绑定不能隐式覆盖所有子项目。
4. 没有绑定时，可以显示与当前任务相符的成功 history 或静态分析候选，但必须形成可校验的新计划。history 不写回默认绑定。
5. 创建/更新默认绑定使用 expected version/CAS。已锁定 plan 继续引用旧 revision；新会话读取更新后的绑定。更新 profile 内容必须创建新 profile_revision_id，再显式更新绑定。
6. archived profile 不再成为新 auto/profile 计划的候选；历史仍可查看。恢复旧计划也需当前策略允许，归档不能被 last_used 绕过。

同一 task/scope/role/target 下可以登记不同浏览器用途的多个 profile，但不能把它们同时视为无歧义默认。TestPlan 矩阵的 cell/component 必须显式选定 profile，或携带已固定浏览器要求交由解析器筛选；请求未说明浏览器且仍有同级候选时返回 needs_selection。前端的“按浏览器分组”不新增 scope 字段，也不把 browser 混入 role 枚举。

绑定 policy 必须表达自动复用条件、指纹覆盖范围、配置继承、验证证据有效期、允许的 runtime/capability、是否需要启动探测及保存/保留策略。默认采用“fingerprint、ACL、policy、capability 均有效才复用”。用户可关闭自动复用，但不得把未通过验证标成已验证。

## 6. Profile 保存哪些参数

每个 profile revision 至少固定或约束：软件环境要求、任务入口及参数 schema、工作目录、选用工具链及 activation、非秘密环境变量、Secret 引用、资源/超时/网络策略、缓存策略、所需端口、产物规则和运行前验证。参数须类型校验；字符串不能被不加区分地拼成 Host shell 命令。

Template revision 可以记录同一种语言的多个已安装版本和一个默认版本；profile 为本次任务选定实际启用版本。activation 使用进程级环境、绝对路径或受验证 wrapper。并行任务不能通过修改全局 PATH、共享软链接或版本管理器 global 设置互相切换工具链。共享只读工具安装可复用，虚拟环境、浏览器用户目录和任务写入路径必须独立。

“已安装多版本”“默认版本”“测试过的版本组合”分别存储。tested combination 绑定具体 template revision、profile、测试套件/探测器版本、OS/arch 和证据；未知组合先验证，不把版本列表的笛卡尔积当作兼容矩阵。AI 可生成候选配置和原因，最终选择由约束求解、权限和实测能力收口。

敏感参数保存 secretrefs、版本/策略引用和注入方式。history 与普通 checkpoint 不保存秘密值；secret 轮换触发授权/运行验证，是否需要重建镜像取决于实际依赖，不把秘密正文加入可见 hash。

## 7. 环境解析、指纹与不可变执行计划

新 session_open.environment_context={scope,task_kind,role,target_id?} 表达环境使用上下文；environment_request 独立表达选择模式，支持下列互斥形式。旧 template_id 与 environment_request 不得同时提交。TestPlan.environments 可保存多条 component_key + role + environment_request；每个 component 解析为明确的计划，并按其角色处理应用、runner 和依赖服务。

~~~json
{"mode":"auto"}
{"mode":"profile","profile_id":"synthetic-profile-web","profile_revision_id":"synthetic-profile-web-r3"}
{"mode":"locked_plan","plan_id":"synthetic-plan-88"}
~~~

profile_revision_id 省略时，服务端读取当前获准 revision 并在解析结果中立即锁定；不把“latest”写入最终 plan。environment resolution 状态只使用 resolved / needs_selection / needs_revalidation / incompatible / blocked。项目 resolution.status 与该枚举不能混用。

| 判定 | 返回与下一步 |
| --- | --- |
| 唯一绑定且全部有效 | resolved，返回新 plan_id 与复用依据 |
| 同级候选/身份已确认但任务环境不唯一 | needs_selection，返回经过 ACL 过滤的候选 |
| 锁文件、profile revision、浏览器组合、探测证据等已变化 | needs_revalidation，说明差异并自动执行已获准的分析/探测；完成后形成新 plan |
| 已确认要求与可用环境不能同时满足 | incompatible，保留约束冲突及候选构建建议 |
| 权限、目标授权、策略或依赖服务阻止执行 | blocked，返回可见原因；不能降级到未经授权的镜像/目标 |

指纹分层：

- 身份键确定属于哪个 Project，不随普通代码修改改变。
- 源版本/manifest 固定本次使用哪些代码、测试和资产。
- environment fingerprint 覆盖环境相关声明、语言版本约束、lockfile、任务配置、profile revision、工具链、OS/arch 和策略版本；普通业务文件修改不必导致镜像重建，但必须生成对应新源版本的执行计划。
- browser/test fingerprint 额外覆盖 runner 版本、浏览器 engine/channel/binary build、启动模式、所需系统依赖、矩阵参数和测试配置。
- dependency cache key 纳入 tenant/允许共享域、实际工具链、image/build、架构和 lockfile 摘要。失效缓存不等于项目身份失效。

ResolvedEnvironmentPlan 保存 project_id、source manifest/checkpoint、请求与选择证据、binding 版本、profile_id/profile_revision_id、template_revision_id、image digest、provider_kind、runtime_instance_id、provider template/build ID、精确工具链及激活配置、依赖/配置指纹、target_id 及目标配置版本、策略/授权验证引用和有效期。provider_kind 只用 e2b_runtime / native_firecracker；远端浏览器执行供应者用独立字段/适配器表示，不伪装成第三种 Sandbox runtime。

运行时只接受服务端生成并对当前调用者可见的 plan_id。启动前重新确认 plan 未过期、ACL/目标权限仍有效、构建仍可用、输入版本匹配、资源配额和后端能力满足。跨会话保存的 plan 不是永久授权凭据。验证失败不得重新解析移动 tag 后继续执行；返回需复核或阻止执行，并保留失败原因。

E2B 绑定使用部署 runtime_instance_id 与 provider template/build ID；语义能力属性库保存在本平台。Adapter 通过其部署版本支持的方式固定实际构建并核验启动结果。可移动 tag/alias 仅作为入口或展示信息，不能代替 build identity。原生 Firecracker 后端同样固定镜像摘要和 kernel/Guest Agent 兼容组合。

## 8. 新会话自动复用完整流程

1. Session Service 验证 client_namespace + external_session_ref，取得或创建平台 session_id。
2. Project Resolver 匹配 Project；有冲突时停止编排，保留旧绑定。
3. 读取任务的 scope、task_kind、role、target_id；按恢复模式确定 Workspace 和 source manifest。内容缺失时执行授权增量传输，不重新要求全量上传。
4. 读取匹配绑定及其 profile revision，重新校验指纹/权限/策略/能力。仅历史候选不直接替换绑定。
5. 返回或保存不可变 plan_id；需要复核时执行已授权探测/构建并更新证据，而不改写旧 plan。
6. RuntimeAdapter 创建/恢复 Sandbox，WorkspaceStorageBackend 取得独立可写副本；envd 或 Guest Agent 校验实际环境及工作区就绪。
7. 启动任务/测试，每个实际 attempt 记录服务端 history；保存日志、版本证据、输入/结果 checkpoint 和测试产物。
8. TTL 释放计算资源时保留 Project、绑定、profile revision、history 和按策略保存的工作区。下一会话重复 1–6，不依赖聊天上下文记住镜像参数。

continue_workspace 必须指向明确 Workspace，并遵循写租约。new_from_saved_revision 固定项目 manifest/revision/checkpoint，或合同支持的 test_suite_revision/empty_project_manifest；无 Git 项目同样可用。new_from_remote_ref 仅用于有 Git 输入的来源集合，无 Git 项目不得捏造 remote ref。原实例内存恢复保持其已锁定环境；要换镜像/工具链基线时先保存文件并创建新环境，不把旧内存快照接到不同镜像上。

## 9. 非 Git 的浏览器 E2E 项目

一个可直接执行的非 Git 项目最少包含：

- 稳定 project_id，以及有效 Session/显式选择/受验证 suite 或应用 identity。
- 版本化测试定义，可为 TestPlan DSL、suite 文件或测试制品；需要脚本时经 project_sources 保存。
- 必要测试资产、配置与依赖锁定信息的 manifest。
- 一个或多个 Project 内 TestTarget，固定目标环境、endpoint 配置 revision、已授权域/路径及允许动作范围。
- 针对 test_runner 角色的一个或多个环境 profile/binding，以及浏览器矩阵定义。

同一套件可测试 staging 和 production，但 target_id、凭证引用、执行授权和数据操作策略分别检查。同一个 target URL 也可能由不同项目/租户使用，不能据此归并项目或跨项目复用认证状态。URL 改动会使相关计划复核，不会自动创建或删除 Project。

测试目标包括用户已经授权的应用/环境。计划阶段固定目标授权范围，运行中跳转、请求和下载仍受该范围及网络策略约束。测试能否修改应用数据由已定义的测试授权与 fixture 策略决定；不能因为浏览器可访问就默认授权生产写操作。范围内已授权测试可自动运行，无需每个请求再次询问用户。

外部被测站点不需要上传源码；上传的是测试套件/资产的缺失字节。平台已保存且无变化时，新会话可以只携带项目和任务标识。请求“继续测试这个 URL”只有弱线索时返回授权项目候选，不自动新建项目并运行。

## 10. 浏览器矩阵、隔离与结果

矩阵至少可以按 browser engine、明确 channel/build、viewport/device、locale/timezone、headless/headed 和 target 形成不同测试单元。一个镜像可安装多个浏览器，也可由多个 template/profile 分担；绑定和计划需准确记录每个单元最终选中的 profile revision 与构建。

Playwright 官方支持通过 projects 对同一套件应用不同浏览器/配置；本产品的 Project 是长期业务对象，不能与 Playwright config 内的 project 条目混淆。Playwright 各版本需要匹配的浏览器二进制；因此安装清单和一次浏览器启动探测必须纳入环境验证。[P1][P2]

浏览器能力必须使用真实名称。Chromium 不自动算 Google Chrome；Playwright WebKit 不自动算正式 Safari；Playwright 自带 Firefox 不自动等同任意品牌 Firefox 二进制。若请求的浏览器/OS 只能由登记的远端浏览器服务满足，计划明确记录执行位置、供应者、凭证引用及证据；已实现远端适配器但缺少获准 endpoint/凭证时返回 blocked；固定为本地执行而能力确实不兼容时返回 incompatible/UNSUPPORTED_CAPABILITY。Generic WebDriver/Selenium 的必需实现与实机验证见 E2E_TESTING.md；不能静默用另一浏览器冒充。[P1]

每单元有稳定 matrix cell ID、独立 task/attempt、写 Workspace、产物前缀和 browser context/user data directory。多个单元可共享不可变测试来源或只读工具缓存；不得并发写同一工作盘、认证状态文件、下载目录或截图基线。存在后端状态修改的并行用例需要独立账号/fixture 或显式串行互斥，不仅依赖浏览器进程隔离。[P3]

认证状态可能含 cookie/token，应通过受控 Secret/敏感制品通道注入，并按 target、账号和必要的 browser scope 分离。不得复制到普通模板、公共缓存、项目 checkpoint、知识库或测试报告。截图/trace 等真实产物按项目权限和保留策略保存；包含敏感数据时使用既有敏感制品策略。[P3]

每个 cell 的终态和基础设施结果分开记录：测试断言失败、环境启动失败、取消、超时、跳过各自可见。未运行的浏览器不能显示通过。重试产生新的 attempt，保留第一次失败证据；“重试后通过”不覆盖历史。矩阵汇总必须满足所有必需 cell 达到允许终态，部分通过不能汇总成全部通过。

## 11. EnvironmentUsageHistory 是证据，不是默认设置

history 由编排器根据任务和运行时观测追加，至少关联 project_id、session_id、task/attempt、test_run_id（如有）、scope、task_kind、role、target_id、binding、profile revision、plan_id、实际 image/build/toolchain/browser 版本、输入与输出版本、退出/测试结果、时间和产物引用。

客户端只能创建运行请求或提交可追溯测试产物，不能传 success=true 直接成为成功历史。Guest 提交的结果须绑定执行凭证与 attempt，并与运行时终态、退出码和必需报告相符；断连/报告缺失返回未知或对应失败原因，不伪造结果。

history 是 append-only 业务审计。开始、完成、取消、修正说明通过新事件记录；列表可以有可重建的聚合投影，但不能改写原始事实。重复终态事件用唯一 attempt/event key 去重。历史中的错误由新的纠正事件关联，不删除失败后伪装第一次成功。数据保留/依法删除通过受控 retention 流程处理，并保留允许保留的删除审计，不开放普通 history PATCH 成功接口。

成功只证明该 input、profile、build、参数和 target 版本下的该次运行成功，不证明任意新版本可复用。last_used、last_success_at 用于显示/候选排序；只在当前 Project/task/scope/role/target 范围内统计，不能写入另一个任务的默认绑定。

## 12. 页面和操作要求

Project 列表支持 project_kind、owner、来源/identity、最后 durable checkpoint、有效环境数、最近任务及测试结果。无 Git 项目不显示伪造分支；替换为 source manifest/suite revision。

Project Detail 必须包含身份与来源、环境绑定、版本化参数、使用历史、测试目标、套件与矩阵、工作区/checkpoint 页面。环境绑定表按 task/scope/role/target 展示，一行对应一条绑定；支持授权的新增、复制成新 revision、绑定/取消绑定、设定对应任务默认、归档、校验和回滚到已有 revision。不能提供会覆盖所有任务的含糊“使用最近镜像”按钮。

新会话展示项目匹配证据、原/新绑定冲突、实际复用 profile/build、需要复核的差异、输入版本和预计增量。已有效的自动流程直接执行；用户只在歧义或需改变既有选择时作具体选择。

History 页面只读，按任务、profile、target、browser 和结果筛选；可以从历史复制新的执行配置，但显式显示“创建新计划”，不把历史记录改成默认绑定。测试矩阵以 cell 展示实际浏览器/版本/环境、attempt、耗时、断言与基础设施状态、日志和受鉴权产物。

## 13. 可执行验收设计

examples/project-environment-cases.json 是合成 specification vectors。实现者必须把每个向量绑定到服务层/数据库/RuntimeAdapter/真实浏览器测试驱动，执行后另存报告；此 JSON 的存在或 JSON 解析通过不代表产品测试通过。

验收驱动需支持：隔离 tenant/principal fixture、注册 connector/identity、插入不可变 profile/build 探测证据、创建真实或受控 backend test double、冻结时钟、修改 manifest、撤销权限、注入存储错误、运行浏览器并收集独立报告。单元测试可以使用 test double；标记为真实运行的端到端用例必须使用受测 E2B/Firecracker 后端与真实浏览器，不得用 mock 代替证据。

每条用例具备 given、when、then 和 evidence_required；执行报告至少含 case_id、测试层级、实际 backend/version、开始结束时间、结果、产物路径及失败原因。JSON 向量的 case_id 必须能追溯到测试报告；未执行应明确 not_executed 或 environment_blocked。

必须覆盖：

1. Git、目录、archive、artifact、target_only 项目及五类身份线索，包含 ACL、撤销、复制、同名/同 hash/同 URL 的反例。
2. 显式项目与 Session 冲突返回 binding_conflict；CAS 切换保留原 dirty Workspace。
3. 一项目绑定多个任务及多个浏览器；历史最近成功不能改变不同 task/role 默认。
4. 指纹有效的新会话复用；lockfile/profile/browser/target/policy 变化返回 needs_revalidation 或明确阻止。
5. 锁定 provider build、工具链及 profile revision；移动 tag 不改变已锁定计划。
6. 同镜像并行使用不同语言版本，进程环境和 Workspace 独立；未知组合不能直接标记已测试。
7. 无 Git suite 增量同步、第二会话恢复、删除 Sandbox 后保留 suite/绑定/history。
8. Chromium、Firefox、WebKit 等已声明能力实际执行；品牌浏览器/OS 不满足时不能伪装通过。
9. 凭证与认证状态隔离、目标范围、部分失败/重试/取消与失败证据。
10. 保存失败、lease/fencing、TTL 清理和 history 重投，保持原有持久化不变量。

## 14. 相关规范及已核查的官方依据

- 项目持久化、独立写盘、checkpoint/RPO/fencing：PROJECT_WORKSPACES.md。
- 镜像属性/多版本匹配：ENVIRONMENT_CATALOG_AND_SELECTION.md；浏览器矩阵与远端 WebDriver：E2E_TESTING.md；运行时适配：RUNTIME_PROVIDERS.md。
- Git 来源证据、增量同步与 dirty 状态：GIT_IDENTITY_AND_SYNC.md。
- 统一字段及工具封装：DOMAIN_CONTRACTS.md、API_SPEC.md、contracts/mcp-tools.json。
- [P1] Playwright Browsers：版本与 browser binary 耦合、engine/channel、WebKit/正式 Safari 边界：https://playwright.dev/docs/browsers
- [P2] Playwright Projects：同套件多浏览器、多配置执行：https://playwright.dev/docs/test-projects
- [P3] Playwright Authentication：认证状态敏感性、并行账号/状态隔离：https://playwright.dev/docs/auth
- [E1] E2B Runtime README：API/orchestrator/envd 与模板/持久能力概览：https://github.com/e2b-dev/runtime/blob/main/README.md
- [E2] E2B 官方 OpenAPI：template/build/tag 的区分：https://github.com/e2b-dev/e2b/blob/main/spec/openapi.yml

检查日期：2026-12-10。上述链接只支持其对应软件行为；ProjectIdentity、环境绑定/历史、计划冻结和本产品选择规则属于本项目设计，不能描述成 E2B 或 Playwright 已提供同名业务功能。上游 main 可变化，真实部署必须锁定发布版本并保存能力测试证据。
