# Spec Delta

## Purpose

管理项目及其多来源版本、独立工作副本和恢复点，使开发与测试会话可以重用已经保存的输入，在计算回收之后仍能恢复并校验内容。

## ADDED Requirements

### Requirement: PROJ-01 项目管理与保留

平台 SHALL 提供项目创建、读取、更新、导入、归档、引用受控删除和恢复。项目身份、来源和备份保留策略独立于 Sandbox。

#### Scenario: 计算回收后的恢复

- **WHEN** 项目存在已保存的输入和 checkpoint，Sandbox 被删除或控制面重启
- **THEN** 项目 ID、有效引用和可恢复字节保持可用，并公开实际恢复点与保留状态

#### Scenario: 删除和归档

- **WHEN** 用户归档项目，或明确授权删除且引用与保留检查通过
- **THEN** 归档后保留可审计历史；删除按受审计的保留和 GC 流程执行，活跃引用仍受到保护

### Requirement: PROJ-02 非 Git 项目身份与资产

平台 SHALL 支持 `git`、`directory`、`archive`、`artifact`、`target_only`、`empty`、`mixed`，按当前授权验证五类 ProjectIdentity，并提供创建、检查、列出、撤销和 CAS 重绑。非 Git 输入、suite 和目标各自版本化。

#### Scenario: 目录移动、同 URL 与撤销

- **WHEN** 已授权目录移动、其他用户登记相同内容或同目标 URL，或项目身份被撤销
- **THEN** 有效 Connector 凭据可以继续命中原项目；弱线索只产生可见候选；撤销停止该凭据匹配，项目数据和其他有效身份仍可用

#### Scenario: 兼容身份管理入口

- **WHEN** 用户通过 MCP 查看 `project_get.data.identities`，或通过 Web/REST 撤销已登记的身份
- **THEN** 返回值按权限过滤并保持现有 MCP schema；撤销按当前版本和授权执行并追加审计，后续解析拒绝该凭据

### Requirement: REPO-01 Git 仓库身份

平台 SHALL 在权限域内使用可信托管实例与稳定 repository ID 匹配 Git 来源。保存全部 fetch/push URL 与来源，按可信规则处理协议、端口、路径语义、alias、Fork/upstream、无 origin、跟踪分支和仓库改名。

#### Scenario: 同一仓库的不同入口与多个项目

- **WHEN** HTTPS 和 SSH 入口已验证为同一 provider repo，但存在多个获准 Project 或路径范围
- **THEN** 结果保留 Repository 身份并返回经过过滤的候选，等待安全消歧；新的 provider repo ID、未知端口或 Fork 保持独立

### Requirement: REPO-02 独立探测远端可访问性

平台 SHALL 将远端访问状态、项目解析和版本同步分别报告。探测在受限 worker 使用允许的协议、目标和凭证，保持 DNS、重定向、TLS 和 SSH 主机身份检查。

#### Scenario: 空库、权限、网络和 ref 差异

- **WHEN** 受控探测返回空 refs、无匹配 ref、权限失败、私有资源响应或 DNS/超时异常
- **THEN** 返回 `remote_check_status` 的对应状态，保持现有项目和工作区；获授权的已保存版本仍可用

### Requirement: SYNC-01 授权 Connector 与增量同步

平台 SHALL 通过 CLI/IDE Connector 的目录授权或受控导入读取来源。Git 抓取缺失对象或传 bundle/pack，非 Git 以不可变 manifest 补齐缺失字节。每次提交按固定聚合基线验证哈希并原子发布，分别统计客户端上传和后端物化。

#### Scenario: 新会话只上传缺失字节

- **WHEN** 已保存的多来源项目开启新会话，首次内容无变化，随后修改一个文件
- **THEN** 无变化时只交换所需元数据；变化时仅发送缺失对象；多来源 checkpoint 的各来源版本保持固定

#### Scenario: 上传中断与无目录权限

- **WHEN** 上传中断、对象校验失败或远程 MCP 只有一个本地路径字符串
- **THEN** 保留上一版本，支持按已验证对象续传，缺已授权来源时返回 `needs_sync` 及下一步

### Requirement: SYNC-02 精确恢复和冲突保护

平台 SHALL 保留 Git 未推送历史、staged/unstaged 区分、untracked、删除墓碑、重命名、二进制、可执行位和链接语义；处理 detached/unborn、LFS、submodule 与不完整对象。忽略/密钥策略可预览。同步与回写使用固定基线及当前 generation 检测冲突。

#### Scenario: 内容与索引往返恢复

- **WHEN** 导入包含分阶段修改、删除和未授权私密文件的工作副本，保存后从新实例恢复
- **THEN** 授权范围内文件、哈希和索引语义一致，排除和缺少内容可见；源码、日志和知识索引中均无秘密正文

#### Scenario: 并发基线或内容冲突

- **WHEN** 上传时本地内容变化、旧 generation 重投或同一路径出现双方编辑
- **THEN** 响应区分会重试的变化、`STALE_VERSION`/`SYNC_CONFLICT`，保留基线及双方内容；写回、commit、merge 和 push 各自鉴权

### Requirement: WS-01 独立工作区与可信 checkpoint

平台 SHALL 提供准备、clone、checkpoint、恢复、导出、附件状态和保留。每个写入任务具有独立工作副本，每个可写附件只有一个生效写者；无法证明旧写者已隔离时拦截重挂。保存按独立的 dirty、save、durability、scope 与 generation 返回证据。

#### Scenario: 恢复与完整复制

- **WHEN** 已校验 checkpoint 被使用，目标后端缺少 COW 能力
- **THEN** 从固定来源完整复制并校验，产生独立可写副本，恢复和导出保留类型、校验值及访问策略

#### Scenario: 部分失败与硬回收

- **WHEN** 存储写入或事务发布失败，或旧 Host 在租约过期后可能继续写
- **THEN** 保留上次确认的恢复点，报告未保存代次、数据窗口与不确定附件；新写者只能使用已安全隔离的设备或从 checkpoint 创建独立副本
