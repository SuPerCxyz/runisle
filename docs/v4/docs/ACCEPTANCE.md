# RunIsle V4 验收计划

本文件要求后续开发实施时执行。资料包校验不能代替以下真实产品测试。

按下列场景保存测试命令、配置、版本、日志/产物和结果。文档/Schema校验通过不等于软件实现；Mock结果不等于实机KVM结果。

**A. 构建、合同与权限**

1. 后端/前端构建、静态检查、迁移、Schema/契约、RBAC正反向测试通过。
2. Web/REST/MCP对相同动作获得一致的身份、状态、错误和幂等结果。
3. 跨租户项目/卷/镜像/Secret ID、路径穿越、无权限产物、模型伪造确认被拒绝。
4. 新旧MCP协议分别用真实官方client验证发现/兼容、tools调用、资源读取和错误；默认HTTP完整可用。

**B. VM和无入站控制**

5. 一台有KVM的Linux机器无外接存储启动真实VM，明确Guest内核和VMM进程；不能用容器冒充。
6. 创建、启动、重启、停止、删除、幂等重试和失败清理真实可验证。
7. 执行、文件、PTY、console、Go/Python调试均经平台完成，Guest无SSH/端口映射/预览/VNC依赖。
8. 长编译任务开始后断开MCP再连，查询相同exec_id；等待取消不杀后台任务，显式取消回收进程树。
9. 输出游标、截断、stdin、signal、PTYresize、Node/Guest重启后的可恢复与不可恢复边界实测。

**C. 项目和持久化**

10. Git地址变体、多remote、Fork、改名、URL复用、私有权限、空库/离线、LFS/submodule有用例。
11. staged/unstaged/untracked/delete/rename/binary/symlink/exec-bit及未推送commit正确保存。
12. 首次导入→Guest改动→checkpoint→删除计算→新Session恢复，未变化内容不重新上传，修改字节与index状态可核对。
13. 同repo多个Project不误合并；显式Project冲突返回BINDING_CONFLICT；无Connector不得凭本地路径读取电脑。
14. 两个Agent独立改同文件不互相覆盖，merge plan检查target tip/冲突，保存/commit/merge/push分开。
15. dirty/save/durability分开显示，last checkpoint已持久而新修改未保存不能显示全部安全。

**D. 模板与镜像工厂**

16. Admin上传模板、固定digest、隔离校验、冷启动Guest握手后发布；普通用户无法访问上传/登记入口。
17. 表单/REST/MCP/YAML禁止外部base URL、用户CustomImage作为base、未知模板、未发布/撤销模板、伪造digest。
18. 普通源码/配置文件上传仍可用；权限收紧不误伤文件功能。
19. 包安装、文件写入、目录权限、环境与系统修改、Guest脚本、验证由单一Recipe合同驱动。
20. 构建只能发生在临时VM；Host未执行用户脚本；配方损坏Guest Agent时冷启动验证失败且不可发布。
21. 镜像版本不可变，更新模板不改变既有镜像；请求属性与实际能力分开；版本错误使环境计划需复核。
22. 构建长任务、取消、失败重试、超额、日志脱敏、临时盘/VM回收和引用保护可验证。

**E. 环境与凭据注入**

23. 用户页面配置普通变量、密码、Token、SSHkey及passphrase/known_hosts，保存后正常读取不返回明文。
24. 启动自动注入后，非登录shell/后台exec能访问授权私有Git/依赖/测试服务，全程无人工认证。
25. 注入失败/Secret过期/作用域不符时不显示READY，错误不含秘密；重试不重复破坏文件。
26. 刷新只改变后续exec，已运行服务显示restart_required；实际重启后显示新applied_revision。
27. Fork/冷重启/运行态恢复重新检查权限，跨用户不能继承私人Secret；tmpfs、swap、内存快照风险策略有测试。
28. 镜像不包含平台主动持久化的长期用户秘密；构建凭据/产物残留限制如实说明，不伪造绝对防泄漏。

**F. E2E与环境历史**

29. 同项目Go/Node/Python/E2E分别绑定环境，新Session按scope/task/role复用正确版本；临时覆盖不改默认。
30. 无Git项目可从空项目写测试文件→checkpoint→登记suite→保存TestPlan→重新会话运行。
31. Chromium/Firefox/WebKit在Guest内访问同VMlocalhost应用，截图/trace/video/JUnit通过平台获取。
32. 同镜像多浏览器和多镜像独立cell真实执行，各attempt隔离profile/cookies/data，重试保留首次失败。
33. 跨VM私网或需要远端浏览器回连Guest的组合明确blocked/unsupported；真实Safari/Windows服务缺失标environment-blocked，覆盖不完整不标全部通过。
34. 目标变更、过期凭据、框架/浏览器版本不匹配、矩阵超额和worker重试有负向用例。

**G. 单机、集群、存储与生命周期**

35. 至少两个Node完成调度、能力过滤、资源预留、Guest任务路由；旧VMM只由一个Provider管理。
36. 集群local卷固定节点，节点失联不能假装卷在别处；复制恢复后字节验证及归属切换有证据。
37. 一个共享后端完成分配/挂接/停止/快照/克隆/恢复/删除；失联旧写者被停止或fenced后才接管。
38. 同部署拒绝异构后端混搭；活跃卷下的配置切换被阻止或由明确迁移完成；S3不充当直接块卷。
39. 运行态Pause与Hibernate的内存占用不同，VM状态+磁盘联合快照一致，挂盘/热插拔只在能力支持时进行。
40. TTL/idle在后台执行，重复事件、控制面重启、保存失败、Host失联、cleanup失败能收敛；计算硬期限不额外删除可恢复数据。
41. 删除Sandbox保留Workspace/卷；备份恢复包含密钥与数据，实际restore drill通过。

**H. 前端与最终交付**

42. Admin模板、用户配方、凭据注入、项目恢复、调试、E2E、集群设置等完整关键旅程真实连API。
43. 桌面/手机、浅深主题、loading/empty/error/stale/权限、长任务重连有截图和行为证据。
44. 核对需求清单、所有已支持Provider/Storage/Template矩阵与测试证据，输出未验证项及原因，不用“接口已留”冒充支持。

## 结果记录

每项至少记录代码commit、依赖/Runtime/Guest版本、部署拓扑、前提、执行命令、输出/截图/产物、预期与实际结果、失败原因及重试记录。状态必须区分passed/failed/not-run/environment-blocked/unsupported；unsupported必测项不能计入通过。
