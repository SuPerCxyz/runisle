# RunIsle V4 · 镜像工厂与环境凭据契约

版本：V4；整理日期：2026-12-13。本文是交给开发 Agent 的实现要求和设计契约，不是功能已实现或已部署的声明。

## 1. 已确认的产品边界

1. 基础虚拟机模板由平台 Admin 上传、验证和发布。普通用户只选择平台提供的可用模板。
2. 用户通过 Web 表单或等价的统一配置指定软件包、文件内容、普通环境变量、系统调整和构建步骤，生成自己的镜像。
3. 普通用户不能上传或导入外部基础虚拟机镜像，不能使用任意外部镜像 URL，也不能把自己的构建产物作为新配方的基础模板。
4. 用户可以在 Web 页面保存密码、Token、SSH 私钥、证书、配置文件等认证信息，并关联项目或 Sandbox；平台在启动时自动注入。
5. Agent 经默认 HTTP MCP 使用 Sandbox。上述认证用于虚拟机内部任务和出站访问，不增加 Sandbox SSH Server、外部端口映射或入站预览入口。
6. 单节点不依赖外接存储；集群使用统一的工作存储配置。镜像构建与普通 Sandbox 使用同一调度、运行时和存储能力模型。

这些限制针对基础 VM 模板来源。用户上传合法源码、测试资源、脚本、证书或构建所需数据文件仍可支持；文件上传不能偷偷成为替换基础系统盘、引入任意 backing image 或执行宿主机命令的途径。

## 2. 对象与命名

| 对象 | 内容与责任 | 主要写入者 |
| --- | --- | --- |
| BaseTemplate | 平台模板逻辑名称、可见范围、可用状态 | Admin |
| BaseTemplateRevision | 不可变磁盘/内核/启动配置、OS/arch/runtime、digest、Guest Agent 兼容证据 | Admin 上传，平台验证 |
| ImageRecipeRevision | 用户标准化构建输入、固定模板引用、配方 hash | 用户或获授权 Agent |
| ImageBuild / ImageBuildAttempt | 一次请求及其实际尝试、资源、日志、进度和结果 | 后台构建服务 |
| CustomImageRevision | 成功构建的不可变镜像产物、来源链、安装清单、探测证据 | 平台构建服务 |
| EnvironmentProfile | 延续 V3：工具激活、镜像选择、任务环境、资源与生命周期设置 | 用户、项目管理者 |
| Secret / SecretVersion | 加密保存的一个敏感对象及其版本，所有权、允许用途和吊销状态 | Web 凭据界面、授权管理服务 |
| CredentialBundle | 可授权的凭据引用集合；不等于秘密值的明文集合 | 用户、项目管理者 |
| EnvironmentInjectionProfile | 普通配置、凭据引用、注入目标及刷新规则的版本化配置 | 用户、项目管理者 |
| InjectionRun | 某 Sandbox incarnation 上的解析、注入、验证记录 | 平台/Guest Agent |

不能把旧 EnvironmentProfile 覆盖成“密码列表”。环境选择计划引用 ImageRecipe/CustomImage 和注入配置修订，保持对象职责清晰。CredentialBundle 可以作为服务端便捷集合；对外配置由 EnvironmentInjectionProfile 明确列出每项引用和用途，不自动挂入用户的全部凭据。

## 3. Admin 模板上传与发布

Admin 页面支持分片上传/续传、文件完整性校验、模板名称、系统及版本、架构、运行时、磁盘格式、最小资源、启动信息和可见范围。虚拟化底层字段由管理员管理，普通用户页面只读展示。

模板上传后先处于隔离的待验证状态。镜像检查器不得让不可信磁盘格式处理在高权限 API 进程中执行。检查外部 backing files、外部 data files、路径和远程引用，拒绝不受控依赖；需要转换时在隔离的受控工具环境完成。为每个最终产物计算 digest，并保存工具版本。

建议模板状态为 `uploaded → validating → available`，失败为 `validation_failed`；发布后允许 `disabled` 和 `revoked`。停用阻止新选择，已有对象按明确兼容策略处理；安全撤销触发新启动/新构建复核，不能静默切换到其他模板版本。

强制验证至少包括：

- 架构、启动方式、磁盘布局与所选 Runtime 兼容。
- 使用真实 KVM VM 启动；Guest Agent 可通过内部通道完成身份绑定和就绪检测。
- 执行命令、读取及写入测试文件、返回准确退出码。
- 模板规定的系统盘扩容和工作卷挂载约定有效。
- Guest Agent 版本、路径、服务配置和所需内核能力可用。
- 检查模板中不应携带的个人凭据与机器身份，记录检查范围和结果。

如果环境没有 KVM，应保留“验证阻塞”，不能靠 Schema 通过把模板发布为已验证。管理员身份也不允许跳过服务端对模板来源、磁盘与运行时兼容性的校验。

## 4. 统一 ImageRecipe

Web 表单、YAML/JSON 导入导出、REST 与获授权的 MCP 构建请求，最终归一到 `contracts/image-recipe.schema.json`。表单不能生成另一套含义不同的参数。

核心引用为：

```yaml
baseTemplateRef:
  id: tpl-rocky9-x86-64
  revision: 1
  digest: sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
```

此处是占位示例。请求时服务端校验三者对应同一条真实的、已发布的 BaseTemplateRevision；只通过格式校验不算有权使用模板。用户不能填写 `baseImage`、`baseUrl`、`sourceUrl`、`rootfsPath`、任意 provider build 或 `customImageRef` 来绕开这条约束。

标准构建项包括包仓库及签名材料、安装/卸载的软件包及可选版本、普通环境变量、文件内容或授权 artifact 引用、目录/权限/属主、Guest 用户组、systemd 服务、Guest sysctl、可限时的命令或 Shell 步骤，以及附加验证命令。自定义脚本始终在临时构建 VM 内执行。

操作系统、CPU 架构、Runtime、启动内核和 Guest Agent 的来源继承平台模板。这些不是用户可通过配方覆盖的可写字段。用户脚本可以执行正常的 Guest 系统调整，但不能因此把损坏的平台启动契约发布为可用镜像。

配方中的 `build.credentialProfiles` 引用的是 `EnvironmentInjectionProfile` 的 `{id, revision}`，仅在本次构建获授权的用途下解析；没有额外的 `CredentialProfile` 领域对象。其名字表达构建所需的凭据/配置集合，不改变运行时注入对象的统一命名。`baseTemplateRef.digest` 固定模板 manifest；该 manifest 覆盖系统盘、独立内核及启动元数据，不能只验证磁盘 hash 后任意替换内核。

包管理器需要按模板选择并检测。不同发行版的软件包名称不自动等价；平台可提供有版本的映射，但不能假定任意 Ubuntu 包名可直接用于 Rocky。参数使用 argv 传递；软件包名不得拼接成宿主机 Shell。

系统路径、安装目标、配方步骤同名、重复环境变量、包安装/卸载冲突、用户/组冲突和服务启用/禁用冲突，都需要服务端语义校验。JSON Schema 不取代这些检查。

## 5. 构建执行与不可变版本

执行次序应可见、可取消、可重试，并由持久 Operation 驱动：

1. 固定配方修订、模板 revision/digest、申请者权限、网络策略和资源预算。
2. 在可访问所配置存储且能力匹配的 Worker 上分配临时构建 VM。
3. 克隆只读模板到独立可写构建盘，通过内部 Guest 通道完成准备。
4. 只注入本次获授权的临时构建凭据，执行仓库、软件包、文件和脚本步骤。
5. 执行用户验证，探测真实工具链、浏览器、服务和内核能力。
6. 清理临时构建信息、撤下平台管理的秘密文件、重置机器身份并停止 VM。
7. 导出或封存不可变镜像，计算 digest，记录存储引用和依赖关系。
8. 从新产物再创建验证 VM；真实执行 boot、Guest Agent、exec、file、工作盘等平台强制检查。
9. 验证成功后发布 CustomImageRevision，失败则保留诊断记录但不进入可用目录。

公开配方可包含用户自己的步骤；平台强制准备、清理和启动验证步骤不可被用户关闭或替换。自动重试不能在未知中间态重复执行非幂等脚本；默认从固定模板创建新 attempt，原日志和失败证据保留。

镜像版本不可被原位覆盖。相同配方可能因软件仓库变化得到不同结果，必须记录 resolved package manifest、源快照/版本、工具探测和最终 digest。固定所有输入提高重建一致性，但在未验证前不能宣称字节级可复现。

用户修改已有镜像时复制或修改其配方，从平台模板重新构建新版本。不能把 CustomImageRevision 直接当 BaseTemplateRevision。Admin 若未来需要把经过审查的产物纳入模板库，需独立的管理员模板发布流程；当前用户工作流不以此为依赖。

## 6. 镜像能力与 Agent 自动匹配

分开记录 `declaredCapabilities`、`detectedInstallations` 和 `verifiedCapabilities`。标签只能用于检索；“包含 Playwright”不等于所有浏览器能启动，“存在 perf”不等于内核及权限满足采样测试。

构建结果至少保存 OS/arch、模板和产物 digest、语言/编译器版本与绝对路径、浏览器 engine/brand/version、包清单、Guest Agent 版本、验证套件版本及结果。被测软件、Guest 内核和 Runtime 能力要一起判断。

项目继续保留 V3 的多个 EnvironmentProfile、任务/角色/模块绑定及使用历史。Agent 没找到匹配镜像时，可以在既有授权与配额内创建配方/提交构建；无权构建时返回具体原因，不要求用户为每次启动重复指定已经保存的配置。

## 7. Web 环境与凭据页面

界面区分“普通环境配置”和“敏感凭据”，提供配置名称、用途、关联项目/Sandbox、注入方式、版本、更新时间和最后使用状态。

| 输入类型 | Web 输入 | Guest 使用方式 |
| --- | --- | --- |
| 普通环境变量 | 名称和值 | 后续 exec/PTY/初始化进程环境 |
| 用户名/密码 | 成对字段，敏感项加密 | 选定程序所需环境或文件 |
| API Token | 敏感输入 | 指定环境变量或配置文件 |
| SSH 私钥 | 文本或私钥文件，必要时附加口令 | Guest ssh-agent 与 SSH Client |
| TLS/kubeconfig 等 | 敏感文件 | 凭据 tmpfs 内文件及环境指向 |
| 普通配置文件 | 内容、路径、权限 | Guest 文件系统 |
| 初始化命令 | 受限时限、用户、工作目录、用途 | Guest 内执行，纳入启动结果 |

保存后默认只显示名称、末次更新时间、类型、引用和状态。敏感值导出/显示不是 MCP 必需接口。UI 表单必须允许覆盖更新、停用、轮换及查看引用影响，不能把真实值放进浏览器错误报告、URL、DOM 调试日志或日志查询接口。

新 Secret 的秘密值通过专用 HTTPS 管理接口输入；`EnvironmentInjectionProfile` 仅保存 `secretRef`。该 Schema 因而不会承担“让秘密经过 MCP”的功能。

## 8. 权限、范围与配置合并

凭据归属租户及用户。项目共享必须显式授权；用户的个人凭据不能因为参加项目就被全部项目 Agent 继承。项目绑定的是可用引用，不是秘密明文副本。

常规配置建议按系统公共设置、用户已授权默认、项目绑定、Sandbox 显式覆盖合并。相同优先级发生重名/重复目标时返回冲突，而不是按遍历顺序偶然覆盖。上层配置不能增加对无权凭据的访问。

一次 `session_open` 或 `sandbox_start` 解析精确的注入配置修订、secret 版本、执行用户和目标路径，记录不可变 InjectionRun。`latest_active` 在本次开始时解析并固定；`pinned` 指定历史版本，但撤销的版本即使固定也不可使用。

网络许可、凭据许可和目标服务许可分别校验。拥有某 Token 不等于允许对任何网络地址发送它；拥有项目访问权也不自动获得生产系统测试权限。

## 9. 自动注入与就绪

启动步骤为：创建/启动计算 → Guest Agent 可连接 → 校验 Sandbox incarnation → 解析授权配置 → 注入普通环境及秘密 → 运行必需初始化 → 验证 → 对 Agent 宣告 READY。

必需项失败返回 `ENVIRONMENT_INJECTION_FAILED`、`SECRET_UNAVAILABLE`、`CREDENTIAL_REVOKED` 或更具体的业务错误，并给出对象引用和可采取的动作。不得回传秘密值；不得忽略注入失败后返回 Ready。可选项缺失必须在状态中可见。

相同 incarnation 与注入 generation 重复交付应幂等。新的 start、cold restore 和 fork 重新鉴权、解析有效版本及注入，不能把“模板里曾经有密码”作为成功证据。

运行中刷新环境只能影响之后创建的进程。既有 GDB、Web 服务、SSH 连接或后台任务不会因为修改 Guest Agent 内存中的 env map 自动获得新环境。需要影响服务时，用显式的 `restart_declared_services` 策略列出服务，按已授权行为重启并回报结果；不能宣称原地修改了全部存量进程的环境。

## 10. SSH 与非交互认证

SSH 密钥用于 Guest 出站 Git/SSH，不意味着 Sandbox 提供 SSH 登录入口。默认无 sshd、无入站映射。

Guest Agent 为授权执行用户维护短期 ssh-agent socket；需要时将经解密的私钥加载到 agent，再为该用户的执行进程提供 `SSH_AUTH_SOCK`。密钥有口令时需要用户事先保存允许使用的口令引用，否则返回缺失条件。

必须保留主机身份验证。用户可选择 Admin/用户已验证的 `known_hosts` 资产；平台不能默认 `StrictHostKeyChecking=no` 或把未验证的首次连接自动当可信。未知主机应返回明确的“主机身份待验证”，不让任务无限等待键盘输入。

对支持的工具采用非交互模式，例如 Git 关闭终端密码提示，SSH 使用 BatchMode；失败应有有限超时。依赖 MFA、人机确认或未提供有效凭据的第三方认证无法被凭据注入保证为全自动，应返回实际限制。

## 11. 存储、快照、Fork 和吊销

默认在 Guest tmpfs 中建立 `/run/runisle/credentials/`，敏感文件使用严格属主及 0400/0600。普通执行通过环境变量或指向临时文件的路径使用凭据，不把秘密写入镜像的全局 `/etc/environment`、Shell 历史或模板。

tmpfs 不等于秘密绝不会落盘：swap、core dump、应用日志及完整内存快照均需单独处理。持久化工作区 checkpoint 不应主动采集平台秘密目录；仍不能证明 Guest root 没有将秘密复制到其他路径。

| 操作 | 必须实现的语义 |
| --- | --- |
| 普通停止/启动 | 保留持久数据；新启动重新鉴权并注入有效凭据 |
| 磁盘镜像构建 | 构建凭据临时使用；发布前移除平台可控的秘密与身份并验证 |
| 磁盘 checkpoint | 排除平台管理秘密目录；明确对任务自行复制秘密的检测限制 |
| 含秘密的内存快照 | 默认不允许；若明确启用专门策略，需同租户加密、严格 ACL、保留和恢复复核 |
| Fork | 新身份、新工作盘；重新授权/注入；不能把原 VM 的秘密能力无条件继承给新主体 |
| Refresh | 新 exec 使用新版本；明确存量任务/服务是否需要重启 |
| Revoke | 阻止新解析、启动和刷新使用旧引用；清除可控文件/agent 状态并记录结果 |
| 外部凭据失效 | RunIsle 吊销记录不能代替目标系统实际撤销 Token/私钥；仍需对接签发方或用户轮换 |

完整内存恢复可能带回旧进程环境、应用缓存、SSH key 和 socket 状态，不能靠“恢复后再注入一次”证明旧秘密已清除。因此含敏感信息的内存快照不作为默认复用路径；默认使用干净冷启动及受控磁盘状态重新注入。

用户授权的任意 root 构建脚本可以读取其被授权的构建凭据。不得承诺通过最后删除文件就保证镜像绝无秘密。私有依赖构建优先短期、最小权限凭据，限制导出和可见范围，记录检查能力与残余限制；不需要外接 Vault 才能运行第一版。

## 12. 单节点与集群实现

凭据 Provider 默认可使用应用层加密数据库，密钥与密文数据分开配置并覆盖备份恢复。集群部署可接外部 Secret/KMS 服务，但不是单机的强制依赖。

控制面到节点使用受认证的内部加密连接。Node Agent 只拿到该节点、本次 Sandbox/incarnation 必需的注入材料；跨节点不广播用户全部秘密。vsock 是本机 Host/Guest 通道，不自动提供应用身份、加密或跨宿主路由，仍需绑定 incarnation 和控制指令权限。

本地构建产物位于本地持久存储；集群使用统一配置的镜像/工作存储能力。磁盘镜像、产物对象仓库和快照存储可有不同角色，不能据此给不同 Worker 私自配置互不兼容的工作卷驱动。调度时验证可访问性、架构、Runtime 和所需模板缓存。

## 13. 建议接口边界

Web/Admin REST 负责模板上传发布、Secret 创建更新、配置版本、共享及影响查看。普通 MCP 提供已授权模板查询、镜像配方/构建操作、注入配置元数据查询和绑定/解绑/刷新；工具名称以主提示词的目录为准。

模板上传与注册是 Admin 行为。原 V3 的 `image_catalog_register` 需要收紧为管理接口或删除租户暴露，不能保留一个普通用户可提交任意 provider build/磁盘引用的后门。构建服务发布产物使用内部身份和已验证 Build lineage，不等于向 Agent 暴露模板注册权限。

不提供普通 Agent 的 `secret_get` 明文接口。不允许 MCP 自填 owner、tenant、verified、admin、injection_success 等字段改变服务端权限或验证结果。

## 14. Schema 与验收

两份 JSON Schema 都使用 Draft 2020-12、内部 `$defs`、受限长度/数量和 `additionalProperties: false`。它们是输入结构合同；ACL、模板真实性、digest 一致性、文件内容 hash、系统保留路径、ID 的存在、重复字段、资源配额和网络策略由业务校验完成。

必要验收用例：

1. 普通用户选择可见平台模板构建成功；填外部 base URL、上传基础磁盘、选择另一个用户镜像作 base 均失败。
2. 隐藏模板、已停用模板、已撤销模板、无 KVM 验证模板、revision/digest 不匹配分别失败。
3. 文件内容与 sourceArtifactRef 二选一；恶意 symlink/路径逃逸不写宿主路径；包名不进入宿主 Shell。
4. 修改 Guest Agent 或启动链后强制启动验证失败，不发布 AVAILABLE。
5. 使用同一配方在单机和集群创建真实 Build/VM；构建取消/失败可清理临时资源且保留证据。
6. Web 保存 Token、SSH Key 和 kubeconfig，Sandbox 首启自动注入；Agent 非交互访问已授权测试目标，凭据不出现在 MCP 回包。
7. secretRef 越权、过期、撤销、错误版本、必需项缺失，不能进入 READY；错误不泄漏秘密。
8. 运行中刷新后新进程读到新配置，旧进程不会被虚假报告为已更新；显式服务重启有实际证据。
9. 含秘密的内存快照默认被策略阻止；磁盘冷恢复/Fork 重新鉴权并注入；新租户不能继承秘密。
10. 镜像/日志/测试产物/配置导出不包含平台直接注入的秘密；同时报告任意 root 任务自行复制秘密的技术边界。

当前附带示例只用于验证设计输入格式。它们引用的模板、secret、artifact 和 policy ID 是占位值，不能用于宣称真实构建或注入已完成。
