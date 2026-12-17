package platform

import (
	"encoding/json"
	"maps"
	"strings"
	"time"
)

type EnvironmentScope struct {
	Kind     string `json:"kind"`
	SourceID string `json:"source_id,omitempty"`
	Path     string `json:"path,omitempty"`
}

type EnvironmentContext struct {
	Scope    EnvironmentScope `json:"scope"`
	TaskKind string           `json:"task_kind"`
	Role     string           `json:"role"`
	TargetID string           `json:"target_id,omitempty"`
}

func defaultEnvironmentContext() EnvironmentContext {
	return EnvironmentContext{Scope: EnvironmentScope{Kind: "project"}, TaskKind: "develop", Role: "workspace"}
}

func (c EnvironmentContext) valid() bool {
	switch c.TaskKind {
	case "develop", "debug", "build", "unit_test", "integration_test", "e2e", "analysis":
	default:
		return false
	}
	switch c.Role {
	case "workspace", "app_under_test", "test_runner", "dependency":
	default:
		return false
	}
	return c.Scope.valid() && (c.TargetID == "" || ValidID(c.TargetID))
}

func (s EnvironmentScope) valid() bool {
	switch s.Kind {
	case "project":
		return s.SourceID == "" && s.Path == ""
	case "source":
		return ValidID(s.SourceID) && s.Path == ""
	case "path":
		return ValidID(s.SourceID) && validManifestPath(s.Path)
	default:
		return false
	}
}

type EnvironmentRequest struct {
	Mode              string `json:"mode"`
	ProfileID         string `json:"profile_id,omitempty"`
	ProfileRevisionID string `json:"profile_revision_id,omitempty"`
	PlanID            string `json:"plan_id,omitempty"`
}

type EnvironmentPlatform struct {
	OS                  string `json:"os"`
	Architecture        string `json:"architecture"`
	Distribution        string `json:"distribution,omitempty"`
	DistributionVersion string `json:"distribution_version,omitempty"`
	Libc                string `json:"libc,omitempty"`
}

type PinnedEnvironmentArtifact struct {
	Kind               string `json:"kind"`
	ImageRef           string `json:"image_ref,omitempty"`
	ImageDigest        string `json:"image_digest,omitempty"`
	KernelDigest       string `json:"kernel_digest,omitempty"`
	RootFSDigest       string `json:"rootfs_digest,omitempty"`
	GuestAgentDigest   string `json:"guest_agent_digest,omitempty"`
	FirecrackerVersion string `json:"firecracker_version,omitempty"`
	TemplateID         string `json:"template_id,omitempty"`
	BuildID            string `json:"build_id,omitempty"`
	RuntimeInstanceID  string `json:"runtime_instance_id,omitempty"`
}

type EnvironmentToolRequirement struct {
	Name              string `json:"name"`
	VersionConstraint string `json:"version_constraint"`
	Required          bool   `json:"required"`
	Purpose           string `json:"purpose"`
}

type environmentEvidence struct {
	SourceType string     `json:"source_type"`
	SourceID   string     `json:"source_id,omitempty"`
	Path       string     `json:"path,omitempty"`
	Digest     string     `json:"content_sha256,omitempty"`
	ArtifactID string     `json:"artifact_id,omitempty"`
	Summary    string     `json:"summary"`
	ObservedAt *time.Time `json:"observed_at,omitempty"`
}

type selectedEnvironmentTool struct {
	Name          string `json:"name"`
	Version       string `json:"version"`
	Executable    string `json:"executable_path"`
	ProbeArtifact string `json:"probe_artifact_id"`
}

type measuredEnvironmentTool struct {
	selectedEnvironmentTool
	Default  bool      `json:"active_by_default"`
	ProbeID  string    `json:"probe_execution_id"`
	Observed time.Time `json:"observed_at"`
}

type environmentObservation struct {
	Name       string     `json:"name"`
	Status     string     `json:"status"`
	Reason     string     `json:"reason"`
	Evidence   []string   `json:"evidence_refs"`
	ObservedAt *time.Time `json:"observed_at"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
}

type EnvironmentResolution struct {
	Status     string                `json:"status"`
	Selected   *string               `json:"selected_plan_id"`
	Candidates []string              `json:"candidate_template_revision_ids"`
	Reasons    []string              `json:"reasons"`
	Action     string                `json:"required_action"`
	Missing    []string              `json:"missing_capabilities"`
	Evidence   []environmentEvidence `json:"evidence"`
}

type EnvironmentResolutionResult struct {
	Resolution EnvironmentResolution    `json:"environment_resolution"`
	Plan       *ResolvedEnvironmentPlan `json:"plan"`
}

func environmentUnresolved(status, action, reason string) EnvironmentResolutionResult {
	return EnvironmentResolutionResult{Resolution: EnvironmentResolution{Status: status, Action: action,
		Candidates: []string{}, Reasons: []string{reason}, Missing: []string{}, Evidence: []environmentEvidence{}}}
}

type ResolvedEnvironmentPlan struct {
	ID                    string                    `json:"plan_id"`
	ProjectID             string                    `json:"project_id"`
	Context               EnvironmentContext        `json:"environment_context"`
	ProfileID             *string                   `json:"profile_id"`
	ProfileRevisionID     *string                   `json:"profile_revision_id"`
	BindingID             *string                   `json:"binding_id"`
	TemplateRevisionID    string                    `json:"template_revision_id"`
	RuntimeInstanceID     string                    `json:"runtime_instance_id"`
	ProviderKind          string                    `json:"provider_kind"`
	Artifact              PinnedEnvironmentArtifact `json:"artifact"`
	Tools                 []selectedEnvironmentTool `json:"selected_tools"`
	DependencyFingerprint string                    `json:"dependency_fingerprint"`
	RevisionID            string                    `json:"project_revision_manifest_id"`
	Generation            *int                      `json:"workspace_generation"`
	Observations          []environmentObservation  `json:"capability_observations"`
	CapabilityStatus      string                    `json:"capability_status"`
	Digest                string                    `json:"plan_sha256"`
	CreatedAt             time.Time                 `json:"created_at"`
	RevalidateAfter       *time.Time                `json:"revalidate_after"`
	Origin                string                    `json:"selection_origin"`
	Evidence              []environmentEvidence     `json:"evidence"`
}

type environmentArgs map[string]any

func (a environmentArgs) text(name string) string {
	value, _ := a[name].(string)
	return value
}

func (a environmentArgs) int(name string) *int {
	var number int
	switch value := a[name].(type) {
	case int:
		number = value
	case float64:
		number = int(value)
	case json.Number:
		parsed, _ := value.Float64()
		number = int(parsed)
	default:
		return nil
	}
	return &number
}

func (a environmentArgs) num(name string, fallback int) int {
	if value := a.int(name); value != nil {
		return *value
	}
	return fallback
}

func (a environmentArgs) raw(name string) json.RawMessage {
	if field, ok := a[name]; ok && field != nil {
		raw, _ := json.Marshal(field)
		return raw
	}
	return nil
}

func (a environmentArgs) businessFields() environmentArgs {
	normalized := maps.Clone(a)
	delete(normalized, "idempotency_key")
	delete(normalized, "approval_token")
	for _, key := range []string{"expected_version", "expected_workspace_generation"} {
		if v := a.int(key); v != nil {
			normalized[key] = *v
		}
	}
	return normalized
}

func environmentDecode[T any](a environmentArgs, name string) (T, error) {
	var target T
	if raw := a.raw(name); raw != nil {
		if err := json.Unmarshal(raw, &target); err != nil {
			return target, Invalid("Invalid " + strings.ReplaceAll(name, "_", " ") + ".")
		}
	}
	return target, nil
}

type environmentPage[T any] struct {
	Items []T     `json:"items"`
	Next  *string `json:"next_cursor"`
}

func environmentPageOf[T any](items []T, limit int, id func(T) string) environmentPage[T] {
	page := environmentPage[T]{Items: items}
	if len(items) > limit {
		cursor := id(items[limit-1])
		page.Next, page.Items = &cursor, items[:limit]
	}
	return page
}
