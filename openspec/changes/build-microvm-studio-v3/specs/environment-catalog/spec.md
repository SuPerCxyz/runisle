# Spec Delta

## Purpose

将可部署镜像及其验证证据与项目任务的配置、选择和运行结果关联，使用户跨会话复用可解释、可验证且版本固定的执行环境。

## ADDED Requirements

### Requirement: TPL-01 模板构建、发布与证据

平台 SHALL 在受限构建器生成 Provider 支持的版本化产物，保存构建日志、来源、校验摘要、兼容组合和生命周期；发布须有成功构建和探测证据。

#### Scenario: 发布失败保留旧版本

- **WHEN** Native kernel/rootfs 兼容验证失败、普通容器制品缺少可启动要件，或 E2B 构建尚未可用
- **THEN** 候选保留日志和失败原因；旧版本和历史引用仍有效，无法部署的制品不得作为 Ready 运行

### Requirement: ENV-01 多值目录和真实探测

镜像目录 SHALL 记录 OS、架构、libc、工具版本和安装路径、浏览器及系统能力，分开存储安装版本、默认激活和测试过的组合；每个 revision 绑定精确镜像摘要或已验证的 E2B build。

#### Scenario: 按真实属性查询

- **WHEN** 用户按多个语言版本、架构或浏览器能力筛选，或者导入仅含声明标签的制品
- **THEN** 可按多值实测事实查找版本和组合；未经实际版本及启动探测的能力标未验证

### Requirement: ENV-02 版本化 Profile 和多维绑定

平台 SHALL 保存不可变的 profile revision，包括任务配置、进程激活和凭证引用。Project 可以按 `scope`、`task_kind`、`role`、可选 `target_id` 维护多个独立绑定，修改/解绑须遵守 CAS，可归档、复制、校验和回滚至已有 revision。

#### Scenario: 不同任务同存和并发编辑

- **WHEN** 项目同时为后端、前端、单测和浏览器角色配置不同 revision，并有两个客户端编辑同一绑定
- **THEN** 不同上下文绑定各自生效；过期版本更新被拒，旧运行保持原计划，归档项不能成为新自动候选

### Requirement: ENV-03 确定性环境解析与跨会话历史

平台 SHALL 按获准显式请求、当前上下文的最具体有效绑定、匹配指纹的成功历史候选和兼容目录候选依次解析。约束先过滤再排序，歧义请求返回候选。历史从实际 attempt 事件追加，临时 override 与默认绑定独立。

#### Scenario: 换会话与相同优先级候选

- **WHEN** 新会话只给已验证项目与任务上下文，曾存在另一个任务的成功记录、临时 override 或同级候选
- **THEN** 唯一合法绑定自动复用并解释依据；同级无法消歧返回 `needs_selection`，历史不会改写默认绑定

### Requirement: ENV-04 指纹、激活和运行时核验

执行计划 SHALL 锁定版本化输入、环境及浏览器指纹、profile、精确 artifact/build、资源、策略、Provider、目标版本和能力证据。执行前复核当前权限和资格；工具链按进程隔离激活，由执行通道核验实际版本。

#### Scenario: 依赖、能力和权限变化

- **WHEN** lockfile、profile、浏览器、目标、策略或权限变化，镜像 tag 移动，或实测版本与计划不同
- **THEN** 返回 `needs_revalidation`、`incompatible` 或 `blocked` 及差异；既有计划内容保持固定，环境核验前不得运行或伪标 Ready

#### Scenario: 并行激活多版本工具链

- **WHEN** 两个任务在同镜像使用不同 Go、Node 或 Python 安装版本
- **THEN** 进程和 PTY 分别使用各自 activation，记录实际版本和隔离缓存证据，共享基础工具不改变其他任务版本
