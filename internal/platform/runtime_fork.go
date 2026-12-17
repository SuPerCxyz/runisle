package platform

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

// The operation is a normal creation for reconciliation and cancellation.
// Its private payload fixes the parent generation and a single sealed disk.
type sandboxForkSource struct {
	SandboxID    string
	ProjectID    string
	Version      int
	Incarnation  string
	HostID       string
	HostIdentity string
	TemplateID   string
	BuildRef     string
	Marker       string
	Source       runtime.DiskForkSource
}

func supportsDiskFork(p runtime.Provider) bool {
	f, ok := p.(runtime.DiskForkProvider)
	return p.Kind() == runtime.NativeKind && ok && f.AllowsDiskFork()
}

func sameForkBuild(config RuntimeBinding, src sandboxForkSource) bool {
	return supportsDiskFork(config.Provider) && config.Provider.Fingerprint() == src.HostIdentity && config.BuildRef == src.BuildRef &&
		config.BuildMarkerSHA256 == src.Marker && config.TemplateRevisionID == src.TemplateID && config.InstanceID == src.HostID
}

func (s *Service) HasDiskFork(actor Actor) bool {
	return slices.ContainsFunc(s.tenantRuntimes(actor.TenantID), func(config RuntimeBinding) bool {
		return supportsDiskFork(config.Provider)
	})
}

func eligibleDiskFork(provider runtime.Provider, b sandboxRecord) bool {
	return supportsDiskFork(provider) && b.ProviderKind == runtime.NativeKind && b.WorkspaceID == nil && b.Volume == nil &&
		b.ParentTestOperation == nil && !b.SessionBound && !b.HostUnverified && !b.TerminationDispatched &&
		(b.State == "HIBERNATED" || b.State == "PAUSED") && b.State == b.Readiness.DesiredState &&
		b.NativeSnapshotID != nil && b.ref().ID != "" && b.ref().ID == b.CreationKey
}

func (s *Service) ForkSandbox(ctx context.Context, cmd Command, id, snapshotID, name string, version *int) (Operation, error) {
	if !ValidID(id) || snapshotID != "" && !ValidID(snapshotID) || name != "" && !validName(name, 256) {
		return Operation{}, Invalid("A sandbox, an optional snapshot and a valid child name are required.")
	}
	input := []any{cmd.Actor.KeyID, id, snapshotID, name, version}
	return mutate(ctx, s, cmd, "sandbox.fork", input, func(tx pgx.Tx, actor Actor) error {
		return authorizeSandboxWrite(ctx, tx, actor, id, nil)
	}, func(tx pgx.Tx, actor Actor) (Operation, error) {
		parent, err := readOwnSandbox(ctx, tx, actor, id, true)
		if err != nil {
			return Operation{}, err
		}
		if err := rejectConfiguredGuest(ctx, tx, actor.TenantID, id); err != nil {
			return Operation{}, err
		}

		if version != nil && parent.Version != *version {
			return Operation{}, StaleVersion()
		}
		source, end, err := s.resolveForkSource(ctx, tx, actor, parent, snapshotID)
		if err != nil {
			return Operation{}, err
		}
		if name == "" {
			name = "Sandbox clone"
		}
		create := CreateSandbox{ProjectID: parent.ProjectID, TemplateID: parent.TemplateRevisionID,
			Name: name, CPUCount: parent.CPUCount, MemoryMB: parent.MemoryMB, DiskSizeMB: requestedGuestDiskMB(parent.DiskSizeMB), HardExpiresAt: &end}
		op, err := s.createSandboxFrom(ctx, tx, actor, cmd, create, "", &source)
		if err != nil {
			return Operation{}, err
		}
		return op, record(ctx, tx, cmd, &parent.ProjectID, &op.ID, "sandbox.fork.cold_disk", parent.ID, "pending")
	})
}

func (s *Service) resolveForkSource(ctx context.Context, tx pgx.Tx, actor Actor, b sandboxRecord, snapshotID string) (sandboxForkSource, time.Time, error) {
	var empty sandboxForkSource
	var zero time.Time
	provider, err := s.providerFor(actor, b)
	if err != nil {
		return empty, zero, err
	}
	if !supportsDiskFork(provider) {
		return empty, zero, Unsupported("A verified cold disk clone is unavailable on the owning runtime.")
	}
	if b.SessionBound || b.Volume != nil || b.WorkspaceID != nil || b.ParentTestOperation != nil {
		return empty, zero, Unsupported("Use an independent workspace checkpoint for an attached sandbox.")
	}
	if err := runtimeBusy(ctx, tx, actor, b); err != nil {
		return empty, zero, err
	}
	if !eligibleDiskFork(provider, b) {
		return empty, zero, conflicts("INVALID_STATE", "Capture a full snapshot or hibernate the standalone sandbox before cloning.")
	}
	if snapshotID != "" && snapshotID != *b.NativeSnapshotID {
		return empty, zero, NotFound()
	}
	snapshotID = *b.NativeSnapshotID
	if _, _, err := s.checkPowerStart(ctx, tx, actor, b); err != nil {
		return empty, zero, err
	}
	var m runtime.NativeSnapshot
	err = tx.QueryRow(ctx, `SELECT manifest FROM runtime_native_snapshots
		WHERE tenant_id=$1 AND sandbox_id=$2 AND id=$3 AND source_incarnation_id=$4
		AND restored_incarnation_id IS NULL AND NOT resumed_in_source FOR SHARE`,
		actor.TenantID, b.ID, snapshotID, b.Readiness.IncarnationID).Scan(&m)
	if err != nil {
		return empty, zero, visibleError(err)
	}
	if m.ID != snapshotID || m.Source != b.ref() || m.Host != b.ProviderIdentity || m.BuildRef != b.BuildRef ||
		m.Release != runtime.NativeFirecrackerVersion || m.CPUCount != b.CPUCount || m.MemoryMB != b.MemoryMB ||
		m.WorkDisk.Size < 1 || !digestPattern.MatchString(m.WorkDisk.SHA256) || b.State == "PAUSED" && !m.SourceRetained {
		return empty, zero, conflicts("SNAPSHOT_INCOMPATIBLE", "The persisted snapshot no longer matches the source.")
	}
	deadline := minDeadline(m.Deadline, minDeadline(b.resumeDeadline(), b.absoluteDeadline()))
	if time.Until(deadline) < time.Second {
		return empty, zero, conflicts("EXPIRED", "The source snapshot has expired.")
	}
	return sandboxForkSource{SandboxID: b.ID, ProjectID: b.ProjectID, Version: b.Version, Incarnation: b.Readiness.IncarnationID,
		HostID: b.RuntimeInstanceID, HostIdentity: b.ProviderIdentity, TemplateID: b.TemplateRevisionID, BuildRef: b.BuildRef, Marker: b.MarkerSHA256,
		Source: runtime.DiskForkSource{Ref: m.Source, SnapshotID: m.ID, WorkDisk: m.WorkDisk, Retained: m.SourceRetained}}, deadline, nil
}

func (s *Service) checkForkDispatch(ctx context.Context, tx pgx.Tx, actor Actor, child sandboxRecord, source sandboxForkSource) error {
	if source.SandboxID == child.ID || source.ProjectID != child.ProjectID || source.HostID != child.RuntimeInstanceID ||
		source.TemplateID != child.TemplateRevisionID || source.HostIdentity != child.ProviderIdentity || source.Marker != child.MarkerSHA256 ||
		source.BuildRef != child.BuildRef || source.Source.Ref.ID == child.CreationKey || child.SessionBound ||
		child.Volume != nil || child.WorkspaceID != nil || child.ParentTestOperation != nil || child.PlanID != nil {
		return conflicts("STALE_OPERATION", "The clone is no longer bound to its source.")
	}
	parent, err := readOwnSandbox(ctx, tx, actor, source.SandboxID, true)
	if err != nil {
		return err
	}
	if parent.Version != source.Version || parent.Readiness.IncarnationID != source.Incarnation {
		return StaleVersion()
	}
	current, deadline, err := s.resolveForkSource(ctx, tx, actor, parent, source.Source.SnapshotID)
	if err != nil {
		return err
	}
	if current != source || child.HardExpiresAt.After(deadline) || child.CPUCount != parent.CPUCount || child.MemoryMB != parent.MemoryMB ||
		requestedGuestDiskMB(child.DiskSizeMB) != requestedGuestDiskMB(parent.DiskSizeMB) {
		return conflicts("SNAPSHOT_INCOMPATIBLE", "The selected execution identity, disk or resource policy changed.")
	}
	return nil
}

func dispatchCreate(ctx context.Context, provider runtime.Provider, work runtimeWork, request runtime.CreateRequest) (runtime.Instance, error) {
	source := work.Payload.Fork
	if source == nil {
		return provider.Create(ctx, request)
	}
	forker, ok := provider.(runtime.DiskForkProvider)
	if !ok || !supportsDiskFork(provider) || provider.Fingerprint() != source.HostIdentity {
		return runtime.Instance{}, &runtime.Error{Code: "UNSUPPORTED_CAPABILITY", Message: "The owning runtime cannot clone this disk.", Status: 422, NotDispatched: true}
	}
	return forker.ForkDisk(ctx, source.Source, request)
}
