# Proposal

## Why

现有资料包定义了 MicroVM Studio v3 的产品和接口，应用源码仍待实现。交付目标是让用户在私有部署中一次登记项目，跨会话恢复代码和任务环境，使用隔离的 MicroVM 开发、调试和运行浏览器矩阵。

## What Changes

- 实现 Go/PostgreSQL 控制面，统一 Web、REST、MCP 和权限审计。项目来源、工作区、会话、任务、运行实例和测试产物各有独立身份和保留策略。
- 实现 Git/非 Git 导入、授权 Connector、差量同步、可恢复 checkpoint、单写者租约、多 Agent 隔离、受控合并和版本化知识检索。
- 接入独立部署的 E2B Runtime，交付原生 Firecracker 后端、Guest 执行和 Go/Python 调试。按实测能力处理生命周期、持久卷、网络策略和回收。
- 提供经过验证的多版本环境目录、不可变 profile revision 和执行计划。跨会话按任务上下文复用绑定，记录实际版本和使用证据。
- 实现无 Git 测试项目、授权目标、版本化套件与矩阵。支持真实 Linux 三引擎和经授权的 Remote WebDriver，保留独立 cell/attempt 的证据与覆盖结果。
- 接通 shadcn 管理台全路由、132 个 MCP 工具、resources/prompts 和双传输/协议。Web/REST 补齐身份撤销、浏览器 Provider 管理及从原运行派生失败组合的操作，沿用已有 MCP 工具合同。
- 提供版本锁、安装/升级/备份恢复脚本、实机验收、操作文档和源码 ZIP。交付报告按 `checklists/requirements.csv` 的 36 个 ID 记录证据。

## Capabilities

### New Capabilities

- `platform-access`：身份、租户授权、配额和审计。
- `project-data`：项目身份、Git/非 Git 来源、同步、工作区和持久化。
- `developer-workflows`：会话、Agent 任务、Guest 调试和知识检索。
- `sandbox-runtime`：E2B/Native 运行时、节点、存储、生命周期和网络。
- `environment-catalog`：镜像构建、验证、环境配置及确定性复用。
- `browser-testing`：套件、测试目标、浏览器矩阵、隔离执行和结果。
- `mcp-interface`：工具、资源、提示词、协议兼容和业务编排。
- `management-console`：真实管理页、调试台、环境档案和测试体验。
- `self-hosting`：部署、升级、恢复和交付验收。

### Modified Capabilities

已有规范通过 `docs/DOMAIN_CONTRACTS.md`、相应专项文档和 `contracts/mcp-tools.json` 约束新增实现。

## Impact

影响 Go 控制面和 worker、Host/Guest Agent、Connector、数据库迁移和受保护的对象存储、E2B API/envd、Firecracker/Jailer、浏览器执行及 Web 前端。须提供 OpenAPI 3.1、版本和许可记录、Compose/systemd 以及目标 Linux 环境的真实验收。高级全局去重与预取、GPU、实时迁移和大规模调度优化沿用 `docs/ROADMAP.md` 的可选范围。测试范围为授权隔离环境及已登记的测试目标。
