# 前端产品与精美模板规范 v3

## 1. 模板选型必须落地

优先使用 shadcn/ui 官方 `dashboard-01`（sidebar/charts/data table）和 Sidebar Blocks 作为真实组件基础，React + TypeScript + Vite + Tailwind + TanStack Query/Table + Lucide + Recharts/ECharts。官方示例可能使用其他React框架文件布局；应适配Vite路由/导入，而不是原样放入无法构建的app目录。记录所用模板源URL、版本/commit和许可证，保留第三方NOTICE。

参考：https://ui.shadcn.com/blocks 。模板是实现依据，不是交付静态截图的替代物。

## 2. 视觉规范

中文优先、关键工程状态保留英文简称，提供主题切换。桌面宽屏布局、移动端可折叠导航；字体使用系统中文+Inter兼容fallback，monospace用于ID、数值与代码。基础字号14px，主内容最大宽度可随数据表扩展；8px间距系统，边框1px，卡片8–12px圆角。

建议品牌色靛蓝，深色Sidebar、浅色内容与完整深色主题。success绿色、warning琥珀、error红、progress蓝、unknown灰；颜色配文字，不能只有色点。避免营销式大渐变背景、过大统计数字和全页彩色卡片。

## 3. 导航与路由

| 导航 | 路由 | 核心界面 |
| --- | --- | --- |
| 总览 | /overview | Host/计算/持久数据/失败任务汇总 |
| Projects | /projects、/projects/:id | 项目、仓库、Git、工作区、知识、会话历史 |
| Sessions | /sessions、/sessions/:id | 当前绑定、会话恢复、关联任务和保存状态 |
| Workspaces | /workspaces、/workspaces/:id | 工作副本、dirty、checkpoint、容量与保留 |
| Agent Tasks | /agent-tasks、/agent-tasks/:id | 列表/看板、并行任务、执行步骤、diff/test |
| Knowledge | /knowledge | 项目结构、依赖、检索、版本和索引状态 |
| Hosts | /hosts、/hosts/:id | 资源、健康、能力、维护 |
| Sandboxes | /sandboxes、/sandboxes/:id | 实例、生命周期和实时调试 |
| Templates | /templates | 镜像/预热模板、构建、发布 |
| Snapshots / Volumes | /snapshots、/volumes | VM快照、代码checkpoint、持久盘类型分开 |
| Network / Ports | /network-policies、/ports | 策略/预览地址/授权 |
| Lifecycle / Operations | /lifecycle、/operations | 期限、任务、重试、清理 |
| MCP | /mcp | endpoints、协议版本、工具Schema、调用审计 |
| 环境目录 | /image-catalog、/environment-profiles | 多属性、多版本、已验证profile、provider产物 |
| 项目环境档案 | /projects/:id/environments、/projects/:id/environment-history | 任务/模块/角色绑定、使用历史、配置diff |
| 测试管理 | /test-plans、/test-runs、/test-runs/:id | 目标、矩阵、队列、cell/attempt、产物与覆盖 |
| 运行提供方 | /runtime-providers、/browser-providers | 版本、探测、能力、受控端点 |
| Admin | /tenants、/users、/api-keys、/audit、/settings | 身份、RBAC、配额、审计 |

顶部固定Project Switcher、当前Session、搜索、Host连接状态和通知。列表有服务端分页/筛选/排序/列显隐；不因数据显示Unknown而使用Demo兜底。

## 4. 项目导入和识别向导

提供 Git URL、本地授权目录（CLI/IDE Connector）、上传归档/资产、无源码测试项目、空项目五类入口。非 Git 不要求填写虚构仓库地址；先选择项目用途，再显示相关信息。

步骤：

1. 显示识别到的origin/upstream/fetch/push地址和host；凭证脱敏。
2. 分开显示“平台项目匹配”和“远端访问状态”，例如：平台已保存，远端权限待配置。
3. 候选项目卡片显示tenant、owner、仓库、最近checkpoint和匹配依据；无权项目完全不出现。
4. 显示分支、commit、staged/unstaged/untracked/排除文件计数。
5. 同步预览：要传输文件/字节、复用对象、删除、重命名、冲突；不变文件不上传。
6. 选择继续已有工作区或创建独立副本；多个含修改的工作区不能自动随机选择。
7. 显示导入校验、durable checkpoint、模板准备、VM启动、Workspace ready的分步状态。

切换项目必须保留原工作；打开新会话默认展示“继续上次保存的工作 / 从指定分支新任务”。浏览器没有本地目录权限时解释需要Connector或上传，不假装已经扫描电脑。

## 5. Project详情

Overview显示项目、来源仓库、多仓库挂载布局、分支、版本、持久占用、最后保存/备份和运行中任务。

Tabs：Files、Branches/History、Changes、Workspaces、Sessions、Tasks、Knowledge、Sync、Storage/Retention、Environments、Environment History、Test Targets、Test Plans、Settings。Git 专属视图仅在存在 Git source 时展示；项目 Files/测试资产和历史始终可用。

重要组件：

- Remote状态徽标：Access OK / Auth Needed / Unreachable / Empty / Ref Missing。
- Workspace保存状态：修改未保存、本地已保存、同步中、已持久化、失败；显示最后成功时间与RPO。
- Diff双栏、binary提示、staged/unstaged标签；支持文件搜索、重命名/删除标志。
- Merge面板显示source基线、target tip、冲突、测试结果；保存/commit/merge/push按钮分别说明范围。
- 项目存储删除与Sandbox删除使用不同文案和对象确认，默认保留项目工作区。

## 6. Agent任务与调试工作台

任务列表/看板：Pending、Preparing、Running、WaitingInput、Saving、Completed、Failed、Cancelled。每个任务展示Agent来源、固定基线、Workspace、Sandbox、进度事件、成本/资源耗时（有真实来源才显示）。

详情工作台采用可调整分栏：左侧文件/结构，中间Monaco代码或Diff，下方xterm.js终端/测试/调试控制台，右侧资源、步骤和保存状态。所有运行与调试发生在Guest。

至少Go/Delve与Python/debugpy DAP工作流：创建调试会话、launch/attach、断点、continue/step、线程/栈/变量、停止；调试socket经鉴权代理，不直接暴露公共Host端口。适配器不可用显示准确原因。

端口预览使用带scope和过期的链接，显示访问控制、目标Guest端口、状态和撤销；不要用永久无认证公网URL作为默认。

## 7. 原基础设施页面完整保留

Overview：CPU/内存/磁盘/网络真实趋势、创建/恢复耗时、即将回收、持久数据增长。
Host：KVM、CPU/NUMA可选、内核、二进制版本、Guest能力、VM数量、Cgroup/网络诊断、Drain/Maintenance。
Sandbox列表：name/project/session/task/host/resources/PID/Guest状态/Workspace状态/TTL。
Sandbox详情：Overview、Lifecycle、Resources、Console、Processes、Files、Storage、Network、Snapshots、Logs、Events。

生命周期时间轴按 Provider 真实语义区分 Paused（resident）、Hibernated（已保存并释放计算）、Stopped、Unknown、CleanupFailed。E2B 原始 paused 映射 Hibernated，并单独显示原始状态和持久性证据。创建API accepted不能立即显示Running。

Templates包含构建日志、软件清单/lock、内核/Guest Agent/Firecracker兼容性和发布版本；Snapshot表按VM运行快照、Workspace检查点、模板三个类别过滤。

## 8. 知识库界面

显示索引基线revision/checkpoint、indexer版本、更新时间、过期状态和任务。搜索命中显示文件、符号、位置、版本、excerpt及来源。AI生成摘要有标识，不能冒充静态解析的精确调用关系。用户可查看/删除索引，不影响源代码。当前任务dirty工作区内容仅在该任务授权范围可见。

## 9. 生命周期表单

最大运行预算（连续或累计明确）、idle有效活动定义、Pause/Hibernate/Stop/Delete动作、绝对删除时间、提醒、Workspace保留和备份策略。给出可读执行预览：何时停止计算、保留哪些数据、何时真正删除数据。计时显示UTC存储对应用户时区；浏览器倒计时只展示，后台执行调度。

## 10. 实现验收

每路由有loading/empty/error/unknown/stale/permission-denied。桌面1440与移动390像素截图验证布局；键盘可操作、焦点管理和颜色对比合格。导入、恢复、并发任务、merge冲突、自动回收均通过真实API。Demo仅显式开发模式，不与生产数据混合。长任务能断线重连，不刷新丢进度。

截图和UI测试是产品实现交付物，本规格包本身不声称已附可运行前端模板。

## 11. 项目环境档案页面

环境表一行是一个任务上下文绑定：模块/scope、task_kind、role、target、profile/revision、语言/工具选中版本、镜像摘要、验证状态、上次运行、复用策略。支持新增、复制成新配置、查看修订差异、显式设为该上下文默认、归档；这些动作不覆盖其他行。

侧栏显示安装版本全集和本 profile 实际启用版本，用“已安装 / 本次启用 / 已验证组合”区分。选择说明按输入来源、命中绑定、失效原因、最终计划展示；不把 AI 信心分数当已验证。过期指纹显示具体文件/版本变化，用户只处理必要变化。

新会话启动卡片显示项目、任务、目标、代码 checkpoint、环境 profile/build、是否自动复用；上下文歧义时列出可授权选项，已确定时直接执行。浏览器 localStorage 可缓存外观偏好，不能成为项目环境的唯一保存位置。

历史表支持 task/scope/profile/build/结果筛选；详情比较 requested 与 observed，提供“以此配置新建运行”。该按钮创建新 plan 并再验证，不修改历史。只读历史不出现编辑 success 的入口。

## 12. E2E 产品页面

创建向导：选择“网站/服务测试项目” → 命名 Project → 保存测试 suite/上传资产或编写测试步骤 → 目标环境与认证引用 → 浏览器矩阵 → 执行参数 → preview。已有测试项目新会话直接找回这一配置。

矩阵编辑器用表格而非自由文字：浏览器引擎/品牌/版本、OS/arch、viewport/模拟设备、locale/timezone、required、使用profile。高级配置包含 max_cells/parallelism_limit、timeout/retries、app/test/dependency 组件与依赖。实时展示预计组合数量，超限无法提交；支持明确 include/exclude。

preview 表逐 cell 显示支持度、固定镜像/框架/实际浏览器预期、目标、资源、队列与不支持原因。Windows/macOS真实浏览器显示外部 BrowserProvider；Linux WebKit 标“WebKit on Linux”，不能用 Safari Logo 配“Safari 已覆盖”。模拟设备加“模拟”文字。

运行详情顶部：run/plan revision、目标版本、coverage_complete、必测通过/失败/阻塞/未跑、原始失败与 flaky、耗时。主体矩阵按组合显示 queued/running/result；点击 cell 展开 attempts、日志、截图、录像、trace、网络/控制台摘要和实际环境版本。取消提示清理中的子组件；不能在父状态取消后假定远端浏览器已释放。

产物查看器在隔离域中加载不可信 HTML/trace，下载经授权，明确过期时间。矩阵桌面二维展示；移动端按浏览器/OS分组卡片，保留必测、阻塞和版本信息。视觉延续 shadcn dashboard，使用紧凑信息层级与可访问控件。

## 13. v3 UI 验收

同项目至少三种环境同时可见；刷新/换客户端仍从服务端恢复。无 Git 测试项目创建无需跳过红色必填仓库框。两种矩阵方案（同镜像多浏览器、多镜像）都能操作。一个必测 cell 不支持时总览不出现“全部通过”。无权限、空产物、凭证失效、环境需复核、provider离线、重试flaky等均有真实状态，且所有按钮调用实际API。
