package httpapi

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
)

func binaryContent(mediaTypes ...string) schema {
	result := make(schema, len(mediaTypes))
	for _, media := range mediaTypes {
		result[media] = schema{}
	}
	return result
}

func (s *Server) outputPayload(contract string) schema {
	wire := s.contractSchema(contract, true)
	properties, _ := wire["properties"].(schema)
	data, _ := properties["data"].(schema)
	if data == nil {
		return schema{}
	}
	if choices, ok := data["anyOf"].([]any); ok {
		choices = slices.DeleteFunc(choices, func(choice any) bool {
			variant, _ := choice.(schema)
			return variant["type"] == "null"
		})
		if len(choices) == 1 {
			data = choices[0].(schema)
		} else {
			data["anyOf"] = choices
		}
	}
	if definitions, ok := wire["$defs"]; ok {
		data["$defs"] = definitions
	}
	return data
}

func (s *Server) documentOperationComponent() {
	value := s.outputPayload("operation_get")
	value["properties"].(schema)["version"] = positiveInteger
	value["properties"].(schema)["observed_mount_state"] = stringEnum("materialized", "detached", "mounted")
	value["required"] = append(value["required"].([]any), "version")
	s.addAPISchema("Operation", value)
}

func (s *Server) documentResponse(action, contract string, success int, operation schema) {
	responses := operation["responses"].(schema)
	result := responses[strconv.Itoa(success)].(schema)
	if success == http.StatusNoContent {
		return
	}
	payload := s.responsePayload(action, contract, success)
	result["content"] = jsonContent(payload)

	switch action {
	case "key.issue":
		responses["200"] = schema{"description": "Idempotent replay returns metadata without the token.", "content": jsonContent(apiKeyIssue(false))}
	case "session.open":
		responses["409"] = schema{"description": "Session binding or request conflict.", "content": jsonContent(schema{"oneOf": []schema{payload, schemaReference("Error")}})}
	case "workspace.restore":
		responses["200"] = schema{"description": "The explicit restore mode returns the operation.", "content": jsonContent(schemaReference("Operation"))}
	case "workspace.checkpoint":
		responses["202"] = schema{"description": "The current Guest owns the workspace. Poll the operation for verified checkpoint evidence.",
			"content": jsonContent(schemaReference("Operation")), "headers": operationLocation()}
	case "workspace.export":
		result["content"].(schema)["application/x-tar"] = schema{}
		result["headers"] = downloadHeaders(true)
	case "sandbox.file.download.read", "sandbox.artifact.download":
		result["content"] = binaryContent("application/octet-stream")
		result["headers"] = downloadHeaders(false)
	case "workspace.export.read":
		result["content"] = binaryContent("application/x-tar", "application/zip", "application/x-git-bundle", "text/x-diff")
		result["headers"] = downloadHeaders(true)
	case "repository.archive.get":
		result["content"] = binaryContent("application/x-tar")
		result["headers"] = downloadHeaders(false)
	case "test_artifact_read":
		result["content"] = binaryContent("application/json", "image/png", "application/xml", "text/html", "text/plain", "application/zip", "video/webm")
		result["headers"] = schema{"Content-Disposition": schema{"schema": textSchema}, "Content-Security-Policy": schema{"schema": textSchema}}
	case "events.list":
		result["content"].(schema)["text/event-stream"] = schema{}
	case "metrics.read":
		result["content"] = schema{"text/plain": schema{"schema": textSchema}}
		operation["description"] = "Current operation counts for the authenticated tenant administrator."
	}
	if success == http.StatusAccepted && action != "vm.image.complete" && action != "vm.image.delete" {
		result["headers"] = operationLocation()
		if action == "sandbox.fork" {
			operation["description"] = "Cold-start an independent sandbox from the current frozen work disk. Memory and processes are not inherited."
			result["headers"].(schema)["RunIsle-Fork-Mode"] = schema{"schema": stringEnum("cold-disk")}
		}
	}
}

func operationLocation() schema {
	return schema{"Location": schema{"description": "Relative URL for the persisted operation.", "schema": textSchema}}
}

func (s *Server) responsePayload(action, contract string, success int) schema {
	if strings.HasPrefix(action, "vm.image.") {
		if action == "vm.image.deletion" {
			return closedObject(schema{"template_revision_id": id, "name": name, "revision_number": positiveInteger, "version": positiveInteger, "state": textSchema, "reserved_bytes": nonnegative, "has_artifact": booleanSchema, "allowed": booleanSchema, "blockers": arraySchema(stringEnum("published", "processing", "sandbox", "snapshot", "dependent", "profile", "runtime_unavailable"))}, nil)
		}
		if action == "vm.image.options" {
			kernel := closedObject(schema{"template_revision_id": id, "runtime_instance_id": id, "name": name, "revision_number": positiveInteger, "kernel_size_bytes": positiveInteger, "kernel_sha256": digestSchema, "guest_kernel": textSchema}, nil)
			return closedObject(schema{"reservation_available_bytes": nonnegative, "tenant_remaining_bytes": nonnegative, "kernels": arraySchema(kernel)}, nil)
		}
		if action == "vm.image.list" {
			return closedObject(schema{"items": arraySchema(schemaReference("VMImage")), "next_cursor": nullable(id), "available": booleanSchema}, nil)
		}
		return schemaReference("VMImage")
	}
	if success == http.StatusAccepted && contract != "admin_image_build_start" {
		return schemaReference("Operation")
	}
	switch contract {
	case "sandbox_upload_file", "sandbox_network_policy_set", "operation_get", "operation_cancel", "project_import", "repository_sync_apply", "workspace_prepare",
		"workspace_merge_apply", "project_index_build", "project_index_delete", "workspace_detach", "volume_detach":
		return schemaReference("Operation")
	}
	if contract != "" {
		value := s.outputPayload(contract)
		if contract == "test_run_get" || contract == "test_run_list" {
			run := value["$defs"].(schema)["TestRun"].(schema)
			run["properties"].(schema)["coverage_complete"] = booleanSchema
			run["required"] = append(run["required"].([]any), "coverage_complete")
		}
		return s.addAPISchema(action+".response", value)
	}
	switch action {
	case "repository.access.list":
		return closedObject(schema{"available": booleanSchema, "items": arraySchema(grantResponse())}, nil)
	case "repository.access.create", "repository.access.update", "repository.access.revoke":
		return grantResponse()
	case "image.recipe.list", "image.build.artifact", "image.build.list":
		return s.imageBuildSchema(action)
	case "operation.retry", "execution.cancel":
		return schemaReference("Operation")
	case "tenant.matrix_quota.get", "tenant.matrix_quota":
		fields := matrixQuotaFields()
		fields["version"] = positiveInteger
		return closedObject(fields, nil)
	case "tenant.get", "tenant.quota":
		return closedObject(schema{"tenant_id": id, "name": name, "project_limit": unsignedInteger,
			"object_quota_bytes": unsignedInteger, "version": positiveInteger}, nil)
	case "web.login", "web.session":
		return closedObject(schema{"tenant_id": id, "user_id": id, "username": loginName, "role": role, "must_change_password": booleanSchema, "expires_at": dateTimeSchema, "csrf_token": textSchema}, nil)
	case "web.logout":
		return closedObject(schema{"logged_out": booleanSchema}, nil)
	case "web.password":
		return closedObject(schema{"changed": booleanSchema}, nil)
	case "web.reset", "user.list", "user.get", "user.create", "user.role":
		member := s.addAPISchema("TenantMember", closedObject(schema{"user_id": id, "name": name, "role": role,
			"version": positiveInteger, "revoked_at": nullable(dateTimeSchema), "artifact_quota_bytes": unsignedInteger}, schema{"username": loginName, "password_version": positiveInteger, "must_change_password": booleanSchema, "password_suspended": booleanSchema}))
		if action == "user.list" {
			return closedObject(schema{"items": arraySchema(member), "next_cursor": nullable(id)}, nil)
		}
		return member
	case "key.revoke":
		return closedObject(apiKeyFields(), nil)
	case "key.list":
		entry := apiKeyFields()
		entry["user_name"], entry["role"], entry["current"] = name, role, booleanSchema
		entry["state"], entry["created_at"] = stringEnum("active", "revoked", "expired"), dateTimeSchema
		return closedObject(schema{"items": arraySchema(s.addAPISchema("APIKeySummary", closedObject(entry, nil))), "next_cursor": nullable(id)}, nil)
	case "identity.current":
		return closedObject(schema{"tenant_id": id, "user_id": id, "role": role}, nil)
	case "sandbox.artifact.usage":
		return closedObject(schema{"used_bytes": unsignedInteger, "reserved_bytes": unsignedInteger, "quota_bytes": unsignedInteger}, nil)
	case "key.issue":
		return apiKeyIssue(true)
	case "storage.upload.complete":
		return closedObject(schema{"artifact_id": id, "size_bytes": unsignedInteger, "sha256": digestSchema, "expires_at": dateTimeSchema}, nil)
	case "storage.upload", "storage.upload.get":
		return closedObject(schema{"upload_id": id, "project_id": id, "expires_at": dateTimeSchema,
			"missing_chunks":        arraySchema(closedObject(schema{"index": unsignedInteger, "sha256": digestSchema, "size": unsignedInteger}, nil)),
			"required_upload_bytes": unsignedInteger}, nil)
	case "workspace.create", "workspace.get", "workspace.status", "workspace.restore", "workspace.lease.release", "workspace.edit":
		return s.addAPISchema("Workspace", workspaceSchema())
	case "workspace.storage":
		return closedObject(schema{"workspace_id": id, "workspace_version": positiveInteger, "storage_ref": id,
			"backend": stringEnum("local_objects"), "durability_scope": stringEnum("host_local"), "available": booleanSchema,
			"capabilities":        arraySchema(stringEnum("checkpoint", "restore_copy", "materialize_copy")),
			"attachment_state":    stringEnum("detached", "writer_lease", "reserved", "materialized", "unverified"),
			"attached_sandbox_id": nullable(id), "runtime_instance_id": nullable(id), "checkpoint_id": nullable(id),
			"recovery_state":        stringEnum("none", "unchecked", "verified", "unavailable", "damaged", "busy", "limit"),
			"checkpoint_generation": nullable(unsignedInteger), "checked_at": nullable(dateTimeSchema),
			"verified_bytes": nullable(unsignedInteger), "verified_manifest_digest": nullable(digestSchema)}, nil)
	case "volume.list":
		return closedObject(schema{"items": arraySchema(s.addAPISchema("Volume", localVolumeSchema())), "next_cursor": nullable(textSchema), "storage_profiles": arraySchema(id)}, nil)
	case "volume.get", "volume.retention", "volume.grant":
		return s.addAPISchema("Volume", localVolumeSchema())
	case "workspace.list":
		return closedObject(schema{"items": arraySchema(s.addAPISchema("Workspace", workspaceSchema())), "next_cursor": nullable(textSchema)}, nil)
	case "workspace.lease":
		return closedObject(schema{"workspace_id": id, "lease_id": id, "fencing_epoch": positiveInteger, "expires_at": dateTimeSchema,
			"current_generation": unsignedInteger, "workspace_version": positiveInteger}, nil)
	case "workspace.files":
		return closedObject(schema{"files": arraySchema(schemaReference("ManifestFile"))}, nil)
	case "workspace.diff":
		return closedObject(schema{"workspace_id": id, "base_revision": id, "generation": unsignedInteger,
			"changed_files": arraySchema(schemaReference("ManifestFile")), "deleted_files": arraySchema(textSchema), "truncated": booleanSchema}, nil)
	case "workspace.checkpoint":
		return s.addAPISchema("Checkpoint", checkpointSchema())
	case "workspace.checkpoint.list":
		return closedObject(schema{"items": arraySchema(s.addAPISchema("Checkpoint", checkpointSchema())), "next_cursor": nullable(textSchema)}, nil)
	case "workspace.export":
		return s.addAPISchema("WorkspaceExport", s.outputPayload("workspace_export"))
	case "project.access":
		grant := closedObject(schema{"user_id": id, "role": stringEnum("viewer", "editor"), "tenant_role": role, "disabled": booleanSchema}, nil)
		return closedObject(schema{"project_id": id, "version": positiveInteger, "state": stringEnum("active", "archived"),
			"role": stringEnum("admin", "owner", "editor", "viewer"), "can_write": booleanSchema, "can_manage": booleanSchema,
			"items": arraySchema(grant), "next_cursor": nullable(id)}, schema{"owner_id": id})
	case "project.member.set", "project.member.revoke":
		return closedObject(schema{"project_id": id, "user_id": id, "role": stringEnum("viewer", "editor", "removed"), "version": positiveInteger}, nil)
	case "project.update", "project.identity.revoke":
		return s.addAPISchema("Project", s.outputPayload("project_get"))
	case "repository.sync.get":
		return s.addAPISchema("RepositorySyncPlan", s.outputPayload("repository_sync_plan"))
	case "workspace.push.status":
		return closedObject(nil, schema{"approval_stale": booleanSchema, "approved_plan": pushPlanSchema(), "grant": s.responsePayload("repository.push.grant", "", 201), "latest": s.responsePayload("repository.push.status", "", 200)})
	case "repository.push.plan":
		return pushPlanSchema()
	case "repository.push.grant", "repository.push.revoke":
		return closedObject(schema{"grant_id": id, "expires_at": dateTimeSchema, "request_digest": digestSchema}, nil)
	case "repository.push.status", "repository.push.reconcile":
		return closedObject(schema{"operation_id": id, "state": stringEnum("queued", "dispatched", "unknown", "rejected", "confirmed", "cancelled", "failed"), "plan": pushPlanSchema()}, nil)
	case "secret.sources", "secret.list", "secret.versions", "secret.get", "secret.create", "secret.rotate", "secret.revoke", "repository.connections":
		entry := schema{"source_id": id, "user_id": id, "project_id": id, "repository_id": id, "repository_url": textSchema,
			"remote_name": id, "purpose": stringEnum("repository_probe", "repository_push"), "expires_at": dateTimeSchema}
		if action == "secret.sources" {
			return arraySchema(closedObject(entry, nil))
		}
		entry["secret_ref"], entry["credential_connection_id"], entry["version"] = id, id, positiveInteger
		entry["state"], entry["activated_at"], entry["closed_at"] = stringEnum("active", "expired", "revoked", "rotated", "unavailable"), dateTimeSchema, nullable(dateTimeSchema)
		value := s.addAPISchema("RepositorySecret", closedObject(entry, nil))
		switch action {
		case "secret.list", "secret.versions":
			return closedObject(schema{"items": arraySchema(value), "next_cursor": nullable(id)}, nil)
		case "repository.connections":
			return arraySchema(value)
		default:
			return value
		}
	case "repository.alias.register", "repository.alias.list":
		value := s.addAPISchema("RepositoryAlias", closedObject(schema{"alias_id": id, "project_id": id, "repository_id": id,
			"provider_instance_id": id, "provider_repo_id": id, "source": stringEnum("provider_api", "admin_mapping"),
			"repository_url": textSchema, "addresses": arraySchema(textSchema), "identity_id": nullable(id),
			"recorded_at": dateTimeSchema, "superseded_at": nullable(dateTimeSchema), "revoked_at": nullable(dateTimeSchema),
			"expires_at": nullable(dateTimeSchema), "conflict_at": nullable(dateTimeSchema),
			"state": stringEnum("active", "disabled", "revoked", "expired", "conflict", "registered", "superseded", "unbound")}, nil))
		if action == "repository.alias.list" {
			return closedObject(schema{"items": arraySchema(value), "next_cursor": nullable(id)}, nil)
		}
		return value
	case "repository.identity.verify":
		return closedObject(schema{"provider_instance_id": id, "provider_repo_id": textSchema, "canonical_path": textSchema}, nil)
	case "suite.issuer.list", "suite.issuer.register", "suite.issuer.replace", "suite.issuer.revoke",
		"application.issuer.list", "application.issuer.register", "application.issuer.replace", "application.issuer.revoke":
		value := s.addAPISchema("ApplicationIssuer", closedObject(schema{"issuer_id": id, "namespace": id, "key_fingerprint": textSchema,
			"version": positiveInteger, "expires_at": dateTimeSchema, "state": stringEnum("active", "expired", "revoked")}, nil))
		if action == "application.issuer.list" || action == "suite.issuer.list" {
			return closedObject(schema{"items": arraySchema(value), "next_cursor": nullable(id)}, nil)
		}
		return value
	case "manifest.issue", "suite.proof.register", "application.proof.register":
		kind := map[string]string{"manifest.issue": "platform_manifest", "suite.proof.register": "test_suite", "application.proof.register": "external_application"}[action]
		fields := schema{"expires_at": dateTimeSchema,
			"identity": closedObject(schema{"kind": stringEnum(kind), "issuer": id, "proof_ref": id, "credential_free_fingerprint": textSchema}, nil)}
		if action == "manifest.issue" {
			fields["project_revision_manifest_id"] = id
		} else {
			fields["project_version"] = positiveInteger
			fields["bind_before"] = dateTimeSchema
		}
		return closedObject(fields, nil)
	case "connector.register":
		return closedObject(schema{"connector_instance_id": id, "identity_id": id, "project_id": id, "source_id": id, "source_type": stringEnum("directory", "git"), "expires_at": dateTimeSchema, "workspace_token": schema{"type": "string", "readOnly": true}}, nil)
	case "repository.connector.stage":
		return closedObject(schema{"manifest_id": id}, nil)
	case "sandbox.readiness":
		return readinessSchema()
	case "sandbox.pty.open", "sandbox.pty.read", "sandbox.pty.write", "sandbox.pty.resize":
		return s.addAPISchema("TerminalView", ptyViewSchema())
	case "execution.get":
		return s.outputPayload("sandbox_exec_get")
	case "runtime.list":
		runtime := closedObject(schema{"runtime_instance_id": id, "provider_kind": textSchema, "template_revision_id": id,
			"capabilities":               schema{"type": "object", "additionalProperties": stringEnum("supported", "unsupported", "unverified")},
			"supported_idle_actions":     arraySchema(idleActionSchema()),
			"configured_runtime_version": textSchema}, schema{"runtime_source_revision": textSchema})
		return closedObject(schema{"items": arraySchema(runtime), "next_cursor": schema{"type": "null"}}, nil)
	case "sandbox.snapshot.history":
		item := closedObject(schema{
			"snapshot_id": id, "artifact_manifest_id": id, "name": textSchema, "created_at": dateTimeSchema,
			"sandbox_id": id, "sandbox_name": textSchema, "project_id": id, "project_name": textSchema,
			"size_bytes": unsignedInteger, "kind": stringEnum("vm_full"), "state": stringEnum("ready", "consumed"),
			"reclaim_state": stringEnum("retained", "reclaiming", "failed", "reclaimed"), "can_reclaim": booleanSchema,
		}, schema{"reclaim_error": textSchema, "reclaim_blocked_reason": textSchema})
		return closedObject(schema{"items": arraySchema(item), "next_cursor": nullable(id)}, nil)
	case "host.list":
		return closedObject(schema{"items": arraySchema(s.addAPISchema("NativeHost", nativeHostSchema())), "next_cursor": nullable(id)}, nil)
	case "host.get", "host.probe", "host.scheduling", "host.limits":
		return s.addAPISchema("NativeHost", nativeHostSchema())
	case "agent_run.finish", "agent_run.retry":
		return s.addAPISchema("AgentRun", s.outputPayload("agent_run_get"))
	case "test_run_preview_get", "test_run_retry_preview":
		preview := s.addAPISchema("TestMatrixPreview", s.outputPayload("test_matrix_preview"))
		return closedObject(schema{"preview": preview, "derived_from_run_id": nullable(id),
			"original_required_total": unsignedInteger, "selected_required_total": unsignedInteger}, nil)
	default:
		return schema{}
	}
}

func nativeHostSchema() schema {
	capacity := closedObject(schema{
		"agent_version": textSchema, "architecture": textSchema, "kernel": textSchema, "firecracker_version": textSchema,
		"kvm_verified": booleanSchema, "cpu_count": unsignedInteger, "memory_mib": unsignedInteger,
		"available_memory_mib": unsignedInteger, "disk_available_bytes": unsignedInteger, "guest_disk_bytes": unsignedInteger, "guest_slots": unsignedInteger,
		"active_guests": unsignedInteger, "max_guest_vcpu": unsignedInteger, "max_guest_memory_mib": unsignedInteger,
		"max_guest_disk_mib": unsignedInteger,
		"resident_pause":     booleanSchema, "graceful_stop": booleanSchema, "full_snapshot": booleanSchema, "private_test_ports": booleanSchema,
	}, schema{"jailer_version": textSchema})
	return closedObject(schema{
		"host_id": id, "template_revision_id": id, "build_ref": textSchema, "version": positiveInteger,
		"scheduling": stringEnum("active", "draining", "maintenance"), "health": stringEnum("online", "unknown"),
		"capacity": capacity, "checked_at": dateTimeSchema, "last_heartbeat_at": nullable(dateTimeSchema),
		"registered_at": dateTimeSchema, "reserved_guests": unsignedInteger, "reserved_memory_mib": unsignedInteger,
	}, schema{"health_reason": textSchema})
}

func apiKeyFields() schema {
	return schema{"api_key_id": id, "user_id": id, "name": name, "prefix": textSchema,
		"expires_at": dateTimeSchema, "revoked_at": nullable(dateTimeSchema)}
}

func apiKeyIssue(initial bool) schema {
	fields := apiKeyFields()
	fields["replayed"] = schema{"const": !initial}
	if initial {
		fields["token"] = textSchema
	}
	return closedObject(fields, nil)
}

func workspaceSchema() schema {
	return closedObject(schema{"workspace_id": id, "project_id": id, "base_revision": id, "name": textSchema, "version": positiveInteger,
		"current_generation": unsignedInteger, "checkpoint_generation": nullable(unsignedInteger), "last_checkpoint_id": nullable(id),
		"dirty_state": textSchema, "save_state": textSchema, "durability": textSchema, "durability_scope": nullable(textSchema),
		"writer_lease_owner": nullable(id), "writer_lease_expires_at": nullable(dateTimeSchema), "fencing_epoch": unsignedInteger,
		"updated_at": dateTimeSchema}, schema{"checkpoint_error": textSchema, "checkpoint_failed_at": dateTimeSchema, "unconfirmed_since": dateTimeSchema, "unconfirmed_until": dateTimeSchema, "recovery_reason": textSchema, "unconfirmed_generation": unsignedInteger, "plan_id": id, "git_repositories": arraySchema(closedObject(schema{
		"repository_id": id, "mount_path": textSchema, "head_oid": textSchema, "branch_ref": textSchema,
	}, nil))})
}

func checkpointSchema() schema {
	return closedObject(schema{"checkpoint_id": id, "workspace_id": id, "project_id": id, "project_revision_manifest_id": id,
		"checkpoint_generation": unsignedInteger, "manifest_digest": digestSchema, "durability": textSchema,
		"durability_scope": textSchema, "created_at": dateTimeSchema}, schema{"workspace_version": positiveInteger})
}

func readinessSchema() schema {
	return closedObject(schema{"display_name": name, "guest_agent_ready": booleanSchema, "pty_supported": booleanSchema, "build_verified": booleanSchema, "workspace_ready": booleanSchema,
		"tools_ready": booleanSchema, "envd_version": nullable(textSchema), "desired_state": textSchema, "observed_at": nullable(dateTimeSchema),
		"provider_end_at": nullable(dateTimeSchema), "provider_pause_mode": nullable(textSchema), "provider_paused_retention_seconds": nullable(unsignedInteger),
		"provider_termination_accepted_at": nullable(dateTimeSchema), "incarnation_id": textSchema,
		"delete_at": nullable(dateTimeSchema), "checkpoint_before_delete": booleanSchema, "warning_before_seconds": unsignedInteger,
		"warning_deadline_at": nullable(dateTimeSchema), "warned_at": nullable(dateTimeSchema),
		"supported_idle_actions": arraySchema(idleActionSchema()), "runtime_budget": sandboxRuntimeBudgetSchema(),
		"supported_debug_adapters": arraySchema(stringEnum("delve", "debugpy")), "supported_power_actions": arraySchema(stringEnum("start", "stop", "reboot"))},
		schema{"checkpoint_interval_seconds": positiveInteger, "persistent_volumes": booleanSchema, "volume_id": id, "volume_state": textSchema, "fork_snapshot_id": id, "guest_agent_version": textSchema, "hard_expiry": hardExpirySchema(), "workspace_attachment_action": stringEnum("attach", "detach")})
}

func idleActionSchema() schema {
	return stringEnum("pause", "hibernate", "stop", "delete")
}

func sandboxRuntimeBudgetSchema() schema {
	duration := nullable(schema{"type": "integer", "minimum": 1, "maximum": 315360000})
	return closedObject(schema{
		"inactivity_policy_enabled": booleanSchema, "inactivity_policy_available": booleanSchema, "can_manage_inactivity": booleanSchema, "active_execution": booleanSchema,
		"server_time": dateTimeSchema, "absolute_limit_at": nullable(dateTimeSchema), "idle_shutdown_at": nullable(dateTimeSchema), "idle_delete_at": nullable(dateTimeSchema),
		"idle_shutdown_seconds": duration, "idle_delete_seconds": duration, "max_runtime_seconds": duration, "idle_timeout_seconds": duration, "idle_action": nullable(idleActionSchema()),
		"running_elapsed_seconds": schema{"type": "number", "minimum": 0}, "runtime_limit_at": nullable(dateTimeSchema),
		"idle_deadline_at": nullable(dateTimeSchema), "last_activity_at": nullable(dateTimeSchema),
	}, nil)
}

func hardExpirySchema() schema {
	asset := closedObject(schema{"asset_id": id, "size_bytes": unsignedInteger, "preserved_at": dateTimeSchema,
		"tenant_id": id, "project_id": id, "sandbox_id": id, "workspace_id": id, "incarnation_id": id,
		"generation": unsignedInteger, "lease_epoch": positiveInteger}, nil)
	return closedObject(schema{"operation_id": id, "deadline": dateTimeSchema, "state": textSchema,
		"uncheckpointed_changes_possible": booleanSchema}, schema{"reason": stringEnum("hard_expires_at", "delete_at", "max_runtime_seconds", "idle_timeout_seconds", "idle_delete_seconds"),
		"idle_action": idleActionSchema(), "workspace_id": id, "last_checkpoint_id": id,
		"last_checkpoint_generation": unsignedInteger, "last_checkpoint_at": dateTimeSchema, "save_state": textSchema, "checkpoint_error": textSchema, "reason_code": textSchema, "unconfirmed_generation": unsignedInteger, "unconfirmed_since": dateTimeSchema, "unconfirmed_until": dateTimeSchema, "native_recovery": asset})
}

func downloadHeaders(manifest bool) schema {
	headers := schema{"Content-Disposition": schema{"schema": textSchema}, "Content-Length": schema{"schema": unsignedInteger},
		"Content-Digest": schema{"schema": textSchema}}
	if manifest {
		headers["X-Workspace-Manifest-Digest"] = schema{"schema": digestSchema}
	}
	return headers
}

func (s *Server) imageBuildSchema(action string) schema {
	recipe := schema{"recipe_artifact_id": id, "tenant_id": id, "runtime_instance_id": id, "provider_kind": stringEnum("native_firecracker", "e2b_runtime"), "license": id, "builder_sha256": digestSchema, "guest_binary_sha256": digestSchema}
	optional := schema{"base_template_revision_id": id, "base_build_ref": textSchema, "kernel_sha256": digestSchema, "busybox_sha256": digestSchema, "native_host_sha256": digestSchema}
	switch action {
	case "image.recipe.list":
		recipe["recipe_sha256"] = digestSchema
		return closedObject(schema{"items": arraySchema(closedObject(recipe, optional))}, nil)
	case "image.build.list":
		build := s.outputPayload("image_build_get")["$defs"].(schema)["ImageBuild"].(schema)
		build["properties"].(schema)["name"] = name
		build["required"] = append(build["required"].([]any), "name")
		return closedObject(schema{"items": arraySchema(build), "next_cursor": nullable(id)}, nil)
	default:
		tool := closedObject(schema{"name": textSchema, "version": textSchema, "executable_path": textSchema, "active_by_default": booleanSchema, "probe_execution_id": id, "probe_artifact_id": id, "observed_at": dateTimeSchema}, nil)
		proof := closedObject(schema{"suite": textSchema, "build_ref": textSchema, "marker_sha256": digestSchema, "runtime_version": textSchema, "guest_agent_version": textSchema,
			"platform": closedObject(schema{"os": textSchema, "architecture": textSchema}, schema{"distribution": textSchema, "distribution_version": textSchema, "libc": textSchema}), "vcpu": positiveInteger, "memory_mb": positiveInteger,
			"tools": arraySchema(tool), "observed_at": dateTimeSchema, "expires_at": dateTimeSchema}, schema{"guest_kernel": textSchema})
		return closedObject(schema{"artifact_id": id, "image_build_id": id, "sha256": digestSchema, "recipe": closedObject(recipe, optional)},
			schema{"events": arraySchema(closedObject(schema{"stage": textSchema, "at": dateTimeSchema}, nil)), "verification": proof})
	}
}
