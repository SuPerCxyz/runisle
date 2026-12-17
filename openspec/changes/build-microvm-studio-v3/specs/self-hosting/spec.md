# Spec Delta

## Purpose

让管理员可从交付源码和固定依赖在目标 Linux 环境重复部署、升级、检查、备份和恢复，同时掌握已验证的平台能力及环境限制。

## ADDED Requirements

### Requirement: OPS-01 可复现部署、恢复与验收证据

交付 SHALL 包含版本锁、许可证、环境探测、控制面 Compose、E2B 官方部署、本地 Native systemd 和 Guest 构建、浏览器环境、Connector、幂等升级和卸载、孤儿清理、备份恢复、操作文档、验收证据及源码 ZIP。

#### Scenario: 从空环境安装与备份恢复

- **WHEN** 在获准隔离 Linux 环境部署、登录、导入并执行用例，再从已验证备份恢复
- **THEN** 数据库、manifest、项目字节、计划、保留产物、访问和实际恢复点可验证；升级失败有按版本说明可执行的恢复路径

#### Scenario: 目标能力或凭证缺少

- **WHEN** KVM、E2B Runtime、远端 BrowserProvider 或其凭证不可用
- **THEN** 有对应的部署与探测步骤；真实用例记录环境、证据和阻塞原因；每条 Must 记录实现、测试和剩余验证状态
