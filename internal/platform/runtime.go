package platform

import (
	"cmp"
	"context"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

// RuntimeBinding is supplied to the service before any requests or operations run.
type RuntimeBinding struct {
	OutputAgentSHA256       string
	LegacyGuestAgentSHA256  []string
	LegacyOutputAgentSHA256 []string
	TenantID                string
	InstanceID              string
	TemplateRevisionID      string
	BuildRef                string
	BuildMarkerSHA256       string
	Provider                runtime.Provider
	CatalogArtifact         PinnedEnvironmentArtifact
	NativePlaywrightPolicy  string
	managedImage            bool
	hostTemplate, hostBuild string
	vmBytes                 int64
}

func validLegacyAgentDigests(digests []string) bool {
	if len(digests) > runtime.MaxLegacyAgentDigests {
		return false
	}
	for _, digest := range digests {
		if !digestPattern.MatchString(digest) {
			return false
		}
	}
	return true
}

func (s *Service) ConfigureRuntime(ctx context.Context, binding RuntimeBinding) error {
	if binding.OutputAgentSHA256 != "" && !digestPattern.MatchString(binding.OutputAgentSHA256) {
		return Invalid("Invalid Native output Agent digest.")
	}
	if !validLegacyAgentDigests(binding.LegacyGuestAgentSHA256) || !validLegacyAgentDigests(binding.LegacyOutputAgentSHA256) {
		return Invalid("Invalid legacy Native Agent digest.")
	}
	if !ValidID(binding.TenantID) || !ValidID(binding.InstanceID) || !ValidID(binding.TemplateRevisionID) ||
		!digestPattern.MatchString(binding.BuildMarkerSHA256) || binding.Provider == nil {
		return Invalid("The runtime binding requires a tenant, an instance, a pinned build and its marker hash.")
	}
	switch binding.Provider.Kind() {
	case runtime.E2BKind:
		if !runtime.ValidBuildRef(binding.BuildRef) {
			return Invalid("The E2B build selector must be immutable.")
		}
	case runtime.NativeKind:
		if !runtime.ValidNativeBuildRef(binding.BuildRef) {
			return Invalid("The Native build must specify a validated artifact digest.")
		}
	default:
		return Invalid("The runtime provider is invalid.")
	}
	if binding.NativePlaywrightPolicy != "" && (binding.Provider.Kind() != runtime.NativeKind ||
		!ValidID(binding.NativePlaywrightPolicy) || binding.CatalogArtifact.Kind != "firecracker") {
		return Invalid("The isolated Native browser policy requires a configurable Native artifact identity.")
	}
	if err := binding.Provider.VerifyScope(ctx); err != nil {
		describer, hasDescription := binding.Provider.(runtime.NativeHostDescriber)
		if binding.Provider.Kind() != runtime.NativeKind || !hasDescription {
			return runtimeProblem(err)
		}
		known, lookupErr := s.KnownNativeHostDescription(ctx, binding.TenantID, binding.InstanceID, binding.TemplateRevisionID)
		if lookupErr != nil || !known.Equal(describer.NativeHostDescription()) {
			return runtimeProblem(err)
		}
	}
	s.runtimeConfigMu.Lock()
	defer s.runtimeConfigMu.Unlock()
	bindings := s.runtimeBindings()
	index := len(bindings)
	for i, existing := range bindings {
		if existing.InstanceID == binding.InstanceID && existing.TenantID == binding.TenantID {
			if existing.managedImage {
				if binding.TemplateRevisionID == existing.TemplateRevisionID || existing.Provider.Kind() != runtime.E2BKind {
					return conflicts("BUILD_SLOT_OCCUPIED", "A verified image owns this deployment slot.")
				}
				continue
			}
			index = i
			if existing.Provider.Kind() != binding.Provider.Kind() || existing.Provider.Fingerprint() != binding.Provider.Fingerprint() {
				return conflicts("RUNTIME_OWNER_MISMATCH", "A different runtime manager already owns this instance ID.")
			}
			continue
		}
		if existing.InstanceID == binding.InstanceID || existing.Provider.Kind() == binding.Provider.Kind() &&
			existing.Provider.Fingerprint() == binding.Provider.Fingerprint() {
			return conflicts("RUNTIME_OWNER_MISMATCH", "Each configured runtime manager must have a unique instance ID and owner.")
		}
		if existing.TenantID == binding.TenantID && existing.TemplateRevisionID == binding.TemplateRevisionID {
			return conflicts("ARTIFACT_DIFFERENT", "The template revision is already assigned to a different runtime instance.")
		}
	}
	if provider, ok := binding.Provider.(*runtime.E2B); ok {
		// Bind legacy records only while the original team credential still matches them.
		if _, err := s.pool.Exec(ctx, `UPDATE runtime_sandboxes SET provider_identity=$4 WHERE tenant_id=$1 AND runtime_instance_id=$2
			AND provider_kind='e2b_runtime' AND provider_identity=$3`, binding.TenantID, binding.InstanceID,
			provider.LegacyFingerprint(), provider.Fingerprint()); err != nil {
			return err
		}
	}
	if err := s.registerRuntimeImage(ctx, binding); err != nil {
		return err
	}
	if err := s.registerNativeHost(ctx, binding); err != nil {
		return err
	}
	s.runtimeMu.Lock()
	defer s.runtimeMu.Unlock()
	if index == len(s.runtimes) {
		s.runtimes = append(s.runtimes, binding)
	} else {
		s.runtimes[index] = binding
	}
	return nil
}

func (s *Service) runtimeBindings() []RuntimeBinding {
	s.runtimeMu.RLock()
	defer s.runtimeMu.RUnlock()
	return slices.Clone(s.runtimes)
}

func (s *Service) tenantRuntimes(tenant string) []RuntimeBinding {
	return slices.DeleteFunc(s.runtimeBindings(), func(binding RuntimeBinding) bool { return binding.TenantID != tenant })
}

func (s *Service) configuredRuntime(tenant, instance, template string) *RuntimeBinding {
	if strings.HasPrefix(template, "vmimg_") {
		s.runtimeMu.RLock()
		defer s.runtimeMu.RUnlock()
		if binding, ok := s.vmBindings[vmBindingKey{tenant, template}]; ok && (instance == "" || binding.InstanceID == instance) {
			return &binding
		}
		return nil
	}
	for _, binding := range s.runtimeBindings() {
		if binding.TenantID == tenant && (instance == "" || binding.InstanceID == instance) &&
			(template == "" || binding.TemplateRevisionID == template) {
			return &binding
		}
	}
	return nil
}

func (s *Service) RuntimeInfo(actor Actor) (map[string]any, error) {
	config := s.configuredRuntime(actor.TenantID, "", "")
	if config == nil {
		return nil, NotFound()
	}
	return runtimeInfo(*config), nil
}

func (s *Service) RuntimeInfos(actor Actor) []map[string]any {
	bindings := s.tenantRuntimes(actor.TenantID)
	slices.SortStableFunc(bindings, func(a, b RuntimeBinding) int { return cmp.Compare(a.InstanceID, b.InstanceID) })
	items := make([]map[string]any, 0, len(bindings))
	for i, binding := range bindings {
		if i > 0 && binding.InstanceID == bindings[i-1].InstanceID {
			continue
		}
		items = append(items, runtimeInfo(binding))
	}
	return items
}

func runtimeInfo(config RuntimeBinding) map[string]any {
	capabilities := make(map[string]string)
	for _, name := range []string{"guest_readiness", "process_exec", "pty", "files", "preview", "hibernate_memory", "persistent_volume", "absolute_deadline_enforcement"} {
		capabilities[name] = runtime.StatusUnverified
	}
	info := map[string]any{
		"runtime_instance_id": config.InstanceID, "provider_kind": config.Provider.Kind(),
		"template_revision_id": config.TemplateRevisionID, "capabilities": capabilities,
		"supported_idle_actions": idleActions(config.Provider, false),
	}
	if config.Provider.Kind() == runtime.NativeKind {
		info["configured_runtime_version"] = runtime.NativeFirecrackerVersion
		capabilities["resident_pause"] = runtime.StatusUnverified
	} else {
		info["configured_runtime_version"] = runtime.E2BVersion
		info["runtime_source_revision"] = runtime.E2BSource
	}
	return info
}

type Sandbox struct {
	Name               string                `json:"name"`
	IsOwner            bool                  `json:"is_owner"`
	RuntimeBudget      *SandboxRuntimeBudget `json:"runtime_budget,omitempty"`
	DeleteAt           *time.Time            `json:"delete_at"`
	ID                 string                `json:"sandbox_id"`
	ProjectID          string                `json:"project_id"`
	SessionID          *string               `json:"session_id,omitempty"`
	WorkspaceIDs       []string              `json:"workspace_ids"`
	RuntimeInstanceID  string                `json:"runtime_instance_id"`
	ProviderKind       string                `json:"provider_kind"`
	ProviderID         *string               `json:"provider_sandbox_id"`
	ProviderState      *string               `json:"provider_state"`
	TemplateRevisionID string                `json:"template_revision_id"`
	PlanID             *string               `json:"plan_id"`
	State              string                `json:"state"`
	CPUCount           int                   `json:"vcpu,omitempty"`
	MemoryMB           int                   `json:"memory_mb,omitempty"`
	DiskSizeMB         int                   `json:"disk_size_mb,omitempty"`
	GuestAgentReady    bool                  `json:"guest_agent_ready"`
	HardExpiresAt      time.Time             `json:"hard_expires_at"`
	ProviderPausedAt   *time.Time            `json:"provider_paused_expires_at"`
	Version            int                   `json:"version"`
	CreatedAt          time.Time             `json:"created_at"`
}

type SandboxPage struct {
	Items      []Sandbox `json:"items"`
	NextCursor *string   `json:"next_cursor"`
}

type SandboxFilter struct {
	ProjectID string
	SessionID string
	State     string
	Cursor    string
	Limit     int
}

type SandboxReadiness struct {
	VolumeID               *string                `json:"volume_id,omitempty"`
	VolumeState            *string                `json:"volume_state,omitempty"`
	PersistentVolumes      bool                   `json:"persistent_volumes,omitempty"`
	GuestAgentReady        bool                   `json:"guest_agent_ready"`
	PTYSupported           bool                   `json:"pty_supported"`
	BuildVerified          bool                   `json:"build_verified"`
	WorkspaceReady         bool                   `json:"workspace_ready"`
	ToolsReady             bool                   `json:"tools_ready"`
	EnvdVersion            *string                `json:"envd_version"`
	GuestAgentVersion      *string                `json:"guest_agent_version,omitempty"`
	DesiredState           string                 `json:"desired_state"`
	ObservedAt             *time.Time             `json:"observed_at"`
	ProviderEndAt          *time.Time             `json:"provider_end_at"`
	ProviderPauseMode      *string                `json:"provider_pause_mode"`
	ProviderRetention      *int64                 `json:"provider_paused_retention_seconds"`
	TerminationAcceptedAt  *time.Time             `json:"provider_termination_accepted_at"`
	IncarnationID          string                 `json:"incarnation_id"`
	DeleteAt               *time.Time             `json:"delete_at"`
	WarningBeforeSeconds   int                    `json:"warning_before_seconds"`
	WarningDeadlineAt      *time.Time             `json:"warning_deadline_at"`
	WarnedAt               *time.Time             `json:"warned_at"`
	CheckpointBeforeDelete bool                   `json:"checkpoint_before_delete"`
	CheckpointInterval     int                    `json:"checkpoint_interval_seconds,omitempty"`
	HardExpiry             *sandboxExpiryEvidence `json:"hard_expiry,omitempty"`
	RuntimeBudget          SandboxRuntimeBudget   `json:"runtime_budget"`
	IdleActions            []string               `json:"supported_idle_actions"`
	DebugAdapters          []string               `json:"supported_debug_adapters"`
	PowerActions           []string               `json:"supported_power_actions"`
	WorkspaceAction        string                 `json:"workspace_attachment_action,omitempty"`
	DisplayName            string                 `json:"display_name"`
	ForkSnapshotID         string                 `json:"fork_snapshot_id,omitempty"`
}

type sandboxRecord struct {
	Volume *runtime.VolumeBinding
	Sandbox
	Principal              *string
	HostUnverified         bool
	ProviderIdentity       string
	BuildRef               string
	MarkerSHA256           string
	CreationKey            string
	Budget                 SandboxRuntimeBudget
	CreateDispatched       bool
	TerminationDispatched  bool
	ActiveOperation        string
	WorkspaceID            *string
	WorkspaceCheckpoint    *string
	WorkspaceGeneration    *int
	WorkspaceLeaseID       *string
	WorkspaceLeaseEpoch    *int64
	WorkspaceArchiveDigest *string
	ParentTestOperation    *string
	NativeSnapshotID       *string
	SessionBound           bool
	Ownership              int64
	Readiness              SandboxReadiness
	RunningElapsedUS       int64
}

func (row sandboxRecord) ref() runtime.Ref {
	return runtime.Ref{ID: valueOrEmpty(row.ProviderID), CreationKey: row.CreationKey}
}

func valueOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

const sandboxRecordFields = `(SELECT jsonb_build_object('tenant_id',v.tenant_id,'volume_id',v.id,'size_mb',v.size_mb,'filesystem_id',v.filesystem_id,'sandbox_id',a.sandbox_id,'epoch',a.writer_epoch)
	FROM volume_attachments a JOIN volumes v ON v.tenant_id=a.tenant_id AND v.id=a.volume_id WHERE a.tenant_id=b.tenant_id AND a.sandbox_id=b.id),
	(SELECT CASE WHEN a.state='mounted' AND a.expires_at<=clock_timestamp() THEN 'uncertain' ELSE a.state END FROM volume_attachments a WHERE a.tenant_id=b.tenant_id AND a.sandbox_id=b.id),b.id,b.name,b.session_id IS NOT NULL,b.project_id,b.workspace_id,b.runtime_instance_id,b.provider_kind,b.provider_sandbox_id,b.provider_state,
	b.template_revision_id,b.state,b.cpu_count,b.memory_mb,b.disk_size_mb,b.guest_agent_ready,b.hard_expires_at,b.provider_paused_expires_at,b.version,b.created_at,
	b.provider_identity,b.build_ref,b.build_marker_sha256,b.creation_key,b.create_dispatched,b.active_operation_id,
	b.ownership_generation,b.incarnation_id,b.build_verified,b.envd_version,b.desired_state,b.last_observed_at,b.provider_end_at,
	b.termination_dispatched,b.termination_accepted_at,b.guest_agent_version,b.environment_plan_id,b.environment_tools_ready,
	b.provider_pause_mode,b.provider_paused_retention_seconds,
	b.workspace_checkpoint_id,b.workspace_generation,b.workspace_lease_id,b.workspace_lease_epoch,b.workspace_archive_sha256,b.parent_test_operation_id,b.native_snapshot_id,
	(SELECT s.id FROM business_sessions s WHERE (s.tenant_id,s.id)=(b.tenant_id,b.session_id) AND s.principal_id=$2),` + sandboxWorkspaceReady + `,b.hard_expiry_evidence,b.guest_pty_ready,b.delete_at,b.checkpoint_before_delete,b.warning_before_seconds,
	b.expiry_warning_deadline_at,b.expiry_warned_at,b.max_runtime_seconds,b.idle_timeout_seconds,b.idle_action,
	b.running_elapsed_us,(b.running_elapsed_us + greatest(0,extract(epoch FROM statement_timestamp()-b.running_since)*1000000))/1000000::float8,
	b.runtime_limit_at,b.idle_deadline_at,b.last_activity_at,b.guest_debug_adapters,
 b.inactivity_owner IS NOT NULL,coalesce(b.inactivity_policy_enabled,false),b.absolute_limit_at,b.idle_delete_seconds,b.idle_delete_at,statement_timestamp(),
 EXISTS (SELECT 1 FROM operations ex WHERE ex.tenant_id=b.tenant_id AND ex.id=b.active_operation_id AND ex.kind='sandbox.exec' AND ex.status IN ('pending','running','cancel_requested')),
 ` + nativeHostUnverified + `,sandbox_principal(b),coalesce(sandbox_principal(b)=$2,false)`

const sandboxFields = sandboxRecordFields + `,false`
const accessibleSandboxFields = sandboxRecordFields + `,b.inactivity_owner IS NOT NULL AND b.state<>'DELETED' AND b.desired_state<>'DELETED'
 AND p.state='active' AND ($3::text='admin' OR (b.inactivity_owner=$2 AND b.idle_action IS DISTINCT FROM 'delete' AND ` + writeProjectPermission + `))`

const sandboxWorkspaceReady = `b.desired_state='RUNNING' AND b.workspace_archive_sha256 IS NOT NULL AND EXISTS (SELECT 1 FROM workspaces w WHERE w.tenant_id=b.tenant_id
		AND w.id=b.workspace_id AND w.generation=b.workspace_generation AND w.writer_lease_id=b.workspace_lease_id
		AND w.writer_epoch=b.workspace_lease_epoch AND w.writer_expires_at>clock_timestamp())`

const sandboxJoin = sandboxTables + sandboxVisibility + ` AND ($3::text='admin' OR sandbox_principal(b)=$2)`

const sandboxTables = ` FROM runtime_sandboxes b JOIN projects p ON p.tenant_id=b.tenant_id AND p.id=b.project_id
	LEFT JOIN workspaces w ON (w.tenant_id,w.id)=(b.tenant_id,b.workspace_id)`

const sandboxVisibility = ` WHERE b.tenant_id=$1 AND p.state<>'deleted' AND ` + readProjectPermission + ` AND ` + readPrivateWorkspace

func scanSandbox(row pgx.Row) (sandboxRecord, error) {
	var b sandboxRecord
	err := row.Scan(&b.Volume, &b.Readiness.VolumeState, &b.ID, &b.Readiness.DisplayName, &b.SessionBound, &b.ProjectID, &b.WorkspaceID, &b.RuntimeInstanceID, &b.ProviderKind, &b.ProviderID, &b.ProviderState,
		&b.TemplateRevisionID, &b.State, &b.CPUCount, &b.MemoryMB, &b.DiskSizeMB, &b.Sandbox.GuestAgentReady, &b.HardExpiresAt, &b.ProviderPausedAt, &b.Version, &b.CreatedAt,
		&b.ProviderIdentity, &b.BuildRef, &b.MarkerSHA256, &b.CreationKey, &b.CreateDispatched, &b.ActiveOperation,
		&b.Ownership, &b.Readiness.IncarnationID, &b.Readiness.BuildVerified, &b.Readiness.EnvdVersion,
		&b.Readiness.DesiredState, &b.Readiness.ObservedAt, &b.Readiness.ProviderEndAt, &b.TerminationDispatched, &b.Readiness.TerminationAcceptedAt,
		&b.Readiness.GuestAgentVersion, &b.PlanID, &b.Readiness.ToolsReady, &b.Readiness.ProviderPauseMode, &b.Readiness.ProviderRetention,
		&b.WorkspaceCheckpoint, &b.WorkspaceGeneration,
		&b.WorkspaceLeaseID, &b.WorkspaceLeaseEpoch, &b.WorkspaceArchiveDigest, &b.ParentTestOperation, &b.NativeSnapshotID, &b.SessionID, &b.Readiness.WorkspaceReady,
		&b.Readiness.HardExpiry, &b.Readiness.PTYSupported, &b.Readiness.DeleteAt, &b.Readiness.CheckpointBeforeDelete, &b.Readiness.WarningBeforeSeconds,
		&b.Readiness.WarningDeadlineAt, &b.Readiness.WarnedAt, &b.Budget.MaxRuntimeSeconds, &b.Budget.IdleTimeoutSeconds,
		&b.Budget.IdleAction, &b.RunningElapsedUS, &b.Budget.RunningElapsedSeconds, &b.Budget.RuntimeLimitAt, &b.Budget.IdleDeadlineAt, &b.Budget.LastActivityAt, &b.Readiness.DebugAdapters,
		&b.Budget.InactivityAvailable, &b.Budget.InactivityEnabled, &b.Budget.AbsoluteLimitAt, &b.Budget.IdleDeleteSeconds, &b.Budget.IdleDeleteAt, &b.Budget.ServerTime, &b.Budget.ActiveExecution,
		&b.HostUnverified, &b.Principal, &b.IsOwner, &b.Budget.CanManageInactivity)
	if err != nil {
		return sandboxRecord{}, visibleError(err)
	}
	if b.Volume != nil {
		b.Readiness.VolumeID = &b.Volume.VolumeID
		if b.HostUnverified || b.State == "UNKNOWN" || b.State == "CLEANUP_FAILED" || b.State == "FAILED" {
			state := "uncertain"
			b.Readiness.VolumeState = &state
		}
		if valueOrEmpty(b.Readiness.VolumeState) != "mounted" && b.State == "RUNNING" {
			b.Sandbox.GuestAgentReady = false
		}
	}
	b.WorkspaceIDs = make([]string, 0, 1)
	if b.WorkspaceID != nil {
		b.WorkspaceIDs = append(b.WorkspaceIDs, *b.WorkspaceID)
	}
	b.Readiness.GuestAgentReady = b.Sandbox.GuestAgentReady
	b.Readiness.PTYSupported = b.Readiness.PTYSupported && b.Sandbox.GuestAgentReady
	if !b.IsOwner {
		b.Readiness.PTYSupported = false
	}
	if !b.IsOwner || !b.Sandbox.GuestAgentReady || !b.Readiness.WorkspaceReady || len(b.Readiness.DebugAdapters) == 0 {
		b.Readiness.DebugAdapters = []string{}
	}
	budget := b.publicBudget()
	b.Sandbox.RuntimeBudget = &budget
	b.Sandbox.DeleteAt = b.Readiness.DeleteAt
	return b, nil
}

func (b sandboxRecord) visible() Sandbox {
	box := b.Sandbox
	box.Name = b.Readiness.DisplayName
	if b.HostUnverified {
		box.State, box.ProviderState, box.GuestAgentReady = "UNKNOWN", nil, false
	}
	return box
}

func readSandbox(ctx context.Context, query queryRow, actor Actor, id string, lock bool) (sandboxRecord, error) {
	if !ValidID(id) {
		return sandboxRecord{}, Invalid("Invalid sandbox ID.")
	}
	statement := `SELECT ` + accessibleSandboxFields + sandboxJoin + ` AND b.id=$4`
	if lock {
		statement += ` FOR NO KEY UPDATE OF b`
	}
	return scanSandbox(query.QueryRow(ctx, statement, actor.TenantID, actor.UserID, actor.Role, id))
}

// Administrative lifecycle access never conveys Guest content authority.
func readOwnSandbox(ctx context.Context, q queryRow, a Actor, id string, lock bool) (sandboxRecord, error) {
	b, err := readSandbox(ctx, q, a, id, lock)
	if err == nil && !b.IsOwner {
		return sandboxRecord{}, Forbidden()
	}
	return b, err
}
func (s *Service) GetSandbox(ctx context.Context, actor Actor, id string) (Sandbox, error) {
	b, err := readSandbox(ctx, s.pool, actor, id, false)
	return b.visible(), err
}

func (s *Service) GetSandboxReadiness(ctx context.Context, actor Actor, id string) (SandboxReadiness, error) {
	b, err := readSandbox(ctx, s.pool, actor, id, false)
	if b.HostUnverified {
		b.Readiness.GuestAgentReady, b.Readiness.PTYSupported = false, false
		b.Readiness.DebugAdapters = []string{}
		b.Readiness.BuildVerified, b.Readiness.WorkspaceReady, b.Readiness.ToolsReady = false, false, false
	}
	b.Readiness.RuntimeBudget = b.publicBudget()
	if b.WorkspaceID != nil && b.ProviderKind == runtime.E2BKind {
		b.Readiness.CheckpointInterval = s.checkpointSeconds()
	}
	b.Readiness.IdleActions = []string{}
	b.Readiness.PowerActions = []string{}
	if err == nil {
		if provider, providerErr := s.providerFor(actor, b); providerErr == nil {
			b.Readiness.IdleActions = idleActions(provider, b.WorkspaceID != nil || b.Volume != nil)
			b.Readiness.PersistentVolumes = supportsVolumes(provider) && !b.HostUnverified
			if !b.HostUnverified && b.ParentTestOperation == nil && actor.Role != "viewer" && b.powerWindow() {
				if b.IsOwner && eligibleDiskFork(provider, b) {
					b.Readiness.ForkSnapshotID = valueOrEmpty(b.NativeSnapshotID)
				}
				if checkColdStartState(b) == nil {
					b.Readiness.PowerActions = []string{"start"}
					if b.IsOwner && b.State == "STOPPED" && b.Volume == nil && b.PlanID == nil && !b.SessionBound && b.NativeSnapshotID == nil &&
						s.objects != nil && supportsWorkspaceAttachment(provider) && validateRuntimeBudget(b.Budget, provider, b.WorkspaceID == nil) == nil {
						b.Readiness.WorkspaceAction = "attach"
						if b.WorkspaceID != nil {
							b.Readiness.WorkspaceAction = "detach"
						}
					}
				}
				if b.canExecute() == nil && supportsStop(provider) && (b.ProviderKind != runtime.E2BKind || b.WorkspaceID != nil) {
					b.Readiness.PowerActions = []string{"stop", "reboot"}
				}
			}
		}
	}
	return b.Readiness, err
}

func (s *Service) SandboxHealth(ctx context.Context, actor Actor, id string) (Sandbox, error) {
	b, err := readSandbox(ctx, s.pool, actor, id, false)
	if err != nil {
		return Sandbox{}, err
	}
	if b.State != "RUNNING" || b.Readiness.DesiredState != "RUNNING" || !time.Now().Before(b.accessDeadline()) ||
		b.Readiness.ProviderEndAt != nil && !time.Now().Before(*b.Readiness.ProviderEndAt) {
		b.Sandbox.GuestAgentReady = false
	}
	return b.visible(), nil
}

func (s *Service) ListSandboxes(ctx context.Context, actor Actor, filter SandboxFilter) (SandboxPage, error) {
	if (filter.ProjectID != "" && !ValidID(filter.ProjectID)) || (filter.Cursor != "" && !ValidID(filter.Cursor)) ||
		(filter.SessionID != "" && !ValidID(filter.SessionID)) || len(filter.State) > 64 || filter.Limit < 1 || filter.Limit > 200 {
		return SandboxPage{}, Invalid("Invalid sandbox filters.")
	}
	if filter.SessionID != "" {
		var id string
		err := s.pool.QueryRow(ctx, `SELECT s.id FROM business_sessions s WHERE `+sessionOwner+` AND s.id=$4`,
			actor.TenantID, actor.UserID, actor.Role, filter.SessionID).Scan(&id)
		if err != nil {
			return SandboxPage{}, visibleError(err)
		}
	}
	rows, err := s.pool.Query(ctx, `SELECT `+accessibleSandboxFields+sandboxJoin+
		` AND ($4='' OR p.id=$4) AND ($5='' OR (b.created_at,b.id)<(
			SELECT c.created_at,c.id FROM runtime_sandboxes c WHERE c.tenant_id=$1 AND c.id=$5))
		AND ($6='' OR `+sandboxVisibleState+`=$6) AND ($8='' OR b.session_id=$8)
		ORDER BY b.created_at DESC,b.id DESC LIMIT $7`,
		actor.TenantID, actor.UserID, actor.Role, filter.ProjectID, filter.Cursor, filter.State, filter.Limit+1, filter.SessionID)
	if err != nil {
		return SandboxPage{}, err
	}
	defer rows.Close()
	page := SandboxPage{Items: make([]Sandbox, 0, filter.Limit)}
	for rows.Next() {
		if len(page.Items) == filter.Limit {
			page.NextCursor = &page.Items[len(page.Items)-1].ID
			break
		}
		record, err := scanSandbox(rows)
		if err != nil {
			return SandboxPage{}, err
		}
		page.Items = append(page.Items, record.visible())
	}
	return page, rows.Err()
}

type CreateSandbox struct {
	GuestSettingsInput
	InactivitySettings
	ProjectID              string
	Name                   string
	TemplateID             string
	PlanID                 string              `json:",omitempty"`
	Context                *EnvironmentContext `json:",omitempty"`
	Request                *EnvironmentRequest `json:",omitempty"`
	WorkspaceIDs           []string
	CPUCount               int
	MemoryMB               int
	DiskSizeMB             int
	HardExpiresAt          *time.Time
	DeleteAt               *time.Time `json:",omitempty"`
	CheckpointBeforeDelete *bool      `json:",omitempty"`
	WarningBeforeSeconds   int        `json:",omitempty"`
	MaxRuntimeSeconds      *int64     `json:",omitempty"`
	IdleTimeoutSeconds     *int64     `json:",omitempty"`
	IdleAction             *string    `json:",omitempty"`
}

type runtimeOperation struct {
	Volume           *volumeMount            `json:"volume,omitempty"`
	Attachment       *attachmentRequest      `json:"attachment,omitempty"`
	Fork             *sandboxForkSource      `json:"fork,omitempty"`
	SandboxID        string                  `json:"sandbox_id"`
	ExecutionID      string                  `json:"execution_id,omitempty"`
	Command          *GuestAction            `json:"command,omitempty"`
	SnapshotID       string                  `json:"snapshot_id,omitempty"`
	SnapshotName     string                  `json:"snapshot_name,omitempty"`
	E2BPolicy        *e2bPolicy              `json:"e2b_policy,omitempty"`
	Checkpoint       *guestCheckpointRequest `json:"checkpoint,omitempty"`
	E2BBuildDefaults bool                    `json:"e2b_build_defaults,omitempty"`
	PowerRetention   *int64                  `json:"power_paused_retention,omitempty"`
	Expiry           *sandboxExpiry          `json:"expiry,omitempty"`
}

func enqueueRuntime(ctx context.Context, tx pgx.Tx, actor Actor, cmd Command, opID, project, resource, kind string, payload any) (Operation, error) {
	var parent, job *string
	var component, attempt string
	if cmd.test != nil {
		parent, job = &cmd.test.claim.ID, &cmd.test.jobID
		component, attempt = cmd.test.component, cmd.test.attemptID
	}
	op, err := scanOperation(tx.QueryRow(ctx, `INSERT INTO operations AS o(tenant_id,id,user_id,key_id,project_id,resource_id,kind,request_id,payload,parent_test_operation_id,test_job_id,test_component_key,test_attempt_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,NULLIF($12,''),NULLIF($13,'')) RETURNING `+operationFields,
		actor.TenantID, opID, actor.UserID, actor.KeyID, project, resource, kind, cmd.RequestID, payload, parent, job, component, attempt))
	if err != nil {
		return Operation{}, err
	}
	return op, record(ctx, tx, cmd, &project, &op.ID, "operation.accepted", resource, op.State)
}

func (s *Service) CreateSandbox(ctx context.Context, cmd Command, input CreateSandbox) (Operation, error) {
	if !ValidID(input.ProjectID) || (input.Name != "" && !validName(input.Name, 256)) ||
		len(input.WorkspaceIDs) > 1 || input.CPUCount < 0 || input.MemoryMB < 0 ||
		input.DiskSizeMB != 0 && (input.DiskSizeMB < runtime.NativeMinDiskMiB || input.DiskSizeMB > runtime.NativeMaxDiskMiB) {
		return Operation{}, Invalid("A project, valid resources and at most one workspace are required.")
	}
	if len(input.WorkspaceIDs) == 1 && !ValidID(input.WorkspaceIDs[0]) {
		return Operation{}, Invalid("Invalid workspace ID.")
	}
	return mutate(ctx, s, cmd, "sandbox.create", input, func(tx pgx.Tx, actor Actor) error {
		if err := authorizeProjectWrite(ctx, tx, actor, input.ProjectID); err != nil {
			return err
		}
		return authorizeSandboxSelection(ctx, tx, actor, input)
	}, func(tx pgx.Tx, actor Actor) (Operation, error) {
		if input.Request != nil || input.Context != nil {
			if err := s.pinSandboxSelection(ctx, tx, actor, &input); err != nil {
				return Operation{}, err
			}
		}
		return s.createSandbox(ctx, tx, actor, cmd, input, "")
	})
}

func (s *Service) createSandbox(ctx context.Context, tx pgx.Tx, actor Actor, cmd Command, input CreateSandbox, session string) (Operation, error) {
	return s.createSandboxFrom(ctx, tx, actor, cmd, input, session, nil)
}

func (s *Service) createSandboxFrom(ctx context.Context, tx pgx.Tx, actor Actor, cmd Command, input CreateSandbox, session string, fork *sandboxForkSource) (Operation, error) {
	var config *RuntimeBinding
	var plan *environmentPlanRecord
	var workspaceID string
	var e2bBuildDefaults bool
	if len(input.WorkspaceIDs) == 1 {
		workspaceID = input.WorkspaceIDs[0]
	}
	var testCheckpoint string
	if cmd.test != nil {
		owner := testSandboxOwner{operationID: cmd.test.claim.ID, jobID: cmd.test.jobID,
			attemptID: cmd.test.attemptID, component: cmd.test.component}
		var err error
		testCheckpoint, err = testSandboxCheckpoint(ctx, tx, actor, input.ProjectID, owner, testWorkspace{Workspace: workspaceID, Plan: input.PlanID})
		if err != nil {
			return Operation{}, err
		}
	}
	if input.DiskSizeMB != 0 && (input.DiskSizeMB < runtime.NativeMinDiskMiB || input.DiskSizeMB > runtime.NativeMaxDiskMiB) {
		return Operation{}, Invalid("The sandbox disk size is out of range.")
	}
	cpus, memory := input.CPUCount, input.MemoryMB
	requestedDiskMB := input.DiskSizeMB
	diskSpecified := requestedDiskMB != 0
	diskMB := input.DiskSizeMB
	if diskMB == 0 {
		diskMB = runtime.NativeDefaultDiskMiB
	}
	if fork != nil {
		config = s.configuredRuntime(actor.TenantID, fork.HostID, input.TemplateID)
		if config == nil || !sameForkBuild(*config, *fork) {
			return Operation{}, conflicts("PLAN_STALE", "The immutable clone source changed.")
		}
		if err := admitNativePlacementWithDisk(ctx, tx, *config, cpus, memory, diskMB, true); err != nil {
			return Operation{}, err
		}
	} else if input.PlanID != "" {
		fixed, err := readEnvironmentPlan(ctx, tx, actor, input.PlanID)
		if err != nil {
			return Operation{}, err
		}
		if fixed.ProjectID != input.ProjectID {
			return Operation{}, NotFound()
		}
		if input.TemplateID != "" && input.TemplateID != fixed.TemplateRevisionID {
			return Operation{}, conflicts("PLAN_STALE", "The requested template differs from the fixed environment plan.")
		}
		if fixed.Context.TargetID != "" && cmd.test == nil {
			if err := checkSessionTargetOwner(ctx, tx, actor, fixed, session, workspaceID); err != nil {
				return Operation{}, err
			}
		} else if fixed.Constraints.TargetSession != "" {
			return Operation{}, conflicts("TEST_RUN_MANAGED", "A private session cannot be used as a TestRun child.")
		}
		if fixed.WorkspaceID != nil {
			if workspaceID != "" && workspaceID != *fixed.WorkspaceID {
				return Operation{}, conflicts("PLAN_STALE", "The selected workspace differs from the fixed environment plan.")
			}
			workspaceID = *fixed.WorkspaceID
		} else if workspaceID != "" {
			return Operation{}, conflicts("PLAN_STALE", "The environment plan does not pin the selected workspace.")
		}
		if _, err := s.validateExecutablePlan(ctx, tx, actor, fixed, true); err != nil {
			return Operation{}, err
		}
		config = s.configuredRuntime(actor.TenantID, fixed.RuntimeInstanceID, fixed.TemplateRevisionID)
		if config == nil || config.Provider.Fingerprint() != fixed.RuntimeIdentity || config.BuildRef != fixed.BuildRef || config.BuildMarkerSHA256 != fixed.Marker {
			return Operation{}, conflicts("PLAN_STALE", "The fixed runtime binding changed before dispatch.")
		}
		plan = &fixed
		e2bBuildDefaults = plan.Constraints.E2BBuildDefaults
		planDiskMB := runtime.NativeDefaultDiskMiB
		if resources := plan.Constraints.Resources; len(resources) > 0 {
			if cpus != 0 && cpus != resources["vcpu"] || memory != 0 && memory != resources["memory_mb"] {
				return Operation{}, conflicts("PLAN_STALE", "Compute resources differ from the fixed environment plan.")
			}
			cpus, memory = resources["vcpu"], resources["memory_mb"]
			if disk := resources["disk_size_mb"]; disk != 0 {
				if disk < runtime.NativeMinDiskMiB || disk > runtime.NativeMaxDiskMiB {
					return Operation{}, conflicts("PLAN_STALE", "The fixed environment plan has an invalid disk size.")
				}
				planDiskMB = disk
				diskSpecified = true
			}
		}
		if requestedDiskMB != 0 && requestedDiskMB != planDiskMB {
			return Operation{}, conflicts("PLAN_STALE", "Disk resources differ from the fixed environment plan.")
		}
		diskMB = planDiskMB
		if err := admitNativePlacementWithDisk(ctx, tx, *config, cpus, memory, diskMB, true); err != nil {
			return Operation{}, err
		}
	} else {
		var err error
		config, err = s.allocateRuntime(ctx, tx, actor, input.TemplateID, cpus, memory, diskMB)
		if err != nil {
			return Operation{}, err
		}
		if config.Provider.Kind() == runtime.E2BKind {
			image, err := readEnvironmentImage(ctx, tx, actor, "", config.TemplateRevisionID)
			if err != nil && !sessionNotFound(err) {
				return Operation{}, err
			}
			e2bBuildDefaults = cpus == 0 && memory == 0
			if err == nil && runtimeImageMatches(config, image) && image.e2bDefaultCompute().satisfies(cpus, memory) {
				e2bBuildDefaults = true
			}
		}
	}
	if config.Provider.Kind() != runtime.NativeKind && (diskSpecified || diskMB > runtime.NativeDefaultDiskMiB) {
		return Operation{}, Unsupported("The configured runtime does not support setting disk_size_mb.")
	}
	legacyIdle := input.IdleTimeoutSeconds != nil || input.IdleAction != nil
	owner, idleDelete, absoluteLimit, err := configureInactivity(&input, config.Provider, cmd.test == nil && session == "" && fork == nil, actor.UserID)
	if err != nil {
		return Operation{}, err
	}
	if valueOrEmpty(input.IdleAction) == "delete" {
		if err := requireAdmin(tx, actor); err != nil {
			return Operation{}, err
		}
	}
	if err := validateRuntimeBudget(SandboxRuntimeBudget{MaxRuntimeSeconds: input.MaxRuntimeSeconds,
		IdleTimeoutSeconds: input.IdleTimeoutSeconds, IdleAction: input.IdleAction}, config.Provider, workspaceID != ""); err != nil {
		return Operation{}, err
	}
	now := time.Now()
	if input.DeleteAt != nil {
		if err := requireAdmin(tx, actor); err != nil {
			return Operation{}, err
		}
		if !input.DeleteAt.After(now.Add(3 * time.Second)) {
			return Operation{}, Invalid("Initial scheduled deletion requires at least three seconds remaining.")
		}
	}
	if input.WarningBeforeSeconds < 0 || input.WarningBeforeSeconds > 86400 {
		return Operation{}, Invalid("A warning must be between zero and 86,400 seconds.")
	}
	expires := now.Add(10 * time.Minute)
	if owner != nil && !legacyIdle {
		expires = now.Add(nativeBootLimit)
	}
	if input.HardExpiresAt != nil {
		expires = *input.HardExpiresAt
	}
	if expires.Before(now.Add(3*time.Second)) || expires.After(now.Add(24*time.Hour)) {
		return Operation{}, Invalid("The expiry must be between three seconds and 24 hours from now.")
	}
	var workspace workspaceReservation
	if workspaceID != "" {
		if _, ok := config.Provider.(runtime.WorkspaceImporter); !ok || !runtime.GuestWorkspaceAvailable(config.Provider) {
			return Operation{}, Unsupported("The runtime cannot materialize a workspace checkpoint.")
		}
		var fixedGeneration *int
		if plan != nil {
			fixedGeneration = plan.Generation
		}
		var err error
		workspace, err = s.reserveSandboxWorkspace(ctx, tx, actor, input.ProjectID, workspaceID, fixedGeneration, expires)
		if err != nil {
			return Operation{}, err
		}
		if testCheckpoint != "" && workspace.CheckpointID != testCheckpoint {
			return Operation{}, conflicts("PLAN_STALE", "The TestRun workspace no longer has the attempt's fixed checkpoint.")
		}
		if err := startTaskWorkspace(ctx, tx, actor.TenantID, workspaceID, input.PlanID, cmd.test != nil); err != nil {
			return Operation{}, err
		}
	}
	displayName := input.Name
	if displayName == "" {
		displayName = "Sandbox"
	}
	opID, id := NewID("op"), NewID("sandbox")
	op, err := enqueueRuntime(ctx, tx, actor, cmd, opID, input.ProjectID, id, "sandbox.create",
		runtimeOperation{SandboxID: id, E2BBuildDefaults: e2bBuildDefaults, Fork: fork})
	if err != nil {
		return Operation{}, err
	}
	var parent *string
	if cmd.test != nil {
		parent = &cmd.test.claim.ID
	}
	var sessionOperation string
	if session != "" {
		sessionOperation = op.ID
	}
	if err = lockNewVMReference(ctx, tx, actor.TenantID, config.TemplateRevisionID); err != nil {
		return Operation{}, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO runtime_sandboxes(tenant_id,id,project_id,name,runtime_instance_id,provider_kind,provider_identity,
			template_revision_id,build_ref,build_marker_sha256,incarnation_id,creation_key,active_operation_id,cpu_count,memory_mb,disk_size_mb,hard_expires_at,
			workspace_id,workspace_checkpoint_id,workspace_generation,workspace_lease_id,workspace_lease_epoch,parent_test_operation_id,
			environment_plan_id,session_id,session_open_operation_id,delete_at,warning_before_seconds,max_runtime_seconds,idle_timeout_seconds,idle_action,checkpoint_before_delete,inactivity_owner,idle_delete_seconds,absolute_limit_at,inactivity_policy_enabled)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,NULLIF($18,''),NULLIF($19,''),$20,NULLIF($21,''),$22,$23,
				NULLIF($24,''),NULLIF($25,''),NULLIF($26,''),$27,$28,$29,$30,$31,COALESCE($32,true),$33,$34,$35,CASE WHEN $33::text IS NOT NULL THEN $36::boolean END)`,
		actor.TenantID, id, input.ProjectID, displayName, config.InstanceID, config.Provider.Kind(), config.Provider.Fingerprint(),
		config.TemplateRevisionID, config.BuildRef, config.BuildMarkerSHA256, NewID("inc"), strings.ReplaceAll(opID, "_", "-"), opID, cpus, memory, diskMB, expires,
		workspaceID, workspace.CheckpointID, workspace.Generation, workspace.LeaseID, workspace.Epoch, parent, input.PlanID, session, sessionOperation, input.DeleteAt, input.WarningBeforeSeconds, input.MaxRuntimeSeconds, input.IdleTimeoutSeconds, input.IdleAction, input.CheckpointBeforeDelete, owner, idleDelete, absoluteLimit, !legacyIdle)
	if err == nil && owner != nil && workspaceID == "" && input.Inherit == nil && valueOrEmpty(input.IdleAction) != "pause" && valueOrEmpty(input.IdleAction) != "hibernate" {
		enabled := true
		input.Inherit = &enabled
	}
	defaultOutbound := input.Outbound == nil && input.OutboundPolicyID == "" && canDefaultGuestOutbound(config.Provider, owner, workspaceID, input)
	if err == nil && (input.HomeFiles != nil || input.Outbound != nil || input.OutboundPolicyID != "" || input.personal() || defaultOutbound) {
		if _, ok := config.Provider.(runtime.GuestConfigurator); (!ok && (input.HomeFiles != nil || input.Outbound != nil || input.OutboundPolicyID != "" || input.Variables != nil)) || owner == nil || workspaceID != "" || config.Provider.Kind() != runtime.NativeKind || valueOrEmpty(input.IdleAction) == "hibernate" || valueOrEmpty(input.IdleAction) == "pause" {
			return Operation{}, Unsupported("Guest settings require a self-service Native sandbox without attached storage.")
		}
		if defaultOutbound {
			p, readErr := readProjectOutbound(ctx, tx, actor.TenantID, input.ProjectID)
			if readErr != nil {
				return Operation{}, readErr
			}
			policyID, inline := defaultOutboundSelection(p)
			if policyID != "" {
				input.OutboundPolicyID = policyID
				input.Outbound = nil
			} else {
				input.Outbound = inline
			}
		}
		if input.HomeFiles == nil && input.Outbound == nil && input.OutboundPolicyID == "" && input.Variables == nil && input.SkipFiles == nil && input.SkipVariables == nil {
			err = saveBinding(ctx, tx, actor.TenantID, id, input.GuestSettingsInput, nil)
		} else {
			err = saveGuestSettings(ctx, tx, actor, id, input.ProjectID, guestSettingsRow{Policy: offlinePolicy()}, input.GuestSettingsInput)
		}
	}
	if err != nil || plan == nil {
		return op, err
	}
	if err = writeEnvironmentHistory(ctx, tx, cmd, op.ID, *plan, "requested", nil, nil); err != nil {
		return Operation{}, err
	}
	// Placement, writer reservation and quota locks may all outlive the
	// probe that admitted the request. Reject the entire transaction.
	var fresh bool
	err = tx.QueryRow(ctx, `SELECT $8::timestamptz>clock_timestamp() AND EXISTS(SELECT 1`+imageJoins+`
		WHERE i.tenant_id=$1 AND i.template_revision_id=$2 AND i.version=$3 AND i.status='enabled'
		 AND i.provider_identity=$4 AND i.build_ref=$5 AND i.marker_sha256=$6
		 AND p.id=$7 AND p.outcome='verified' AND p.expires_at>clock_timestamp())`,
		actor.TenantID, plan.TemplateRevisionID, plan.ImageVersion, plan.RuntimeIdentity, plan.BuildRef, plan.Marker, plan.ProbeID, plan.RevalidateAfter).Scan(&fresh)
	if err != nil {
		return Operation{}, err
	}
	if !fresh {
		return Operation{}, conflicts("PLAN_STALE", "The fixed plan's image evidence changed or expired during admission.")
	}
	return op, nil
}

func authorizeSandboxWrite(ctx context.Context, tx pgx.Tx, actor Actor, id string, test *testRuntimeCommand) error {
	b, err := readSandbox(ctx, tx, actor, id, false)
	if err != nil {
		return err
	}
	if b.ParentTestOperation != nil {
		if test == nil || *b.ParentTestOperation != test.claim.ID {
			return conflicts("TEST_RUN_MANAGED", "Use the owning TestRun to manage this sandbox.")
		}
		create, err := testChild(ctx, tx, test, "sandbox.create")
		if err == pgx.ErrNoRows || err == nil && valueOrEmpty(create.ResourceID) != id {
			return conflicts("TEST_ATTEMPT_CHANGED", "The sandbox belongs to a different test component or attempt.")
		}
		if err != nil {
			return err
		}
	}
	return authorizeProjectWrite(ctx, tx, actor, b.ProjectID)
}

func runtimeBusy(ctx context.Context, tx pgx.Tx, actor Actor, sandbox sandboxRecord) error {
	var state string
	if err := tx.QueryRow(ctx, `SELECT status FROM operations WHERE tenant_id=$1 AND id=$2`,
		actor.TenantID, sandbox.ActiveOperation).Scan(&state); err != nil {
		return err
	}
	if state == "pending" || state == "running" || state == "cancel_requested" {
		return conflicts("SANDBOX_BUSY", "A sandbox operation is already in progress.")
	}
	return nil
}

func (s *Service) SandboxAction(ctx context.Context, cmd Command, id, action string, version *int) (Operation, error) {
	return s.SandboxLifecycle(ctx, cmd, id, action, "", "", version)
}

func (s *Service) SandboxLifecycle(ctx context.Context, cmd Command, id, action, mode, snapshotID string, version *int) (Operation, error) {
	return s.sandboxLifecycle(ctx, cmd, id, action, mode, snapshotID, "", version)
}

func (s *Service) CreateSandboxSnapshot(ctx context.Context, cmd Command, id, kind, name string, version *int) (Operation, error) {
	if kind != "vm_full" {
		return Operation{}, Unsupported("This Native Host provides full memory snapshots.")
	}
	if name != "" && !validName(name, 256) {
		return Operation{}, Invalid("Invalid snapshot name.")
	}
	return s.sandboxLifecycle(ctx, cmd, id, "snapshot", "", "", name, version)
}

func (s *Service) sandboxLifecycle(ctx context.Context, cmd Command, id, action, mode, snapshotID, name string, version *int) (Operation, error) {
	switch action {
	case "connect", "reconcile", "kill", "destroy", "pause", "resume", "hibernate", "unhibernate", "snapshot", "restore", "image_probe":
	default:
		return Operation{}, Unsupported("The requested runtime action is unavailable.")
	}
	if mode != "" && (action != "resume" || mode != "auto" && mode != "resident" && mode != "snapshot") {
		return Operation{}, Invalid("Invalid sandbox resume mode.")
	}
	if action == "restore" && !ValidID(snapshotID) || action != "restore" && snapshotID != "" {
		return Operation{}, Invalid("An explicit snapshot ID is required for the restore action.")
	}
	kind := "sandbox." + action
	input := []any{id, version}
	if (mode != "" && mode != "auto") || snapshotID != "" {
		input = append(input, mode, snapshotID)
	}
	if name != "" {
		input = append(input, name)
	}
	return mutate(ctx, s, cmd, kind, input, func(tx pgx.Tx, actor Actor) error {
		if err := authorizeSandboxWrite(ctx, tx, actor, id, cmd.test); err != nil {
			return err
		}
		if runtimeTermination(kind) || action == "image_probe" || action == "restore" {
			return requireAdmin(tx, actor)
		}
		return nil
	}, func(tx pgx.Tx, actor Actor) (Operation, error) {
		b, err := readSandbox(ctx, tx, actor, id, true)
		if err != nil {
			return Operation{}, err
		}
		if version != nil && b.Version != *version {
			return Operation{}, StaleVersion()
		}
		if !b.IsOwner && action != "kill" && action != "destroy" && action != "reconcile" {
			return Operation{}, Forbidden()
		}
		if (!time.Now().Before(b.accessDeadline()) || b.idleDeletionDue(time.Now())) && action != "kill" && action != "destroy" && action != "reconcile" {
			return Operation{}, conflicts("EXPIRED", "The sandbox deadline or runtime budget elapsed.")
		}
		if action == "snapshot" || action == "hibernate" || action == "unhibernate" || action == "restore" || action == "pause" || mode == "snapshot" {
			if err := rejectSnapshotGuest(ctx, tx, actor.TenantID, id); err != nil {
				return Operation{}, err
			}
		}
		if b.Volume != nil && (action == "snapshot" || action == "hibernate" || action == "unhibernate" || action == "restore" || mode == "snapshot") {
			return Operation{}, Unsupported("Detach the volume after a controlled stop before snapshotting.")
		}
		if b.WorkspaceID != nil && (action == "resume" || action == "restore" || action == "unhibernate") {
			if err := taskWorkspaceWritable(ctx, tx, actor.TenantID, *b.WorkspaceID); err != nil {
				return Operation{}, err
			}
		}
		if err := runtimeBusy(ctx, tx, actor, b); err != nil {
			return Operation{}, err
		}
		if b.State == "HIBERNATING" || b.State == "RESUMING" {
			if action == "reconcile" {
				return retryInterruptedLifecycle(ctx, tx, actor, cmd, b)
			}
			return Operation{}, conflicts("LIFECYCLE_OUTCOME_UNKNOWN", "Reconcile the interrupted sandbox transition before starting another action.")
		}
		provider, err := s.providerFor(actor, b)
		if err != nil {
			return Operation{}, err
		}
		if b.HostUnverified && action != "reconcile" && !runtimeTermination(kind) {
			return Operation{}, nativePlacementUnavailable("NATIVE_HOST_UNKNOWN", "The owning Native Host or the sandbox has not been verified since reconnecting.")
		}
		if action == "image_probe" {
			if err := b.canExecute(); err != nil {
				return Operation{}, err
			}
			config := s.configuredRuntime(actor.TenantID, b.RuntimeInstanceID, b.TemplateRevisionID)
			if config == nil || config.BuildRef != b.BuildRef || config.BuildMarkerSHA256 != b.MarkerSHA256 ||
				(provider.Kind() == runtime.NativeKind && config.CatalogArtifact.Kind == "") {
				return Operation{}, Unsupported("The sandbox does not have a registered immutable runtime artifact.")
			}
		}
		opID := NewID("op")
		operationKind, payload := kind, runtimeOperation{SandboxID: b.ID}
		snapshotResume := action == "unhibernate" || action == "restore" ||
			action == "resume" && (mode == "snapshot" || mode != "resident" && b.State == "HIBERNATED")
		if provider.Kind() == runtime.E2BKind && (action == "pause" || action == "resume" || action == "hibernate" || action == "unhibernate") {
			if _, ok := provider.(runtime.E2BLifecycle); !ok {
				return Operation{}, Unsupported("E2B lifecycle is unavailable for this runtime instance.")
			}
			operationKind, err = e2bTransition(b, action, mode)
			if err != nil {
				return Operation{}, err
			}
		} else if action == "hibernate" || action == "snapshot" || snapshotResume {
			snapshotter, ok := provider.(runtime.NativeSnapshotLifecycle)
			if !ok || !snapshotter.AllowsFullSnapshot() || b.WorkspaceID != nil {
				return Operation{}, Unsupported("Full Native snapshots require an eligible same-host sandbox without an attached Workspace.")
			}
			if snapshotResume {
				if (b.State != "HIBERNATED" && b.State != "PAUSED") || b.NativeSnapshotID == nil || !time.Now().Before(b.accessDeadline()) {
					return Operation{}, conflicts("INVALID_STATE", "The sandbox has no restorable memory snapshot within its hard deadline.")
				}
				if snapshotID != "" && snapshotID != *b.NativeSnapshotID {
					return Operation{}, NotFound()
				}
				operationKind, payload.SnapshotID = nativeRestoreOperation, *b.NativeSnapshotID
				if action == "restore" || b.State == "PAUSED" {
					if err := requireAdmin(tx, actor); err != nil {
						return Operation{}, err
					}
					operationKind = nativeExplicitRestoreOperation
				}
				if b.State == "HIBERNATED" {
					if config := s.configuredRuntime(actor.TenantID, b.RuntimeInstanceID, b.TemplateRevisionID); config != nil {
						if err := admitNativePlacementWithDisk(ctx, tx, *config, b.CPUCount, b.MemoryMB, b.DiskSizeMB, true); err != nil {
							return Operation{}, err
						}
					}
				}
			} else {
				if err := b.canExecute(); err != nil {
					return Operation{}, err
				}
				operationKind, payload.SnapshotID = nativeHibernateOperation, nativeOperationKey("snapshot", opID)
				if action == "snapshot" {
					if _, ok := provider.(runtime.NativeCaptureLifecycle); !ok {
						return Operation{}, Unsupported("Resident snapshot capture is unavailable on this host.")
					}
					operationKind, payload.SnapshotName = nativeCaptureOperation, name
				}
			}
		} else if action == "pause" || action == "resume" {
			lifecycle, ok := provider.(runtime.ResidentLifecycle)
			if !ok || !lifecycle.AllowsResidentPause() {
				return Operation{}, Unsupported("Resident pause and resume are unavailable for this runtime instance.")
			}
			if (action == "pause" && b.State != "RUNNING") || (action == "resume" && b.State != "PAUSED") ||
				!time.Now().Before(b.accessDeadline()) {
				return Operation{}, conflicts("INVALID_STATE", "The sandbox cannot make the requested resident transition.")
			}
		}
		destroyKilled := (b.State == "KILLED" || b.State == "STOPPED") && action == "destroy"
		if b.State == "DELETED" || (b.State == "KILLED" && !destroyKilled) ||
			(b.Readiness.TerminationAcceptedAt != nil && action != "reconcile" && !destroyKilled) ||
			(action == "connect" && (!time.Now().Before(b.accessDeadline()) || b.State != "RUNNING")) {
			return Operation{}, conflicts("INVALID_STATE", "The sandbox cannot make the requested transition.")
		}
		op, err := enqueueRuntime(ctx, tx, actor, cmd, opID, b.ProjectID, b.ID, operationKind, payload)
		if err != nil {
			return Operation{}, err
		}
		_, err = tx.Exec(ctx, `UPDATE runtime_sandboxes SET active_operation_id=$3,version=version+1 WHERE tenant_id=$1 AND id=$2`,
			actor.TenantID, b.ID, op.ID)
		return op, err
	})
}

type GuestAction struct {
	Executable      string            `json:"executable"`
	Args            []string          `json:"args"`
	WorkingDir      string            `json:"working_dir"`
	TimeoutSeconds  int               `json:"timeout_seconds"`
	Environment     map[string]string `json:"environment,omitempty"`
	ExpectedVersion *int              `json:"expected_version,omitempty"`
}

type Execution struct {
	OutputMode     string         `json:"output_mode"`
	Page           *ExecutionPage `json:"page,omitempty"`
	Outcome        string         `json:"outcome"`
	ErrorCode      *string        `json:"error_code"`
	OperationState string         `json:"operation_state"`
	ID             string         `json:"execution_id"`
	OperationID    string         `json:"operation_id"`
	State          string         `json:"state"`
	ExitCode       *int           `json:"exit_code"`
	Stdout         string         `json:"stdout"`
	Stderr         string         `json:"stderr"`
	Truncated      bool           `json:"output_truncated"`
}

func (s *Service) QueueExecution(ctx context.Context, cmd Command, id string, input GuestAction) (Operation, error) {
	if !path.IsAbs(input.Executable) || path.Clean(input.Executable) != input.Executable || input.Executable == "/" ||
		!validGuestCwd(input.WorkingDir) || input.TimeoutSeconds < 1 || input.TimeoutSeconds > 86400 || len(input.Args) > 512 {
		return Operation{}, Invalid("A Guest executable, work directory and a bounded timeout are required.")
	}
	for _, argument := range append(append([]string(nil), input.Args...), input.Executable, input.WorkingDir) {
		if strings.ContainsRune(argument, 0) {
			return Operation{}, Invalid("Guest arguments and paths cannot contain NUL.")
		}
	}
	for name, value := range input.Environment {
		if name == "" || strings.ContainsAny(name, "=\x00") || strings.ContainsRune(value, 0) {
			return Operation{}, Invalid("Invalid Guest environment.")
		}
	}
	return mutate(ctx, s, cmd, "sandbox.exec", []any{id, input}, func(tx pgx.Tx, actor Actor) error {
		return authorizeSandboxWrite(ctx, tx, actor, id, cmd.test)
	}, func(tx pgx.Tx, actor Actor) (Operation, error) {
		b, err := readOwnSandbox(ctx, tx, actor, id, true)
		if err != nil {
			return Operation{}, err
		}
		if b.ProviderKind == runtime.NativeKind {
			for name := range input.Environment {
				if name == "HOME" || name == "PATH" || name == "TMPDIR" || strings.HasPrefix(name, "RUNISLE_") || strings.HasPrefix(name, "LD_") {
					return Operation{}, Invalid("Native Guest system variables are reserved.")
				}
			}
		}
		if input.ExpectedVersion != nil && b.Version != *input.ExpectedVersion {
			return Operation{}, StaleVersion()
		}
		if err := runtimeBusy(ctx, tx, actor, b); err != nil {
			return Operation{}, err
		}
		if err := b.canExecute(); err != nil {
			return Operation{}, err
		}
		if b.WorkspaceID != nil {
			if err := taskWorkspaceWritable(ctx, tx, actor.TenantID, *b.WorkspaceID); err != nil {
				return Operation{}, err
			}
			if err := b.verifyWorkspaceFence(ctx, tx, actor, false); err != nil {
				return Operation{}, err
			}
		}
		if b.PlanID != nil {
			plan, err := readEnvironmentPlan(ctx, tx, actor, *b.PlanID)
			if err != nil {
				return Operation{}, err
			}
			if err := s.validateSandboxPlan(ctx, tx, actor, b, plan, false, false); err != nil {
				return Operation{}, err
			}
			input, err = activateEnvironmentTool(input, plan)
			if err != nil {
				return Operation{}, err
			}
		}
		if _, err := s.providerFor(actor, b); err != nil {
			return Operation{}, err
		}
		if b.ProviderKind == runtime.NativeKind {
			effective := input
			if err := applyPersonalEnvironment(ctx, tx, actor, b, &effective); err != nil {
				return Operation{}, err
			}
			if err := checkNativeCommand(effective); err != nil {
				return Operation{}, err
			}
		}
		resource, opID := NewID("exec"), NewID("op")
		op, err := enqueueRuntime(ctx, tx, actor, cmd, opID, b.ProjectID, resource, "sandbox.exec",
			runtimeOperation{SandboxID: b.ID, ExecutionID: resource, Command: &input})
		if err != nil {
			return Operation{}, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_executions(tenant_id,id,sandbox_id,operation_id,incarnation_id)
			VALUES ($1,$2,$3,$4,$5)`, actor.TenantID, resource, b.ID, op.ID, b.Readiness.IncarnationID); err != nil {
			return Operation{}, err
		}
		if err = s.reserveExecutionOutput(ctx, tx, actor, b, resource); err != nil {
			return Operation{}, err
		}
		_, err = tx.Exec(ctx, `UPDATE runtime_sandboxes SET active_operation_id=$3,version=version+1,last_activity_at=clock_timestamp()
			WHERE tenant_id=$1 AND id=$2`, actor.TenantID, b.ID, op.ID)
		return op, err
	})
}

func validGuestCwd(value string) bool {
	return value == "/workspace" || (strings.HasPrefix(value, "/workspace/") && path.Clean(value) == value)
}

func (b sandboxRecord) canExecute() error {
	if b.idleDeletionDue(time.Now()) && !b.Budget.ActiveExecution {
		return conflicts("EXPIRED", "Idle deletion is due.")
	}
	if !time.Now().Before(b.activityDeadline()) {
		return conflicts("EXPIRED", "The sandbox does not have a remaining runtime budget.")
	}
	if b.HostUnverified {
		return nativePlacementUnavailable("NATIVE_HOST_UNKNOWN", "The owning Native Host or the sandbox has not been verified since reconnecting.")
	}
	if b.State != "RUNNING" || b.Readiness.DesiredState != "RUNNING" || !b.Sandbox.GuestAgentReady || !b.Readiness.BuildVerified {
		return conflicts("GUEST_NOT_READY", "The runtime and pinned Guest build have not been verified.")
	}
	if b.WorkspaceID != nil && !b.Readiness.WorkspaceReady {
		return conflicts("WORKSPACE_NOT_READY", "The workspace has no verified Guest materialization.")
	}
	if b.PlanID != nil && !b.Readiness.ToolsReady {
		return conflicts("ENVIRONMENT_NOT_READY", "The fixed environment's tools have not been verified in this sandbox.")
	}
	return nil
}

func (s *Service) GetExecution(ctx context.Context, actor Actor, id string) (Execution, error) {
	return s.getExecution(ctx, actor, "", id)
}

func (s *Service) GetSandboxExecution(ctx context.Context, actor Actor, sandbox, id string) (Execution, error) {
	if !ValidID(sandbox) {
		return Execution{}, Invalid("Invalid sandbox ID.")
	}
	return s.getExecution(ctx, actor, sandbox, id)
}

const executionFields = `e.id,e.operation_id,
 CASE WHEN o.status='cancelled' AND e.state IN ('pending','running') THEN 'cancelled'
 WHEN o.status='failed' AND e.state IN ('pending','running') THEN 'failed' ELSE e.state END,
 e.exit_code,o.status,CASE WHEN o.status='failed' THEN o.error_code END,` + outputMode + `,e.output_truncated`

func (s *Service) getExecution(ctx context.Context, actor Actor, sandbox, id string) (Execution, error) {
	if !ValidID(id) {
		return Execution{}, Invalid("Invalid execution ID.")
	}
	var e Execution
	err := s.pool.QueryRow(ctx, `SELECT `+executionFields+`,
 CASE WHEN (`+outputMode+`)='expired' THEN '' ELSE e.stdout END,
 CASE WHEN (`+outputMode+`)='expired' THEN '' ELSE e.stderr END`+visibleExecution,
		actor.TenantID, actor.UserID, actor.Role, id, sandbox).Scan(&e.ID, &e.OperationID, &e.State, &e.ExitCode, &e.OperationState, &e.ErrorCode, &e.OutputMode, &e.Truncated, &e.Stdout, &e.Stderr)
	e.Outcome = executionOutcome(e)
	return e, visibleError(err)
}

func (s *Service) providerFor(actor Actor, sandbox sandboxRecord) (runtime.Provider, error) {
	config := s.configuredRuntime(actor.TenantID, sandbox.RuntimeInstanceID, "")
	if config == nil || sandbox.RuntimeInstanceID == "" ||
		config.Provider.Kind() != sandbox.ProviderKind || config.Provider.Fingerprint() != sandbox.ProviderIdentity {
		return nil, &Error{Code: "RUNTIME_INSTANCE_UNAVAILABLE", Message: "The owning runtime instance is unavailable.", Status: http.StatusServiceUnavailable}
	}
	return config.Provider, nil
}
