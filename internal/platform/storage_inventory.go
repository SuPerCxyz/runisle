package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/jackc/pgx/v5"
)

// The maintenance command emits stable identifiers and digests only. Keep the
// transaction open until pg_dump has consumed this exact exported snapshot.
func (s *Service) StorageInventory(ctx context.Context, out io.Writer, hold bool, ack io.Reader) error {
	store, err := s.objectStore()
	if err != nil {
		return err
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if hold {
		var snapshot string
		var at time.Time
		if err = tx.QueryRow(ctx, `SELECT pg_export_snapshot(),transaction_timestamp()`).Scan(&snapshot, &at); err != nil {
			return err
		}
		if _, err = fmt.Fprintf(out, "%s %s\n", snapshot, at.UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
	}
	enc := json.NewEncoder(out)
	if err = enc.Encode(map[string]string{"format": "runisle-checkpoints-v1", "scope": "host_local"}); err != nil {
		return err
	}
	// Only published objects. Uncommitted uploads may legitimately have
	// missing chunks, and exports retain their own expiry and access policy.
	objects, err := tx.Query(ctx, `SELECT tenant_id,digest,size_bytes FROM content_objects ORDER BY tenant_id COLLATE "C",digest COLLATE "C"`)
	if err != nil {
		return err
	}
	defer objects.Close()
	h := sha256.New()
	var total, count int64
	for objects.Next() {
		var tenant string
		var ref ObjectRef
		if err = objects.Scan(&tenant, &ref.SHA256, &ref.Size); err != nil {
			return err
		}
		ok, err := store.verified(ctx, tenant, ref)
		if err != nil {
			return err
		}
		if !ok {
			return errObjectUnavailable
		}
		fmt.Fprintf(h, "%s %s %d\n", tenant, ref.SHA256, ref.Size)
		count++
		total += ref.Size
	}
	if err = objects.Err(); err != nil {
		return err
	}
	if err = enc.Encode(map[string]any{"published_objects": count, "object_bytes": total, "content_sha256": hex.EncodeToString(h.Sum(nil))}); err != nil {
		return err
	}

	// The cursor bounds memory. Each lookup and each Git graph check uses this
	// transaction, not a later view from another pooled connection.
	_, err = tx.Exec(ctx, `DECLARE recovery_cursor NO SCROLL CURSOR FOR
 SELECT tenant_id,project_id,id AS workspace_id,'' AS point_id FROM workspaces
 UNION ALL SELECT tenant_id,project_id,workspace_id,id FROM workspace_checkpoints
 ORDER BY 1,2,3,4`)
	if err != nil {
		return err
	}
	for {
		rows, err := tx.Query(ctx, `FETCH FORWARD 64 FROM recovery_cursor`)
		if err != nil {
			return err
		}
		var batch [][4]string
		for rows.Next() {
			var ids [4]string
			if err = rows.Scan(&ids[0], &ids[1], &ids[2], &ids[3]); err != nil {
				rows.Close()
				return err
			}
			batch = append(batch, ids)
		}
		if err = rows.Err(); err != nil {
			return err
		}
		if len(batch) == 0 {
			break
		}
		for _, ids := range batch {
			if err = s.inventoryEntry(ctx, tx, enc, ids); err != nil {
				return err
			}
		}
	}
	if hold {
		if _, err = fmt.Fprintln(out, "inventory-ready"); err != nil {
			return err
		}
		var b [1]byte
		done := make(chan error, 1)
		go func() { _, err := io.ReadFull(ack, b[:]); done <- err }()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err = <-done:
			if err != nil || b[0] != '1' {
				return errors.New("snapshot not consumed")
			}
		}
	}
	return tx.Commit(ctx)
}

func (s *Service) inventoryEntry(ctx context.Context, tx pgx.Tx, enc *json.Encoder, ids [4]string) error {
	tenant, project, workspace, point := ids[0], ids[1], ids[2], ids[3]
	a := Actor{TenantID: tenant}
	row := map[string]any{"tenant_id": tenant, "project_id": project, "workspace_id": workspace}
	c := Checkpoint{ID: point, WorkspaceID: workspace, ProjectID: project}
	if point != "" {
		var err error
		c, err = readCheckpoint(ctx, tx, a, workspaceRecord{Workspace: Workspace{ID: workspace, ProjectID: project}}, point)
		if err != nil {
			return err
		}
		row["checkpoint_id"] = point
		row["created_at"] = c.CreatedAt.UTC()
	} else {
		var last, reason *string
		var generation, gap *int
		var since, until *time.Time
		var active bool
		err := tx.QueryRow(ctx, `SELECT w.generation,w.files,w.file_digest,w.base_revision_id,w.git_state,w.last_checkpoint_id,c.generation,
    w.unconfirmed_generation,w.unconfirmed_since,w.unconfirmed_until,w.recovery_reason,w.writer_id IS NOT NULL
    FROM workspaces w LEFT JOIN workspace_checkpoints c ON (w.tenant_id,w.project_id,w.id,w.last_checkpoint_id)=(c.tenant_id,c.project_id,c.workspace_id,c.id)
    WHERE w.tenant_id=$1 AND w.project_id=$2 AND w.id=$3`, tenant, project, workspace).Scan(&c.Generation, &c.Files, &c.ManifestDigest, &c.BaseRevisionID, &c.Git, &last, &generation, &gap, &since, &until, &reason, &active)
		if err != nil {
			return err
		}
		if last != nil && generation == nil {
			return errSnapshotDigest
		}
		row["last_checkpoint_id"] = last
		row["checkpoint_generation"] = generation
		row["unconfirmed_generation"] = gap
		if since != nil {
			row["unconfirmed_since"] = since.UTC()
		}
		if until != nil {
			row["unconfirmed_until"] = until.UTC()
		}
		row["recovery_reason"] = reason
		row["writer_recorded"] = active
	}
	n, err := s.verifyCheckpointBytes(ctx, tx, a, c)
	if err != nil {
		return err
	}
	git, err := contentDigest(c.Git)
	if err != nil {
		return err
	}
	row["verified_bytes"] = n
	row["generation"] = c.Generation
	row["manifest_digest"] = c.ManifestDigest
	row["git_state_digest"] = git
	row["base_revision"] = c.BaseRevisionID
	return enc.Encode(row)
}
