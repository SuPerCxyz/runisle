package mcpapi

import (
	"context"
	"encoding/json"
	"errors"
	"unicode/utf8"

	"runisle/internal/platform"
)

type arguments map[string]any

func (a arguments) text(key string) string {
	value, _ := a[key].(string)
	return value
}

func (a arguments) optionalInt(key string) *int {
	if value, ok := a[key].(json.Number); ok {
		number, _ := value.Float64() // The schema restricts these integers to 32-bit bounds.
		converted := int(number)
		return &converted
	}
	return nil
}

func (a arguments) integer(key string, defaultValue int) int {
	if value := a.optionalInt(key); value != nil {
		return *value
	}
	return defaultValue
}

func (a arguments) command(call caller) platform.Command {
	return platform.Command{Actor: call.Actor, RequestID: call.requestID, Key: a.text("idempotency_key")}
}

func decode[T any](fields arguments) (T, error) {
	var args T
	encoded, err := json.Marshal(fields)
	if err == nil {
		err = json.Unmarshal(encoded, &args)
	}
	return args, err
}

func success[T any](value T, err error) (string, any, error) { return "ok", value, err }

func operationResult(op platform.Operation, err error) (string, any, error) {
	status := "ok"
	if op.State == "pending" || op.State == "running" || op.State == "cancel_requested" {
		status = "accepted"
	}
	return status, op.OperationView, err
}

func (s *toolsServer) handlers() map[string]registeredTool {
	service := s.service
	handlers := map[string]registeredTool{
		"project_create": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			if version := a.optionalInt("expected_version"); version != nil && *version != 0 {
				return "", nil, platform.StaleVersion()
			}
			value, err := decode[platform.CreateProject](a)
			if err != nil {
				return "", nil, err
			}
			return success(service.CreateProject(ctx, a.command(call), value))
		}},
		"project_get": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.GetProject(ctx, call.Actor, a.text("project_id")))
		}},
		"project_list": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			filter := platform.ProjectFilter{Name: a.text("name"), Kind: a.text("project_kind"), State: a.text("state"),
				Cursor: a.text("cursor"), Limit: a.integer("limit", 50)}
			return success(service.ListProjects(ctx, call.Actor, filter))
		}},
		"project_archive": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return operationResult(service.ArchiveProject(ctx, a.command(call), a.text("project_id"), a.integer("expected_version", 0)))
		}},
		"project_delete": {admin: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			if a.text("approval_token") != "" {
				return "", nil, platform.Forbidden()
			}
			return operationResult(service.DeleteProject(ctx, a.command(call), a.text("project_id"), a.integer("expected_version", 0)))
		}},
		"project_import": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return operationResult(service.ImportProjectSource(ctx, a.command(call), a))
		}},
		"project_identity_bind": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.ProjectIdentityAction(ctx, a.command(call), "project_identity_bind", a))
		}},
		"project_resolve": {invoke: s.resolveProject},
		"session_open":    {invoke: s.openSession},
		"session_get": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.GetSession(ctx, call.Actor, a.text("session_id")))
		}},
		"session_list": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.ListSessions(ctx, call.Actor, a.text("project_id"), a.text("cursor"), a.integer("limit", 50)))
		}},
		"session_bind_project":   {invoke: s.changeSessionBinding(false)},
		"session_unbind_project": {invoke: s.changeSessionBinding(true)},
		"operation_get": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return operationResult(service.GetOperation(ctx, call.Actor, a.text("operation_id")))
		}},
		"operation_cancel": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return operationResult(service.ChangeOperation(ctx, a.command(call), a.text("operation_id"), a.optionalInt("expected_version"), false))
		}},
		"sandbox_operation_get": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return operationResult(service.GetSandboxOperation(ctx, call.Actor, a.text("operation_id")))
		}},
		"debug_session_start": {debug: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			input, err := decode[platform.StartDebug](a)
			if err != nil {
				return "", nil, platform.Invalid("Invalid debug launch inputs.")
			}
			return success(service.StartDebugSession(ctx, a.command(call), a.text("sandbox_id"), input))
		}},
		"debug_session_get": {debug: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			include, _ := a["include_variables"].(bool)
			return success(service.GetDebugSession(ctx, call.Actor, a.text("debug_session_id"), include, a.optionalInt("frame_id")))
		}},
		"debug_session_action": {debug: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			input, err := decode[platform.ChangeDebug](a)
			if err != nil {
				return "", nil, platform.Invalid("Invalid debug action inputs.")
			}
			return success(service.ChangeDebugSession(ctx, a.command(call), a.text("debug_session_id"), input))
		}},
		"debug_session_stop": {debug: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return operationResult(service.StopDebugSession(ctx, a.command(call), a.text("debug_session_id"), a.optionalInt("expected_version")))
		}},
		"sandbox_get": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.GetSandbox(ctx, call.Actor, a.text("sandbox_id")))
		}},
		"sandbox_health_check": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.SandboxHealth(ctx, call.Actor, a.text("sandbox_id")))
		}},
		"sandbox_logs_get": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.SandboxLogs(ctx, call.Actor, a.text("sandbox_id"), a.text("source"), a.text("since"), a.text("cursor"), a.integer("limit", 50)))
		}},
		"personal_settings_get": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.PersonalSettings(ctx, call.Actor))
		}},
		"personal_settings_set": {write: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			in, err := platform.DecodePersonal(a)
			if err != nil {
				return "", nil, err
			}
			return success(service.ChangePersonal(ctx, a.command(call), in, a.integer("expected_version", -1)))
		}},
		"outbound_policy_list": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.ListOutboundPolicies(ctx, call.Actor))
		}},
		"outbound_policy_get": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.GetOutboundPolicy(ctx, call.Actor, a.text("outbound_policy_id")))
		}},
		"outbound_policy_create": {write: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			in, err := decode[platform.OutboundConfigInput](a)
			if err != nil {
				return "", nil, platform.Invalid("Invalid outbound policy.")
			}
			return success(service.CreateOutboundPolicy(ctx, a.command(call), in))
		}},
		"outbound_policy_update": {write: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			in, err := decode[platform.OutboundConfigInput](a)
			if err != nil {
				return "", nil, platform.Invalid("Invalid outbound policy.")
			}
			return success(service.UpdateOutboundPolicy(ctx, a.command(call), a.text("outbound_policy_id"), in, a.integer("expected_version", -1)))
		}},
		"outbound_policy_delete": {write: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.DeleteOutboundPolicy(ctx, a.command(call), a.text("outbound_policy_id"), a.integer("expected_version", -1)))
		}},
		"project_outbound_get": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.ProjectOutbound(ctx, call.Actor, a.text("project_id")))
		}},
		"project_outbound_set": {admin: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			in, err := platform.DecodeProjectOutbound(a)
			if err != nil {
				return "", nil, err
			}
			return success(service.SetProjectOutbound(ctx, a.command(call), a.text("project_id"), in, a.integer("expected_version", -1)))
		}},
		"repository_access_list": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.RepositoryDirectory(ctx, call.Actor))
		}},
		"sandbox_repository_import": {write: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.ImportGuestRepository(ctx, a.command(call), a.text("sandbox_id"), platform.GuestRepositoryInput{Access: a.text("access_id"), Version: a.integer("expected_version", 0), Directory: a.text("directory"), Ref: a.text("ref")}))
		}},
		"sandbox_settings_get": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.SandboxSettings(ctx, call.Actor, a.text("sandbox_id")))
		}},
		"sandbox_settings_set": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			in, err := platform.DecodeGuestSettings(a)
			if err != nil {
				return "", nil, err
			}
			return success(service.ChangeGuestSettings(ctx, a.command(call), a.text("sandbox_id"), in, a.integer("expected_version", -1)))
		}},
		"sandbox_network_get": {network: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.GetNetwork(ctx, call.Actor, a.text("sandbox_id")))
		}},
		"sandbox_network_policy_set": {network: true, admin: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return operationResult(service.SetNetwork(ctx, a.command(call), a.text("sandbox_id"), a.text("network_policy_id"), a.optionalInt("expected_version")))
		}},
		"sandbox_process_list": {inspection: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.SandboxProcesses(ctx, call.Actor, a.text("sandbox_id"), a.text("cursor"), a.integer("limit", 50)))
		}},
		"sandbox_process_kill": {inspection: true, admin: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return operationResult(service.KillSandboxProcess(ctx, a.command(call), a.text("sandbox_id"), platform.SignalInput{PID: a.integer("pid", 0), ExecutionID: a.text("execution_id"), Signal: a.text("signal"), Version: a.optionalInt("expected_version")}))
		}},
		"sandbox_metrics_get": {inspection: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.SandboxMetrics(ctx, call.Actor, a.text("sandbox_id"), a.text("since"), a.text("until"), a.integer("step_seconds", 0)))
		}},
		"sandbox_events_list": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.SandboxEvents(ctx, call.Actor, a.text("sandbox_id"), a.text("cursor"), a.integer("limit", 50)))
		}},
		"sandbox_list": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.ListSandboxes(ctx, call.Actor, platform.SandboxFilter{
				ProjectID: a.text("project_id"), SessionID: a.text("session_id"), State: a.text("state"),
				Cursor: a.text("cursor"), Limit: a.integer("limit", 50),
			}))
		}},
		"sandbox_create": {runtime: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			if version := a.optionalInt("expected_version"); version != nil && *version != 0 {
				return "", nil, platform.StaleVersion()
			}
			delete(a, "expected_version")
			for _, field := range []string{"vcpu", "memory_mb", "disk_size_mb"} {
				if value := a.optionalInt(field); value != nil {
					a[field] = *value
				}
			}
			value, err := platform.DecodeSandboxCreate(a)
			if err != nil {
				return "", nil, err
			}
			return operationResult(service.CreateSandbox(ctx, a.command(call), value))
		}},
		"sandbox_pty_open":   {pty: true, write: true, invoke: s.openPTY},
		"sandbox_pty_write":  {pty: true, write: true, invoke: s.writePTY},
		"sandbox_pty_resize": {pty: true, write: true, invoke: s.resizePTY},
		"sandbox_pty_close":  {pty: true, write: true, invoke: s.closePTY},
		"sandbox_exec":       {runtime: true, invoke: s.startExecution},
		"sandbox_exec_start": {runtime: true, invoke: s.startExecution},
		"sandbox_exec_get":   {invoke: s.getExecution},
		"sandbox_exec_cancel": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			execution, err := service.GetSandboxExecution(ctx, call.Actor, a.text("sandbox_id"), a.text("execution_id"))
			if err != nil {
				return "", nil, err
			}
			return operationResult(service.ChangeOperation(ctx, a.command(call), execution.OperationID, a.optionalInt("expected_version"), false))
		}},
		"sandbox_upload_file": {transfers: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			input, err := decode[platform.GuestUpload](a)
			if err != nil {
				return "", nil, platform.Invalid("Invalid Guest file upload.")
			}
			return operationResult(service.UploadSandboxFile(ctx, a.command(call), a.text("sandbox_id"), input))
		}},
		"sandbox_artifact_save": {write: true, transfers: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.SaveSandboxArtifact(ctx, a.command(call), a.text("sandbox_id"), a.text("path")))
		}},
		"sandbox_artifact_list": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.SandboxArtifacts(ctx, call.Actor, a.text("project_id"), a.text("sandbox_id"), a.text("cursor"), a.integer("limit", 50)))
		}},
		"sandbox_artifact_read": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.ReadSandboxArtifact(ctx, a.command(call), a.text("artifact_id"), a.integer("offset", 0), a.integer("max_bytes", platform.ArtifactChunkSize)))
		}},
		"sandbox_artifact_delete": {write: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.DeleteSandboxArtifact(ctx, a.command(call), a.text("artifact_id")))
		}},
		"sandbox_download_file": {transfers: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			limit := int64(platform.MaxObjectSize)
			if value, ok := a["max_bytes"].(json.Number); ok {
				size, _ := value.Float64()
				limit = int64(size)
			}
			return success(service.DownloadSandboxFile(ctx, a.command(call), a.text("sandbox_id"), a.text("path"), limit))
		}},
		"sandbox_read_file": {files: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.ReadSandboxFile(ctx, call.Actor, a.text("sandbox_id"), a.text("path"),
				a.integer("offset", 0), a.integer("max_bytes", 1<<20)))
		}},
		"sandbox_list_files": {directories: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.ListSandboxFiles(ctx, call.Actor, a.text("sandbox_id"), platform.DirectoryInput{Path: a.text("path"), Limit: a.integer("limit", 50), Cursor: a.text("cursor")}))
		}},
		"sandbox_watch_directory": {directories: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.WatchSandboxDirectory(ctx, call.Actor, a.text("sandbox_id"), platform.DirectoryInput{Path: a.text("path"), Wait: a.integer("wait_seconds", 0), Cursor: a.text("cursor")}))
		}},
		"sandbox_mkdir": {directories: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.MakeSandboxDirectory(ctx, a.command(call), a.text("sandbox_id"), platform.DirectoryInput{Path: a.text("path"), Version: a.optionalInt("expected_version")}))
		}},
		"sandbox_delete_file": {admin: true, directories: true, deleteFile: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			var digest *string
			if value, ok := a["expected_sha256"].(string); ok {
				digest = &value
			}
			recursive, _ := a["recursive"].(bool)
			return operationResult(service.DeleteSandboxFile(ctx, a.command(call), a.text("sandbox_id"), platform.DirectoryInput{Path: a.text("path"), Version: a.optionalInt("expected_version"), Recursive: recursive, Expected: digest}))
		}},
		"sandbox_write_file": {files: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			var digest *string
			if value, ok := a["expected_sha256"].(string); ok {
				digest = &value
			}
			return success(service.WriteSandboxFile(ctx, a.command(call), a.text("sandbox_id"), platform.SandboxFileInput{
				Path: a.text("path"), Content: a.text("content"), Encoding: a.text("encoding"),
				ExpectedSHA256: digest, Version: a.optionalInt("expected_version"),
			}))
		}},
		"sandbox_start":       {runtime: true, write: true, invoke: s.powerAction("start")},
		"volume_create":       {volumes: true, write: true, invoke: s.volumeAction("create")},
		"volume_list":         {volumes: true, invoke: s.volumeAction("list")},
		"volume_attach":       {volumes: true, write: true, invoke: s.volumeAction("attach")},
		"volume_detach":       {volumes: true, write: true, invoke: s.volumeAction("detach")},
		"volume_delete":       {volumes: true, admin: true, write: true, invoke: s.volumeAction("delete")},
		"workspace_attach":    {attachments: true, write: true, invoke: s.attachmentAction(true)},
		"workspace_detach":    {attachments: true, write: true, invoke: s.attachmentAction(false)},
		"sandbox_stop":        {controlledStop: true, write: true, invoke: s.powerAction("stop")},
		"sandbox_reboot":      {controlledStop: true, write: true, invoke: s.powerAction("reboot")},
		"sandbox_pause":       {resident: true, invoke: s.residentAction("pause")},
		"sandbox_resume":      {resume: true, invoke: s.residentAction("resume")},
		"sandbox_hibernate":   {memory: true, invoke: s.residentAction("hibernate")},
		"sandbox_unhibernate": {memory: true, invoke: s.residentAction("unhibernate")},
		"sandbox_kill":        {runtime: true, admin: true, invoke: s.residentAction("kill")},
		"sandbox_destroy":     {runtime: true, admin: true, invoke: s.residentAction("destroy")},
		"sandbox_extend_ttl": {runtime: true, write: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.ExtendSandboxTTL(ctx, a.command(call), a.text("sandbox_id"), a.integer("expected_version", 0), a.integer("extend_seconds", 0)))
		}},
		"sandbox_set_lifecycle_policy": {runtime: true, write: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			values, _ := a["policy"].(map[string]any)
			policy, err := platform.DecodeSandboxLifecyclePolicy(values)
			if err != nil {
				return "", nil, err
			}
			return success(service.SetSandboxLifecyclePolicy(ctx, a.command(call), a.text("sandbox_id"), policy, a.integer("expected_version", 0)))
		}},
		"sandbox_fork": {diskFork: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return operationResult(service.ForkSandbox(ctx, a.command(call), a.text("sandbox_id"), a.text("snapshot_id"), a.text("name"), a.optionalInt("expected_version")))
		}},
		"sandbox_snapshot_reclaim": {write: true, snapshot: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.ReclaimSnapshot(ctx, a.command(call), a.text("sandbox_id"), a.text("snapshot_id")))
		}},
		"sandbox_snapshot_list": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.ListSandboxSnapshots(ctx, call.Actor, a.text("sandbox_id"), a.text("cursor"), a.integer("limit", 50)))
		}},
		"sandbox_snapshot_restore": {snapshot: true, admin: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return operationResult(service.SandboxLifecycle(ctx, a.command(call), a.text("sandbox_id"), "restore", "", a.text("snapshot_id"), a.optionalInt("expected_version")))
		}},
		"sandbox_snapshot_create": {snapshot: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return operationResult(service.CreateSandboxSnapshot(ctx, a.command(call), a.text("sandbox_id"), a.text("kind"), a.text("name"), a.optionalInt("expected_version")))
		}},
		"workspace_prepare": {invoke: s.prepareWorkspace},
		"workspace_restore": {projectPolicy: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return operationResult(service.RestoreWorkspaceAction(ctx, a.command(call), a.text("workspace_id"), a.text("checkpoint_id"),
				a.text("mode"), a.integer("expected_version", 0)))
		}},
		"repository_push": {admin: true, push: true, invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			if a.text("approval_token") != "" {
				return "", nil, platform.Forbidden()
			}
			input, err := decode[platform.RepositoryPushInput](a)
			if err != nil {
				return "", nil, err
			}
			return operationResult(service.PushRepository(ctx, a.command(call), input, a.optionalInt("expected_version")))
		}},
		"workspace_commit": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			value, err := service.WorkspaceCommitAction(ctx, a.command(call), "workspace_commit", a)
			if op, ok := value.(platform.Operation); ok {
				return operationResult(op, err)
			}
			return "", nil, err
		}},
		"workspace_export": {invoke: s.exportWorkspace},
		"workspace_get":    {invoke: s.getWorkspace},
		"workspace_status": {invoke: s.workspaceStatus},
		"workspace_list":   {invoke: s.listWorkspaces},
		"workspace_diff":   {invoke: s.diffWorkspace},
		"workspace_checkpoint": {invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			include, specified := a["include_untracked"].(bool)
			result, err := service.RequestWorkspaceCheckpoint(ctx, a.command(call), a.text("workspace_id"), a.text("target_durability"),
				a.integer("expected_version", 0), nil, !specified || include, true)
			if err != nil {
				return "", nil, err
			}
			return operationResult(*result.Operation, nil)
		}},
	}
	for _, name := range []string{"project_index_build", "project_index_delete", "project_knowledge_search", "project_knowledge_get"} {
		handlers[name] = registeredTool{projectPolicy: name == "project_index_delete" || name == "workspace_merge_apply", invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			value, err := service.KnowledgeAction(ctx, a.command(call), name, a)
			if operation, ok := value.(platform.Operation); ok {
				return operationResult(operation, err)
			}
			return success(value, err)
		}}
	}
	for _, name := range []string{"workspace_merge_plan", "workspace_merge_apply"} {
		handlers[name] = registeredTool{projectPolicy: name == "project_index_delete" || name == "workspace_merge_apply", invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			value, err := service.WorkspaceMergeAction(ctx, a.command(call), name, a)
			if operation, ok := value.(platform.Operation); ok {
				return operationResult(operation, err)
			}
			return success(value, err)
		}}
	}
	for _, name := range []string{"agent_task_create", "agent_task_get", "agent_task_list", "agent_task_cancel", "agent_run_get"} {
		handlers[name] = registeredTool{invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			value, err := service.AgentAction(ctx, a.command(call), name, a)
			if operation, ok := value.(platform.Operation); ok {
				return operationResult(operation, err)
			}
			return success(value, err)
		}}
	}
	for _, name := range []string{"repository_probe", "repository_sync_plan", "repository_sync_apply"} {
		handlers[name] = registeredTool{invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			value, err := service.RepositoryAction(ctx, a.command(call), name, a)
			if operation, ok := value.(platform.Operation); ok {
				return operationResult(operation, err)
			}
			return success(value, err)
		}}
	}
	for _, name := range []string{"vm_image_recommend", "image_build_get", "image_catalog_list", "image_catalog_get",
		"runtime_provider_list", "runtime_provider_get", "environment_profile_create", "environment_profile_get", "environment_profile_list",
		"environment_profile_update", "environment_profile_archive", "project_environment_bind", "project_environment_unbind",
		"project_environment_list", "project_environment_history", "environment_analyze", "environment_resolve", "environment_plan_get"} {
		handlers[name] = registeredTool{admin: name == "image_build_get", invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			value, err := s.service.EnvironmentAction(ctx, a.command(call), name, a)
			status := "ok"
			if match, ok := value.(platform.VMRecommendation); ok {
				switch match.Status {
				case "needs_selection":
					status = "needs_selection"
				case "resolved":
				default:
					status = "unavailable"
				}
			}
			if resolved, ok := value.(platform.EnvironmentResolutionResult); ok {
				switch resolved.Resolution.Status {
				case "needs_selection":
					status = "needs_selection"
				case "blocked", "incompatible", "needs_revalidation":
					status = "unavailable"
				}
			}
			return status, value, err
		}}
	}
	for _, name := range []string{"test_target_create", "test_target_get", "test_target_list", "test_target_update", "test_target_archive",
		"test_plan_create", "test_plan_get", "test_plan_list", "test_plan_update", "test_plan_archive", "test_matrix_preview",
		"test_run_start", "test_run_get", "test_run_list", "test_run_cancel", "test_artifact_list"} {
		handlers[name] = registeredTool{invoke: func(ctx context.Context, call caller, a arguments) (string, any, error) {
			return success(service.TestAction(ctx, a.command(call), name, a))
		}}
	}
	return handlers
}

func (s *toolsServer) attachmentAction(attach bool) func(context.Context, caller, arguments) (string, any, error) {
	return func(ctx context.Context, call caller, a arguments) (string, any, error) {
		return operationResult(s.service.ChangeWorkspaceAttachment(ctx, a.command(call), a.text("workspace_id"), a.text("sandbox_id"), attach, a.optionalInt("expected_version")))
	}
}

func (s *toolsServer) powerAction(action string) func(context.Context, caller, arguments) (string, any, error) {
	return func(ctx context.Context, call caller, a arguments) (string, any, error) {
		save, _ := a["save_workspace"].(bool)
		return operationResult(s.service.SandboxPower(ctx, a.command(call), a.text("sandbox_id"), action, save, a.optionalInt("expected_version")))
	}
}

func (s *toolsServer) residentAction(action string) func(context.Context, caller, arguments) (string, any, error) {
	return func(ctx context.Context, call caller, a arguments) (string, any, error) {
		if save, _ := a["save_workspace"].(bool); save {
			return "", nil, platform.Unsupported("Guest checkpoint materialization has not been verified.")
		}
		return operationResult(s.service.SandboxLifecycle(ctx, a.command(call), a.text("sandbox_id"), action, a.text("mode"), "", a.optionalInt("expected_version")))
	}
}

func (s *toolsServer) startExecution(ctx context.Context, call caller, a arguments) (string, any, error) {
	if a.text("working_dir") != "." {
		return "", nil, platform.Unsupported("This Guest path supports execution at the workspace root only.")
	}
	a["working_dir"] = "/workspace"
	a["timeout_seconds"] = a.integer("timeout_seconds", 0)
	if version := a.optionalInt("expected_version"); version != nil {
		a["expected_version"] = *version
	}
	value, err := platform.DecodeGuestAction(a)
	if err != nil {
		return "", nil, err
	}
	sandboxID := a.text("sandbox_id")
	op, err := s.service.QueueExecution(ctx, a.command(call), sandboxID, value)
	if err != nil {
		return "", nil, err
	}
	if op.ResourceID == nil {
		return "", nil, errors.New("queued execution has no resource ID")
	}
	execution, err := s.service.GetSandboxExecution(ctx, call.Actor, sandboxID, *op.ResourceID)
	if err != nil {
		// The transaction has committed. Return only its original receipt if a
		// subsequent observation failed, never a false pre-dispatch rejection.
		return "accepted", platform.Execution{ID: *op.ResourceID, OperationID: op.ID, State: "pending", Outcome: "unknown", OutputMode: "unknown", OperationState: op.State}, nil
	}
	status := "ok"
	if execution.State == "pending" || execution.State == "running" {
		status = "accepted"
	}
	return status, execution, err
}

func (s *toolsServer) getExecution(ctx context.Context, call caller, a arguments) (string, any, error) {
	if a.text("output_stream") != "" {
		if !platform.ValidID(a.text("sandbox_id")) {
			return "", nil, platform.Invalid("A sandbox ID is required.")
		}
		return success(s.service.GetExecutionPage(ctx, call.Actor, a.text("sandbox_id"), a.text("execution_id"), a.text("output_stream"), a.text("output_cursor"), a.integer("max_output_bytes", 262144)))
	}
	if _, requested := a["output_cursor"]; requested {
		return "", nil, platform.Invalid("Select the output stream for this cursor.")
	}
	value, err := s.service.GetSandboxExecution(ctx, call.Actor, a.text("sandbox_id"), a.text("execution_id"))
	if err != nil {
		return "", nil, err
	}
	if limit := a.optionalInt("max_output_bytes"); limit != nil && len(value.Stdout)+len(value.Stderr) > *limit {
		value.Stdout = utf8Prefix(value.Stdout, *limit)
		value.Stderr = utf8Prefix(value.Stderr, *limit-len(value.Stdout))
		value.Truncated = true
	}
	return success(value, nil)
}

func utf8Prefix(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	for limit > 0 && !utf8.RuneStart(value[limit]) {
		limit--
	}
	return value[:limit]
}

func (s *toolsServer) volumeAction(action string) func(context.Context, caller, arguments) (string, any, error) {
	return func(ctx context.Context, call caller, a arguments) (string, any, error) {
		id, version := a.text("volume_id"), a.optionalInt("expected_version")
		switch action {
		case "list":
			page, err := s.service.ListVolumes(ctx, call.Actor, a.text("project_id"), a.text("cursor"), a.integer("limit", 50))
			if err != nil {
				return "", nil, err
			}
			items := make([]map[string]any, 0, len(page.Items))
			for _, v := range page.Items {
				items = append(items, map[string]any{"volume_id": v.ID, "state": v.State, "size_mb": v.SizeMiB, "persistent": v.Persistent, "attached_sandbox_id": v.SandboxID, "version": v.Version})
			}
			return success(map[string]any{"items": items, "next_cursor": page.NextCursor}, nil)
		case "attach", "detach":
			return operationResult(s.service.VolumeAttachment(ctx, a.command(call), id, a.text("sandbox_id"), a.text("mount_path"), action == "attach", version))
		}
		input := platform.VolumeInput{Name: a.text("name"), HostID: a.text("storage_profile_id"), SizeMiB: a.integer("size_mb", 0)}
		return operationResult(s.service.VolumeAction(ctx, a.command(call), action, id, input, version))
	}
}
