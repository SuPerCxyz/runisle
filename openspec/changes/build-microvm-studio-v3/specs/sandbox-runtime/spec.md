# Spec Delta

## Purpose

提供实际可创建和清理的隔离计算实例，按运行时公布可验证的能力。控制面能够解释节点故障、执行状态、期限、存储和网络边界。

## ADDED Requirements

### Requirement: INF-01 节点能力和调度状态

平台 SHALL 提供授权探测、注册、版本、心跳、容量、维护及 drain。Native 据实际能力和占用放置；E2B 使用所支持的调度和独立管理员能力。失联用 `UNKNOWN` 表达并在回联后对账。

#### Scenario: 容量约束和节点失联

- **WHEN** 调度遇到不匹配的架构、配额、未隔离的旧附件、draining 或失联节点
- **THEN** 不在不合格节点分配；显示证据和原因，并在资源所有者提供实测结果后更新状态

### Requirement: VM-01 从创建到 Guest 执行

平台 SHALL 支持从 Web、REST 和 MCP 创建实际 MicroVM，逐步核验创建、启动、Guest 连接和工作区就绪。执行、PTY、文件、进程和资源观测由该实例所属的 Guest 通道实现。

#### Scenario: 两种 Provider 实测

- **WHEN** 分别创建 E2B 与 Native 实例并在授权 Guest 中运行命令和文件操作
- **THEN** 记录实际版本、访问通道、Guest 字节和进程证据；Host/Guest 资源限制和执行身份分别验证

### Requirement: VM-02 生命周期和兼容快照

平台 SHALL 按 Provider 真实语义提供 start、pause、resume、hibernate、stop、kill、delete、snapshot、restore 和 fork；区分 Native resident pause 与保存后退出的 hibernate、E2B pause 和 filesystem-only 恢复。快照与磁盘一致性及兼容证据共同核验。

#### Scenario: 状态与资源跨恢复一致

- **WHEN** 请求受支持的暂停、快照、恢复或 fork
- **THEN** 按实测明确驻留内存/释放资源、磁盘范围、网络重连和重新认证；缺失磁盘或版本不兼容时拒绝恢复

#### Scenario: 局部清理失败

- **WHEN** 实例停止但有 VMM/辅助进程、网络、cgroup 或临时卷未能确认清理
- **THEN** 可见 `CLEANUP_FAILED` 或 `UNKNOWN`，仅由归属 Provider 对账重试，受保护的持久资产保持可恢复

### Requirement: LIFE-01 后台期限、闲置与续期

平台 SHALL 跟踪累计运行期限、idle、绝对硬期限和回收、休眠保留、续期、自动恢复与通知。调度在浏览器关闭和 worker 重启后仍执行，活动任务防 idle 的租约受硬期限约束。

#### Scenario: 保存失败与硬期限同时到达

- **WHEN** 后台到期，临近硬期限时保存失败且 worker 重新领取操作
- **THEN** 计算在有界时间内释放，受保护的唯一可保留副本转恢复资产；E2B 仅承诺已验证可恢复的数据，报告未保存代次，重投不重复销毁

### Requirement: STORE-01 持久卷与附件证据

平台 SHALL 处理卷创建、挂载、卸载、扩容、保留、备份与恢复。只有通过完整数据面和隔离验证的 Provider 能力可用，MMIO 原生基线启动前挂载，在线不支持时明确所需停机重配置。

#### Scenario: 附件和备份降级行为

- **WHEN** 环境只发现卷 API，或原生实例运行中请求未验证的热挂载
- **THEN** 分别使用已验证的 checkpoint 物化路径或返回 `REQUIRES_STOP_RECONFIGURE`；实际挂载和卷恢复以 Guest 和持久字节核验结果为证据

### Requirement: NET-01 网络边界与授权预览

平台 SHALL 对 Host/Guest、Provider、Git worker、浏览器和预览实施按权限配置的网络策略。覆盖 IPv4、IPv6、DNS、出口代理、元数据/管理网边界，预览凭证绑定租户、用户、实例 incarnation、端口、协议和期限。

#### Scenario: 正常访问与非法目的地

- **WHEN** Guest 访问已登记目标，随后目标重定向到不在策略中的地址，或其他实例复用预览令牌
- **THEN** 获准流量可通，越界 DNS、网络、重定向及令牌复用被拒，关闭计算时撤销路由与凭证

### Requirement: RUNTIME-01 固定 Runtime 与资源所有权

平台 SHALL 以独立运行实例接入 E2B 公开 API/envd 和原生 Firecracker/Jailer/Vsock。实例标记 Provider、版本及具体能力证据；E2B 管理端和内部入口隔离，Native 仅管理自有资源。Mock 明示且只用于开发验证。

#### Scenario: 真实能力及所有权检查

- **WHEN** 客户端使用 E2B 创建、连接、执行、暂停和终止，或请求某 Provider 未验证的动作
- **THEN** 公开路径返回真实观测，缺能力明确 `UNSUPPORTED_CAPABILITY` 或未验证状态；租户和另一 Provider 无法访问管理端或操作已有资源
