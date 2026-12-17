package platform

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

type Volume struct {
	ID           string    `json:"volume_id"`
	Name         string    `json:"name"`
	ProjectID    *string   `json:"project_id"`
	HostID       string    `json:"storage_profile_id"`
	State        string    `json:"state"`
	SizeMiB      int       `json:"size_mb"`
	Persistent   bool      `json:"persistent"`
	Backup       bool      `json:"backup"`
	SourceID     *string   `json:"source_id"`
	SHA256       *string   `json:"sha256"`
	Generation   int64     `json:"generation"`
	Epoch        int64     `json:"fencing_epoch"`
	SandboxID    *string   `json:"attached_sandbox_id"`
	Observed     *string   `json:"observed_mount_state"`
	OperationID  *string   `json:"operation_id"`
	RetainUntil  time.Time `json:"retain_until"`
	VerifiedSize int       `json:"verified_size_mb"`
	Version      int       `json:"version"`
}

type volumeRecord struct {
	Volume
	Owner, Identity, FilesystemID string
	Grant                         bool
}

type VolumePage struct {
	Items      []Volume `json:"items"`
	NextCursor *string  `json:"next_cursor"`
	Profiles   []string `json:"storage_profiles"`
}

type VolumeInput struct {
	Name    string `json:"name,omitempty"`
	HostID  string `json:"storage_profile_id,omitempty"`
	SizeMiB int    `json:"size_mb,omitempty"`
}

const volumeFields = `v.id,v.name,v.project_id,v.host_id,v.state,v.size_mb,v.backup,v.source_id,v.digest,v.generation,v.epoch,a.sandbox_id,CASE WHEN a.state='mounted' AND a.expires_at<=clock_timestamp() THEN 'uncertain' ELSE a.state END,
	v.operation_id,v.retain_until,v.verified_size_mb,v.version,v.owner_id,v.host_identity,v.filesystem_id,
	coalesce(v.delete_grant_key=$4 AND v.delete_grant_until>clock_timestamp() AND v.delete_grant_version=v.version AND v.retain_until<=clock_timestamp() AND
		v.delete_grant_membership=(SELECT m.version FROM tenant_memberships m WHERE m.tenant_id=v.tenant_id AND m.user_id=$2),false)`
const volumeJoin = ` FROM volumes v LEFT JOIN volume_attachments a ON a.tenant_id=v.tenant_id AND a.volume_id=v.id
	WHERE v.tenant_id=$1 AND ($3::text='admin' OR v.owner_id=$2) AND v.state<>'deleted' AND (v.project_id IS NULL OR
	EXISTS (SELECT 1 FROM projects p WHERE p.tenant_id=v.tenant_id AND p.id=v.project_id AND ` + readProjectPermission + `))`

func scanVolume(row pgx.Row) (volumeRecord, error) {
	var v volumeRecord
	err := row.Scan(&v.ID, &v.Name, &v.ProjectID, &v.HostID, &v.State, &v.SizeMiB, &v.Backup, &v.SourceID, &v.SHA256, &v.Generation, &v.Epoch, &v.SandboxID, &v.Observed, &v.OperationID, &v.RetainUntil, &v.VerifiedSize, &v.Version, &v.Owner, &v.Identity, &v.FilesystemID, &v.Grant)
	v.Persistent = true
	return v, visibleError(err)
}

func readVolume(ctx context.Context, q queryRow, actor Actor, id string, lock bool) (volumeRecord, error) {
	stmt := `SELECT ` + volumeFields + volumeJoin + ` AND v.id=$5`
	if lock {
		stmt += ` FOR NO KEY UPDATE OF v`
	}
	return scanVolume(q.QueryRow(ctx, stmt, actor.TenantID, actor.UserID, actor.Role, actor.KeyID, id))
}

func supportsVolumes(provider runtime.Provider) bool {
	p, ok := provider.(runtime.VolumeProvider)
	return ok && provider.Kind() == runtime.NativeKind && p.AllowsVolumes()
}

func (s *Service) HasVolumes(actor Actor) bool {
	return slices.ContainsFunc(s.tenantRuntimes(actor.TenantID), func(binding RuntimeBinding) bool { return supportsVolumes(binding.Provider) })
}

func (s *Service) volumeRuntime(tenant, host, identity string) (RuntimeBinding, error) {
	var found *RuntimeBinding
	for _, binding := range s.tenantRuntimes(tenant) {
		if !supportsVolumes(binding.Provider) || host != "" && host != binding.InstanceID || identity != "" && identity != binding.Provider.Fingerprint() {
			continue
		}
		if found != nil {
			return RuntimeBinding{}, Invalid("Specify a storage_profile_id when more than one Native storage Host is available.")
		}
		found = &binding
	}
	if found == nil {
		return RuntimeBinding{}, Unsupported("The requested persistent volume profile is unavailable on this runtime.")
	}
	return *found, nil
}

func (s *Service) GetVolume(ctx context.Context, actor Actor, id string) (Volume, error) {
	v, err := readVolume(ctx, s.pool, actor, id, false)
	if err == nil {
		volumeState(ctx, s.pool, actor, &v)
	}
	return v.Volume, err
}

func volumeState(ctx context.Context, query queryRow, actor Actor, v *volumeRecord) {
	if v.SandboxID == nil {
		return
	}
	b, err := readSandbox(ctx, query, actor, *v.SandboxID, false)
	if err != nil || valueOrEmpty(v.Observed) == "uncertain" || b.HostUnverified || b.State == "UNKNOWN" || b.State == "CLEANUP_FAILED" || b.State == "FAILED" ||
		valueOrEmpty(v.Observed) == "mounted" && (b.State != "RUNNING" && b.State != "PAUSED" || !time.Now().Before(b.accessDeadline())) {
		v.State = "uncertain"
		status := "uncertain"
		v.Observed = &status
	}
}

func (s *Service) ListVolumes(ctx context.Context, actor Actor, project, cursor string, limit int) (VolumePage, error) {
	page := VolumePage{Items: []Volume{}, Profiles: []string{}}
	if actor.Role != "viewer" {
		for _, config := range s.tenantRuntimes(actor.TenantID) {
			if supportsVolumes(config.Provider) && !slices.Contains(page.Profiles, config.InstanceID) {
				page.Profiles = append(page.Profiles, config.InstanceID)
			}
		}
		slices.Sort(page.Profiles)
	}
	if limit < 1 || limit > 200 || project != "" && !ValidID(project) || cursor != "" && !ValidID(cursor) {
		return page, Invalid("Invalid volume filter.")
	}
	rows, err := s.pool.Query(ctx, `SELECT `+volumeFields+volumeJoin+` AND ($5::text='' OR v.project_id=$5) AND v.id>$6 ORDER BY v.id LIMIT $7`, actor.TenantID, actor.UserID, actor.Role, actor.KeyID, project, cursor, limit+1)
	if err != nil {
		return page, err
	}
	var records []volumeRecord
	for rows.Next() {
		v, err := scanVolume(rows)
		if err != nil {
			rows.Close()
			return page, err
		}
		records = append(records, v)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if len(records) > limit {
		page.NextCursor = &records[limit-1].ID
		records = records[:limit]
	}
	for _, v := range records {
		volumeState(ctx, s.pool, actor, &v)
		page.Items = append(page.Items, v.Volume)
	}
	return page, nil
}

func requireOffline(v volumeRecord, version *int) error {
	if version != nil && *version != v.Version {
		return StaleVersion()
	}
	if v.State != "available" || v.OperationID != nil || v.SandboxID != nil {
		return conflicts("VOLUME_BUSY", "The disk must be detached and free of outstanding operations.")
	}
	return nil
}

// Check current authorization before replay, including the project associated
// by a previous first attachment. Acquire project locks before volume locks.
func authorizeVolume(ctx context.Context, tx pgx.Tx, actor Actor, id string, admin bool) error {
	if actor.Role == "viewer" || admin && actor.Role != "admin" {
		return Forbidden()
	}
	if id == "" {
		return nil
	}
	var project, locked *string
	const lookup = `SELECT project_id FROM volumes WHERE tenant_id=$1 AND id=$2 AND ($4::text='admin' OR owner_id=$3)`
	args := []any{actor.TenantID, id, actor.UserID, actor.Role}
	if err := tx.QueryRow(ctx, lookup, args...).Scan(&project); err != nil {
		return visibleError(err)
	}
	if project != nil {
		if err := authorizeProjectWrite(ctx, tx, actor, *project); err != nil {
			return err
		}
	}
	if err := tx.QueryRow(ctx, lookup+" FOR NO KEY UPDATE", args...).Scan(&locked); err != nil {
		return visibleError(err)
	}
	if valueOrEmpty(project) != valueOrEmpty(locked) {
		return StaleVersion()
	}
	_, err := currentActor(ctx, tx, actor)
	return err
}

func (s *Service) RetainVolume(ctx context.Context, cmd Command, id string, version int, until time.Time, grant bool) (Volume, error) {
	return mutate(ctx, s, cmd, "volume.retention", []any{cmd.Actor.KeyID, id, version, until, grant}, func(tx pgx.Tx, actor Actor) error { return authorizeVolume(ctx, tx, actor, id, true) }, func(tx pgx.Tx, actor Actor) (Volume, error) {
		v, err := readVolume(ctx, tx, actor, id, true)
		if err != nil {
			return Volume{}, err
		}
		if err := requireOffline(v, &version); err != nil {
			return Volume{}, err
		}
		if grant {
			if !until.IsZero() || v.RetainUntil.After(time.Now()) {
				return Volume{}, conflicts("RETENTION_ACTIVE", "Active retention cannot be overridden.")
			}
			_, err = tx.Exec(ctx, `UPDATE volumes SET version=version+1,delete_grant_key=$3,delete_grant_until=clock_timestamp()+interval '2 minutes',delete_grant_version=version+1,
				delete_grant_membership=(SELECT version FROM tenant_memberships WHERE tenant_id=$1 AND user_id=$4) WHERE tenant_id=$1 AND id=$2`, actor.TenantID, id, actor.KeyID, actor.UserID)
		} else {
			if until.Before(v.RetainUntil) || !until.After(time.Now()) || until.After(time.Now().AddDate(10, 0, 0)) {
				return Volume{}, Invalid("Retention can only be extended, up to ten years.")
			}
			_, err = tx.Exec(ctx, `UPDATE volumes SET version=version+1,retain_until=$3,delete_grant_key=NULL,delete_grant_until=NULL,delete_grant_version=NULL WHERE tenant_id=$1 AND id=$2`, actor.TenantID, id, until)
		}
		if err != nil {
			return Volume{}, err
		}
		out, err := readVolume(ctx, tx, actor, id, false)
		if err != nil {
			return Volume{}, err
		}
		action := "volume.retention"
		if grant {
			action = "volume.deletion.granted"
		}
		return out.Volume, record(ctx, tx, cmd, v.ProjectID, nil, action, id, "succeeded")
	})
}

func (s *Service) VolumeAction(ctx context.Context, cmd Command, action, id string, in VolumeInput, version *int) (Operation, error) {
	if action == "create" && version != nil && *version != 0 {
		return Operation{}, StaleVersion()
	}
	if !slices.Contains([]string{"create", "backup", "restore", "extend", "delete", "verify"}, action) || id != "" && !ValidID(id) ||
		action == "create" && id != "" || action != "create" && id == "" || in.HostID != "" && (action != "create" || !ValidID(in.HostID)) {
		return Operation{}, Invalid("Invalid volume request.")
	}
	if action == "create" || action == "extend" {
		if in.SizeMiB < runtime.MinVolumeMiB || in.SizeMiB > runtime.MaxVolumeMiB {
			return Operation{}, Invalid("Specify 64 to 8192 MiB for the local volume.")
		}
	} else if in.SizeMiB != 0 {
		return Operation{}, Invalid("Only create and extend accept a size.")
	}
	if (action == "create" || action == "restore" || action == "backup") && !validName(in.Name, 256) {
		return Operation{}, Invalid("A volume name is required.")
	}
	if action == "delete" && version == nil {
		return Operation{}, Invalid("Deletion requires the approved volume version.")
	}
	return mutate(ctx, s, cmd, "volume."+action, []any{cmd.Actor.KeyID, id, in, version}, func(tx pgx.Tx, actor Actor) error {
		return authorizeVolume(ctx, tx, actor, id, action == "delete")
	}, func(tx pgx.Tx, actor Actor) (Operation, error) {
		var prior volumeRecord
		r := runtime.VolumeRequest{Action: action, TenantID: actor.TenantID, VolumeID: id, SizeMiB: in.SizeMiB}
		var err error
		if id != "" {
			prior, err = readVolume(ctx, tx, actor, id, true)
			if err != nil {
				return Operation{}, err
			}
			if (action == "restore" || action == "backup") && prior.Owner != actor.UserID {
				return Operation{}, Forbidden()
			}
			if err = requireOffline(prior, version); err != nil {
				return Operation{}, err
			}
			if prior.Backup && (action == "backup" || action == "extend") || !prior.Backup && action == "restore" {
				return Operation{}, Invalid("Back up a writable volume or restore an immutable backup.")
			}
			if action == "delete" && !prior.Grant {
				return Operation{}, conflicts("APPROVAL_REQUIRED", "Obtain a version-bound deletion grant for this key after retention ends.")
			}
			if action == "delete" {
				if err := tx.QueryRow(ctx, `SELECT delete_grant_until FROM volumes WHERE tenant_id=$1 AND id=$2`, actor.TenantID, id).Scan(&r.NotAfter); err != nil {
					return Operation{}, err
				}
				var referenced bool
				if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM volumes WHERE tenant_id=$1 AND source_id=$2 AND state<>'deleted')`, actor.TenantID, id).Scan(&referenced); err != nil {
					return Operation{}, err
				}
				if referenced {
					return Operation{}, conflicts("VOLUME_REFERENCED", "Resolve dependent physical copies before deleting their source.")
				}
			}
			if action == "extend" && in.SizeMiB <= prior.SizeMiB {
				return Operation{}, Invalid("A volume cannot be shrunk.")
			}
			r.Epoch, r.FilesystemID = prior.Epoch, prior.FilesystemID
			if action != "extend" {
				r.SizeMiB = prior.SizeMiB
			}
			if prior.Backup {
				r.SourceSHA256 = valueOrEmpty(prior.SHA256)
			}
		}
		host := prior.HostID
		if action == "create" {
			host = in.HostID
		}
		binding, err := s.volumeRuntime(actor.TenantID, host, prior.Identity)
		if err != nil {
			return Operation{}, err
		}
		fresh := action == "create" || action == "backup" || action == "restore"
		if fresh || action == "extend" {
			delta := r.SizeMiB
			if !fresh {
				delta -= prior.SizeMiB
			}
			quota, err := lockStorageBudget(ctx, tx, actor.TenantID)
			if err != nil {
				return Operation{}, err
			}
			if err = reserveStorageBytes(ctx, tx, actor.TenantID, quota, int64(delta)<<20, false); err != nil {
				return Operation{}, err
			}
		}
		if fresh {
			r.SourceID = id
			r.VolumeID = NewID("vol")
			if action == "backup" {
				r.VolumeID = NewID("bak")
			}
			if action == "create" {
				var uuid [16]byte
				_, _ = rand.Read(uuid[:])
				r.FilesystemID = hex.EncodeToString(uuid[:])
			}
		}
		op, err := scanOperation(tx.QueryRow(ctx, `INSERT INTO operations AS o(tenant_id,id,user_id,key_id,project_id,resource_id,kind,request_id,payload)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING `+operationFields, actor.TenantID, NewID("op"), actor.UserID, actor.KeyID, prior.ProjectID, r.VolumeID, "volume."+action, cmd.RequestID, r))
		if err != nil {
			return Operation{}, err
		}
		if fresh {
			_, err = tx.Exec(ctx, `INSERT INTO volumes(tenant_id,id,owner_id,name,project_id,host_id,host_identity,filesystem_id,size_mb,source_id,backup,state,operation_id)
				VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,NULLIF($10,''),$11,'creating',$12)`, actor.TenantID, r.VolumeID, actor.UserID, in.Name, prior.ProjectID, binding.InstanceID, binding.Provider.Fingerprint(), r.FilesystemID, r.SizeMiB, id, action == "backup", op.ID)
			if err != nil {
				return Operation{}, err
			}
		}
		if id != "" {
			_, err = tx.Exec(ctx, `UPDATE volumes SET operation_id=$3,reserved_mb=CASE WHEN $4='extend' THEN $5::integer-size_mb ELSE 0 END,
				version=version+1 WHERE tenant_id=$1 AND id=$2`, actor.TenantID, id, op.ID, action, r.SizeMiB)
			if err != nil {
				return Operation{}, err
			}
		}
		return op, record(ctx, tx, cmd, prior.ProjectID, &op.ID, "volume."+action, r.VolumeID, "pending")
	})
}

func volumeOperation(kind string) bool { return strings.HasPrefix(kind, "volume.") }

func settleVolumeFailure(ctx context.Context, tx pgx.Tx, tenant, op string) error {
	_, err := tx.Exec(ctx, `UPDATE volumes SET state=CASE WHEN state='creating' THEN 'deleted' ELSE state END,operation_id=NULL,reserved_mb=0,version=version+1
		WHERE tenant_id=$1 AND operation_id=$2`, tenant, op)
	return err
}
