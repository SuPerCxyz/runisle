package platform

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const (
	MaxTestCells       = 24
	MaxTestParallelism = 4
	MaxTestAttempts    = 2
	MaxTestSeconds     = 86400
)

type MatrixQuota struct {
	Cells       int `json:"max_cells"`
	Parallelism int `json:"parallelism_limit"`
	Attempts    int `json:"max_platform_attempts"`
	Timeout     int `json:"timeout_seconds"`
	Version     int `json:"version"`
}

type MatrixQuotaPatch struct {
	Cells       *int `json:"max_cells,omitempty"`
	Parallelism *int `json:"parallelism_limit,omitempty"`
	Attempts    *int `json:"max_platform_attempts,omitempty"`
	Timeout     *int `json:"timeout_seconds,omitempty"`
}

const matrixQuotaFields = `max_cells,parallelism_limit,max_platform_attempts,timeout_seconds,version`

func scanMatrixQuota(row pgx.Row) (MatrixQuota, error) {
	var quota MatrixQuota
	err := row.Scan(&quota.Cells, &quota.Parallelism, &quota.Attempts, &quota.Timeout, &quota.Version)
	return quota, err
}

// Keep the effective budget stable through creation of a preview, run, workspace or Sandbox.
func readMatrixQuota(ctx context.Context, query queryRow, tenant string) (MatrixQuota, error) {
	return scanMatrixQuota(query.QueryRow(ctx, `SELECT `+matrixQuotaFields+` FROM test_matrix_quotas WHERE tenant_id=$1 FOR SHARE`, tenant))
}

func (s *Service) GetMatrixQuota(ctx context.Context, actor Actor) (MatrixQuota, error) {
	if actor.Role != "admin" {
		return MatrixQuota{}, Forbidden()
	}
	return readMatrixQuota(ctx, s.pool, actor.TenantID)
}

func (s *Service) SetMatrixQuota(ctx context.Context, cmd Command, version int, patch MatrixQuotaPatch) (MatrixQuota, error) {
	outside := func(value *int, upper int) bool { return value != nil && (*value < 1 || *value > upper) }
	if patch == (MatrixQuotaPatch{}) || outside(patch.Cells, MaxTestCells) || outside(patch.Parallelism, MaxTestParallelism) ||
		outside(patch.Attempts, MaxTestAttempts) || outside(patch.Timeout, MaxTestSeconds) {
		return MatrixQuota{}, Invalid("Specify matrix limits within the server's cell, parallelism, attempt and timeout limits.")
	}
	return mutate(ctx, s, cmd, "tenant.matrix_quota", []any{version, patch}, requireAdmin, func(tx pgx.Tx, actor Actor) (MatrixQuota, error) {
		quota, err := scanMatrixQuota(tx.QueryRow(ctx, `UPDATE test_matrix_quotas SET
			max_cells=coalesce($3,max_cells),parallelism_limit=coalesce($4,parallelism_limit),
			max_platform_attempts=coalesce($5,max_platform_attempts),timeout_seconds=coalesce($6,timeout_seconds),version=version+1
			WHERE tenant_id=$1 AND version=$2 RETURNING `+matrixQuotaFields,
			actor.TenantID, version, patch.Cells, patch.Parallelism, patch.Attempts, patch.Timeout))
		if errors.Is(err, pgx.ErrNoRows) {
			return MatrixQuota{}, StaleVersion()
		}
		if err != nil {
			return MatrixQuota{}, err
		}
		outcome := fmt.Sprintf("v%d max_cells=%d parallelism_limit=%d max_platform_attempts=%d timeout_seconds=%d",
			quota.Version, quota.Cells, quota.Parallelism, quota.Attempts, quota.Timeout)
		if err := audit(ctx, tx, cmd, "tenant.matrix_quota", actor.TenantID, outcome); err != nil {
			return MatrixQuota{}, err
		}
		return quota, publish(ctx, tx, actor.TenantID, nil, nil, "tenant.matrix_quota", actor.TenantID, "updated")
	})
}
