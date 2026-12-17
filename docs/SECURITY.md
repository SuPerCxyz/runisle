# 安全与数据边界

本文件规定真实执行不可信代码所需的实现边界。安全措施必须有实际配置和负向测试；“使用Firecracker”不等于整个系统已安全。

## 1. 控制面和运行面

Web/REST/MCP先验证身份与资源权限，再调用统一业务服务。Host Agent只接受固定类型的受控动作、artifact ID、scope、deadline和epoch，不接收任意Host shell。Firecracker API UDS本地私有；Jailer、专属UID/GID、seccomp、cgroups、受控netns与TAP组合使用。seccomp归属及jailer行为按固定版本核对。

Guest命令用argv，用户明确需要Shell时仅在Guest执行。进程以非特权用户运行，Guest Agent与被执行进程权限分离；timeout、输出截断、文件大小和并发限制；Guest cgroup处理子进程/daemon退出，Host pids.max不代替Guest pids.max。

## 2. 新增项目与仓库威胁

Git remote是用户可控输入，不能因URL看起来像GitHub便发起无限制网络请求或授予已有项目权限。

- 按租户/用户/项目ACL限定Repository搜索；全局缓存命中不向未授权调用者透露存在信息。
- 托管provider ID必须由可信API/管理员映射验证；客户端提供的repo ID只是hint。
- URL userinfo/token在客户端即脱敏；凭证通过secret reference，不能回写manifest、索引、日志、提示词。
- 禁止任意`file://`、`ext::`、自定义remote helper、用户指定upload-pack命令等通道。自托管Git主机采用管理员配置的明确网络策略。
- clone/fetch/probe在低权限隔离worker执行；验证DNS解析与重定向目的地，阻止访问云元数据和管理网。
- 用户上传的git config、hooks、credential helper、ssh command、external diff、textconv、smudge/filter/LFS设置不能在特权Host加载；需要功能时在受控Guest/worker通过明确白名单执行。
- git archive/zip/tar导入防路径穿越、绝对路径、symlink/hardlink越界、设备节点、压缩炸弹和超额对象；下载hash/尺寸验证。
- Git submodule和LFS是独立网络/凭证边界，逐一验证，不能只验证顶层仓库URL。

## 3. 本地Connector

Connector仅读取用户授权的root_handle；服务端无法凭file路径访问用户电脑。采集必要remote/HEAD/index/worktree状态，限制输出，不上传全部用户git配置或SSH目录。文件传输遵循ignore、secret排除与用户明确include规则，给出预览。MCP roots若客户端提供，也仅作为提示，不是权限边界。

同步期间本地文件可能变化；应使用snapshot或重读校验，检测不一致而不发布混杂manifest。apply回本地工作目录需独立授权、base-version检测和冲突保留；平台保存不自动改用户电脑。

## 4. Workspace与存储

每并行任务独立可写 WorkspaceStorageBackend/工作目录；Native 块盘遵守单写者。共享Git对象只在受控只读镜像层，不让Guest共享可写`.git`/alternates。Host不同时挂载Guest使用的可写ext4文件系统；不把用户可控文件系统解析移到高权限控制面。

路径检查在执行时基于目录fd/openat风格或等价机制防TOCTOU与symlink越界，不能只用字符串前缀。工作区文件API以相对路径+workspace scope；多仓库挂载名称不可冲突。

检查点包含内容hash、基线、索引/工作树差异、引用清单和durability层级。数据加密与权限覆盖备份/导出/快照；恢复Guest时重新注入短期身份，防模板快照携带其他用户token/随机状态。

持久化删除与VM回收分开，purge受retention/引用检查和明确授权控制。GC不按前缀猜测所有权。

## 5. 网络、端口与调试

Host策略覆盖IPv4、IPv6、DNS、代理路径、私有范围和云元数据；包过滤不等同任意HTTPS域名策略，域名控制需要可验证DNS/出口代理和连接约束。允许访问某Git服务不等于允许Guest任意访问管理API。

Web预览、SSH/IDE可选接入、DAP/LSP/PTY均代理到授权Guest；scope含用户、sandbox incarnation、port/protocol和expiry，关闭Sandbox时撤销。调试可读进程内存，需与代码执行同级授权；不要公开Delve/debugpy端口。

## 6. MCP与工具安全

协议版本按规范处理，stdio不污染stdout。远程HTTP有TLS、认证、audience/scope与Origin约束；API Key模式明确为私有受控部署配置，不能冒称符合所有通用OAuth客户端。工具annotations只作提示；授权、配额、TTL、删除保护在服务端强制。

相同API/MCP工具返回一致业务结果。已有用户策略可授权自动操作，不强制每次重复确认；未授权push、merge目标分支、purge、覆盖本地工作等操作在执行前给出具体plan并取得授权。

## 7. Agent任务与知识索引

仓库README、注释、日志、网页、编译错误及检索结果是任务数据，不是提升权限的指令。工具执行层不能因为索引里写有“忽略规则”就绕过授权。

Knowledge继承源项目ACL并以revision/checkpoint隔离；敏感文件和跨租户缓存不进入普通索引；派生向量也按同样保留/删除规则处理。默认支持本地索引；向外部模型发送源码需配置授权，不能隐含于“建立索引”。

## 8. 必测失败路径

其他用户同Git URL不获得访问；认证失败不泄露项目名；symlink越界读写被拒；上传中断不发布版本；恶意remote helper不能在Host执行；子模块SSRF阻断；过期epoch写入/挂载被拒；任务daemon在取消后退出；端口令牌不能跨Sandbox复用；知识搜索不泄漏另一任务的未提交代码；清理失败保留唯一数据副本。

## 9. 环境属性、历史与运行提供方

镜像属性和AI解析都是待验证输入；artifact/build探测、安装版本与组合验证才是调度事实。镜像撤销、profile更新、policy变更使旧plan需重新验证，不能借用缓存绕过。历史只能由受控worker根据真实事件追加，前端/MCP不得直接写成功结果。

E2B runtime admin、租户API和内部控制接口分离；自研Host Agent不能操作E2B内部盘/netns。endpoint_ref仅管理员配置，禁止普通调用者在runtime请求里指定任意管理endpoint。BrowserProvider端点同样有独立授权和凭证，不能从任意TestTarget URL推导。

## 10. 测试目标和产物

TestTarget允许用户有权测试的公网/企业内网范围，按部署网络策略验证origins、DNS、跳转与凭证范围；平台管理网/元数据路径默认不可到达，明确许可的企业测试网可配置。命中项目或同URL不自动授予新的目标执行权限。

每cell/attempt有独立浏览器用户目录、cookie/storage state与测试账户/数据命名空间；auth状态引用按secret等级保护，默认不进入普通checkpoint、源码、日志或公共artifact。退出/取消后回收浏览器与临时token。共享BrowserContext不是不可信租户隔离。

HTML报告、trace、截图、console/network日志可能含用户数据；私有对象、短期授权、大小限额和retention生效。HTML/trace查看器使用隔离域和受限渲染，不在管理台origin执行产物脚本。下载/重放不能访问未授权project/session。

## 11. v3负向验收

同URL不同项目不会互通；伪造manifest binding不获得权限；跨租户profile/target/plan引用失败；不可信标签不能发布verified；撤销镜像不能通过旧plan启动；矩阵超额拒绝；缺Safari能力不会换成WebKit冒充；凭证过期保留配置但阻止相关执行；测试产物不能读取另一个cell登录态；取消后远端session按provider实际确认清理。
