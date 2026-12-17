# 镜像能力目录、环境配置与自动选择 v3

这是 MicroVM Studio 的实现合同。用户所说的“镜像 tag”在本产品中指可组合、可检索的**能力属性**，一个镜像可以有多个语言和多个版本。OCI tag、E2B template tag 是产物引用层；能力属性由本平台维护，不要求修改 E2B Runtime 内部实现。

## 1. 分开保存四类事实

| 层 | 保存内容 | 是否可变 |
| --- | --- | --- |
| EnvironmentTemplateRevision | 某次产物的 digest、provider build、OS/arch/libc、已安装工具与路径、探测证据 | 产物和能力快照不可变；生命周期可标 retired/revoked |
| EnvironmentProfile revision | 启用的工具版本、执行账户、工作目录、资源、非敏感变量、secret refs、网络/生命周期/缓存策略 | 每次修改产生新 revision |
| ProjectEnvironmentBinding | 项目、scope、task_kind、role、可选 target、profile 版本与复用规则 | CAS 更新且留审计；一个项目多条 |
| EnvironmentUsageHistory | 某次执行请求和实际使用的环境、结果、基线和产物引用 | 服务端 append-only；不是用户可编辑的默认值 |

“镜像装了 Go 1.24 和 1.25”“本任务选了 1.25”“1.25 与 Node 22 组合通过测试”是三项不同记录。检测到安装不等于组合已验证。镜像说明文字不能冒充实际能力。

## 2. 能力属性和精确产物

支持多值结构化属性，前端显示为标签，后端以类型化字段筛选：

- OS、distribution/release、CPU architecture、libc、运行时后端、执行用户。
- languages/toolchains：实现名称、完整版本、installation_id、绝对 executable、activation、默认 installation。
- browser：engine、distribution/brand、version、channel、build/revision、OS、architecture、automation framework/version；各字段独立。
- tools/frameworks：Git、构建器、测试器、DAP、浏览器依赖等精确版本与路径。
- build recipe digest、基础镜像 digest、E2B template/build ID 或 native kernel/rootfs/agent digest、attestation、探测输出和时间。
- 已验证 profile 组合、verification suite 版本、受测任务类型、证据引用、有效期、支持状态。

版本是字符串但不能用字典序比较；解析器明确 Go/toolchain 规则、npm semver、Python 版本约束等各自语法。未知语法返回可解释的未解析约束，不能当作无约束。

能力录入分三步：导入声明 → 隔离构建/探测 → READY 发布。管理员手工加标签也只改变声明；必须产生新能力修订或核验记录，不可篡改某次历史运行的事实。失效或被撤销的镜像禁止新调度，历史仍可查看。

同一 recipe 可为多个 runtime 实例产生不同 provider build。绑定必须包含 runtime_instance_id；不能拿 A 部署的 build ID 去 B 部署执行。移动的 latest/default/tag 不可用于已锁定 plan；真实启动引用也必须固定 build/digest，启动后核对实际产物。

## 3. 多版本工具链的激活

例如一个镜像可安装 Go 1.24.x/1.25.x、Node 22.x/24.x、Python 3.11.x/3.12.x。这里的版本只说明模型，不是推荐当前版本，更不是默认镜像预装事实。

profile 选定具体 installation_id；执行通过绝对 executable、进程级 PATH/GOROOT/VIRTUAL_ENV 等变量激活。PTY 启动时继承该 profile 的环境并显示选中版本。禁止多个并行任务修改镜像全局软链接、全局版本管理器或共享默认环境。

每个可写任务独立 Workspace；Python venv、node_modules、编译输出和可变缓存按 workspace/profile/fingerprint 隔离。只读缓存可在同信任边界内按内容 hash 共享；不可信内容不能污染其他租户依赖缓存。环境变更不自动污染旧工作区。

## 4. 项目需求分析

分析服务读取已授权、已固定的源版本；不能为了探测语言在控制面执行仓库代码。按以下信息生成带 provenance 的约束：

1. 用户本次明确环境要求或已锁定 plan。
2. 项目管理者维护的环境配置与测试计划。
3. 明确子目录中的 devcontainer/构建描述和语言配置。
4. go.mod/toolchain、package.json/lockfile、pyproject/requirements、版本文件、CI 与 Playwright 配置的静态提取。
5. 文件类型和任务自然语言作为补充证据。

devcontainer/Dockerfile 是配置输入，不代表宿主机执行许可。initializeCommand、构建 RUN、安装 hook 都在受限构建器或 Guest 执行；不在平台 Host root 下执行。

AI 可以解释“修复 backend 的 Go 测试”“兼容性测试只跑 Firefox”并形成候选约束。最终由服务端验证路径权限、版本规则、资源、兼容性和 provider capability。AI 只能从已授权目录中选择具体候选，不能虚构镜像、版本、构建 ID 或支持状态。

## 5. 确定性选择顺序

先解析 Project，再解析任务环境；不要通过选出的镜像反推项目归属。

1. 检查当前明确的 plan/profile/image override；冲突返回错误，不静默覆盖。
2. 查找 project + scope + task_kind + role + target 的有效绑定。精确 scope 优先，路径匹配按路径分量，不能把 `web` 匹配成 `web-old`。
3. 若规则优先级相同且结果不唯一，返回 needs_selection。不要靠数据库返回顺序选一个。
4. 用当前环境需求指纹、ACL、产物状态和 provider 探测重新校验绑定。
5. 同任务同作用域成功历史只作为兼容候选或排序因素；失败记录保留诊断，不自动晋升为默认。
6. 在可用目录中硬过滤 OS/arch、工具版本、资源、执行语义和组织策略，再按验证覆盖、缓存、延迟和成本排序。
7. 生成不可变 ResolvedEnvironmentPlan，固定全部输入和选择解释；执行前再次核对权限、撤销状态和有效期。

环境解析状态为 resolved / needs_selection / needs_revalidation / incompatible / blocked。它和项目匹配状态、资源运行状态分别返回。没有候选时可生成受控构建请求，但构建未 READY、未核验前不能启动任务并宣称兼容。

## 6. 指纹和失效

environment_fingerprint 对与环境相关的规范化输入求 hash：依赖/锁文件、版本约束、选定 scope、profile revision、build recipe、系统依赖、测试器与浏览器要求、相关策略版本。Git commit/项目 manifest 另存为审计基线；普通注释修改不必无理由让全部环境缓存失效。

以下变化必须重新验证：依赖锁变化、语言约束变化、profile 更新、镜像撤销、运行时能力变化、浏览器/测试框架版本变化、目标配置或授权变化。保存旧设置避免重复录入，但不能跳过重新授权或运行时验证。凭证引用仍存在不代表凭证未过期。

plan 固定 source manifest/test suite revision、profile revision、runtime instance/build、所选 installation、资源与网络策略、目标 revision、输入指纹、验证证据及过期时间。一次运行不得偷偷解析移动 tag。复现旧记录时产生新 plan，并显示无法复现的原因。

## 7. 一个项目使用多个镜像

不仅支持“先后换镜像”，也支持一个任务中多个角色：

| task_kind / role | 典型环境 | 复用范围 |
| --- | --- | --- |
| debug / workspace | Go + Delve | backend source/scope |
| build / workspace | Node + pnpm | frontend source/scope |
| unit_test / workspace | Python + pytest | Python 子模块 |
| e2e / app_under_test | 被测应用运行环境 | 本次 test run 独立服务 |
| e2e / test_runner | 浏览器及自动化框架 | 某个 matrix cell |
| e2e / dependency | 测试数据库或 mock service | 本次 run 的隔离网络与数据 |

TaskGroup 保存角色依赖 DAG，按就绪条件启动 app/dependency 后再运行 browser；循环依赖拒绝。E2B/Native 每个 Sandbox 仍有自己的镜像和唯一管理者。跨 Sandbox 地址通过本次 run 的服务发现/受控代理提供，不能把 browser 内 localhost 当成另一个 VM。角色映射是调度配置，不意味着 E2B 本身有我们的 DAG API。

多个 browser cell 可映射同一镜像 revision 的不同 profile，也可分别用不同镜像。单镜像包含 Chromium/Firefox/WebKit 能减少构建和缓存成本；隔离的浏览器/版本镜像更易固定系统依赖。两者都必须支持，由目录和 profile 决定，不强迫一个浏览器一个镜像。

## 8. 与持久 Workspace 的关系

EnvironmentProfile 保存环境配置，WorkspaceCheckpoint 保存项目内容。VM Snapshot 保存某运行实例状态。三者使用独立 ID 和保留策略。

新会话可重建 Sandbox 并物化已保存的代码，不需要每次客户端上传全量文件。更换 rootfs/kernel/工具链时优先从业务 checkpoint 新建隔离工作副本；不能把旧内存快照恢复到任意新镜像。旧未保存代码必须明确保留或先保存。删除环境 profile 采用 archive；历史 revision 和被引用镜像/产物按引用和 retention 管理。

## 9. 管理页面与解释

镜像目录页面：多值筛选、安装版本列表、默认版本、验证覆盖、底层 digest/build、构建日志、可用 provider 和撤销原因。

项目 Environments：按 scope/task/role 分组的绑定表，显示 profile revision、上次实际版本、复用策略、环境变更 diff、最后成功/失败、关联 workspace。新增角色配置不能覆盖旧绑定；“设为默认”是显式独立动作。

运行前“环境选择说明”展示发现的需求、来源文件、排除候选原因、命中绑定/历史、最终固定版本。新会话展示“已找回 backend 调试环境”及所用 checkpoint；需要复核只解释具体变化。信息从服务端获取，不能仅保存到浏览器 localStorage。

## 10. 官方参考与事实边界

- [E2B Template tags](https://docs.e2b.dev/template/tags)：template tag 与具体构建关系，使用时固定所部署 API 的确切引用。
- [Dockerfile LABEL](https://docs.docker.com/reference/dockerfile/#label)：镜像元数据可作为声明入口，不自动替代实测能力。
- [DevPod devcontainer](https://devpod.sh/docs/developing-in-workspaces/devcontainer-json)：优先显式环境配置，缺失时检测的社区参考。
- [Cloud Native Buildpacks detect](https://buildpacks.io/docs/for-platform-operators/concepts/lifecycle/detect/)：规则化检测流程参考；本平台的 VM 选择器另行实现。
- [Go toolchains](https://go.dev/doc/toolchain)：Go 版本与 toolchain 选择的实际规则。
- [Playwright browsers](https://playwright.dev/docs/browsers)：浏览器与测试框架版本关联、品牌和引擎边界。

以上领域模型、排序、指纹、表结构与 UI 是本产品设计。官方支持事实按固定版本验证，不把文档示例版本当已部署事实。

### 按测试目标准备私有工作区

在同一项目为测试源码设置精确绑定，范围为 `source`，任务为 `e2e`，角色为 `test_runner`，同时指定目标和已验证的环境配置修订。以 `session.open` 或 `session_open` 选择已保存修订，传入上述 `environment_context` 与 `environment_request.mode=auto`。平台检查当前权限、策略、依赖指纹、目标版本和镜像探测，创建私有工作副本及独立计划。轮询同一请求回执，确认 `guest_agent_ready`、`workspace_ready`、`image_ready` 和 `tools_ready` 全部为真。策略、绑定、目标或探测失效时须重新核验。

此流程只准备普通、已授权、禁网的 Native 工作环境。`sandbox_service` 要求部署认可的策略和单个 `http://127.0.0.1` 高端口，`external_url` 要求登记的项目、来源、策略、所有权匹配和新鲜的浏览器提供方探测。带凭据的目标、要求浏览器或秘密注入的配置、专用测试镜像及受管构建槽不能通过这个入口启动。工作环境不会启动目标程序或开通预览。执行测试需要通过单独的测试预检和 TestRun 授权。仅原会话可继续使用目标计划。释放写入租约后，同一所有者可在普通权限允许的范围内继续私有源码，另行生成无目标计划。
