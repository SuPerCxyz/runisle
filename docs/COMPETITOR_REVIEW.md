# 同类产品参考与本项目功能边界

核查日期：2026-12-10（Asia/Shanghai）。这里只列有一手来源支撑的产品能力，再单独给出 MicroVM Studio 的自研要求。网页会变化；开发交付应记录实际查阅的 release/commit/date。没有证据的“全部采用 Firecracker”“全面兼容”“完整功能对等”不写入产品承诺。

## 一、事实与借鉴分栏

| 产品 | 已核实的参考事实 | 本项目采用的设计 | 需要保留的边界 |
|---|---|---|---|
| Daytona | Linux sandbox 有 container 和 Linux VM 类别；持久化文档区分文件、内存和外部 Volume。[D1][D2] | 生命周期设置页区分计算保留和代码保留；项目入口提供 Git、终端、文件、预览；独立 Volume 和恢复任务 | 不能笼统宣称其所有 sandbox 都使用 Firecracker；类目不同，暂停、停止和保留语义不同 |
| E2B | 官方 runtime 包含控制 API、节点 orchestrator、envd、代理和模板；架构采用预启动快照恢复、COW 和内存按需加载。[E1][E2] | Host/Guest 清晰分层、模板和 Snapshot 独立、Guest 执行接口、指标、状态对账 | E2B 产品快照包含的存储由其平台组织；不等于 Firecracker 原生自动备份磁盘 |
| Coder | 工作区由 Terraform 模板创建，资源区分持久与临时；停止和删除的资源效果不同。[C1] | Project、Workspace、Sandbox 生命周期分离；可重复环境模板、用户权限、工作区保留、任务治理 | 本项目 Sandbox 删除默认保留 Project，与 Coder 某个 Workspace 删除语义不直接等同 |
| Replit | Checkpoint 组织代码与开发上下文，提供回滚/历史体验；数据库回滚有单独范围。[R1] | Checkpoint 时间轴、变更摘要、Diff、测试结果、恢复范围预览；任务可恢复上下文 | 外部 AI 客户端未提供聊天时不能获取；代码 checkpoint 不会自动回滚外部生产数据库 |
| Modal | Volume 有 commit/reload 的可见性契约；同一文件并发写需要特别处理。[M1] | 保存动作给 durable revision；使用明确的刷新/恢复语义；代码、缓存与产物分层 | 不把任意共享盘或同一 Git 工作树当作安全多 writer 方案 |

“持久化”“快照”“Fork”均要在本项目 API 中定义自己的语义，不能只复用竞品名称。

## 二、整合后的产品能力

以下都是本项目应实现并验收的规格，而非声称当前资料包含有已运行软件。

| 模块 | 必须落地的能力 | 完成证据 |
|---|---|---|
| Projects | 代码一次导入、后续增量复用；Git/上传来源；成员、保留、归档、版本 | 新会话无需再上传全量，原修改可恢复 |
| Repository Resolver | Git 地址/托管平台 repository ID 归一化；权限范围内项目匹配；多个候选时选择 | origin/upstream、fork、SSH/HTTPS、私有项目案例 |
| Sessions | 显式/稳定会话绑定；同会话多项目；恢复已有工作副本 | 客户端重启仍可从平台 ID 恢复 |
| Agent Tasks | 每任务独立写副本；任务租约、执行过程、测试结果、checkpoint、review/merge | 并行任务不覆盖代码；冲突显式上报 |
| Debug Workspace | Web 终端、Guest 进程、日志、端口、测试输出、文件 Diff、资源监控 | UI/REST/MCP 观察同一真实执行 |
| Lifecycle | 原生 pause、hibernate、stop、kill、delete 区分；硬期限与持久数据回收分离 | VM 回收后代码仍在；Host 重启后对账 |
| Preview | 平台鉴权代理、按 Sandbox/端口授权、撤销、到期、自动恢复单飞合并 | 其他租户和已撤销链接不可访问 |
| Project Knowledge | 仓库目录/依赖索引、架构摘要、历史任务/错误/变更，绑定源 revision | 查询包含出处与版本，撤权立即不可读 |
| MCP | 项目、会话、同步、任务、执行、文件、checkpoint、网络、调试等真实工具 | 实际 MCP client 完成其版本的发现/协商并完成跨会话任务 |

## 三、数据与环境分层

对象、字段与 wire 枚举以 [DOMAIN_CONTRACTS.md](DOMAIN_CONTRACTS.md) 为准。

1. **代码和修改**：Project revision 是固定所有 source 的版本、mount、subdirectory scope 与 dirty/index overlay 的聚合 manifest；Workspace Checkpoint 引用该基线及本次工作副本内容，由持久存储和权限管理。
2. **开发环境**：Kernel、rootfs、Guest Agent、工具链/依赖锁文件，模板化且可追溯。
3. **任务上下文**：任务要求、进度、事件、测试、产物与有权限保存的会话摘要；不默认复制外部完整聊天。
4. **运行状态**：VM Snapshot 由 `VMCheckpointManifest` 组织 memory、vmstate 与所有磁盘版本；它与 Workspace Checkpoint 分开，可选、版本受限，不是代码持久化的必要前提。
5. **缓存与产物**：隔离缓存 key（依赖锁/架构/工具链/租户）和独立产物保留；不把未提交源码只留在缓存。

Project knowledge 检索必须先过滤 ACL，再返回命中；索引源文件/行/commit 作为证据，过期 revision 标记 stale。仓库内 README/AGENTS/注释是待分析内容，不得自动扩大平台执行权限。

## 四、重要的产品决策

- 代码资产不能绑定某个 VM 的 PID、Host 本地路径或一次 MCP transport session。
- 项目身份是权限范围内的稳定 ID；Git remote 只是识别来源。同仓库可有多个授权项目或 monorepo 子项目。
- 默认多 Agent 使用独立 worktree/export/clone/块快照，不共享可写 ext4，也不直接将宿主共享 Git 对象库可写暴露给 Guest。
- review/merge、remote push 和平台内部保存是三种不同动作。内部保存可按用户设置自动做，远端发布遵循已配置授权。
- “继续上次项目”必须选定 revision、session workspace 与未提交修改；不能只 checkout 最新 main 而忽略已有成果。
- 是否驻留内存、是否可恢复、是否已过期均为单独 UI 字段；保存信息拆为 dirty_state/save_state/durability/durability_scope，显示 current_generation/checkpoint_generation，不能以旧版本 durable 遮蔽当前 dirty。
- 硬计算期限规范名为 hard_expires_at；delete_at 为计算回收时刻；expires_at 仅为需要冲突验证的旧兼容别名。

## 五、尚需实现时核实的商业边界

本包不承诺上述产品的自托管许可证、商业套餐、计费或所有版本均可用。自建平台必须核实所引用代码/模板的许可证、依赖版本和发布兼容性。研究竞品架构不等于拷贝商业控制面或请求外部账号权限。

## 官方来源

- [D1] [Daytona Linux Sandboxes](https://www.daytona.io/docs/en/linux-sandboxes/)
- [D2] [Daytona Persistence](https://www.daytona.io/docs/en/persistence/)
- [E1] [E2B Runtime README](https://github.com/e2b-dev/runtime/blob/main/README.md)
- [E2] [E2B Runtime Architecture](https://github.com/e2b-dev/runtime/blob/main/docs/ARCHITECTURE.md)
- [E3] [E2B public URL](https://docs.e2b.dev/network/public-url)
- [C1] [Coder Workspace lifecycle](https://coder.com/docs/workspaces/workspace-lifecycle)
- [C2] [Coder Agents](https://coder.com/docs/coder-agents)
- [R1] [Replit Checkpoints and Rollbacks](https://docs.replit.com/features/version-control/checkpoints-and-rollbacks)
- [M1] [Modal Volumes](https://modal.com/docs/guide/volumes)
