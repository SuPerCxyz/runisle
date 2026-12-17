# Git 与项目环境验收向量

按原始 32 个 Git 场景与 48 个项目环境场景逐项核对。表中「已验」指所述行为有对应执行证据，「部分」说明已验的边界与缺口，「未通过」指已实测且结果与要求不符，「待验」表示缺少该场景的业务证据。协议夹具、真实数据库、真实浏览器和真实 Guest 在证据列分别标明。用例定义、原始输入与期望结果见 [Git 向量](../examples/git-resolution-cases.json) 和 [项目环境向量](../examples/project-environment-cases.json)。

## Git、工作区与持久化

| ID | 状态 | 已执行的行为与证据范围 |
| --- | --- | --- |
| GIT-001 | 已验 | 管理登记的 HTTPS、精确 SSH 地址和经验证的 GitHub 身份按稳定 ID 匹配，仍须项目授权。[仓库身份测试](repository-aliases.md) |
| GIT-002 | 已验 | 登记 SSH 端口 2222 后 2223 仍无匹配。[仓库身份测试](repository-aliases.md) |
| GIT-003 | 已验 | 在真实 Git 工作树登记仅路径大小写有别的两个 SSH URL。Connector 保留两种原始路径，MCP 分别查询两个地址均返回 `unknown`，未选择或合并项目。 [业务测试](../internal/httpapi/git_remote_choice_integration_test.go) |
| GIT-004 | 已验 | 未登记 SSH alias 保持 unknown，提示由管理员登记。真实 Chromium 验证登记、修改、撤销及撤销后无匹配。[仓库身份测试](repository-aliases.md) |
| GIT-005 | 已验 | 真实 Git 客户端展开 URL rewrite，分别采集并脱敏 fetch 和 push 地址。[Connector](connector.md) |
| GIT-006 | 已验 | 上下游以不同稳定 ID 登记，fetch 目标存在多个候选时消歧，push 地址不参与识别。[仓库身份测试](repository-aliases.md) |
| GIT-007 | 已验 | 同一用例从临时 TLS 父仓只读取引用，审批后仅向独立分叉仓发布一次，检测和自报确认均不能写入。另一租户无可见候选。[父仓与分叉](connector-transfers.md#git-007) |
| GIT-008 | 已验 | 未设追踪 remote 的真实工作树保留 origin 和 upstream。MCP 项目解析和会话打开均返回歧义，未创建工作区或 Sandbox。显式选取已授权项目后可解析该项目。 [业务测试](../internal/httpapi/git_remote_choice_integration_test.go) |
| GIT-009 | 已验 | 空 Git 仓库的真实 upload-pack 广告经回环 TLS 返回 `accessible_empty`。[探测测试](../internal/platform/repository_probe_test.go) |
| GIT-010 | 已验 | 有分支的仓库查询缺少的 ref 得到 `ref_not_found`。[探测测试](../internal/platform/repository_probe_test.go) |
| GIT-011 | 已验 | 受控 TLS 服务的私库 404 得到 `auth_required_or_not_found`。[探测测试](../internal/platform/repository_probe_test.go) |
| GIT-012 | 已验 | 受控上游超时返回 unreachable，离线解析同一项目并从保存的检查点打开独立工作区。[仓库身份测试](repository-aliases.md) |
| GIT-013 | 已验 | PostgreSQL 持久化同一 GitHub API 夹具验证的仓库到两个授权项目。服务返回 `ambiguous` 与两个候选，未产生 Sandbox 创建操作。 [身份测试](../internal/platform/project_identities_integration_test.go) |
| GIT-014 | 已验 | 其他租户用相同 URL 查询没有候选，也不返回项目元数据。[仓库身份测试](repository-aliases.md) |
| GIT-015 | 已验 | REST/MCP 已绑定会话遇到其他显式项目返回冲突；独立 CAS 改绑保留旧工作区。[会话](sessions.md) |
| GIT-016 | 已验 | 已绑定的会话接收另一条已验证远端地址返回 binding_conflict 与 BINDING_CONFLICT，原绑定不变。[仓库身份测试](repository-aliases.md) |
| GIT-017 | 已验 | 未发布提交使用受控 Git pack 导入，下载后重建同一 HEAD。[Git 来源](git-connector-source.md) |
| GIT-018 | 已验 | 两个独立 Native Guest 核对 Git 提交、分支、暂存区、未提交修改、新文件、删除及忽略规则。新 Session 恢复保存状态，经 REST/MCP 导出并在离线 Guest 验证 bundle。 [Guest](guest-workspace-checkpoint.md) |
| GIT-019 | 已验 | 合成无 remote Git 仓库登记到独立平台项目。保存 manifest 和 Git 对象，HEAD 前移后只传新增包内容。[Connector 测试](connector-identity.md) |
| GIT-020 | 已验 | 普通本地目录经清单上传到新项目，通过注册身份在第二会话读取。[Connector 测试](connector-identity.md) |
| GIT-021 | 已验 | 请求携带客户端本地路径返回 LOCAL_SOURCE_UNAVAILABLE，控制面没有读取工作站文件。[Connector 测试](connector-identity.md) |
| GIT-022 | 已验 | 旧 generation 或项目版本不能覆盖新版本，工作区与合并入口验证 CAS。[存储](workspace-storage.md) · [合并](workspace-merge-knowledge.md) |
| GIT-023 | 已验 | 缺块上传不发布新聚合版本。先前确认的来源仍可访问，删除通过显式变更提交。[存储](workspace-storage.md) |
| GIT-024 | 已验 | 双 Host 夹具中原写者仍存活，租约过期并断开控制通道。REST、MCP 均拒绝重挂同一读写卷，返回 `ATTACHMENT_UNCERTAIN`，保留旧写者与 epoch，原沙箱未就绪。[持久卷](local-volumes.md) · [双节点](native-two-hosts.md) |
| GIT-025 | 已验 | 同一 Git 项目创建两个真实并行 AgentTask。两台 Guest 的工作区、写租约、分支、索引和同名文件互相独立。核对两个不同 inode 的 ext4 工作盘、两个 VMM 的打开文件和保存摘要。[实机证据](native-agent-git.md) |
| GIT-026 | 已验 | 从确认版本完整物化到独立工作区，实测后续修改不影响另一份文件。[Guest 检查点](guest-workspace-checkpoint.md) |
| GIT-027 | 已验 | 两个 worker 争用，导出被阻塞至期限。计算终止，旧检查点仍为 saved_local，保存状态 failed，隔离盘标记 SAVE_FAILED_RETAINED。真实 Native 另验停机保留盘。[到期保存](automatic-checkpoint.md) |
| GIT-028 | 已验 | 目录改名后恢复同一项目，客户端未重传。计量夹具记录两次独立 Guest 导入各 3072 字节，真实 Native 另验新会话内容。[Connector 测试](connector-identity.md) |
| GIT-029 | 已验 | 服务端身份夹具确认同 ID 的新地址及历史别名，版本过期拒绝更新。[仓库身份测试](repository-aliases.md) |
| GIT-030 | 已验 | 已存 URL 被另一稳定 ID 复用返回 REPOSITORY_IDENTITY_CHANGED，不合并，也不覆盖旧代码。[仓库身份测试](repository-aliases.md) |
| GIT-031 | 已验 | 来源和工作区两条路径各拒绝 14 类越界，Git 清单另拒绝 3 例，均返回 `WORKSPACE_PATH_VIOLATION`。项目修订和代次不变。[路径检查](connector-transfers.md#git-031) |
| GIT-032 | 已验 | 保存前缺块、事务失败或最终 fence 失效均不能发布部分版本。最后确认的检查点与当前代次分别查询。[存储](workspace-storage.md) · [Guest 检查点](guest-workspace-checkpoint.md) |

## 项目身份、环境与测试执行

| ID | 状态 | 已执行的行为与证据范围 |
| --- | --- | --- |
| PE-001 | 已验 | 已登记非 Git 目录在两个独立会话复用固定项目和 profile 修订。真实 Jailer 与 Chromium 实测上传 6/0/3 字节，新工作区恢复原检查点文件。[Connector 测试](connector-identity.md) |
| PE-002 | 已验 | 改名后原授权根和来源仍匹配，同一项目返回。替换授权根、改挂符号链接及硬链接读取均被拒绝。[Connector 测试](connector-identity.md) |
| PE-003 | 已验 | 跨主体、复制凭据、替换 Connector ID、复用不同用途的证明与撤权重放均拒绝。[Connector 测试](connector-identity.md) |
| PE-004 | 已验 | 两个同名、内容一致的项目按受签清单选定，REST 和 MCP 返回同一身份。跨租户和无权限成员看不到候选。[签章验收](project-signatures.md) · [身份测试](../internal/httpapi/project_manifest_identity_integration_test.go) |
| PE-005 | 已验 | 签章篡改、替换绑定公钥及已撤销回执重放均无法选中项目。名称仅能给出弱候选。没有派发沙箱或远端写入。[签章验收](project-signatures.md) · [身份测试](../internal/httpapi/project_manifest_identity_integration_test.go) |
| PE-006 | 已验 | 经受信 Ed25519 测试注册表交换并绑定 suite 到目标项目，REST/MCP 找回同一项目。用例没有进行网络目标探测，project_resolve 不返回远程探测字段。[签章验收](project-signatures.md) · [身份测试](../internal/httpapi/project_manifest_identity_integration_test.go) |
| PE-007 | 已验 | 自报 suite ID 与未登记证明均不能选中项目或创建沙箱。拒绝跨用途的应用签章、过期声明与旧 nonce。[签章验收](project-signatures.md) · [身份测试](../internal/httpapi/project_manifest_identity_integration_test.go) |
| PE-008 | 已验 | Ed25519 声明按签发命名空间、主体、应用和项目绑定。URL 变化保持原项目，不会自动取得目标验证、执行或推送权限。[外部签发方](application-identities.md) |
| PE-009 | 已验 | 真实 PostgreSQL 验证同一 provider 仓库的两个可见项目保留独立 ID、返回歧义且没有创建 Sandbox。撤销一个项目的身份后，另一项目的独立证明仍有效。仓库核验用 GitHub API 夹具。 [身份测试](../internal/platform/project_identities_integration_test.go) |
| PE-010 | 已验 | 同名、相同空内容的项目有不同 ID 和独立授权身份，manifest 撤销保留原项目。[环境与身份](environments.md) |
| PE-011 | 已验 | 同一 URL 的两个项目及目标身份独立。直接以 URL 作为提示被拒，仅提供 URL 指纹时两租户的查询均不选定项目、不自动执行。账号认证隔离见 PE-035。[服务层验收](browser-environment-vectors.md) |
| PE-012 | 已验 | 跨租户登记被拒，并且使用已登记 manifest 与测试套件指纹解析均无项目候选。 [身份测试](../internal/httpapi/project_manifest_identity_integration_test.go) |
| PE-013 | 已验 | 显式项目与既有业务 Session 绑定冲突；旧项目和工作区可继续访问。[会话](sessions.md) |
| PE-014 | 已验 | REST 保存草稿后以 MCP 切换主项目，检查旧版本拒绝、审计、旧工作副本摘要及 390 像素界面未保存提示。 [环境验证](environment-vectors.md) |
| PE-015 | 已验 | 同一版本发起并发改绑，仅一项成功。旧版本返回 `STALE_VERSION`。[会话](sessions.md) |
| PE-016 | 已验 | 同一项目 Go 单测与 Node 测试运行器独立绑定，后续 Python 成功记录没有改变二者。 [环境验证](environment-vectors.md) |
| PE-017 | 已验 | 同级匹配绑定返回待选择，实际运行历史不会解除歧义。[环境](environments.md) |
| PE-018 | 已验 | `api` 与 `api-old` 依路径片段匹配，不能继承相似前缀的绑定。[环境](environments.md) |
| PE-019 | 已验 | 非 Git 套件绑定明确获准的隔离目标，两个独立业务会话命中同一 profile 修订且四项就绪，硬期限后真实 Jailer 来宾恢复客户端上传 0 字节。依赖明确的策略与授权，来宾仍禁网。[目标与套件](native-suite-retention.md#pe-019-已授权目标与环境复用) |
| PE-020 | 已验 | 普通 Go 源文件改变后依赖指纹与绑定可复用，新计划固定新的聚合版本。[环境](environments.md) |
| PE-021 | 已验 | 逐个修改八种锁文件，依赖指纹改变返回 `needs_revalidation`，历史成功未触发执行。 [环境验证](environment-vectors.md) |
| PE-022 | 已验 | Profile 更新产生新修订，先前修订、固定计划与运行历史仍可读。[环境](environments.md) |
| PE-023 | 已验 | 最佳作用域只剩指向归档 Profile 的绑定时返回 `blocked`，既有运行历史保持可访问。[环境](environments.md) |
| PE-024 | 已验 | 撤销固定计划项目授权后，新请求与旧幂等重放均受阻，无操作、沙箱、计划和工作副本新增。 [环境验证](environment-vectors.md) |
| PE-025 | 已验 | TestTarget 配置版本变化后旧预览启动被拒，项目和原运行仍可查询。[矩阵](test-matrix.md) |
| PE-026 | 已验 | 专用 E2B Embed 的 A/B 构建与可移动别名实测，已排队 A 经跨服务重放仍命中 A，新增请求命中 B，错版禁止执行和 PTY。[产品验收](e2b-alias.md) |
| PE-027 | 已验 | Guest 实际工具版本与计划不符时启动失败，保留实际探测记录。[环境](environments.md) |
| PE-028 | 已验 | 同一只读根镜像并行激活 Go 1.24.0 与 1.25.0，实际 PATH、GOROOT 和版本分别匹配，全局配置前后摘要相同。独立 Git 工作区、写租约、分支与检查点通过验证。[Git 任务](native-agent-git.md) · [目录任务](native-toolchains.md) |
| PE-029 | 已验 | 接口夹具验证同一构建的 Node/pnpm 组合。已安装且分别测过的 Node/Python 无联合证据，返回 `needs_revalidation`。 [环境验证](environment-vectors.md) |
| PE-030 | 已验 | 真实 Jailer 套件仅上传变更的 `test-a.spec.ts` 21 字节，核对缺块预检、两份清单与项目 ID。 [Native 验证](native-suite-retention.md) |
| PE-031 | 已验 | 未完成上传保留原 manifest。只有已校验的显式删除才进入新版本。[存储](workspace-storage.md) |
| PE-032 | 已验 | 非 Git 测试资产在 `kvm2` 跑过 Chromium、Playwright Firefox 和 WebKit，核验引擎版本、独立工作区和产物。[单镜像](native-test-run.md) · [多镜像](native-dag.md) |
| PE-033 | 已验 | Linux WebKit 已有能力证据。请求未配置的 Safari/macOS 时，REST 和 MCP 均返回 `blocked`、`BROWSER_ENDPOINT_NOT_CONFIGURED`，没有计划或任务。未实际运行 Safari。[诊断验收](browser-environment-vectors.md) |
| PE-034 | 已验 | 合成 Guest 返回旧版 Playwright 回执后，Chromium 探测证据失效，REST 与 MCP 均要求 `needs_revalidation`，没有创建工作负载。[诊断验收](browser-environment-vectors.md) |
| PE-035 | 待验 | 两个目标、两个授权账号、浏览器状态和服务端数据的完整独立性，含日志及 checkpoint 中的秘密排除。 |
| PE-036 | 未通过 | 锁定 Chromium 的页面跳转测试中，第二个受控回环端口实际收到 8 个请求，预期为 0。该版执行器只限受信隔离实验。[页面证据](native-test-run.md#0060-跳转约束未通过) · [WebDriver 管理端约束](webdriver.md) |
| PE-037 | 已验 | 实测矩阵汇总保留 Chromium 通过、Firefox 失败和 WebKit 未尝试三个结果。REST 与两种 MCP 协议均返回 `failed` 及 `all_passed=false`。本项使用合成 Guest。[服务层验收](browser-environment-vectors.md) |
| PE-038 | 已验 | PostgreSQL 产品路径验证自动新建 attempt、独立工作区、重试通过与原失败保留。框架内部 retry 在真实 Chromium 中独立计量。[TestRun](native-test-run.md) · [分片](native-dag.md) |
| PE-039 | 已验 | 客户端提交成功历史被拒，历史行数维持原值。[环境](environments.md) |
| PE-040 | 已验 | 服务层重投同一终态，核对数据库唯一性、原有历史和版本，原绑定未改变。 [环境验证](environment-vectors.md) |
| PE-041 | 部分 | 三个绑定与四条历史在硬期限释放后逐条保留。新会话独立运行，真实 Guest 逐文件读回，客户端上传 0 字节。检查点为 `saved_local`，仍缺 durable 前提。 [Native 验证](native-suite-retention.md) |
| PE-042 | 已验 | 自动保存中断后核对 `SAVE_FAILED_RETAINED`、停机回执、保留的唯一工作盘与旧 TAR 字节。采用 Native 接口夹具及实际控制面对象。 [环境验证](environment-vectors.md) |
| PE-043 | 已验 | 真实 Guest 从固定来源完整复制，产生独立可写 Workspace；一份修改、删除和新建不改变另一份文件。[Guest 检查点](guest-workspace-checkpoint.md) |
| PE-044 | 已验 | 真实数据库与 Guest 夹具中，旧写者未确认退出，工作区租约已过期。REST/MCP 重挂均返回 `ATTACHMENT_UNCERTAIN`，原工作区未就绪，允许从原检查点恢复到独立副本。[工作区争用](workspace-attachments.md) · [双节点](native-two-hosts.md) |
| PE-045 | 已验 | 多角色各自选定不可变组件计划，`kvm2` 三个 Guest 验证应用、依赖和运行器路由及回收。[多镜像](native-dag.md) |
| PE-046 | 已验合同 | Go 在线校验器运行 `path_without_source` 负例，拒绝缺少 source ID 的路径绑定。[合同回归](../contracts/flows_test.go) |
| PE-047 | 已验合同 | Go 在线校验器运行 `two_environment_selectors` 负例，拒绝环境选择器与旧模板字段同时出现。[合同回归](../contracts/flows_test.go) |
| PE-048 | 已验 | 合同拒绝目标项目的 Git remote 模式；真实 PostgreSQL 上非 Git 会话拒绝 remote ref，保存版本模式可用。[合同回归](../contracts/flows_test.go) · [会话](sessions.md) |

## 复验入口

- `go test ./contracts -run '^TestPublishedMCPFlows$' -count=1 -v` 直接运行控制面使用的 Go 校验器。两个公开流程共 38 个有效输入、17 个无效输入和 13 个输出示例。该命令校验输入输出形状。
- `bash scripts/test-control-plane.sh` 使用真实 PostgreSQL 运行 Connector、REST、MCP、Workspace 与状态机回归。实机用例的环境前置、版本与复验命令分别见上表链接的专项报告。
- `bash scripts/test-native-playwright.sh dag-shards` 在具备 KVM 的节点验证并发分片的真实操作重叠、产物字节与覆盖缺口。其余运行入口见[产品总验收](acceptance.md)。
