# 变更记录

## V4 单机 0065 · 2026-12-14

- 从 0061.1 增量迁移网页登录账号与独立会话。新增受信 HTTPS 入口、临时密码首次改密、成员重置、登出和限速。
- 管理台集中展示资源、权限、存储与检查点恢复。开发与测试由 Agent 通过原 REST 和 MCP 接口执行。

## v3.0 · 2026-12-10

- 将单项目单镜像假设改为Project→多个scope/task/role/target环境绑定，服务端保存不可变配置版本和真实使用历史。
- 增加多属性镜像能力目录、实测安装清单、多版本工具激活、环境指纹、确定性解析与固定plan。
- 补充Git以外身份、target_only/empty/混合项目、测试suite与资产，无需产品源码即可保存测试项目。
- 增加TestTarget、TestPlan、矩阵preview、组件DAG、cell/attempt、BrowserProvider、产物和覆盖率合同。
- 默认采用独立E2B Runtime服务+Adapter；Native后端保留且不双重管理。修正pause、retention、Volume与kill恢复保证。
- 保留原95个MCP工具，新增37个，共132个；264个input/output JSON Schema，新增正负调用例与输出约束。
- session_open支持auto/profile/locked_plan与任务上下文，保留互斥旧template_id。显式Project冲突先返回BINDING_CONFLICT。
- 同步MASTER_PROMPT、AGENTS、PRD、架构、数据、REST、UI、部署、安全、验收、需求追踪与官方来源。
- 保留全部v2资料内容的业务范围；新增内容是规格和可验证接口合同，不宣称产品已实现。

## v2.0 · 2026-12-10

整合持久项目、Git身份识别、Local Connector、增量同步、Session/Workspace、多Agent、知识库与95工具MCP；纠正VM快照/磁盘、Pause/Hibernate、fencing和保存状态混用。原版本资料包已交付，v3继续其全量开发目标。
