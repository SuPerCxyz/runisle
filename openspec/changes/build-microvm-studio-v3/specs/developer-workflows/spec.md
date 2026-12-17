# Spec Delta

## Purpose

从稳定的业务会话恢复任务、项目与授权工作区，提供用户可观察的执行、调试、历史、合并和知识检索，并在失败后保护输入和旧结果。

## ADDED Requirements

### Requirement: SES-01 业务会话与项目绑定

平台 SHALL 为认证主体、注册 client namespace 和外部引用维护稳定 Session 映射，支持多个 Project 与独立的 CAS 绑定、切换、解绑和审计。传输协议重连保持已有业务身份。

#### Scenario: 模糊匹配与显式切换

- **WHEN** 会话出现两个合法候选，或当前显式 Project 与已选绑定冲突
- **THEN** 返回候选或 `BINDING_CONFLICT`，保持旧工作区及绑定；独立授权的 CAS 切换保留旧修改与恢复状态

### Requirement: SES-02 从解析到真实就绪

`session_open` SHALL 协调授权、项目解析、固定版本和环境计划、差量传输、工作区物化与 Sandbox 创建或恢复。`continue_workspace` 使用明确的 Workspace，saved 模式使用不可变输入，remote 模式固定实际 Git refs。

#### Scenario: 重试与就绪证据

- **WHEN** 编排被重复提交、需要补齐数据，或 Guest 连接正常但仍未核验 Workspace
- **THEN** 用同一有效操作继续并公开基线与同步进度；Guest 和工作区均核验完成后返回 ready，失败可查询且不重复创建 Sandbox

### Requirement: TASK-01 独立任务、尝试和结果集成

平台 SHALL 为每个并行写任务提供独立工作区和适用的任务分支，固定基线与环境计划，记录日志、结果、diff 和保存状态。取消回收执行范围，重试保留原 attempt；集成按目标 generation 审阅、合并、测试和保存。

#### Scenario: 并发修改与恢复

- **WHEN** 两个任务从同一基线编辑同一文件，随后一个被取消或重试
- **THEN** 两个工作区的字节仍隔离，保留前次证据和有效修改；合并时返回三方冲突，过期目标版本须重新生成计划

### Requirement: DEBUG-01 受控 Guest 工作台

平台 SHALL 提供 Guest 终端、进程、文件、日志、测试和指标，并创建受鉴权的短期端口预览。每次输入、文件访问和进程操作都校验 Sandbox incarnation、工作区范围和资源限制。

#### Scenario: 可观察运行及关闭

- **WHEN** 授权用户启动终端、编辑文件、运行测试并打开端口预览，随后撤权或删除实例
- **THEN** 功能连接实际 Guest，输出及文件变化可核查；结束时撤销通道，取消或超时回收 Guest 任务树

### Requirement: DEBUG-02 Go 与 Python 断点调试

平台 SHALL 在 Guest 提供 Delve 和 debugpy 调试，经鉴权代理实现 launch/attach、断点、继续、暂停、单步、栈、变量和结束。源码版本、资源与 Guest ptrace 授权必须校验。

#### Scenario: 命中断点、版本变化和撤权

- **WHEN** 两种语言分别启动授权调试，用户设置断点并查询栈和变量，随后修改源码版本或结束调试
- **THEN** 实际进程命中断点，响应标明不匹配版本，结束后回收适配器和代理；无权主体无法接入调试端口

### Requirement: KB-01 可溯源知识检索

平台 SHALL 提供授权版本的文件和代码/文档索引、依赖清单、任务/测试历史检索和保留控制。返回来源、范围、摘要、revision/checkpoint、索引时间和 stale 状态，区分稳定与私有 dirty 数据。

#### Scenario: 版本更新与撤权

- **WHEN** 创建新 revision，索引旧版本仍可定位，随后用户请求重新索引或撤回查看权限
- **THEN** 旧索引明确 stale，新索引结果可回溯原文；权限变化同步过滤索引、派生数据和缓存，敏感内容保持排除
