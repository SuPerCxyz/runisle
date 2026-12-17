package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

type Command struct {
	Console    bool
	Actor      Actor
	RequestID  string
	Key        string
	test       *testRuntimeCommand
	auditActor string
	fetchScope string
}

func mutate[T any](ctx context.Context, s *Service, cmd Command, action string, input any,
	authorize func(pgx.Tx, Actor) error, apply func(pgx.Tx, Actor) (T, error)) (T, error) {
	var result T
	if strings.TrimSpace(cmd.Key) == "" || utf8.RuneCountInString(cmd.Key) > 128 {
		return result, Invalid("A valid Idempotency-Key is required.")
	}
	request, err := json.Marshal(input)
	if err != nil {
		return result, err
	}
	hash := sha256.Sum256(request)
	err = s.transaction(ctx, func(tx pgx.Tx) error {
		if cmd.test != nil {
			state, err := lockOperationLease(ctx, tx, cmd.test.claim)
			if err != nil {
				return err
			}
			if state == "cancel_requested" {
				return context.Canceled
			}
		}
		actor, err := currentActor(ctx, tx, cmd.Actor)
		if err != nil {
			return err
		}
		if cmd.test != nil && actor.Role != "admin" {
			return Forbidden()
		}
		if err := authorize(tx, actor); err != nil {
			return err
		}
		args := []any{actor.TenantID, actor.UserID, action, cmd.Key}
		tag, err := tx.Exec(ctx, `INSERT INTO idempotency_keys(tenant_id,user_id,action,idempotency_key,request_hash)
			VALUES ($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`, append(args, hash[:])...)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			var storedHash []byte
			var response json.RawMessage
			if err := tx.QueryRow(ctx, `SELECT request_hash,response FROM idempotency_keys
				WHERE tenant_id=$1 AND user_id=$2 AND action=$3 AND idempotency_key=$4`, args...).Scan(&storedHash, &response); err != nil {
				return err
			}
			if !bytes.Equal(storedHash, hash[:]) {
				return conflicts("IDEMPOTENCY_CONFLICT", "This key is already bound to a different request.")
			}
			if err := json.Unmarshal(response, &result); err != nil {
				return err
			}
			// Creation has no target ID to authorize before looking up its receipt.
			// Never return an earlier project body once ordinary access is closed.
			if project, ok := any(result).(Project); ok {
				return lockProjectRead(ctx, tx, actor, project.ID)
			}
			return nil
		}
		result, err = apply(tx, actor)
		if err != nil {
			return err
		}
		response, err := json.Marshal(result)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE idempotency_keys SET response=$5
			WHERE tenant_id=$1 AND user_id=$2 AND action=$3 AND idempotency_key=$4`, append(args, response)...)
		return err
	})
	return result, err
}

func audit(ctx context.Context, tx pgx.Tx, cmd Command, action, resourceID, outcome string) error {
	actor := cmd.auditActor
	if actor == "" {
		actor = cmd.Actor.UserID
	}
	_, err := tx.Exec(ctx, `INSERT INTO audit_logs(tenant_id,id,actor_id,action,resource_id,request_id,outcome)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`, cmd.Actor.TenantID, NewID("audit"), actor, action, resourceID, cmd.RequestID, outcome)
	return err
}

func publish(ctx context.Context, tx pgx.Tx, tenantID string, projectID, operationID *string, kind, resourceID, state string) error {
	var sequence int64
	err := tx.QueryRow(ctx, `INSERT INTO tenant_event_sequences(tenant_id,last_sequence) VALUES ($1,1)
		ON CONFLICT(tenant_id) DO UPDATE SET last_sequence=tenant_event_sequences.last_sequence+1
		RETURNING last_sequence`, tenantID).Scan(&sequence)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO event_outbox(tenant_id,sequence,project_id,operation_id,kind,resource_id,state)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`, tenantID, sequence, projectID, operationID, kind, resourceID, state)
	return err
}

func record(ctx context.Context, tx pgx.Tx, cmd Command, projectID, operationID *string, action, resourceID, state string) error {
	if err := audit(ctx, tx, cmd, action, resourceID, state); err != nil {
		return err
	}
	return publish(ctx, tx, cmd.Actor.TenantID, projectID, operationID, action, resourceID, state)
}

func visibleError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return NotFound()
	}
	return err
}

func requireAdmin(_ pgx.Tx, actor Actor) error {
	if actor.Role != "admin" {
		return Forbidden()
	}
	return nil
}
