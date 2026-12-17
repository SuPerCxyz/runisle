package mcpapi

import (
	"context"

	"runisle/internal/platform"
)

func (s *toolsServer) resolveProject(ctx context.Context, call caller, a arguments) (string, any, error) {
	input, err := decode[struct {
		Hints platform.ResolveHints `json:"hints"`
	}](a)
	if err != nil {
		return "", nil, platform.Invalid("Invalid project resolution input.")
	}
	result, err := s.service.ResolveProject(ctx, call.Actor, a.text("session_id"), input.Hints)
	status := "ok"
	switch result.Status {
	case "binding_conflict":
		status = "conflict"
	case "ambiguous":
		status = "needs_selection"
	case "unknown":
		status = "unavailable"
	}
	return status, result, err
}

func (s *toolsServer) openSession(ctx context.Context, call caller, a arguments) (string, any, error) {
	for _, field := range []string{"expected_version", "requested_vcpu", "requested_memory_mb"} {
		if value := a.optionalInt(field); value != nil {
			a[field] = *value
		}
	}
	value, err := decode[platform.SessionOpen](a)
	if err != nil {
		return "", nil, platform.Invalid("Invalid session input.")
	}
	result, err := s.service.OpenSession(ctx, a.command(call), value)
	return result.Status(), result, err
}

func (s *toolsServer) changeSessionBinding(unbind bool) func(context.Context, caller, arguments) (string, any, error) {
	return func(ctx context.Context, call caller, a arguments) (string, any, error) {
		value := platform.SessionBindingChange{ProjectID: a.text("project_id"), Role: a.text("role"), ResolutionID: a.text("resolution_id"),
			ExpectedBindingVersion: a.integer("expected_binding_version", 0), ExpectedVersion: a.optionalInt("expected_version")}
		return success(s.service.ChangeSessionBinding(ctx, a.command(call), a.text("session_id"), value, unbind))
	}
}
