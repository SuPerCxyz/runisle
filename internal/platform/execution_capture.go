package platform

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/nativeguest"
	"runisle/internal/runtime"
)

func (s *Service) reserveExecutionOutput(ctx context.Context, tx pgx.Tx, a Actor, b sandboxRecord, id string) error {
	if b.ProviderKind != runtime.NativeKind || b.ParentTestOperation != nil {
		return nil
	}
	c := s.configuredRuntime(a.TenantID, b.RuntimeInstanceID, b.TemplateRevisionID)
	if c == nil || !c.executionOutputEnabled() {
		return nil
	}
	if _, ok := c.Provider.(runtime.ExecutionOutputReader); !ok {
		return Unsupported("The output-enabled Native Host is unavailable.")
	}
	quota, err := lockStorageBudget(ctx, tx, a.TenantID)
	if err != nil {
		return err
	}
	if err = reserveStorageBytes(ctx, tx, a.TenantID, quota, 2*nativeguest.MaxExecutionStream, false); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "INSERT INTO runtime_execution_outputs(tenant_id,execution_id) VALUES($1,$2)", a.TenantID, id)
	return err
}

type streamProgress struct {
	stream   string
	offset   int
	cut, end bool
}

// The Guest owns process lifetime. A poll never runs or replays a command.
// Each committed prefix is fenced by the worker lease and its exact offset.
func (s *Service) collectStream(ctx context.Context, job *claim, work runtimeWork, r runtime.ExecutionOutputReader, progress *streamProgress) error {
	id, tenant := work.Payload.ExecutionID, work.Actor.TenantID
	for !progress.end {
		q, stop := context.WithTimeout(ctx, 4*time.Second)
		p, err := r.ExecutionOutput(q, work.Sandbox.ref(), id, progress.stream, progress.offset)
		stop()
		if err != nil {
			return err
		}
		if p.Tag != id || p.Stream != progress.stream || p.Offset != progress.offset || len(p.Data) > nativeguest.OutputChunk || p.Offset > nativeguest.MaxExecutionStream-len(p.Data) {
			return conflicts("OUTPUT_UNVERIFIED", "Invalid Guest output receipt.")
		}
		if len(p.Data) == 0 && !p.End && p.Truncated == progress.cut {
			return nil
		}
		err = s.transaction(ctx, func(tx pgx.Tx) error {
			if _, err := lockOperationLease(ctx, tx, job); err != nil {
				return err
			}
			stmt := `UPDATE runtime_execution_outputs SET out_size=$4,out_cut=out_cut OR $5,out_end=$6
      WHERE tenant_id=$1 AND execution_id=$2 AND out_size=$3 AND NOT out_end AND NOT purged`
			if p.Stream == "stderr" {
				stmt = `UPDATE runtime_execution_outputs SET err_size=$4,err_cut=err_cut OR $5,err_end=$6
      WHERE tenant_id=$1 AND execution_id=$2 AND err_size=$3 AND NOT err_end AND NOT purged`
			}
			tag, err := tx.Exec(ctx, stmt, tenant, id, p.Offset, p.Offset+len(p.Data), p.Truncated, p.End)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return errLeaseLost
			}
			if len(p.Data) > 0 {
				_, err = tx.Exec(ctx, `INSERT INTO runtime_execution_chunks(tenant_id,execution_id,stream,start_byte,data) VALUES($1,$2,$3,$4,$5)`, tenant, id, p.Stream, p.Offset, p.Data)
			}
			return err
		})
		if err != nil {
			return err
		}
		progress.offset += len(p.Data)
		progress.end, progress.cut = p.End, p.Truncated
		if len(p.Data) < nativeguest.OutputChunk {
			return nil
		}
	}
	return nil
}

func (s *Service) runCaptured(ctx, runCtx context.Context, job *claim, provider runtime.Provider, w runtimeWork, cancel *atomic.Bool) runtimeResult {
	reader, ok := provider.(runtime.ExecutionOutputReader)
	if !ok {
		return runtimeResult{Problem: Unsupported("The output-enabled Host is unavailable."), ExecState: "failed"}
	}
	done := make(chan runtimeResult, 1)
	go func(work runtimeWork) { done <- executeOnRuntime(ctx, runCtx, provider, work, cancel) }(w)
	poll := func(ctx context.Context) {
		for i := range w.Output {
			if !w.Output[i].end {
				_ = s.collectStream(ctx, job, w, reader, &w.Output[i])
			}
		}
	}
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			poll(ctx)
		case result := <-done:
			if w.Dispatch || w.ExecDispatched {
				// A transport interruption must not replay the execution or turn a
				// partial prefix into EOF. Bound final drain independently of runCtx.
				final, stop := context.WithTimeout(ctx, 15*time.Second)
				defer stop()
				for retry := 0; retry < 3 && final.Err() == nil; retry++ {
					if retry > 0 {
						select {
						case <-final.Done():
							continue
						case <-time.After(150 * time.Millisecond):
						}
					}
					poll(final)
					if w.Output[0].end && w.Output[1].end {
						break
					}
				}
				if (!w.Output[0].end || !w.Output[1].end) && result.Execution != nil {
					result.Execution.Truncated = true
				}
			}
			return result
		}
	}
}

func (s *Service) expireExecutionOutput(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `WITH expired AS MATERIALIZED (
 SELECT x.tenant_id,x.execution_id FROM runtime_execution_outputs x
 JOIN runtime_executions e ON (x.tenant_id,x.execution_id)=(e.tenant_id,e.id)
 JOIN operations o ON (o.tenant_id,o.id)=(e.tenant_id,e.operation_id)
 WHERE NOT x.purged AND o.completed_at<=statement_timestamp()-interval '24 hours'
 ORDER BY o.completed_at LIMIT 16 FOR UPDATE OF x SKIP LOCKED
 ), removed AS (DELETE FROM runtime_execution_chunks c USING expired x
 WHERE (c.tenant_id,c.execution_id)=(x.tenant_id,x.execution_id)),
 previews AS (UPDATE runtime_executions e SET stdout='',stderr='' FROM expired x
 WHERE (e.tenant_id,e.id)=(x.tenant_id,x.execution_id))
 UPDATE runtime_execution_outputs o SET purged=true FROM expired x
 WHERE (o.tenant_id,o.execution_id)=(x.tenant_id,x.execution_id)`)
	return err
}
