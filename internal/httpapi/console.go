package httpapi

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
)

// Cookie grants are restricted to the management API. A new development route
// must never become accessible to a console session just by being registered.
func consoleAction(action string) bool {
	switch action {
	case "repository.access.list", "repository.access.create", "repository.access.update", "repository.access.revoke", "vm.image.deletion", "vm.image.delete", "vm.image.list", "vm.image.get", "vm.image.import", "vm.image.options", "vm.image.chunk", "vm.image.complete", "vm.image.edit", "vm.image.cancel", "vm.image.retry", "vm.image.publish", "vm.image.disable", "vm.image.rollback", "vm.image.revalidate", "vm.image.revoke", "vm_image_recommend",
		"web.reset", "identity.current", "tenant.get", "tenant.quota", "user.list", "user.get", "user.create", "user.role", "key.issue", "key.list", "key.revoke", "audit.list", "events.list", "mcp.catalogue",
		"operation.get", "operation.cancel", "operation.retry",
		"project.create", "project.list", "project.get", "project.update", "project.archive", "project.access", "project.member.set", "project.member.revoke", "project.deletion", "project.retention", "project.delete.grant", "project.delete.revoke", "project.restore", "project.delete",
		"workspace.list", "workspace.get", "workspace.storage", "workspace.checkpoint.list", "workspace.checkpoint", "workspace.restore",
		"host.list", "host.get", "host.probe", "host.scheduling", "host.limits", "runtime.list", "runtime_provider_get", "browser_provider_list", "browser_provider_get", "browser_provider_probe",
		"sandbox.artifact.list", "sandbox.artifact.download", "sandbox.artifact.usage", "sandbox.artifact.delete", "sandbox.list", "sandbox.get", "sandbox.create", "sandbox.readiness", "sandbox.events.list", "sandbox.reconcile", "sandbox.start", "sandbox.stop", "sandbox.reboot", "sandbox.pause", "sandbox.resume", "sandbox.hibernate", "sandbox.unhibernate", "sandbox.snapshot.reclaim", "sandbox.snapshot.history", "sandbox.snapshot.list", "sandbox.snapshot.create", "sandbox.snapshot.restore", "sandbox.fork", "sandbox.extend_ttl", "sandbox.lifecycle_policy", "sandbox.kill", "sandbox.destroy", "personal.settings.get", "personal.settings.set", "outbound.policy.list", "outbound.policy.create", "outbound.policy.get", "outbound.policy.update", "outbound.policy.delete", "project.outbound.get", "project.outbound.set", "sandbox.settings.get", "sandbox.settings.set", "sandbox.network.get", "sandbox.network.set",
		"volume.list", "volume.get", "volume.create", "volume.extend", "volume.backup", "volume.restore", "volume.verify", "volume.delete", "volume.attach", "volume.detach", "volume.retention", "volume.grant",
		"image.build.list", "image_build_get", "image_catalog_list", "image_catalog_get", "admin_image_catalog_register", "admin_image_catalog_set_status",
		"environment_profile_list", "environment_profile_get", "environment_profile_create", "environment_profile_update", "environment_profile_archive", "project_environment_list", "project_environment_bind", "project_environment_unbind", "project_environment_history", "environment_resolve":
		return true
	}
	return false
}

func consoleResult(action string, data any) (any, error) {
	if !consoleAction(action) {
		return data, nil
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var value any
	if err = d.Decode(&value); err != nil {
		return nil, err
	}
	if action == "mcp.catalogue" {
		if catalogue, ok := value.(map[string]any); ok {
			delete(catalogue, "tools")
		}
	}
	if strings.HasPrefix(action, "vm.image.") {
		consoleImageMetadata(value)
	}
	projectMetadata(value)
	return value, nil
}

func projectMetadata(value any) {
	switch item := value.(type) {
	case []any:
		for _, child := range item {
			projectMetadata(child)
		}
	case map[string]any:
		for _, field := range []string{"identities", "git_repositories", "git", "manifest_digest", "manifest", "result_source_import", "error_message"} {
			delete(item, field)
		}
		if evidence, ok := item["result_checkpoint"].(map[string]any); ok {
			for field := range evidence {
				if field != "checkpoint_id" && field != "checkpoint_generation" && field != "durability_scope" {
					delete(evidence, field)
				}
			}
		}
		for _, child := range item {
			projectMetadata(child)
		}
	}
}

func consoleImageMetadata(value any) {
	image, ok := value.(map[string]any)
	if !ok {
		return
	}
	if items, ok := image["items"].([]any); ok {
		for _, item := range items {
			consoleImageMetadata(item)
		}
		return
	}
	actions, ok := image["actions"].([]any)
	if !ok {
		return
	}
	custom := image["kind"] == "custom"
	if custom {
		image["packages"] = []any{}
	}
	image["actions"] = slices.DeleteFunc(actions, func(a any) bool {
		return a == "build" || custom && (a == "complete" || a == "retry")
	})
}
