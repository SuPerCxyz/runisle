package platform

import (
	"context"
	"github.com/jackc/pgx/v5"
)

// An expired lease or upgrade alone does not prove that either Guest has
// stopped. Preserve the original IDs until both exact incarnations and
// their writers have been accounted for under this run and attempt.
func confirmLegacyTestRoutes(ctx context.Context, tx pgx.Tx, claim *claim, run *testRun, job *testJob, attempt *testAttempt, clean bool) ([]string, bool, error) {
	rows, err := tx.Query(ctx, `UPDATE test_service_bindings r SET state=CASE WHEN $7 AND (
		SELECT count(*)=2 FROM runtime_sandboxes b
		JOIN workspaces w ON (w.tenant_id,w.project_id,w.id)=(b.tenant_id,b.project_id,b.workspace_id)
		WHERE b.tenant_id=r.tenant_id AND b.project_id=r.project_id AND b.parent_test_operation_id=$6
		AND b.state='DELETED' AND w.writer_id IS NULL AND w.writer_lease_id IS NULL
		AND (b.id,b.incarnation_id) IN ((r.consumer_sandbox_id,r.consumer_incarnation),(r.provider_sandbox_id,r.provider_incarnation))
		AND EXISTS (SELECT 1 FROM operations child WHERE child.tenant_id=b.tenant_id AND child.parent_test_operation_id=$6
			AND child.test_job_id=$8 AND child.test_attempt_id=r.attempt_id AND child.kind='sandbox.create' AND child.resource_id=b.id)
	) THEN 'closed' ELSE 'unverified' END
	WHERE r.tenant_id=$1 AND r.project_id=$2 AND r.run_id=$3 AND r.cell_id=$4 AND r.attempt_id=$5 AND r.state <> 'closed'
	RETURNING r.id,r.state`, claim.Command.Actor.TenantID, run.ProjectID, run.ID, job.CellID, attempt.ID, claim.ID, clean, job.ID)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var ids []string
	verified := true
	for rows.Next() {
		var id, state string
		if err := rows.Scan(&id, &state); err != nil {
			return nil, false, err
		}
		ids = append(ids, id)
		verified = verified && state == "closed"
	}
	return ids, verified, rows.Err()
}
