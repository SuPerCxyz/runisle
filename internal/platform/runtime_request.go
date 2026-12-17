package platform

import (
	"encoding/json"
)

func DecodeSandboxCreate(fields map[string]any) (CreateSandbox, error) {
	for key := range fields {
		switch key {
		case "inherit_personal", "variables", "exclude_files", "exclude_variables", "home_files", "outbound", "outbound_policy_id", "idempotency_key", "project_id", "workspace_ids", "name", "template_id", "image_revision_id", "injection_profile_refs", "plan_id", "environment_context", "environment_request", "lifecycle_policy", "vcpu", "memory_mb", "disk_size_mb":
		default:
			return CreateSandbox{}, Unsupported("This sandbox request needs a feature unavailable on the configured runtime path.")
		}
	}
	var wire struct {
		GuestSettingsInput
		ImageRevision string              `json:"image_revision_id"`
		Injection     []json.RawMessage   `json:"injection_profile_refs"`
		ProjectID     string              `json:"project_id"`
		WorkspaceIDs  []string            `json:"workspace_ids"`
		Name          string              `json:"name"`
		TemplateID    string              `json:"template_id"`
		PlanID        string              `json:"plan_id"`
		Context       *EnvironmentContext `json:"environment_context"`
		Request       *EnvironmentRequest `json:"environment_request"`
		CPUCount      int                 `json:"vcpu"`
		MemoryMB      int                 `json:"memory_mb"`
		DiskSizeMB    int                 `json:"disk_size_mb"`
		Lifecycle     map[string]any      `json:"lifecycle_policy"`
	}
	data, err := json.Marshal(fields)
	if err != nil {
		return CreateSandbox{}, err
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return CreateSandbox{}, Invalid("Invalid sandbox configuration.")
	}
	if len(wire.Injection) > 0 {
		return CreateSandbox{}, Unsupported("Required environment injection is not configured. No sandbox was created.")
	}
	if wire.ImageRevision != "" {
		if wire.TemplateID != "" {
			return CreateSandbox{}, Invalid("Select one image revision.")
		}
		wire.TemplateID = wire.ImageRevision
	}
	input := CreateSandbox{GuestSettingsInput: wire.GuestSettingsInput, ProjectID: wire.ProjectID, WorkspaceIDs: wire.WorkspaceIDs, Name: wire.Name, TemplateID: wire.TemplateID,
		PlanID: wire.PlanID, Context: wire.Context, Request: wire.Request, CPUCount: wire.CPUCount, MemoryMB: wire.MemoryMB, DiskSizeMB: wire.DiskSizeMB}
	choices := 0
	for _, present := range []bool{wire.PlanID != "", wire.TemplateID != "", wire.Request != nil} {
		if present {
			choices++
		}
	}
	if choices != 1 || wire.Request != nil && !validWorkspaceEnvironmentRequest(*wire.Request) || wire.Context != nil && !wire.Context.valid() {
		return CreateSandbox{}, Invalid("Provide exactly one template, plan or environment request with a valid context.")
	}
	if err := decodeSandboxSchedule(wire.Lifecycle, &input); err != nil {
		return CreateSandbox{}, err
	}
	return input, nil
}

func decodeSandboxSchedule(values map[string]any, input *CreateSandbox) error {
	if len(values) == 0 {
		return nil
	}
	policy, err := DecodeSandboxLifecyclePolicy(values)
	if err != nil {
		return err
	}
	if policy.Retention != nil {
		return Unsupported("Configure provider paused retention after the Sandbox is created.")
	}
	budget, err := policy.runtimeSettings(SandboxRuntimeBudget{})
	if err != nil {
		return err
	}
	input.InactivitySettings = policy.InactivitySettings
	input.MaxRuntimeSeconds, input.IdleTimeoutSeconds, input.IdleAction = budget.MaxRuntimeSeconds, budget.IdleTimeoutSeconds, budget.IdleAction
	input.CheckpointBeforeDelete = policy.CheckpointBeforeDelete
	input.HardExpiresAt = policy.HardDeadline
	if policy.WarningBefore != nil {
		input.WarningBeforeSeconds = *policy.WarningBefore
	}
	if policy.DeleteAt != nil {
		return json.Unmarshal(policy.DeleteAt, &input.DeleteAt)
	}
	return nil
}

func DecodeGuestAction(fields map[string]any) (GuestAction, error) {
	for key := range fields {
		switch key {
		case "sandbox_id", "idempotency_key", "executable", "args", "working_dir", "timeout_seconds", "environment", "expected_version":
		default:
			return GuestAction{}, Unsupported("This execution input is unavailable on the configured runtime path.")
		}
	}
	data, err := json.Marshal(fields)
	if err != nil {
		return GuestAction{}, err
	}
	var command GuestAction
	if err := json.Unmarshal(data, &command); err != nil {
		return GuestAction{}, Invalid("Invalid execution input.")
	}
	return command, nil
}
