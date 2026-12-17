> **0065 单机版** 迁移 0065 在 api_keys 增加 credential_kind 与 web_origin，旧行为 api_key。web_session 持有独立随机凭据摘要，绑定来源，沿用任务授权复核与撤销路径。web_credentials 使用租户和用户复合外键、租户内唯一登录名、随机盐、PBKDF2-HMAC-SHA256 600000 轮和独立版本。web_login_limits 保存租户和 4096 个散列桶内的分钟计数。密码操作不推进成员版本。

# 数据模型与一致性约束 v3

PostgreSQL + versioned migrations；所有timestamp为UTC timestamptz；tenant-owned数据默认以tenant_id过滤并做对象级授权。安全边界不能只靠前端筛选。元数据不保存整库源码、访问token、Guest完整环境变量或聊天全文。

## 1. 关系层

| 实体 | 主要字段/职责 |
| --- | --- |
| tenants/users/roles/role_bindings | 身份、组织、成员和资源范围授权 |
| projects/project_members | id、tenant_id、owner_id、name、slug、description、retention_policy、status |
| provider_instances | id、provider类型、canonical_api_origin、端口、已验证SSH/HTTPS入口aliases、tenant/security scope |
| repositories | id、tenant_id、provider_instance_id、provider_repo_id、object_format、canonical_identity、identity_status |
| repository_aliases | repository_id、normalized_transport_url、observed_url_redacted、verified_at、evidence、case_policy |
| project_repositories | project_id、repository_id、role、workspace_mount_name、default_ref、permission_scope |
| repository_credentials | credential_ref、principal_scope、allowed_repo_ids、expiry；不存明文token |
| project_sources | project_id、source_type=local_manifest/archive/artifact/test_suite（仅非Git来源）、connector_id、mount_name、source_metadata_redacted |
| source_revisions | id、repository_id或project_source_id、commit_oid、tree_oid、file_manifest_id、parent_revision、created_by |
| project_revision_manifests | id、project_id、digest、parent_manifest_id、immutable items：每项project_repository_id或project_source_id、source_revision_id、mount_name、subdirectory_scope、index/dirty_overlay_id |
| business_sessions | id、tenant_id、principal_id、registered_client_id、external_session_ref_hash、status、last_activity_at |
| session_project_bindings | session_id、project_id、repository_selection、resume_mode、preferred_workspace_id、selected_revision、binding_version |
| project_workspaces | id、project_id、owner_id、base_revision_id（项目聚合manifest ID）、branch_ref、state、storage_ref、storage_generation、version/current_generation、dirty_state、save_state、durability、durability_scope、checkpoint_generation、last_durable_checkpoint_id/at |
| workspace_bindings | session_id、agent_task_id、workspace_id、mode、created_at；保留历史 |
| workspace_attachments | workspace_id、sandbox_id、device_slot、rw_mode、fencing_epoch、state、attach/detach times |
| workspace_leases | workspace_id、writer_id、epoch、expires_at、storage_fence_status |
| workspace_checkpoints | workspace_id、manifest_id、index_manifest_id、base_revision（项目聚合manifest）、各source dirty/index overlay、durability、durability_scope、completed_at |
| workspace_sync_jobs | base_manifest、target_manifest、client_manifest、plan_digest、missing_bytes、deletions、conflicts、operation_id |
| file_manifests/file_objects | 相对路径、kind、hash、size、mode、link_target、tombstone、chunk_refs；tenant作用域content addressing |
| agent_tasks/agent_runs | task意图、session/project/workspace、基线、plan_id/profile revision、state；每次attempt单独run |
| agent_run_steps | execution/tool/test/checkpoint/merge事件引用、时间、结果、redacted error |
| project_indexes | project_id、revision/checkpoint、indexer_version、status、artifact_ref、created_at |
| knowledge_entries | scope、source_file、symbol、range、revision、content_ref、summary_origin、stale状态 |
| knowledge_acl_bindings | 与源代码同等或更严格权限，不因检索扩大可见范围 |

Project与Repository通过中间表关联，不对remote URL设置“全局唯一Project”约束。

## 2. 运行基础设施

保留并完善原有表：

| 实体 | 关键字段 |
| --- | --- |
| hosts | id/name/os/kernel/arch/cpu/memory/disk、kvm_status、agent_version、firecracker_version、jailer_version、capabilities、last_heartbeat、drain/maintenance |
| sandboxes | tenant/host/template/session、runtime_instance_id/provider_sandbox_id/provider_state/plan_id、state、vcpu/memory/disk、guest_agent_state、workspace_ready、runtime_generation、timestamps、policy_id、observed_state_version |
| sandbox_runtime_inventory | 私有pid/start_time/socket/netns/tap/cgroup/paths，限Host管理权限 |
| sandbox_lifecycle_policies | max_runtime_mode、running_budget、idle_timeout、idle_activity_kinds、expiration_action、pause_mode、delete_at、hibernate_retention、warning_before |
| sandbox_events | from/to、reason、actor、operation、generation、sequence、occurred_at |
| templates/template_versions/template_builds | kernel/rootfs/Guest Agent、build recipe/lock、artifact hash、Firecracker兼容性、创建者、状态 |
| vm_snapshots | memory_ref、vmstate_ref、disk_manifest_ref、compatibility_manifest、parent/diff_chain、consistency_level、status |
| volumes/volume_attachments | owner/size/backend/generation、single-writer status、retention、device slot、attachment state |
| network_policies/port_mappings | tenant、规则版本、egress、DNS、IPv4/IPv6、预览授权、revoked_at |
| executions/pty_sessions/debug_sessions | sandbox/workspace/principal/run、command redacted、timeout、process scope、cursor、result、closed_at |
| operations/operation_attempts | type、idempotency、request_hash、state、lease、retry、host assignment、progress、result_ref、error |
| audit_logs | actor、scope、action、target、request_id、source_ip、redacted_parameters、outcome |
| event_outbox/webhook_deliveries | 数据库状态变化和对外事件投递可恢复 |
| api_keys/settings/artifacts/storage_policies | API key仅hash/last prefix、设置版本、对象refs、backup policy |

指标高频样本进入Prometheus/时序存储；数据库只记录最近采样摘要及索引，不能无限累积每秒完整JSON。

## 3. 唯一键与并发

- 业务会话映射唯一键：`(tenant_id, principal_id, registered_client_id, external_session_ref_hash)`，只在external ref存在时约束；opaque ref不是登录凭证。
- 仓库稳定身份：tenant/security scope内`(provider_instance_id, provider_repo_id)`已验证时唯一；unverified URL不能强行并库。
- 同一Repository可映射多个Project；Project相同显示名允许但slug唯一范围明确。
- 每个可写Workspace至多一个active writer；用部分唯一索引+事务锁配合Host/storage fencing，数据库约束不代替I/O隔离。
- checkpoint manifest不可变；publish需hash验证且CAS更新workspace latest pointer。
- 幂等键作用域+request_hash，不能跨用户命中他人任务结果。
- merge plan绑定source revision、target expected tip、conflict list和授权scope；tip变化后重新plan。
- task lease超时可重新领取；被撤销epoch的worker不得继续提交状态/写入artifact manifest。
- 生命周期删除不得级联删除project/workspace/checkpoint/持久Volume。外键以restrict或显式引用管理。

## 4. 关键索引

Project tenant/name/last_access；repository aliases；Session mapping；Workspace project/owner/state；active attachment；due lifecycle/delete_at；operations state/lease_expires；events sandbox/sequence；agent_runs task/time；checkpoint workspace/completed；knowledge project/revision/ACL；audit tenant/time。

## 5. 数据耐久与垃圾回收

先写临时对象 → 校验hash和大小 → 满足durability policy → 事务发布manifest引用 → 通知saved。失败保留可恢复任务，不发布半成品manifest。

GC使用引用扫描、retention和宽限期，覆盖Project、Workspace、Snapshot、任务artifact和进行中的upload；不能仅按文件mtime删除。记录logical_bytes、physical_bytes、reserved_bytes、backup_bytes以免COW/稀疏盘配额失真。

项目删除先撤销访问与写租约、关闭active计算、按用户选择处理备份及retention；在grace period内可恢复。真正purge必须独立审计。

## 6. 升级兼容

如果旧版仅有Sandbox及Volume，先新增实体和nullable引用，按明确资源所有者迁移持久盘，再收紧约束；不得在迁移时猜测remote归属或删除未归类盘。支持回滚schema的范围应说明，数据备份先验证可恢复。

## 7. 多仓库版本与状态统一补充

一个Project Workspace可含多个仓库/非Git输入。`base_revision_id`必须引用不可变`project_revision_manifests.id`，其中items固定每个来源的revision、挂载名、scope及dirty/index overlay；单个Git commit不能代表整个项目。API `/projects/{id}/revisions`返回聚合版本，单仓库版本在其source下检索。`project_repositories`仅Git，`project_sources`仅非Git；不要维护两套重复的Git关联。

规范wire枚举见 [DOMAIN_CONTRACTS.md](DOMAIN_CONTRACTS.md)。已保存旧checkpoint与当前dirty代码可以同时存在；状态必须拆为dirty_state、save_state、durability、durability_scope，不互相覆盖。Project整体恢复验证全部manifest项，禁止某个仓库悄悄切到最新分支。

## 8. 环境档案与运行时扩展表

| 表 | 主要字段和约束 |
| --- | --- |
| project_identities | tenant/project、kind、issuer_namespace/instance、identity_key_hash、verification/evidence、revoked_at；可一线索多项目 |
| runtime_instances | provider_kind、endpoint_ref、server credential_ref、版本/pin、admin endpoint隔离、status |
| provider_capability_probes | instance、capability、supported/unsupported/unverified、版本、证据、checked_at/expires_at |
| environment_template_revisions | template_revision_id、镜像digest/native artifacts/E2B template+build、runtime instance、attributes hash、state |
| toolchain_installations | template revision、implementation/version、installation_id、absolute executable/activation、probe evidence |
| profile_verifications | profile revision、template revision、suite version、task coverage、result、evidence |
| environment_profiles | profile_id、tenant、name、owner、active/archived、current_revision_id、version |
| environment_profile_revisions | profile_revision_id、profile_id、immutable spec/hash、creator/time、parent revision |
| project_environment_bindings | project_id、normalized scope_key、task_kind、role、target discriminator、profile/revision、policy、version、active |
| environment_usage_history | project/session/task/run、plan/profile/revision、requested/observed配置、基线/指纹、result/artifact/checkpoint refs、时间；append-only |
| resolved_environment_plans | plan_id、project、immutable inputs、profile/template revision、provider instance/artifact、selected tools、policy/target版本、hash/有效期 |
| task_component_bindings | task/run、component_key、role、dependencies、plan_id、sandbox/workspace/service refs、state |

JSONB 只用于有 schema 的可扩展 attributes/spec，常用筛选字段建索引；不可用一个任意 JSON 替代完整约束。Secret 永远是引用。HTTP 返回的脱敏 observed 值与凭证存储分开。

Binding 的项目/任务/角色/目标/scoped key 采用规范化键；target_id 可空时明确 null 参与唯一规则，不能依赖默认 SQL NULL 行为生成多个“默认绑定”。同优先级重叠必须冲突或返回 needs_selection，不以最近更新时间自动覆盖。历史以 project/context/time 建索引，默认绑定用独立表。

## 9. 测试计划与矩阵数据

| 表 | 主要字段 |
| --- | --- |
| test_targets/test_target_revisions | project/name、target_id、URL/origins、网络策略、secret refs、revision/hash、状态；URL非全局唯一 |
| test_suites/test_suite_revisions | project_source、manifest/assets、framework/入口、配置hash、不可变revision |
| test_plans/test_plan_revisions | project、suite+target revision、environments/DAG、matrix、include/exclude、限额、retention、CAS pointer |
| matrix_previews | preview_id、test_plan revision、project manifest、展开后的cell/component plans、hash、valid_until、覆盖和成本/资源估计 |
| test_runs | test_run_id、preview/hash、session/project、execution_policy、state、coverage_complete、aggregate result |
| test_run_cells | cell_id/run、immutable dimensions/required、capability status、plans、state、blocked reason |
| test_attempts | attempt_id/cell、ordinal、runtime/browser refs、实际OS/版本、workspace、时间、结果/timeout/取消、flaky证据 |
| test_artifacts | artifact_id/project/run/cell/attempt、kind、private object_ref/hash/size、content_type、retention、脱敏与访问等级 |
| test_service_bindings | run/component、服务地址代理、readiness、网络scope、lease、cleanup operation |
| browser_provider_instances | local/remote protocol、endpoint_ref、credential_ref、能力探测、允许browser/OS、status；独立于target |

唯一键覆盖 run+cell identity、cell+attempt ordinal、run+component_key；worker epoch 防止旧 attempt 写回新结果。取消父 run 要编排所有子执行/远端 browser session 的取消与最终对账；不是仅更新父表状态。

## 10. v2→v3 数据迁移

旧 Sandbox.template_id 作为历史 requested/observed 证据保留，不凭一次运行自动创建全项目默认。明确用户配置可迁移为 legacy profile revision；关联不明的数据保留待映射。旧 Git 项目补 project_kind，不强制补假 repository；非 Git 建源manifest。新增表/nullable引用后再回填和收紧约束；历史不会随着镜像 alias 移动而改写。

profile/plan/TestPlan 与镜像产物、来源revision均纳入引用GC。归档profile或停止Sandbox不删除审计历史；删除包含敏感测试产物的项目按保留策略独立清理并记录结果。
