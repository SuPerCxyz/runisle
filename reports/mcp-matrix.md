# MCP 逐工具观测

来源与复现见 [MCP 验收](mcp-acceptance.md)。合同 SHA-256 为 `bfa5ad2c970aa53d7a0eb082a8dc711b2130bd08d5d76c512a298b8ef536ac52`。

共 132 个工具。103 个收到过 ok，其中 5 个也收到过 accepted。另有 29 个仅返回 accepted。未观测到有效业务回复的工具为 0 个。标准拒绝矩阵包含 1056 次调用。去重后另有 272 条业务场景事件。

- admin 在每一协议和传输组合下均有 82 个发现后拒绝非法参数、0 个权限拒绝和 50 个当前能力不支持。
- viewer 在每一协议和传输组合下均有 43 个发现后拒绝非法参数、80 个权限拒绝和 9 个当前能力不支持。

I 表示 INVALID_ARGUMENT，F 表示 FORBIDDEN，U 表示 UNSUPPORTED_CAPABILITY。H 为 Streamable HTTP，S 为 stdio，26 和 25 分别代表 2026-07-28 与 2025-11-25。每行分别列出业务请求返回 ok 与 accepted 的实际通道。其余列含独立的错误和待处理状态。短横线表示本轮未观察到对应结果。ok 仅指工具成功响应，任务结论与异步终态请看末列和对应测试。用例省略 TestPostgres 前缀。TestNativePTYKVM 和 TestNativeMatrixKVM 为独立实机验证，其余均为本机隔离用例。完整事件仅记录工具、传输、协议、类别与测试名，见 [脱敏事件](mcp-events.json)。

| 工具 | 所需权限 | admin | viewer | ok | accepted | 其他业务响应 | 有效回复用例 | 额外终态断言 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| agent_run_get | task:read | I | I | H26 | - | NOT_FOUND | AgentTaskIsolationAndCancellation | - |
| agent_task_cancel | task:write | I | F | - | H26 | - | AgentTaskIsolationAndCancellation | 取消完成，保留检查点 |
| agent_task_create | task:write | I | F | H26 | - | - | AgentTaskIsolationAndCancellation, ProjectKnowledgeRevisionsAndRevocation | - |
| agent_task_get | task:read | I | I | H26 | - | - | AgentTaskIsolationAndCancellation | - |
| agent_task_list | task:read | I | I | H25 | - | - | AgentTaskIsolationAndCancellation | - |
| debug_session_action | sandbox:debug | U | F | H25 | - | - | DebugRESTMCP | - |
| debug_session_get | sandbox:debug | U | F | H25 | - | NOT_FOUND | DebugRESTMCP | - |
| debug_session_start | sandbox:debug | U | F | H25 | - | - | DebugRESTMCP | - |
| debug_session_stop | sandbox:debug | U | F | - | H25 | - | DebugRESTMCP | 过期会话回收，重复停止只清理一次 |
| environment_analyze | project:read, environment:write | I | F | H26 | - | - | EnvironmentDirectoryExecutionAndRevocation | - |
| environment_plan_get | environment:read | I | I | H25, H26 | - | - | EnvironmentDirectoryExecutionAndRevocation, NativeMatrixProduct, TestNativeMatrixKVM | - |
| environment_profile_archive | environment:write | I | F | H26 | - | - | EnvironmentDirectoryExecutionAndRevocation | - |
| environment_profile_create | environment:write | I | F | H26 | - | - | EnvironmentDirectoryExecutionAndRevocation | - |
| environment_profile_get | environment:read | I | I | H26 | - | - | EnvironmentDirectoryExecutionAndRevocation | - |
| environment_profile_list | environment:read | I | I | H26 | - | - | EnvironmentDirectoryExecutionAndRevocation | - |
| environment_profile_update | environment:write | I | F | H26 | - | - | EnvironmentDirectoryExecutionAndRevocation | - |
| environment_resolve | project:read, environment:write | I | F | H26 | - | - | EnvironmentHistoryRanksVerifiedBuilds | - |
| image_build_get | image:read | I | F | H25, H26 | - | - | ImageBuildRESTMCP | - |
| image_build_start | image:build | U | F | - | H25, H26 | IDEMPOTENCY_CONFLICT | ImageBuildRESTMCP | 本批仅取消和失败，成功构建另见实机报告 |
| image_catalog_get | image:read | I | I | H26 | - | - | EnvironmentDirectoryExecutionAndRevocation | - |
| image_catalog_list | image:read | I | I | H26 | - | - | EnvironmentDirectoryExecutionAndRevocation | - |
| image_catalog_register | image:write | I | F | H26 | - | - | EnvironmentDirectoryExecutionAndRevocation | - |
| image_catalog_set_status | image:write | I | F | H26 | - | - | EnvironmentDirectoryExecutionAndRevocation | - |
| operation_cancel | operation:write | I | F | H26 | H26 | - | GuestCheckpointPersistsAndFences, ImageBuildRESTMCP, MCPSharedOperations | 已取消，目标项目保持活动 |
| operation_get | operation:read | I | I | H25, H26 | H26 | - | GuestCheckpointPersistsAndFences, MCPSharedOperations, NonGitTestMatrix, ProjectIdentityBindProofs, WorkspaceCommit | 读回完成的归档操作 |
| project_archive | project:write | I | F | - | H26 | - | MCPSharedOperations | 跨会话读回 archived，另测取消 |
| project_create | project:write | I | F | H25, H26, S25, S26 | - | FORBIDDEN, IDEMPOTENCY_CONFLICT | MCPAuthorization, MCPSharedOperations, MCPTransports | - |
| project_delete | project:delete | I | F | - | H26 | FORBIDDEN, INVALID_ARGUMENT | ProjectDeletion | 进入保留，另验撤权阻断和到期回收 |
| project_environment_bind | project:write, environment:write | I | F | H26 | - | - | EnvironmentDirectoryExecutionAndRevocation, EnvironmentHistoryRanksVerifiedBuilds | - |
| project_environment_history | project:read, environment:read | I | I | H26 | - | - | EnvironmentDirectoryExecutionAndRevocation, EnvironmentHistoryRanksVerifiedBuilds, SessionOpenLaunchesAndContinuesWorkspace | - |
| project_environment_list | project:read, environment:read | I | I | H26 | - | - | EnvironmentDirectoryExecutionAndRevocation | - |
| project_environment_unbind | project:write, environment:write | I | F | H26 | - | - | EnvironmentDirectoryExecutionAndRevocation, EnvironmentHistoryRanksVerifiedBuilds | - |
| project_get | project:read | I | I | H25, H26 | - | INVALID_ARGUMENT, NOT_FOUND | MCPSharedOperations | - |
| project_identity_bind | project:write | I | F | H26 | - | - | ProjectIdentityBindProofs | - |
| project_import | project:write, workspace:write | I | F | H26 | - | NOT_FOUND | GitConnectorSourceRoundTrip, NonGitTestMatrix | - |
| project_index_build | knowledge:write | I | F | H26 | - | NOT_FOUND | ProjectKnowledgeRevisionsAndRevocation | - |
| project_index_delete | knowledge:write | I | F | H25, H26 | - | FORBIDDEN, IDEMPOTENCY_CONFLICT, NOT_FOUND | KnowledgePrivateHistory, ProjectDeletion, ProjectKnowledgeRevisionsAndRevocation | - |
| project_knowledge_get | knowledge:read | I | I | H25 | - | NOT_FOUND | KnowledgePrivateHistory, ProjectKnowledgeRevisionsAndRevocation | - |
| project_knowledge_search | knowledge:read | I | I | H25, H26 | - | NOT_FOUND | ProjectKnowledgeRevisionsAndRevocation | - |
| project_list | project:read | I | I | H26 | - | - | MCPTransports | - |
| project_resolve | project:read | I | I | H26 | - | needs_selection, unavailable | ConnectorRemoteChoice, GitConnectorSourceRoundTrip | - |
| repository_probe | repository:read | I | I | H26, S25 | - | NOT_FOUND | RepositorySecretsHTTPMCP | - |
| repository_push | repository:push | U | F | - | H26 | FORBIDDEN | RepositoryPushTransports | 隔离 TLS 仓库核对分支，仅接收一次 |
| repository_sync_apply | repository:write, workspace:write | I | F | H26 | - | - | GitConnectorSourceRoundTrip | - |
| repository_sync_plan | repository:read, workspace:read | I | I | H26 | - | NOT_FOUND | GitConnectorSourceRoundTrip | - |
| runtime_provider_get | runtime:read | I | I | H26 | - | - | EnvironmentDirectoryExecutionAndRevocation | - |
| runtime_provider_list | runtime:read | I | I | H26 | - | - | NativeCatalogRouting | - |
| sandbox_create | sandbox:write | U | F | - | H25, H26 | - | EnvironmentDirectoryExecutionAndRevocation, MCPSharedOperations, NativeCatalogRouting, RuntimeBudgetRESTAndMCPSharePolicy | 启动完成，另验受理时来宾尚未就绪 |
| sandbox_delete_file | workspace:write | U | F | - | H26 | - | TestNativePTYKVM | 删除完成，目录复查为空 |
| sandbox_destroy | sandbox:write | U | F | - | H25 | FORBIDDEN | MCPSharedOperations | 回收完成，提供方无残留 |
| sandbox_download_file | workspace:read | U | U | H26 | - | - | GuestTransfer | - |
| sandbox_events_list | sandbox:read | I | I | H25, H26 | - | INVALID_ARGUMENT, NOT_FOUND | MCPSharedOperations | - |
| sandbox_exec | sandbox:exec | U | F | H25 | H25 | UNSUPPORTED_CAPABILITY | MCPSharedOperations | 读回退出结果，与 REST 共用执行记录 |
| sandbox_exec_cancel | sandbox:exec | I | F | H26 | - | NOT_FOUND | MCPSharedOperations | - |
| sandbox_exec_get | sandbox:read | I | I | H26 | - | NOT_FOUND | MCPSharedOperations | - |
| sandbox_exec_start | sandbox:exec | U | F | - | H26 | STALE_VERSION | MCPSharedOperations, TestNativePTYKVM | 执行完成，提供方仅执行一次 |
| sandbox_extend_ttl | sandbox:write | U | F | H26 | - | - | RuntimeBudgetRESTAndMCPSharePolicy | - |
| sandbox_fork | sandbox:write | U | F | - | H25 | - | SandboxFork | 独立冷克隆，核对子实例与回收 |
| sandbox_get | sandbox:read | I | I | H26 | - | - | MCPSharedOperations | - |
| sandbox_health_check | sandbox:read | I | I | H25, H26 | - | - | MCPSharedOperations, RuntimeBudgetRESTAndMCPSharePolicy | - |
| sandbox_hibernate | sandbox:write | U | F | - | H25 | - | SnapshotRESTMCP | 休眠完成，保留快照 |
| sandbox_kill | sandbox:write | U | F | - | H25 | FORBIDDEN, UNSUPPORTED_CAPABILITY | MCPSharedOperations | 终止完成，健康状态不再就绪 |
| sandbox_list | sandbox:read | I | I | H26 | - | NOT_FOUND | MCPSharedOperations, SessionOpenLaunchesAndContinuesWorkspace | - |
| sandbox_list_files | workspace:read | U | U | H26 | - | - | TestNativePTYKVM | - |
| sandbox_logs_get | sandbox:read | I | I | H26 | - | UNSUPPORTED_CAPABILITY | MCPSharedOperations | - |
| sandbox_metrics_get | sandbox:read | U | U | H26 | - | UNSUPPORTED_CAPABILITY | TestNativePTYKVM | - |
| sandbox_mkdir | workspace:write | U | F | H26 | - | - | TestNativePTYKVM | - |
| sandbox_network_get | sandbox:read | U | U | H26 | - | - | PreviewAuthorization | - |
| sandbox_network_policy_set | network:write | U | F | H26 | - | - | PreviewAuthorization | - |
| sandbox_operation_get | sandbox:read | I | I | H26 | H26 | NOT_FOUND | MCPSharedOperations | 受理与终态分别读回 |
| sandbox_pause | sandbox:write | U | F | - | H26 | - | TestNativePTYKVM | 已暂停 |
| sandbox_port_expose | network:write | U | F | H26 | - | - | PreviewAuthorization | - |
| sandbox_port_list | sandbox:read | U | U | H26 | - | - | PreviewAuthorization | - |
| sandbox_port_revoke | network:write | U | F | H26 | - | - | PreviewAuthorization | - |
| sandbox_process_kill | sandbox:exec | U | F | - | H26 | - | TestNativePTYKVM | 执行已取消，进程列表已清空 |
| sandbox_process_list | sandbox:read | U | U | H26 | - | UNSUPPORTED_CAPABILITY | TestNativePTYKVM | - |
| sandbox_pty_close | sandbox:exec | U | F | - | H25 | - | TestNativePTYKVM | 终端到达 EOF，清理来宾进程组 |
| sandbox_pty_open | sandbox:exec | U | F | H25 | - | - | TestNativePTYKVM | - |
| sandbox_pty_resize | sandbox:exec | U | F | H25 | - | - | TestNativePTYKVM | - |
| sandbox_pty_write | sandbox:exec | U | F | H25 | - | - | TestNativePTYKVM | - |
| sandbox_read_file | workspace:read | U | U | H26 | - | - | TestNativePTYKVM | - |
| sandbox_reboot | sandbox:write | U | F | - | H26 | - | SandboxPower | 重启完成，重验新运行实例 |
| sandbox_resume | sandbox:write | U | F | - | H26 | - | TestNativePTYKVM | 恢复运行，可读取原文件 |
| sandbox_set_lifecycle_policy | sandbox:write | U | F | H26 | - | - | RuntimeBudgetRESTAndMCPSharePolicy, ScheduledDeletionRESTMCP | - |
| sandbox_snapshot_create | snapshot:write | U | F | - | H26 | - | TestNativePTYKVM | 快照入列表，恢复后原文件可读 |
| sandbox_snapshot_list | snapshot:read | I | I | H25, H26 | - | - | SnapshotRESTMCP, TestNativePTYKVM | - |
| sandbox_snapshot_restore | snapshot:write | U | F | - | H25 | FORBIDDEN | SnapshotRESTMCP | 新运行实例就绪，重复恢复共用操作 |
| sandbox_start | sandbox:write | U | F | - | H26 | - | SandboxPower | 启动完成 |
| sandbox_stop | sandbox:write | U | F | - | H26 | - | SandboxPower | 关机完成 |
| sandbox_unhibernate | sandbox:write | U | F | - | H25 | - | SnapshotRESTMCP | 唤醒完成 |
| sandbox_upload_file | workspace:write | U | F | H26 | - | - | GuestTransfer | - |
| sandbox_watch_directory | workspace:read | U | U | H26 | - | - | TestNativePTYKVM | - |
| sandbox_write_file | workspace:write | U | F | H26 | - | - | TestNativePTYKVM | - |
| session_bind_project | session:write, project:read | I | F | H26 | - | STALE_VERSION | SessionRESTMCP | - |
| session_get | session:read | I | I | H26 | - | NOT_FOUND | SessionRESTMCP | - |
| session_list | session:read | I | I | H26 | - | - | SessionRESTMCP | - |
| session_open | session:write, project:read, workspace:write, sandbox:write | I | F | H26 | H26 | needs_selection, needs_sync, unavailable | SessionOpenLaunchesAndContinuesWorkspace | 来宾就绪，下一会话继续工作区 |
| session_unbind_project | session:write, project:read | I | F | H26 | - | - | UnbindIdempotencyTargetsBinding | - |
| test_artifact_list | test:read, artifact:read | I | I | H26 | - | - | NativeMatrixProduct, NonGitTestMatrix | - |
| test_matrix_preview | test:write, environment:write | I | F | H25, H26 | - | - | NativeMatrixProduct, NonGitTestMatrix, TestNativeMatrixKVM | - |
| test_plan_archive | test:write | I | F | H26 | - | - | NonGitTestMatrix | - |
| test_plan_create | test:write | I | F | H25, H26 | - | - | NativeMatrixProduct, NonGitTestMatrix, TestNativeMatrixKVM | - |
| test_plan_get | test:read | I | I | H25, H26 | - | - | NativeMatrixProduct, NonGitTestMatrix, TestNativeMatrixKVM | - |
| test_plan_list | test:read | I | I | H26 | - | - | NonGitTestMatrix | - |
| test_plan_update | test:write | I | F | H26 | - | - | NonGitTestMatrix | - |
| test_run_cancel | test:execute | I | F | H26 | - | - | NativeMatrixProduct, TestNativeMatrixKVM | 创建中取消，等待终态与清理 |
| test_run_get | test:read | I | I | H25, H26 | - | NOT_FOUND | NativeMatrixProduct, NonGitTestMatrix, TestNativeMatrixKVM | - |
| test_run_list | test:read | I | I | H26 | - | - | NonGitTestMatrix | - |
| test_run_start | test:execute, sandbox:write, workspace:write | I | F | H25, H26 | - | - | NativeMatrixProduct, NonGitTestMatrix, TestNativeMatrixKVM | 复跑保留断言失败与独立尝试记录 |
| test_target_archive | test:write | I | F | H26 | - | - | NonGitTestMatrix | - |
| test_target_create | project:write, test:write | I | F | H26 | - | - | NonGitTestMatrix | - |
| test_target_get | test:read | I | I | H26 | - | - | NonGitTestMatrix | - |
| test_target_list | test:read | I | I | H26 | - | - | NonGitTestMatrix | - |
| test_target_update | test:write | I | F | H26 | - | - | NonGitTestMatrix | - |
| volume_attach | volume:write | U | F | - | H26 | - | NativeVolumes | 已挂接 |
| volume_create | volume:write | U | F | - | H26 | - | NativeVolumes | 卷已可用 |
| volume_delete | volume:delete | U | F | - | H26 | - | NativeVolumes | 已删除 |
| volume_detach | volume:write | U | F | H26 | - | - | NativeVolumes | - |
| volume_list | volume:read | U | U | H26 | - | - | NativeVolumes | - |
| workspace_attach | workspace:write, sandbox:write | U | F | - | H26 | - | SandboxPower | 已挂接并读回工作文件 |
| workspace_checkpoint | workspace:write | I | F | - | H26 | - | GuestCheckpointPersistsAndFences | 已保存，内容与来宾一致 |
| workspace_commit | workspace:commit | I | F | - | H25, H26 | FORBIDDEN, IDEMPOTENCY_CONFLICT, NOT_FOUND | WorkspaceCommit | 提交完成，核对导出 Git bundle |
| workspace_detach | workspace:write, sandbox:write | U | F | H26 | - | - | SandboxPower | - |
| workspace_diff | workspace:read | I | I | H26 | - | - | MCPAuthorization | - |
| workspace_export | workspace:read | I | I | H26 | - | NOT_FOUND | GitConnectorSourceRoundTrip, MCPWorkspacePrepareRestoreExport, WorkspaceCommit | - |
| workspace_get | workspace:read | I | I | H26 | - | NOT_FOUND | GitConnectorSourceRoundTrip, MCPAuthorization, SessionOpenLaunchesAndContinuesWorkspace | - |
| workspace_list | workspace:read | I | I | H26 | - | - | MCPAuthorization, SessionRESTMCP | - |
| workspace_merge_apply | workspace:merge | I | F | H26 | - | MERGE_CONFLICT, NOT_FOUND | WorkspaceMergeCASAndConflicts | - |
| workspace_merge_plan | workspace:read | I | I | H26 | - | - | WorkspaceMergeCASAndConflicts | - |
| workspace_prepare | workspace:write | I | F | H26 | - | NOT_FOUND, WORKSPACE_BUSY | MCPWorkspacePrepareRestoreExport, SessionOpenLaunchesAndContinuesWorkspace | - |
| workspace_restore | workspace:write | I | F | H26 | - | FORBIDDEN, STALE_VERSION, WORKSPACE_BUSY | MCPWorkspacePrepareRestoreExport | - |
| workspace_status | workspace:read | I | I | H26 | - | - | MCPAuthorization, SandboxPower, WorkspaceCommit, WorkspaceStorageHTTP | - |
