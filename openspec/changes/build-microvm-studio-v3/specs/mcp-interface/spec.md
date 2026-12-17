# Spec Delta

## Purpose

让已认证 MCP 客户端通过固定版本协议发现并调用完整平台能力，跨连接保持独立业务会话，并取得结构化、可授权和可验证的运行反馈。

## ADDED Requirements

### Requirement: MCP-01 真实协议、双传输与兼容性

MCP Server SHALL 支持 stdio 和 Streamable HTTP，分别实现合同的 `2026-07-28` 与 `2025-11-25` profile。工具、资源模板、资源与提示词调用走统一授权服务；协议输出、错误和操作进度遵照固定版本合同。

#### Scenario: 两代客户端发现、调用和重连

- **WHEN** 官方客户端分别使用现代 discover/请求元数据与 legacy initialize 生命周期，通过两种传输连接、读资源和调用工具
- **THEN** 版本协商遵照所选 profile；stdio stdout 仅协议；重连保持允许的业务 Session，资源读权限和副作用授权重新校验

### Requirement: MCP-02 完整工具合同与实际行为

平台 SHALL 实现 `contracts/mcp-tools.json` 的 132 项工具并保留原 95 项名称与兼容行为。校验输入及结构化输出，权限、CAS、幂等、异步操作以及实际 Provider 能力纳入工具结果，生产只公布有实现的可用工具。

#### Scenario: 完整合约和真实业务链

- **WHEN** 按固定 schema 校验目录，并使用真实客户端完成 Git 恢复、多环境选择、无 Git suite 创建、矩阵运行与产物查询
- **THEN** 每项工具的成功、拒绝和能力限制均可追踪证据；接受操作后查询最终状态，关键路径的绑定、文件哈希、环境版本和结果与 REST 一致

#### Scenario: 无上传授权和副作用保护

- **WHEN** 客户端传入未授权目录、跨租户对象、未知字段、过期 generation 或自称同意执行
- **THEN** 返回相应同步、校验、冲突或权限信息，受保护数据和资源未发生越界变更
