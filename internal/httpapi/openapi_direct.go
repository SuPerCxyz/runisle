package httpapi

import (
	"net/http"
	"slices"
	"strings"

	"runisle/internal/platform"
)

var (
	positiveInteger = schema{"type": "integer", "minimum": 1}
	unsignedInteger = schema{"type": "integer", "minimum": 0}
	digestSchema    = schema{"type": "string", "pattern": `^[0-9a-f]{64}$`}
	dateTimeSchema  = schema{"type": "string", "format": "date-time"}
)

func arraySchema(items schema) schema {
	return schema{"type": "array", "items": items}
}

func nullable(value schema) schema {
	return schema{"anyOf": []schema{value, {"type": "null"}}}
}

func closedObject(required, optional schema) schema {
	properties := make(schema, len(required)+len(optional))
	requiredNames := make([]string, 0, len(required))
	for field, value := range required {
		properties[field] = value
		requiredNames = append(requiredNames, field)
	}
	for field, value := range optional {
		properties[field] = value
	}
	slices.Sort(requiredNames)
	return jsonObject(properties, requiredNames...)
}

func hasOptionalVersion(action string) bool {
	switch action {
	case "repository.push", "repository.push.plan", "admin_image_build_start", "volume.attach", "volume.detach", "operation.cancel", "session.open", "session.project.bind", "workspace.prepare", "workspace_merge_apply", "workspace.commit", "workspace.attach", "workspace.detach",
		"sandbox.connect", "sandbox.reconcile", "sandbox.image_probe", "sandbox.pause", "sandbox.resume", "sandbox.hibernate",
		"sandbox.start", "sandbox.stop", "sandbox.reboot", "sandbox.unhibernate", "sandbox.kill", "sandbox.destroy", "sandbox.snapshot.create", "sandbox.fork", "sandbox.snapshot.restore", "sandbox.file.write", "sandbox.file.upload",
		"sandbox.network.set",
		"sandbox.pty.open", "sandbox.pty.write", "sandbox.pty.resize", "sandbox.pty.close",
		"sandbox.directory.make", "sandbox.file.delete", "sandbox.process.kill", "sandbox.debug.start", "sandbox.debug.action", "sandbox.debug.stop":
		return true
	default:
		return false
	}
}

func useJSONBody(operation, value schema, required bool) {
	operation["requestBody"] = schema{"required": required, "content": jsonContent(value)}
}

func (s *Server) documentDirectRequest(pattern, action, contract string, operation schema) {
	method, _, _ := strings.Cut(pattern, " ")
	controls := []string{"idempotency_key", "expected_version", "approval_token"}
	switch action {
	case "project.create", "session.open":
		s.documentContractRequest(operation, method, contract, true, controls...)
	case "session.project.bind":
		s.documentContractRequest(operation, method, contract, true, append(controls, "session_id")...)
	case "workspace.prepare":
		s.documentContractRequest(operation, method, contract, true, "idempotency_key", "approval_token")
	case "project.resolve", "project.list", "session.list", "sandbox.list", "sandbox.artifact.list":
		s.documentContractRequest(operation, method, contract, method != http.MethodGet)
	case "repository_probe":
		s.documentContractRequest(operation, method, contract, true)
		appendParameter(operation, parameter("ref", "query", false, textSchema))
	case "repository_sync_plan":
		field := "project_id"
		if strings.Contains(pattern, "{binding}") {
			field = "repository_id"
		}
		s.documentContractRequest(operation, method, contract, true, field)
	case "repository_sync_apply":
		s.documentContractRequest(operation, method, contract, false, append(controls, "project_id", "sync_plan_id")...)
	case "repository.push", "repository.push.plan":
		s.documentContractRequest(operation, method, "repository_push", true, append(controls, "repository_id")...)
	case "repository.identity.verify":
		useJSONBody(operation, jsonObject(schema{"repository_url": textSchema, "credential_connection_id": id, "previous_alias_id": id, "expected_provider_repo_id": id}, "repository_url"), true)
	case "workspace.commit":
		s.documentContractRequest(operation, method, contract, true, append(controls, "workspace_id")...)
	case "workspace.attach":
		useJSONBody(operation, jsonObject(schema{"sandbox_id": id}, "sandbox_id"), true)
	case "execution.get":
		appendParameter(operation, parameter("output_stream", "query", false, stringEnum("stdout", "stderr")))
		appendParameter(operation, parameter("output_cursor", "query", false, textSchema))
		appendParameter(operation, parameter("max_output_bytes", "query", false, schema{"type": "integer", "minimum": 1, "maximum": 262144}))
	case "sandbox.snapshot.reclaim", "workspace.detach", "volume.detach", "volume.verify", "volume.delete", "volume.grant":
		delete(operation, "requestBody")
	case "workspace_merge_plan":
		s.documentContractRequest(operation, method, contract, true, "target_workspace_id")
	case "workspace_merge_apply":
		s.documentContractRequest(operation, method, contract, true, controls...)
	case "sandbox.artifact.save", "sandbox.file.upload", "sandbox.file.download", "sandbox.extend_ttl", "sandbox.network.set", "sandbox.directory.make", "sandbox.file.delete", "sandbox.process.kill", "sandbox.debug.start":
		s.documentContractRequest(operation, method, contract, true, append(controls, "sandbox_id")...)
	case "sandbox.debug.action":
		s.documentContractRequest(operation, method, contract, true, append(controls, "debug_session_id")...)
	case "sandbox.debug.get":
		s.documentContractRequest(operation, method, contract, false, "debug_session_id")
	case "sandbox.pty.read":
		appendParameter(operation, parameter("cursor", "query", false, ptyCursorSchema()))
	case "sandbox.repository.import":
		s.documentContractRequest(operation, method, contract, true, "sandbox_id", "idempotency_key")
	case "personal.settings.get":
		s.documentContractRequest(operation, method, contract, false)
	case "personal.settings.set":
		s.documentContractRequest(operation, method, contract, true, controls...)
	case "outbound.policy.list":
		s.documentContractRequest(operation, method, contract, false)
		appendParameter(operation, parameter("limit", "query", false, schema{"type": "integer", "minimum": 1, "maximum": 200, "default": 100}))
	case "outbound.policy.get":
		s.documentContractRequest(operation, method, contract, false, "outbound_policy_id")
	case "outbound.policy.create":
		s.documentContractRequest(operation, method, contract, true, controls...)
	case "outbound.policy.update":
		s.documentContractRequest(operation, method, contract, true, append(controls, "outbound_policy_id")...)
	case "outbound.policy.delete":
		s.documentContractRequest(operation, method, contract, true, append(controls, "outbound_policy_id")...)
	case "project.outbound.set":
		s.documentContractRequest(operation, method, contract, true, append(controls, "project_id")...)
	case "project.outbound.get":
		s.documentContractRequest(operation, method, contract, false, "project_id")
	case "sandbox.settings.set":
		s.documentContractRequest(operation, method, contract, true, append(controls, "sandbox_id")...)
	case "sandbox.settings.get", "sandbox.network.get", "sandbox.logs", "sandbox.metrics", "sandbox.processes", "sandbox.directory.list", "sandbox.directory.watch", "sandbox.events.list", "sandbox.snapshot.list", "sandbox.file.read":
		s.documentContractRequest(operation, method, contract, false, "sandbox_id")
	case "sandbox.snapshot.restore", "sandbox.file.write":
		s.documentContractRequest(operation, method, contract, true, append(controls, "sandbox_id")...)
	case "sandbox.create":
		value := s.contractSchema(contract, false)
		sandboxFields := append(controls, "network_policy_id", "env_profile", "session_id")
		omitHTTPFields(value, sandboxFields)
		properties := value["properties"].(schema)
		properties["lifecycle_policy"] = sandboxScheduleSchema(false)
		workspace := properties["workspace_ids"].(schema)
		workspace["maxItems"] = 1
		value["required"] = []string{"project_id"}
		useJSONBody(operation, s.addAPISchema("sandbox.create.request", value), true)
	case "sandbox.fork":
		useJSONBody(operation, jsonObject(schema{"snapshot_id": id, "name": name}), true)
	case "sandbox.snapshot.create":
		useJSONBody(operation, jsonObject(schema{"kind": stringEnum("vm_full"), "name": name}, "kind"), true)
	case "sandbox.start", "sandbox.stop", "sandbox.reboot":
		save := schema{"type": "boolean"}
		if action == "sandbox.start" {
			save["const"] = false
		}
		useJSONBody(operation, jsonObject(schema{"save_workspace": save}), false)
	case "sandbox.lifecycle_policy":
		policy := sandboxScheduleSchema(true)
		policy["minProperties"] = 1
		useJSONBody(operation, jsonObject(schema{"policy": policy}, "policy"), true)
	case "sandbox.connect", "sandbox.reconcile", "sandbox.image_probe", "sandbox.pause", "sandbox.resume", "sandbox.hibernate",
		"sandbox.unhibernate", "sandbox.kill", "sandbox.destroy":
		mode := stringEnum("")
		if action == "sandbox.resume" {
			mode = stringEnum("", "auto", "resident", "snapshot")
		}
		useJSONBody(operation, jsonObject(schema{"mode": mode, "save_workspace": schema{"type": "boolean", "const": false}}), false)
	case "storage.upload.complete":
		useJSONBody(operation, closedObject(nil, nil), false)
	case "storage.upload":
		useJSONBody(operation, jsonObject(schema{"project_id": id, "chunks": schema{"type": "array", "minItems": 1,
			"maxItems": 4096, "items": schemaReference("ObjectRef")}}, "project_id", "chunks"), true)
	case "vm.image.list":
		appendPageParameters(operation)
		appendParameter(operation, parameter("image_id", "query", false, id))
	case "vm.image.chunk":
		appendParameter(operation, parameter("part", "query", true, schema{"type": "string", "pattern": "^(root|kernel|[0-7])$"}))
		appendParameter(operation, parameter("progress", "query", false, stringEnum("compact")))
		appendParameter(operation, parameter("X-Chunk-SHA256", "header", true, digestSchema))
		operation["requestBody"] = schema{"required": true, "content": binaryContent("application/octet-stream")}
	case "storage.upload.chunk":
		operation["requestBody"] = schema{"required": true, "description": "Raw content for the referenced chunk, up to 8 MiB.", "content": binaryContent("application/octet-stream")}
	case "project.sync":
		useJSONBody(operation, closedObject(schema{"source_type": stringEnum("directory", "archive", "artifact", "test_suite"),
			"mount_path": textSchema, "changes": arraySchema(schemaReference("FileChange"))},
			schema{"source_id": id, "name": name, "base_revision_id": nullable(id), "local_connector_id": id, "connector_proof": textSchema}), true)
	case "repository.connector.stage":
		useJSONBody(operation, closedObject(schema{"local_connector_id": id, "repository_ref": id, "mount_path": textSchema,
			"archive": schemaReference("GitArchiveManifest"), "pack": schemaReference("ManifestFile")}, schema{"base_revision_id": nullable(id)}), true)
	case "workspace.create":
		useJSONBody(operation, jsonObject(schema{"project_id": id, "base_revision": id, "name": name}, "project_id", "base_revision", "name"), true)
	case "workspace.lease":
		useJSONBody(operation, jsonObject(schema{"ttl_seconds": schema{"type": "integer", "minimum": 1, "maximum": 600}, "renew": nullable(schemaReference("WriteFence"))}, "ttl_seconds"), true)
	case "workspace.lease.release":
		useJSONBody(operation, schemaReference("WriteFence"), true)
	case "workspace.edit":
		useJSONBody(operation, jsonObject(schema{"lease_id": id, "fencing_epoch": positiveInteger, "expected_generation": nonnegative,
			"changes": arraySchema(schemaReference("FileChange"))}, "lease_id", "fencing_epoch", "expected_generation", "changes"), true)
	case "workspace.restore":
		useJSONBody(operation, schema{"oneOf": []schema{
			jsonObject(schema{"checkpoint_id": id, "name": name}, "checkpoint_id", "name"),
			jsonObject(schema{"checkpoint_id": id, "mode": stringEnum("new_workspace", "replace_current")}, "checkpoint_id", "mode"),
		}}, true)
	case "workspace.export":
		value := jsonObject(schema{"format": stringEnum("tar", "zip", "patch", "git_bundle"), "checkpoint_id": id,
			"project_revision_manifest_id": id, "repository_id": id}, "format")
		value["if"] = schema{"properties": schema{"format": stringEnum("tar", "zip")}, "required": []string{"format"}}
		value["then"] = schema{"not": schema{"anyOf": []schema{{"required": []string{"repository_id"}},
			{"required": []string{"checkpoint_id", "project_revision_manifest_id"}}}}}
		value["else"] = schema{"required": []string{"repository_id"}}
		useJSONBody(operation, value, true)
	case "agent_run.finish":
		useJSONBody(operation, jsonObject(schema{"state": stringEnum("succeeded", "failed"), "result_summary": schema{"type": "string", "minLength": 1, "maxLength": 16384},
			"checkpoint_id": id}, "state", "result_summary"), true)
	case "workspace.diff":
		appendParameter(operation, parameter("base_revision", "query", false, id))
		appendParameter(operation, parameter("max_bytes", "query", false, schema{"type": "integer", "minimum": 1024,
			"maximum": platform.MaxObjectSize, "default": 1 << 20}))
	case "workspace.storage":
		appendParameter(operation, parameter("checkpoint_id", "query", false, id))
	case "key.list":
		appendParameter(operation, parameter("user_id", "query", false, id))
		appendPageParameters(operation)
	case "repository.alias.list":
		appendParameter(operation, parameter("repository_id", "query", false, id))
		appendPageParameters(operation)
	case "project.access", "suite.issuer.list", "application.issuer.list", "user.list", "secret.list", "secret.versions":
		appendPageParameters(operation)
	case "volume.list":
		appendParameter(operation, parameter("project_id", "query", false, id))
		appendPageParameters(operation)
	case "workspace.list":
		appendParameter(operation, parameter("project_id", "query", false, id))
		appendParameter(operation, parameter("session_id", "query", false, id))
		appendPageParameters(operation)
	case "image.build.list", "project.revisions", "workspace.checkpoint.list", "knowledge.index.list", "audit.list", "host.list", "sandbox.snapshot.history":
		appendPageParameters(operation)
	case "events.list":
		appendParameter(operation, parameter("after", "query", false, unsignedInteger))
		appendParameter(operation, parameter("Last-Event-ID", "header", false, unsignedInteger))
	}
}

func sandboxScheduleSchema(providerUpdate bool) schema {
	duration := nullable(schema{"type": "integer", "minimum": 1, "maximum": 315360000})
	properties := schema{"hard_expires_at": dateTimeSchema, "delete_at": nullable(dateTimeSchema),
		"checkpoint_before_delete": booleanSchema, "warning_before_seconds": schema{"type": "integer", "minimum": 0, "maximum": 86400},
		"idle_shutdown_seconds": duration, "idle_delete_seconds": duration, "max_runtime_seconds": duration, "idle_timeout_seconds": duration, "idle_action": idleActionSchema()}
	if providerUpdate {
		properties["paused_retention_seconds"] = nullable(schema{"type": "integer", "minimum": 3600, "maximum": 315360000})
	}
	return jsonObject(properties)
}

func appendPageParameters(operation schema) {
	appendParameter(operation, parameter("limit", "query", false, schema{"type": "integer", "minimum": 1, "maximum": 200, "default": 50}))
	appendParameter(operation, parameter("cursor", "query", false, textSchema))
}

func apiComponents() schema {
	return schema{
		"Error": jsonObject(schema{"code": textSchema, "message": textSchema, "request_id": textSchema,
			"retryable": booleanSchema, "details": schema{"type": "object"}}, "code", "message", "request_id", "retryable", "details"),
		"ObjectRef": jsonObject(schema{"sha256": digestSchema, "size": schema{"type": "integer", "minimum": 0,
			"maximum": platform.MaxObjectSize}}, "sha256", "size"),
		"ManifestFile": closedObject(schema{"path": textSchema, "size": unsignedInteger, "mode": unsignedInteger},
			schema{"sha256": digestSchema, "chunks": arraySchema(schemaReference("ObjectRef")), "link_target": textSchema}),
		"FileChange": jsonObject(schema{"path": textSchema, "file": schemaReference("ManifestFile"), "delete": booleanSchema}, "path"),
		"WriteFence": jsonObject(schema{"lease_id": id, "fencing_epoch": positiveInteger}, "lease_id", "fencing_epoch"),
		"GitArchiveManifest": closedObject(schema{"object_format": stringEnum("sha1", "sha256"), "pack_sha256": digestSchema,
			"pack_size": unsignedInteger, "files": arraySchema(schemaReference("ManifestFile")),
			"index": arraySchema(jsonObject(schema{"path": textSchema, "mode": textSchema, "oid": textSchema, "stage": unsignedInteger},
				"path", "mode", "oid", "stage"))}, schema{"head_oid": textSchema, "branch_ref": textSchema}),
	}
}
