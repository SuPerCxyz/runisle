package platform

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

const nativeHostFresh = `h.connected AND h.last_heartbeat>statement_timestamp()-interval '20 seconds'`
const nativeHostOwnsSandbox = `(h.tenant_id,h.runtime_instance_id,h.provider_identity)=
	(b.tenant_id,b.runtime_instance_id,b.provider_identity)`

type NativeHost struct {
	ID                string                   `json:"host_id"`
	Template          string                   `json:"template_revision_id"`
	Build             string                   `json:"build_ref"`
	Scheduling        string                   `json:"scheduling"`
	Health            string                   `json:"health"`
	Version           int                      `json:"version"`
	Status            runtime.NativeHostStatus `json:"capacity"`
	CheckedAt         time.Time                `json:"checked_at"`
	Heartbeat         *time.Time               `json:"last_heartbeat_at"`
	Registered        time.Time                `json:"registered_at"`
	Reserved          int                      `json:"reserved_guests"`
	ReservedMemoryMiB uint64                   `json:"reserved_memory_mib"`
	Reason            string                   `json:"health_reason,omitempty"`
	pending           uint64
	pendingMemoryMiB  uint64
	pendingDiskBytes  uint64
	owner             string
	reconnected       *time.Time
}

const nativeHostColumns = `h.runtime_instance_id,h.template_revision_id,h.build_ref,h.scheduling,h.version,h.status,
	h.checked_at,h.last_heartbeat,h.registered_at,h.provider_identity,h.reconnected_at,h.connected,h.health_reason,
	coalesce(` + nativeHostFresh + `,false)`
const nativeHostOccupied = `b.provider_kind='native_firecracker' AND b.state NOT IN ('DELETED','STOPPED','KILLED','HIBERNATED')
	AND (b.state<>'FAILED' OR b.create_dispatched)`
const nativeHostUnverified = `(` + nativeHostOccupied + ` AND b.create_dispatched AND EXISTS(
	SELECT 1 FROM native_hosts h WHERE ` + nativeHostOwnsSandbox + ` AND
	(NOT (` + nativeHostFresh + `) OR h.reconnected_at>=coalesce(b.last_observed_at,'-infinity'))))`
const sandboxVisibleState = `CASE WHEN ` + nativeHostUnverified + ` THEN 'UNKNOWN' ELSE b.state END`

func scanNativeHost(row pgx.Row) (NativeHost, error) {
	var host NativeHost
	var connected, alive bool
	err := row.Scan(&host.ID, &host.Template, &host.Build, &host.Scheduling, &host.Version, &host.Status,
		&host.CheckedAt, &host.Heartbeat, &host.Registered, &host.owner, &host.reconnected, &connected, &host.Reason, &alive)
	host.Health = "unknown"
	switch {
	case alive:
		host.Health = "online"
	case connected:
		host.Reason = "HEARTBEAT_STALE"
	}
	return host, visibleError(err)
}

func (h *NativeHost) loadReservations(ctx context.Context, query queryRow, tenant string) error {
	// A heartbeat can predate the last create. Count unobserved copies until the
	// next measurement includes their disk and memory use.
	return query.QueryRow(ctx, `SELECT count(*),coalesce(sum(mib),0),
		count(CASE WHEN pending THEN 1 END),coalesce(sum(CASE WHEN pending THEN mib ELSE 0 END),0),coalesce(sum(CASE WHEN pending THEN disk ELSE 0 END),0)
		FROM (SELECT coalesce(nullif(b.memory_mb,0),$5)+$6 AS mib,
            $7::bigint + (b.disk_size_mb::bigint - 512) * 1048576 + coalesce((SELECT (v.receipt->>'SizeBytes')::bigint + coalesce((v.receipt->>'KernelSizeBytes')::bigint,0)
                FROM vm_image_revisions v WHERE v.tenant_id=b.tenant_id AND v.id=b.template_revision_id),0) AS disk,
			b.state NOT IN ('RUNNING','PAUSED') OR b.last_observed_at IS NULL OR b.last_observed_at>=$4 AS pending
			FROM runtime_sandboxes b WHERE b.tenant_id=$1
			AND b.runtime_instance_id=$2 AND b.provider_identity=$3 AND `+nativeHostOccupied+`) AS occupied`,
		tenant, h.ID, h.owner, h.CheckedAt, runtime.NativeDefaultMemoryMiB, runtime.NativeVMMOverheadMiB, h.Status.GuestDiskBytes).
		Scan(&h.Reserved, &h.ReservedMemoryMiB, &h.pending, &h.pendingMemoryMiB, &h.pendingDiskBytes)
}

func requestedGuestDiskMB(diskMB int) int {
	if diskMB <= 0 {
		return runtime.NativeDefaultDiskMiB
	}
	return diskMB
}

func normalizeGuestDiskMB(diskMB int) int {
	if diskMB < runtime.NativeMinDiskMiB {
		return runtime.NativeDefaultDiskMiB
	}
	return diskMB
}

// GuestDiskBytes includes the default 512 MiB template scratch disk. Charge
// only the additional logical work-disk bytes above that baseline.
func nativeGuestDiskBytes(base uint64, diskMB int) uint64 {
	diskMB = normalizeGuestDiskMB(diskMB)
	return base + uint64(diskMB-runtime.NativeDefaultDiskMiB)<<20
}

func resourceDiskMB(resources map[string]int) int {
	return requestedGuestDiskMB(resources["disk_size_mb"])
}

func (h NativeHost) hasCapacity(memory int) bool {
	return h.hasGuestCapacity(1, memory)
}

func (h NativeHost) hasGuestCapacity(guests, memory int, diskMBs ...int) bool {
	diskMB := runtime.NativeDefaultDiskMiB
	if len(diskMBs) > 0 {
		diskMB = normalizeGuestDiskMB(diskMBs[0])
	}
	requestDiskBytes := uint64(guests) * nativeGuestDiskBytes(h.Status.GuestDiskBytes, diskMB)
	return h.hasGuestCapacityBytes(guests, memory, requestDiskBytes)
}

func (h NativeHost) hasGuestCapacityBytes(guests, memory int, requestDiskBytes uint64) bool {
	c := h.Status
	needed := uint64(memory + guests*runtime.NativeVMMOverheadMiB)
	// A legacy reservation supplies only a count. Do not lose that lower bound
	// when the exact per-image disk total is unavailable.
	if c.GuestDiskBytes == 0 || c.DiskAvailable/c.GuestDiskBytes < h.pending {
		return false
	}
	pendingBytes := max(h.pendingDiskBytes, h.pending*c.GuestDiskBytes)
	return guests > 0 && max(h.Reserved, c.ActiveGuests)+guests <= c.Slots &&
		h.ReservedMemoryMiB+needed <= c.MemoryMiB && h.pendingMemoryMiB+needed <= c.AvailableMemoryMiB &&
		c.DiskAvailable >= pendingBytes && c.DiskAvailable-pendingBytes >= requestDiskBytes
}

func readNativeHost(ctx context.Context, query queryRow, tenant, id string, lock bool) (NativeHost, error) {
	statement := `SELECT ` + nativeHostColumns + ` FROM native_hosts h WHERE h.tenant_id=$1 AND h.runtime_instance_id=$2`
	if lock {
		statement += ` FOR NO KEY UPDATE OF h`
	}
	return scanNativeHost(query.QueryRow(ctx, statement, tenant, id))
}

// Heartbeats expose kernel + base root + scratch as one number. Do not
// guess the root size from a digest. Leave that conservative baseline intact
// for each pending guest and charge each factory root only to its own copy.
// A single shared Host reserve must remain strictly free after staging.
const vmHostDiskFloor = 512 << 20

func (h *NativeHost) budgetFactoryGuest(size int64) {
	if size <= 0 {
		return
	}
	extra := uint64(size) + vmHostDiskFloor + 1
	h.Status.DiskAvailable -= min(h.Status.DiskAvailable, extra)
}

// Placement and scheduling changes use the same database row lock. The caller
// records the reservation by inserting or transitioning its Sandbox in this transaction.
func admitNativePlacement(ctx context.Context, tx pgx.Tx, config RuntimeBinding, cpus, memory int, reserve bool) error {
	return admitNativePlacementWithDisk(ctx, tx, config, cpus, memory, runtime.NativeDefaultDiskMiB, reserve)
}

func admitNativePlacementWithDisk(ctx context.Context, tx pgx.Tx, config RuntimeBinding, cpus, memory, diskMB int, reserve bool) error {
	if _, managed := config.Provider.(runtime.NativeHostObserver); !managed || config.Provider.Kind() != runtime.NativeKind {
		return nil
	}
	diskMB = requestedGuestDiskMB(diskMB)
	host, err := readNativeHost(ctx, tx, config.TenantID, config.InstanceID, true)
	if sessionNotFound(err) {
		return nativePlacementUnavailable("NATIVE_HOST_UNKNOWN", "The selected Native Host has no current registration.")
	}
	if err != nil {
		return err
	}
	host.budgetFactoryGuest(config.vmBytes)
	if err := host.checkAvailability(config, reserve); err != nil {
		return err
	}
	if cpus == 0 {
		cpus = runtime.NativeDefaultCPU
	}
	if memory == 0 {
		memory = runtime.NativeDefaultMemoryMiB
	}
	if cpus > min(host.Status.CPUCount, host.Status.MaxGuestCPU) || memory < runtime.NativeMinMemoryMiB || memory > host.Status.MaxGuestMemoryMiB ||
		diskMB < runtime.NativeMinDiskMiB || diskMB > host.Status.MaxGuestDiskMiB {
		return conflicts("NATIVE_HOST_INCOMPATIBLE", "The selected Native Host does not support the requested compute or disk resources.")
	}
	requestDiskBytes := nativeGuestDiskBytes(host.Status.GuestDiskBytes, diskMB)
	if !reserve {
		if host.Status.GuestDiskBytes == 0 || host.Status.DiskAvailable < requestDiskBytes {
			return nativePlacementUnavailable("NATIVE_CAPACITY_UNAVAILABLE", "The selected Native Host has insufficient available disk capacity.")
		}
		return nil
	}
	if err := host.loadReservations(ctx, tx, config.TenantID); err != nil {
		return err
	}
	if !host.hasGuestCapacity(1, memory, diskMB) {
		return nativePlacementUnavailable("NATIVE_CAPACITY_UNAVAILABLE", "The selected Native Host has insufficient verified capacity.")
	}
	return nil
}

func (h NativeHost) checkAvailability(config RuntimeBinding, reserve bool) error {
	if config.hostTemplate != "" {
		config.TemplateRevisionID, config.BuildRef = config.hostTemplate, config.hostBuild
	}
	if h.owner != config.Provider.Fingerprint() || h.Template != config.TemplateRevisionID || h.Build != config.BuildRef {
		return conflicts("RUNTIME_OWNER_MISMATCH", "The selected Native Host no longer matches the configured owner and build.")
	}
	if h.Health != "online" {
		return nativePlacementUnavailable("NATIVE_HOST_UNKNOWN", "The selected Native Host has no current verified heartbeat.")
	}
	if h.Scheduling == "maintenance" || reserve && h.Scheduling == "draining" {
		return conflicts("NATIVE_HOST_UNSCHEDULABLE", "The selected Native Host is draining or in maintenance.")
	}
	return nil
}

func nativePlacementUnavailable(code, message string) *Error {
	return &Error{Code: code, Message: message, Status: http.StatusServiceUnavailable, Retryable: true}
}

func (s *Service) registerNativeHost(ctx context.Context, binding RuntimeBinding) error {
	if _, managed := binding.Provider.(runtime.NativeHostObserver); !managed || binding.Provider.Kind() != runtime.NativeKind {
		return nil
	}
	var registered bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tenants WHERE id=$1)`, binding.TenantID).Scan(&registered); err != nil || !registered {
		return err
	}
	_, err := saveNativeHostObservation(ctx, s.pool, binding)
	return err
}

// KnownNativeHostDescription is only used by the trusted deployment
// configuration to reopen a registered, temporarily unreachable socket.
func (s *Service) KnownNativeHostDescription(ctx context.Context, tenant, instance, template string) (runtime.NativeDescription, error) {
	var description runtime.NativeDescription
	err := s.pool.QueryRow(ctx, `SELECT description FROM native_hosts WHERE tenant_id=$1 AND runtime_instance_id=$2
		AND template_revision_id=$3 AND description IS NOT NULL`, tenant, instance, template).Scan(&description)
	return description, visibleError(err)
}

func (s *Service) allocateRuntime(ctx context.Context, tx pgx.Tx, actor Actor, template string, cpus, memory, diskMB int) (*RuntimeBinding, error) {
	if err := s.ensureVMBinding(ctx, tx, actor.TenantID, template); err != nil {
		return nil, err
	}
	current := s.configuredRuntime(actor.TenantID, "", template)
	if current == nil {
		if template == "" {
			return nil, Unsupported("A runtime is not configured for this tenant.")
		}
		return nil, conflicts("NEEDS_SELECTION", "The template does not have a configured immutable build.")
	}
	candidates := []RuntimeBinding{*current}
	if template == "" && current.Provider.Kind() == runtime.NativeKind {
		// Unpinned requests can use another registered copy of the same verified build.
		for _, binding := range s.tenantRuntimes(actor.TenantID) {
			if binding.InstanceID != current.InstanceID && binding.Provider.Kind() == runtime.NativeKind &&
				binding.BuildRef == current.BuildRef && binding.BuildMarkerSHA256 == current.BuildMarkerSHA256 &&
				binding.CatalogArtifact == current.CatalogArtifact && binding.NativePlaywrightPolicy == current.NativePlaywrightPolicy {
				candidates = append(candidates, binding)
			}
		}
		slices.SortFunc(candidates, func(a, b RuntimeBinding) int { return cmp.Compare(a.InstanceID, b.InstanceID) })
	}
	var rejected error
	for _, binding := range candidates {
		image, err := readEnvironmentImage(ctx, tx, actor, "", binding.TemplateRevisionID)
		if err != nil && !sessionNotFound(err) {
			return nil, err
		}
		if err == nil && image.Status != "enabled" {
			rejected = conflicts("IMAGE_DISABLED", "The runtime image is disabled for new sandboxes.")
			continue
		}
		if binding.managedImage && (err != nil || !runtimeImageMatches(&binding, image) || image.RevisionData.VerificationState != "verified") {
			rejected = conflicts("IMAGE_UNVERIFIED", "This template needs a fresh verification before new placement.")
			continue
		}
		err = admitNativePlacementWithDisk(ctx, tx, binding, cpus, memory, diskMB, true)
		if err == nil {
			return &binding, nil
		}
		var reason *Error
		if !errors.As(err, &reason) || reason.Code == "RUNTIME_OWNER_MISMATCH" {
			return nil, err
		}
		rejected = err
	}
	return nil, rejected
}

func saveNativeHostObservation(ctx context.Context, query queryRow, config RuntimeBinding) (NativeHost, error) {
	if config.hostTemplate != "" {
		config.TemplateRevisionID, config.BuildRef = config.hostTemplate, config.hostBuild
	}
	observer, ok := config.Provider.(runtime.NativeHostObserver)
	if !ok || config.Provider.Kind() != runtime.NativeKind {
		return NativeHost{}, NotFound()
	}
	var start time.Time
	if err := query.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&start); err != nil {
		return NativeHost{}, err
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	status, err := observer.ObserveNativeHost(probe)
	cancel()
	var description *runtime.NativeDescription
	if source, ok := config.Provider.(runtime.NativeHostDescriber); ok {
		verified := source.NativeHostDescription()
		description = &verified
	}
	online := err == nil && status.KVM && status.Architecture == "amd64" && status.Agent != "" &&
		status.Firecracker == runtime.NativeFirecrackerVersion && status.Slots > 0 && status.Slots <= runtime.NativeMaxGuests &&
		status.CPUCount > 0 && status.MemoryMiB > 0 && status.GuestDiskBytes > 0 &&
		status.ActiveGuests >= 0 && status.ActiveGuests <= status.Slots &&
		status.MaxGuestCPU > 0 && status.MaxGuestCPU <= runtime.NativeMaxCPUCount &&
		status.MaxGuestMemoryMiB >= runtime.NativeMinMemoryMiB && status.MaxGuestMemoryMiB <= runtime.NativeMaxMemoryMiB &&
		status.MaxGuestDiskMiB >= runtime.NativeMinDiskMiB && status.MaxGuestDiskMiB <= runtime.NativeMaxDiskMiB
	reason := ""
	var problem *runtime.Error
	switch {
	case errors.As(err, &problem) && problem.Code == "RUNTIME_OWNER_MISMATCH":
		reason = "RUNTIME_OWNER_MISMATCH"
	case err != nil:
		reason = "HOST_PROBE_UNAVAILABLE"
	case !online:
		reason = "HOST_CAPABILITY_UNVERIFIED"
	}
	host, err := scanNativeHost(query.QueryRow(ctx, `INSERT INTO native_hosts AS h(tenant_id,runtime_instance_id,provider_identity,
		template_revision_id,build_ref,status,connected,checked_at,last_heartbeat,reconnected_at,description,health_reason)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,CASE WHEN $7 THEN clock_timestamp() ELSE NULL END,
			CASE WHEN $7 THEN clock_timestamp() ELSE NULL END,$9,$10)
		ON CONFLICT (tenant_id,runtime_instance_id) DO UPDATE SET
			status=CASE WHEN EXCLUDED.connected THEN EXCLUDED.status ELSE h.status END,
			description=CASE WHEN EXCLUDED.connected THEN coalesce(EXCLUDED.description,h.description) ELSE h.description END,
			connected=EXCLUDED.connected,checked_at=EXCLUDED.checked_at,health_reason=EXCLUDED.health_reason,
			last_heartbeat=coalesce(EXCLUDED.last_heartbeat,h.last_heartbeat),
			reconnected_at=CASE WHEN EXCLUDED.connected AND (NOT h.connected OR
				h.last_heartbeat<=EXCLUDED.checked_at-interval '20 seconds') THEN clock_timestamp() ELSE h.reconnected_at END
		WHERE h.provider_identity=EXCLUDED.provider_identity AND h.build_ref=EXCLUDED.build_ref
			AND h.template_revision_id=EXCLUDED.template_revision_id AND h.checked_at<=EXCLUDED.checked_at
		RETURNING `+nativeHostColumns, config.TenantID, config.InstanceID, config.Provider.Fingerprint(),
		config.TemplateRevisionID, config.BuildRef, status, online, start, description, reason))
	if sessionNotFound(err) {
		host, err = readNativeHost(ctx, query, config.TenantID, config.InstanceID, false)
		if err == nil && (host.owner != config.Provider.Fingerprint() || host.Build != config.BuildRef || host.Template != config.TemplateRevisionID) {
			return NativeHost{}, conflicts("RUNTIME_OWNER_MISMATCH", "The stored Native Host has a different owner or build.")
		}
	}
	return host, err
}

func (s *Service) ListNativeHosts(ctx context.Context, actor Actor, cursor string, limit int) (environmentPage[NativeHost], error) {
	if actor.Role != "admin" {
		return environmentPage[NativeHost]{}, Forbidden()
	}
	if limit < 1 || limit > 200 || cursor != "" && !ValidID(cursor) {
		return environmentPage[NativeHost]{}, Invalid("Invalid Native Host pagination.")
	}
	rows, err := s.pool.Query(ctx, `SELECT `+nativeHostColumns+` FROM native_hosts h WHERE h.tenant_id=$1 AND h.runtime_instance_id>$2
		ORDER BY h.runtime_instance_id LIMIT $3`, actor.TenantID, cursor, limit+1)
	if err != nil {
		return environmentPage[NativeHost]{}, err
	}
	defer rows.Close()
	hosts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (NativeHost, error) { return scanNativeHost(row) })
	if err != nil {
		return environmentPage[NativeHost]{}, err
	}
	page := environmentPageOf(hosts, limit, func(host NativeHost) string { return host.ID })
	for i := range page.Items {
		if err := page.Items[i].loadReservations(ctx, s.pool, actor.TenantID); err != nil {
			return environmentPage[NativeHost]{}, err
		}
	}
	return page, nil
}

func (s *Service) GetNativeHost(ctx context.Context, actor Actor, id string) (NativeHost, error) {
	if actor.Role != "admin" {
		return NativeHost{}, Forbidden()
	}
	if !ValidID(id) {
		return NativeHost{}, Invalid("Invalid Native Host ID.")
	}
	host, err := readNativeHost(ctx, s.pool, actor.TenantID, id, false)
	if err == nil {
		err = host.loadReservations(ctx, s.pool, actor.TenantID)
	}
	return host, err
}

func (s *Service) ProbeNativeHost(ctx context.Context, cmd Command, id string) (NativeHost, error) {
	if !ValidID(id) {
		return NativeHost{}, Invalid("Invalid Native Host ID.")
	}
	return mutate(ctx, s, cmd, "host.probe", id, requireAdmin, func(tx pgx.Tx, actor Actor) (NativeHost, error) {
		config := s.configuredRuntime(actor.TenantID, id, "")
		if config == nil {
			return NativeHost{}, NotFound()
		}
		host, err := saveNativeHostObservation(ctx, tx, *config)
		if err != nil {
			return host, err
		}
		if err := host.loadReservations(ctx, tx, actor.TenantID); err != nil {
			return host, err
		}
		return host, record(ctx, tx, cmd, nil, nil, "host.probe", id, host.Health)
	})
}

func (s *Service) SetNativeHostLimits(ctx context.Context, cmd Command, id string, limits runtime.NativeHostLimits, version int) (NativeHost, error) {
	if !ValidID(id) || version < 1 {
		return NativeHost{}, Invalid("A valid Host and limits are required.")
	}
	if err := runtime.ValidateNativeHostLimits(limits); err != nil {
		return NativeHost{}, Invalid("Invalid Native Host limits: " + err.Error() + ".")
	}
	return mutate(ctx, s, cmd, "host.limits", []any{id, limits, version}, requireAdmin, func(tx pgx.Tx, actor Actor) (NativeHost, error) {
		host, err := readNativeHost(ctx, tx, actor.TenantID, id, true)
		if err != nil {
			return host, err
		}
		if host.Version != version {
			return NativeHost{}, StaleVersion()
		}
		config := s.configuredRuntime(actor.TenantID, id, "")
		if config == nil {
			return NativeHost{}, NotFound()
		}
		configurer, ok := config.Provider.(runtime.NativeHostConfigurer)
		if !ok || config.Provider.Kind() != runtime.NativeKind {
			return NativeHost{}, Unsupported("The selected Native Host does not support runtime limit updates.")
		}
		if _, err := configurer.ConfigureNativeHostLimits(ctx, limits); err != nil {
			return NativeHost{}, runtimeProblem(err)
		}
		updated, err := saveNativeHostObservation(ctx, tx, *config)
		if err != nil {
			return NativeHost{}, err
		}
		if _, err := tx.Exec(ctx, `UPDATE native_hosts SET version=version+1 WHERE tenant_id=$1 AND runtime_instance_id=$2`,
			actor.TenantID, id); err != nil {
			return NativeHost{}, err
		}
		updated.Version++
		if err := updated.loadReservations(ctx, tx, actor.TenantID); err != nil {
			return NativeHost{}, err
		}
		return updated, record(ctx, tx, cmd, nil, nil, "host.limits", id, "updated")
	})
}

func (s *Service) SetNativeHostScheduling(ctx context.Context, cmd Command, id, scheduling string, version int) (NativeHost, error) {
	if !ValidID(id) || version < 1 || !slices.Contains([]string{"active", "draining", "maintenance"}, scheduling) {
		return NativeHost{}, Invalid("A valid Host and scheduling mode are required.")
	}
	return mutate(ctx, s, cmd, "host.scheduling", []any{id, scheduling, version}, requireAdmin, func(tx pgx.Tx, actor Actor) (NativeHost, error) {
		host, err := readNativeHost(ctx, tx, actor.TenantID, id, true)
		if err != nil {
			return host, err
		}
		if host.Version != version {
			return NativeHost{}, StaleVersion()
		}
		if _, err := tx.Exec(ctx, `UPDATE native_hosts SET scheduling=$3,version=version+1 WHERE tenant_id=$1 AND runtime_instance_id=$2`,
			actor.TenantID, id, scheduling); err != nil {
			return host, err
		}
		host.Scheduling, host.Version = scheduling, host.Version+1
		if err := host.loadReservations(ctx, tx, actor.TenantID); err != nil {
			return host, err
		}
		return host, record(ctx, tx, cmd, nil, nil, "host.scheduling", id, scheduling)
	})
}

func (s *Service) runNativeHostMonitor(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		var group sync.WaitGroup
		for _, config := range s.runtimeBindings() {
			if _, managed := config.Provider.(runtime.NativeHostObserver); !managed || config.Provider.Kind() != runtime.NativeKind {
				continue
			}
			group.Go(func() {
				probe, stop := context.WithTimeout(ctx, 4*time.Second)
				defer stop()
				host, err := saveNativeHostObservation(probe, s.pool, config)
				if err == nil && host.Health == "online" && host.reconnected != nil {
					err = s.refreshNativeHostSandboxes(probe, config, *host.reconnected)
				}
				if err != nil && !errors.Is(err, context.Canceled) && ctx.Err() == nil {
					s.log.Warn("Native Host heartbeat failed", "runtime_instance_id", config.InstanceID)
				}
			})
		}
		group.Wait()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) refreshNativeHostSandboxes(ctx context.Context, config RuntimeBinding, reconnected time.Time) error {
	// Operations own in-flight transitions. Recover established VMMs using their
	// pinned owner and compare the saved sandbox version before publishing.
	rows, err := s.pool.Query(ctx, `SELECT `+sandboxFields+` FROM runtime_sandboxes b
		JOIN operations o ON (o.tenant_id,o.id)=(b.tenant_id,b.active_operation_id)
		WHERE b.tenant_id=$1 AND b.runtime_instance_id=$3 AND b.provider_identity=$4
		AND ((b.build_ref=$5 AND b.build_marker_sha256=$6) OR EXISTS(
 SELECT 1 FROM vm_image_revisions v WHERE v.tenant_id=b.tenant_id AND v.id=b.template_revision_id
 AND v.receipt->>'BuildRef'=b.build_ref AND v.receipt->>'MarkerSHA256'=b.build_marker_sha256)) AND b.create_dispatched
		AND b.state IN ('RUNNING','PAUSED','UNKNOWN','STARTING','CREATING','CLEANUP_FAILED','FAILED')
		AND NOT b.termination_dispatched AND b.desired_state NOT IN ('KILLED','DELETED')
		AND o.status IN ('succeeded','failed','cancelled') AND coalesce(b.last_observed_at,'-infinity')<=$7
		ORDER BY b.last_observed_at NULLS FIRST,b.id`, config.TenantID, "", config.InstanceID,
		config.Provider.Fingerprint(), config.BuildRef, config.BuildMarkerSHA256, reconnected)
	if err != nil {
		return err
	}
	pending, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (sandboxRecord, error) { return scanSandbox(row) })
	if err != nil {
		return err
	}
	var group sync.WaitGroup
	failures := make(chan error, len(pending))
	for _, b := range pending {
		group.Go(func() {
			bound := s.configuredRuntime(config.TenantID, config.InstanceID, b.TemplateRevisionID)
			if bound == nil || bound.BuildRef != b.BuildRef || bound.BuildMarkerSHA256 != b.MarkerSHA256 || bound.Provider.Fingerprint() != b.ProviderIdentity {
				return
			}
			if err := s.refreshNativeHostSandbox(ctx, *bound, b, reconnected); err != nil {
				failures <- err
			}
		})
	}
	group.Wait()
	close(failures)
	var refreshErr error
	for err := range failures {
		refreshErr = errors.Join(refreshErr, err)
	}
	return refreshErr
}

func (s *Service) refreshNativeHostSandbox(ctx context.Context, config RuntimeBinding, b sandboxRecord, reconnected time.Time) error {
	if b.TerminationDispatched || b.Readiness.DesiredState == "KILLED" || b.Readiness.DesiredState == "DELETED" {
		// Termination requires its own receipt and workflow evidence.
		return nil
	}
	result := observeRuntime(ctx, config.Provider, b, b.ref())
	if result.Observed.ID == "" || result.Problem != nil || result.State != "RUNNING" && result.State != "PAUSED" &&
		result.State != "STOPPED" && result.State != "KILLED" && result.State != "DELETED" {
		return nil
	}
	if b.ProviderID != nil && result.Observed.ID != *b.ProviderID {
		return nil
	}
	if result.State == "RUNNING" && (b.Readiness.DesiredState != "RUNNING" || !result.Readiness.BuildVerified ||
		!result.Readiness.GuestAgentReady || config.CatalogArtifact.GuestAgentDigest != "" &&
		"sha256:"+result.Readiness.GuestAgentSHA256 != config.CatalogArtifact.GuestAgentDigest) {
		return nil
	}
	toolsReady := result.State == "RUNNING" && b.Readiness.ToolsReady &&
		result.Observed.ID == valueOrEmpty(b.ProviderID)
	return s.transaction(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE runtime_sandboxes b SET state=$4,provider_sandbox_id=$5,provider_state=$6,
			last_observed_at=clock_timestamp(), guest_agent_ready=$7,build_verified=$8,guest_pty_ready=$9,
			environment_tools_ready=$10,guest_agent_version=coalesce(nullif($11,''),guest_agent_version),
			guest_debug_adapters=coalesce($14::text[],'{}'),
			provider_end_at=coalesce($12,provider_end_at),version=version+1
			WHERE b.tenant_id=$1 AND b.id=$2 AND b.version=$3 AND EXISTS (
				SELECT 1 FROM native_hosts h WHERE `+nativeHostOwnsSandbox+` AND `+nativeHostFresh+` AND h.reconnected_at=$13)`,
			config.TenantID, b.ID, b.Version, result.State, result.Observed.ID, result.Observed.State,
			result.Readiness.GuestAgentReady, result.Readiness.BuildVerified, result.Readiness.PTYSupported,
			toolsReady, result.Readiness.GuestAgentVersion, timeOrNull(result.Observed.EndAt), reconnected, result.Readiness.DebugAdapters)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		if result.State != "RUNNING" && result.State != "PAUSED" {
			return releaseSandboxWorkspace(ctx, tx, config.TenantID, b)
		}
		return nil
	})
}
