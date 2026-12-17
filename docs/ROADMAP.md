# 全量交付实施顺序 v3

这些阶段用于安排依赖，不是可选择只交付第一阶段的里程碑。每个 Must 在最终报告逐项给出实现和验证证据。

| 阶段 | 工作 | 阶段证据 |
| --- | --- | --- |
| 1 | 环境盘点、真实UI模板、鉴权/DB/migration、RuntimeProvider版本和边界 | 实际可构建应用、版本锁、需求追踪 |
| 2 | 通用ProjectIdentity、Git/非Git导入、Connector与增量同步 | ACL内找回项目，未改内容不重传 |
| 3 | WorkspaceStorageBackend、独立副本、checkpoint/restore/lease | 字节验证、durability、复制fallback、单写者 |
| 4 | E2B Runtime API/envd接入、Native Host/Guest独立实现 | 真实VM执行与所有权对账；缺硬件准确blocked |
| 5 | 镜像多属性/多版本探测、profile revisions、项目绑定和历史 | 正确激活版本，依赖变化需复核，last_used不污染默认 |
| 6 | session_open环境解析、固定plan、Web跨会话恢复 | Git与非Git项目配置/代码找回，选择可解释 |
| 7 | TestTarget/TestPlan、matrix preview、多镜像组件DAG | 支持度与组合限额，角色独立，目标授权 |
| 8 | Linux三引擎E2E、远端WebDriver适配、产物与报告 | cell/attempt隔离、实际版本、coverage和flaky准确 |
| 9 | 全部MCP工具/resources/prompts、双传输/协议矩阵 | 真实client完成项目/环境/E2E闭环 |
| 10 | 多Agent、Go/Python调试、diff/test/merge、知识库 | 并行不互改，结果与索引来源可追溯 |
| 11 | 生命周期/快照/hibernate/fork、Volume、节点/能力/网络/审计 | 后台TTL、Provider差异、失败恢复、数据保留 |
| 12 | 全路由UI、部署/升级/备份/故障演练、完整源码ZIP | 每个Must有真实状态/证据，未执行项明确 |

Native实施不能抢改E2B资源；E2B外部服务依赖不写成已经内嵌的库。真正Safari/macOS和Windows浏览器按外部端点配置验收，无端点明确环境阻塞；实现通用WebDriver接口与失败路径仍是交付要求。

## 可后置的优化

高级全局去重/预取、额外GPU后端、实时内存迁移和超大规模调度优化。已采用E2B内部的lazy restore由其版本维护；本平台不需要重新实现这些内部机制才能完成业务闭环。优化不能替代正确的checkpoint、环境选择、矩阵和资源清理。

## 完成标记

Implemented、Tested、Environment-blocked、Not-implemented分别记录。文档/Schema/合成fixture通过只说明规格一致，不是API或真实VM测试通过。不得通过降低Must、把所有功能标Planned或生成一套Mock页面来宣称全量完成。
