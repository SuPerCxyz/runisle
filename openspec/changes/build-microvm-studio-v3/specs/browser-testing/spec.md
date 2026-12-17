# Spec Delta

## Purpose

在有或无产品源码的项目中保存可复现的测试输入和授权目标，按浏览器与组件组合运行，并让每个结果追溯到真实执行环境和产物。

## ADDED Requirements

### Requirement: E2E-01 可保存的目标、套件和测试计划

平台 SHALL 保存版本化 TestTarget、TestPlan、suite 和资产，允许从 `target_only` 或 `empty`、上传内容或 checkpoint 创建套件并 CAS 更新。目标固定 endpoint 配置、origin/数据权限及 Secret 引用，suite 和目标身份独立。

#### Scenario: 从空项目创建测试并跨会话重用

- **WHEN** 用户将工作区测试文件保存为 checkpoint 后登记 suite，创建获准目标和计划，再从新会话打开项目
- **THEN** 从服务端取得确切 suite/target/计划和环境绑定；无需预置 suite ID 或重传未变化文件，其他同 URL 项目维持独立

### Requirement: E2E-02 矩阵预览和配额

平台 SHALL 在分配资源前按版本化 axes/include/exclude 计算确定性的 cell 与组件计划，保存必测集合、能力、原因、证据、输入哈希和有效期。开始前复核预算、覆盖集、目标、授权及计划，按 `max_cells`、并行和 attempt 限额执行。

#### Scenario: 超限和支持不足

- **WHEN** 矩阵超额、必测 cell 无支持，或预览后目标/能力发生变化
- **THEN** 返回可解释的拒绝、排队、阻塞或需复核结果；保留原始组合、必测集合和排除原因，部分运行维持覆盖缺口

### Requirement: E2E-03 组件 DAG 与并行隔离

平台 SHALL 支持同镜像多浏览器及多镜像 `app_under_test`、`test_runner`、`dependency` 有向无环图。按依赖就绪启动、隔离服务路由，每 cell/attempt 使用独立工作区、浏览器状态、凭证和测试数据，按观测核验清理。

#### Scenario: 依赖失败及多角色路由

- **WHEN** 应用、runner 和依赖位于不同实例，或中间依赖失败后取消运行
- **THEN** 仅在依赖就绪后通过运行范围内服务地址执行；报告失败组件，收集受限日志并对账清理子资源和连接

### Requirement: E2E-04 本地三引擎与远端 WebDriver

平台 SHALL 实际执行锁定的 Linux Chromium、Playwright Firefox、WebKit。Generic Remote WebDriver/Selenium 使用已登记 Provider 与相配协议的 suite，探测并记录真实 engine/brand/build、OS、位置、会话和 quit 结果；标明设备模拟。

#### Scenario: Safari 与远端失联

- **WHEN** 用户要求真实 Safari、Windows 浏览器或真机，而本地能力、远端端点、协议或权限不匹配
- **THEN** 返回具体 `incompatible` 或 `blocked`，保留证据；仅在远端会话实际验证到要求能力时记录相关浏览器覆盖，失联会话查询或重试清理

### Requirement: E2E-05 尝试、失败复跑、产物与准确覆盖

平台 SHALL 追加 run/cell/attempt、输入和实际版本、退出/断言与基础设施结果、产物和覆盖，区分框架重试与新环境 attempt；提供按已授权的原运行派生失败组合的入口。隔离 HTML/trace 并按权限和保留授予访问。

#### Scenario: 部分失败后复跑

- **WHEN** 一项必测阻塞/跳过或分片缺失，另一项失败后重试通过，用户选择复跑原失败组合
- **THEN** 保留原尝试、锁定输入与重试事实，覆盖完整性和最终结果分别报告；仅当必测非空且全部实跑通过、已执行的可选项没有失败时汇总 `all_passed`；重跑重新鉴权与复核，不静默更换源码、环境或目标

#### Scenario: 使用现有 MCP 工具复用失败环境

- **WHEN** 自动策略要求重试，或授权客户端根据 `test_run_get` 和原不可变输入用 `include_only` 及 `locked_plan` 派生失败组合
- **THEN** 自动重试在原 run 追加 attempt；手动派生经 preview 和 start 复核实际计划、原目标和输入并记录新 run，原覆盖与证据持续可见

#### Scenario: 产物和远端清理状态

- **WHEN** 产生报告、截图、录像、trace 或日志，随后取消队列或产物超过保留期
- **THEN** 按租户、项目、run/cell/attempt、hash 保存并保护访问；结果保留可追踪证据，未确认的子任务或远端会话标正在清理或未知
