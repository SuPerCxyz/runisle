# 验收矩阵与执行证据

下列均为待实现产品必须执行的测试，不是本规格包已经通过的实机结果。构建者记录日期、commit、环境、命令、结果、日志/截图路径。任何模拟测试必须标Mock。

## A. 用户最关心的跨会话闭环

1. 使用一个小型Go项目，包含已提交文件、staged修改、unstaged修改、untracked文件和删除。
2. 用户授权本地Connector目录，发现remote、分支、HEAD和工作状态；上传第一次必要内容。
3. 创建Project与Session A，通过session_open准备Workspace A和Sandbox。
4. Web和MCP分别执行Guest内`go test`，改一处文件并保存checkpoint。
5. 删除Sandbox，验证VMM/netns/TAP/cgroup/临时盘回收，Project与Workspace字节仍在。
6. 创建Session B，使用同仓库另一URL形式或显式Project；按continue_workspace恢复A的检查点。
7. 对比文件hash、index/staged/unstaged/untracked、删除标记，确认内容与恢复点一致。
8. 记录上传日志：无变化的客户端文件没有再次上传；后端materialize拷贝/下载另计，不承诺零IO。
9. 修改一个文件后重试，日志只出现增量内容+元数据；发生冲突时不覆盖任一版本。
10. 远端断网后继续明确已保存revision，UI显示Remote Unreachable和所用版本。

## B. 仓库身份与同步

| 编号 | 场景 | 必须结果 |
| --- | --- | --- |
| G01 | HTTPS/SSH/尾部.git指向已验证同一provider repo | 关联同Repository，但多个Project仍需选择 |
| G02 | Fork的origin与upstream | 不合并成同一写目标 |
| G03 | 自托管路径大小写/非默认端口/SSH alias | 未验证不误合并，保留实际endpoint差异 |
| G04 | remote不存在、多个fetch/push URL、URL rewrite | 返回明确结果，不能硬编码origin |
| G05 | 私有库无凭证、超时、空库、指定ref不存在 | 分类而非全部标not_found |
| G06 | 同remote在不同Tenant | 不泄漏项目存在或复用可写数据 |
| G07 | 同repo同branch但不同dirty overlay | 生成独立Workspace，不把branch当工作副本ID |
| G08 | 未推送commit、detached HEAD、未出生branch | 保存可恢复基线；不假设origin已有对象 |
| G09 | rename/delete/binary/symlink/可执行位/Unicode路径 | manifest和恢复语义明确且不越界 |
| G10 | submodule/LFS、浅克隆、稀疏检出 | 准确表达可用内容，缺失对象可恢复/报错 |
| G11 | 同步期间本地文件继续变化、断网 | 不发布混杂或半成品revision，支持重传 |
| G12 | gitignore及secret策略 | 默认排除敏感/缓存内容，排除清单可见 |

另见examples/git-resolution-cases.json，它是合成测试输入，需实现后真正运行。

## C. 多Agent与合并

- 同项目基线创建任务A/B，各有独立盘和分支；一方删改不影响另一方。
- 两任务修改同文件，merge plan显示冲突；目标tip变化后旧plan必须失效。
- checkpoint不是commit、commit不是push；默认流程不发生远端写。
- 同Workspace第二写者被拒；lease过期但旧Host未fence时不重挂。
- task取消/超时清理Guest任务作用域；daemonize孙进程不遗留。
- 重试创建attempt记录，固定输入revision，结果和旧attempt可比较。

## D. 生命周期与持久化

- 短TTL由后端执行；关闭浏览器、重启API后仍到期回收。
- Native Pause仍计Host内存；Native Hibernate在snapshot+磁盘manifest验证后退出并重新认证Vsock。E2B pause映射HIBERNATED，用其envd通道恢复；是否durable另验业务checkpoint证据。
- Snapshot缺失磁盘artifact或CPU/版本不兼容时拒绝，不返回假成功。
- active task保持idle活动租约但不能越过硬期限；metrics/list轮询不延长idle。
- 保存失败遇硬期限：有界停止计算；Native保留受控盘为recovery asset，E2B基于最后确认业务checkpoint/provider保留artifact恢复，不能承诺kill后仍能取内部盘。记录未保存代次和数据窗口。
- Host失联：UNKNOWN，不把猜测写进DELETED；回联对账；fencing防双写。
- 两scheduler重复投递，只有一次有效动作；删除重试不影响Project/Volume。
- 控制面恢复与对象备份restore drill能恢复最后durable revision；报告RPO。

## E. VM/Guest/网络

- 所选Host KVM实际可用、Jailer和权限配置生效。
- Native 验证 Vsock Host CONNECT；E2B 验证 API/envd/代理，分别核验 Guest readiness、token/incarnation。
- 在Guest执行uname、PID/文件标记，证实用户命令未在Host执行。
- 挂Workspace前置配置；MMIO不能热插拔时UI返回需停止重配而非已挂载。
- CPU/Guest内存/Host RSS/磁盘逻辑与实际用量指标区分。
- Guest PID限制独立验证；Host cgroup内存预算覆盖VMM开销。
- 网络默认拒绝路径含IPv6/DNS/元数据；授权Git源可访问；Preview令牌过期失效。

## F. MCP

- 官方SDK客户端验证支持的2026-07-28及legacy2025-11-25路径；不对所有版本硬编码initialize/ping/session header。
- stdio和Streamable HTTP均工作，stdio无非协议stdout。
- 工具schema逐项校验；required、enum、additionalProperties和权限正确。
- session_open→resolve→bind→sync→workspace→VM ready→exec→checkpoint→destroy→新会话restore端到端。
- 无client external session ref时返回可复用平台ID；MCP重连不能丢业务绑定。
- 本地路径但无Connector授权时返回needs_sync/unsupported access，不假装读到代码。
- resources/templates/prompts列表与读取均ACL过滤；tools annotations不能替代授权。
- 未授权merge/push/purge拒绝；已批准策略不要求重复无意义确认。

## G. 前端、调试与知识库

- 所有导航真实路由；模板组件源码和许可证在仓库；主题/响应式截图。
- 同时显示remote可访问/平台已有/同步版本/dirty/save状态，颜色带文本。
- Console/PTY/file manager、Go和Python调试会话、端口预览真实Guest连接。
- 知识索引绑定revision，切分支后展示stale并能重建；命中可回到来源文件。
- 两租户/两个私有任务互相检索不到未授权dirty内容。
- 任务结果日志、测试报告、diff与checkpoint引用可追踪。

## H. 交付报告模板

每个Must需求记录`requirement_id / implementation_path / tested_surface / command / result / evidence_path / remaining_risk`。最后给出真实实现清单、未完成清单、环境阻塞项、启动/登录/导入/会话恢复/MCP配置步骤与源码ZIP。文档检查通过不等于产品测试通过。

## I. 项目多环境档案

| 编号 | 场景 | 必须结果 |
| --- | --- | --- |
| ENV01 | 同项目backend Go、frontend Node、Python单测三配置 | 按scope/task/role分别保存，互不覆盖 |
| ENV02 | 新会话只给项目及任务意图 | 从服务端恢复正确profile、命令、资源和baseline；不重填未变字段 |
| ENV03 | 同镜像有多个Go/Python/Node版本 | 按profile进程级激活，并行任务不串用全局版本 |
| ENV04 | 临时镜像override和失败运行 | 保存历史，但不自动改变默认绑定 |
| ENV05 | 更新依赖锁/profile/target/policy | needs_revalidation，显示差异并生成新plan |
| ENV06 | E2B template tag移动、镜像撤销、产物缺失 | 锁定build不漂移；不支持/撤销拒绝启动 |
| ENV07 | 相同路径前缀web和web-old、同级多候选 | 按路径分量与明确优先级，歧义不猜 |
| ENV08 | 请求配置与实际工具版本不符 | readiness失败，结果保留observed证据 |
| ENV09 | 跨tenant的profile/plan/target/identity | 拒绝且不泄漏对象存在 |
| ENV10 | profile绑定并发更新、旧worker晚到写入 | CAS/epoch阻止覆盖，历史不可手工伪造 |

## J. 非 Git 与浏览器 E2E

1. 无 .git、无产品源码，以suite/assets+staging目标创建target_only项目，平台保存稳定ID和版本。
2. 同URL两个测试项目不自动合并；同项目staging/production两个target不会自动互换。
3. 同镜像三引擎profile和三张镜像分别运行，结果都保留确切build/framework/browser/OS。
4. TestPlan preview固定suite、target、matrix、required cells与component plans；超过max_cells/parallelism_limit/预算按策略拒绝或排队，不无限扩容。
5. app_under_test、test_runner、dependency使用不同镜像/隔离网络；服务就绪与失败清理可观测，跨VM地址不错误使用localhost。
6. 每cell/attempt独立Workspace/browser profile/cookie/账号数据；并行修改和测试状态不相互污染。
7. Linux Chromium/Playwright Firefox/WebKit完整实测；正式Safari通过macOS WebDriver。缺端点显示blocked；限定Linux无法满足Safari返回不兼容，不做WebKit偷换。
8. Playwright包与浏览器/image版本不匹配时在准备阶段阻断并显示原因。
9. 一个必测cell blocked/skipped/cancelled时不可all_passed，coverage_complete单独显示；重试通过仍保留原始失败和flaky。
10. 截图/video/trace/JUnit/console按run/cell/attempt存储；过期/无权访问拒绝，HTML报告不在管理台origin执行脚本。
11. 取消run后所有子任务、测试服务和远端browser sessions按Provider对账释放；未知状态不能伪写已清理。
12. 回收Sandbox、关闭浏览器、换新MCP会话后按项目恢复默认TestPlan/目标/环境和历史，重跑失败组合不用全量重新上传资产。

详见 examples/project-environment-cases.json 和 examples/mcp-environment-e2e-flow.json；这些合成向量本身不是实测结果。

## K. E2B与Native后端

默认E2B部署按固定release验证create/exec/files/pause/resume/snapshot/terminate；Native按独立资源执行原有VMM/Vsock测试。原生Host Agent对E2B资源没有写权限。admin API和内部端口不对普通MCP token开放。E2B Volume只有完成数据面与限制验收后可用；未配置时业务checkpoint materialization仍可恢复代码。

对E2B的provider_paused_expires_at、平台hard_expires_at与delete_at进行边界测试，不能把保留到期误映射为运行硬期限。保存未确认不得提前标durable。无KVM/无外部浏览器端点时保存未执行证据与部署步骤，报告environment-blocked。
