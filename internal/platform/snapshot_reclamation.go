package platform

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
	"runisle/internal/runtime"
)

// Consumption is monotonic. Both snapshot and fork dispatch lock the source
// sandbox. A restored VM still references the memory inode until its jail is
// removed. In addition to these checks the Host verifies actual hard links.
const snapshotJoin = sandboxTables + `
 JOIN runtime_native_snapshots n ON (n.tenant_id,n.sandbox_id)=(b.tenant_id,b.id)
 LEFT JOIN runtime_snapshot_reclamation rc ON (rc.tenant_id,rc.snapshot_id)=(n.tenant_id,n.id)` + sandboxVisibility + `
 AND sandbox_principal(b)=$2`
const reclaimColumns = `
 CASE WHEN rc.state='reclaiming' AND rc.updated_at<statement_timestamp()-interval '3 minutes' THEN 'failed'
 ELSE coalesce(rc.state,'retained') END,
 CASE
 WHEN rc.state='reclaimed' THEN 'RECLAIMED'
 WHEN rc.state='reclaiming' AND rc.updated_at>=statement_timestamp()-interval '3 minutes' THEN 'RECLAIMING'
 ELSE ` + reclaimProtection + ` END,coalesce(rc.failure_code,'')`
const reclaimProtection = `CASE
 WHEN n.restored_incarnation_id IS NULL AND NOT n.resumed_in_source THEN 'NOT_CONSUMED'
 WHEN p.state<>'active' OR NOT ` + writeProjectPermission + ` OR b.parent_test_operation_id IS NOT NULL THEN 'NO_PERMISSION'
 WHEN ` + nativeHostUnverified + ` OR EXISTS (SELECT 1 FROM native_hosts h WHERE ` + nativeHostOwnsSandbox + ` AND NOT (` + nativeHostFresh + `)) THEN 'HOST_UNAVAILABLE'
 WHEN b.state NOT IN ('DELETED','STOPPED','RUNNING','KILLED') OR b.native_snapshot_id IS NOT NULL
 OR (b.state='RUNNING' AND b.incarnation_id=n.restored_incarnation_id)
 OR EXISTS (SELECT 1 FROM operations o WHERE o.tenant_id=n.tenant_id
 AND o.status IN ('pending','running','cancel_requested') AND
 (o.id=b.active_operation_id OR o.payload#>>'{fork,Source,SnapshotID}'=n.id OR o.payload->>'snapshot_id'=n.id))
 THEN 'IN_USE' ELSE '' END`

func reclaimError(reason string) error {
	switch reason {
	case "NOT_CONSUMED":
		return conflicts("SNAPSHOT_NOT_CONSUMED", "Resume or restore this snapshot before reclamation.")
	case "NO_PERMISSION":
		return Forbidden()
	case "RECLAIMING":
		return conflicts("SNAPSHOT_RECLAIMING", "Reclamation is in progress.")
	case "HOST_UNAVAILABLE", "UNVERIFIED":
		return &Error{Code: "SNAPSHOT_RECLAIM_FAILED", Message: "Verify the owning Host and retry.", Status: 503, Retryable: true}
	default:
		return conflicts("SNAPSHOT_IN_USE", "The snapshot still has a reference or an unresolved operation.")
	}
}

type reclaimTarget struct {
	SandboxSnapshot
	Input   runtime.SnapshotReclaim
	Attempt string
}

func lockReclaimTarget(ctx context.Context, tx pgx.Tx, a Actor, box, id string) (reclaimTarget, error) {
	var t reclaimTarget
	var restored string
	err := tx.QueryRow(ctx, `SELECT n.id,n.manifest,n.resumed_in_source,coalesce(n.restored_incarnation_id,''),coalesce(rc.attempt_id,''),`+reclaimColumns+snapshotJoin+
		` AND b.id=$4 AND n.id=$5 FOR UPDATE OF n`, a.TenantID, a.UserID, a.Role, box, id).
		Scan(&t.ID, &t.Input.Manifest, &t.Input.Continued, &restored, &t.Attempt, &t.ReclaimState, &t.ReclaimBlockedReason, &t.ReclaimError)
	if err != nil {
		return t, visibleError(err)
	}
	t.populate(t.Input.Manifest, t.Input.Continued || restored != "")
	if t.Input.Continued {
		t.Input.Consumer = t.Input.Manifest.Source.ID
	} else if strings.HasPrefix(restored, "inc_") {
		t.Input.Consumer = "restore-" + strings.TrimPrefix(restored, "inc_")
	}
	if t.Input.Manifest.ID != id || (t.Input.Continued && restored != "") || t.State == "consumed" && t.Input.Consumer == "" {
		return t, reclaimError("IN_USE")
	}
	return t, nil
}

// Reserve the exact target before touching the Host. A lost response can be
// reconciled with the same key. A new key may take over an abandoned attempt
// only after its time bound; no background sweep acts on historical rows.
func (s *Service) ReclaimSnapshot(ctx context.Context, cmd Command, box, id string) (SandboxSnapshot, error) {
	var result SandboxSnapshot
	if !ValidID(box) || !ValidID(id) {
		return result, Invalid("A sandbox and snapshot ID are required.")
	}
	const action = "sandbox.snapshot.reclaim"
	authorize := func(tx pgx.Tx, a Actor) error {
		if err := authorizeSandboxWrite(ctx, tx, a, box, nil); err != nil {
			return err
		}
		_, err := readOwnSandbox(ctx, tx, a, box, true)
		return err
	}
	attempt, err := mutate(ctx, s, cmd, action, []string{box, id}, authorize, func(tx pgx.Tx, a Actor) (string, error) {
		t, err := lockReclaimTarget(ctx, tx, a, box, id)
		if err != nil {
			return "", err
		}
		if t.ReclaimState == "reclaimed" {
			return t.Attempt, nil
		}
		if !t.CanReclaim {
			return "", reclaimError(t.ReclaimBlockedReason)
		}
		attempt := NewID("reclaim")
		_, err = tx.Exec(ctx, `INSERT INTO runtime_snapshot_reclamation(tenant_id,snapshot_id,attempt_id,state) VALUES($1,$2,$3,'reclaiming')
     ON CONFLICT(tenant_id,snapshot_id) DO UPDATE SET state='reclaiming',attempt_id=$3,updated_at=clock_timestamp(),failure_code=NULL`, a.TenantID, id, attempt)
		if err != nil {
			return "", err
		}
		return attempt, audit(ctx, tx, cmd, action, id, "reclaiming")
	})
	if err != nil {
		return result, err
	}
	var failure error
	err = s.transaction(ctx, func(tx pgx.Tx) error {
		a, err := currentActor(ctx, tx, cmd.Actor)
		if err != nil {
			return err
		}
		if err = authorize(tx, a); err != nil {
			return err
		}
		t, err := lockReclaimTarget(ctx, tx, a, box, id)
		if err != nil {
			return err
		}
		result = t.SandboxSnapshot
		if t.ReclaimState == "reclaimed" {
			return nil
		}
		if t.Attempt != attempt {
			return reclaimError("RECLAIMING")
		}
		if t.ReclaimState == "failed" && t.ReclaimError != "" {
			return reclaimError(t.ReclaimError)
		}
		b, err := readOwnSandbox(ctx, tx, a, box, true)
		if err != nil {
			return err
		}
		// Repeat the reference check under the source lock, ignoring only our own reservation.
		var block string
		if err = tx.QueryRow(ctx, "SELECT "+reclaimProtection+snapshotJoin+" AND b.id=$4 AND n.id=$5", a.TenantID, a.UserID, a.Role, box, id).Scan(&block); err != nil {
			return visibleError(err)
		}
		var code *string
		if block == "" {
			provider, e := s.providerFor(a, b)
			h, ok := provider.(runtime.SnapshotReclaimer)
			if e != nil || !ok || b.ProviderIdentity != t.Input.Manifest.Host || b.BuildRef != t.Input.Manifest.BuildRef {
				block = "HOST_UNAVAILABLE"
			} else if e = h.ReclaimSnapshot(ctx, t.Input); e != nil {
				block = "HOST_UNAVAILABLE"
				switch runtimeProblem(e).Code {
				case "SNAPSHOT_UNVERIFIED", "SNAPSHOT_INCOMPATIBLE":
					block = "UNVERIFIED"
				case "SNAPSHOT_IN_USE":
					block = "IN_USE"
				}
			}
		}
		state := "reclaimed"
		if block != "" {
			state = "failed"
			code = &block
			failure = reclaimError(block)
		}
		if _, err = tx.Exec(ctx, `UPDATE runtime_snapshot_reclamation SET state=$3,failure_code=$4,updated_at=clock_timestamp()
      WHERE tenant_id=$1 AND snapshot_id=$2`, a.TenantID, id, state, code); err != nil {
			return err
		}
		result.ReclaimState = state
		result.ReclaimBlockedReason = "RECLAIMED"
		result.CanReclaim = false
		return audit(ctx, tx, cmd, action, id, state)
	})
	if err != nil {
		return SandboxSnapshot{}, err
	}
	return result, failure
}
