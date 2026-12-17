package platform

import (
	"context"
	"strconv"
	"time"
)

type Event struct {
	Sequence    int64     `json:"sequence"`
	ProjectID   *string   `json:"project_id,omitempty"`
	OperationID *string   `json:"operation_id,omitempty"`
	Kind        string    `json:"kind"`
	ResourceID  string    `json:"resource_id"`
	State       string    `json:"state"`
	CreatedAt   time.Time `json:"created_at"`
}

type SandboxEvent struct {
	ID          string    `json:"event_id"`
	OccurredAt  time.Time `json:"occurred_at"`
	Type        string    `json:"type"`
	Message     string    `json:"message"`
	OperationID *string   `json:"operation_id,omitempty"`
}

type SandboxEventPage struct {
	Items      []SandboxEvent `json:"items"`
	NextCursor *string        `json:"next_cursor"`
}

func (s *Service) SandboxEvents(ctx context.Context, actor Actor, id, cursor string, limit int) (SandboxEventPage, error) {
	return s.sandboxEventPage(ctx, actor, id, cursor, limit, "", nil)
}

// Only server-authored lifecycle and execution transitions can be exposed as
// redacted logs. Never copy free-form Guest output or request payloads.
func (s *Service) SandboxLogs(ctx context.Context, actor Actor, id, source, since, cursor string, limit int) (SandboxEventPage, error) {
	if source != "execution" && source != "lifecycle" {
		return SandboxEventPage{}, Unsupported("The selected Guest or Host log stream is unavailable.")
	}
	var from *time.Time
	if since != "" {
		value, err := time.Parse(time.RFC3339Nano, since)
		if err != nil {
			return SandboxEventPage{}, Invalid("Invalid log start time.")
		}
		from = &value
	}
	return s.sandboxEventPage(ctx, actor, id, cursor, limit, source, from)
}

func (s *Service) sandboxEventPage(ctx context.Context, actor Actor, id, cursor string, limit int, source string, from *time.Time) (SandboxEventPage, error) {
	if limit < 1 || limit > 200 {
		return SandboxEventPage{}, Invalid("Invalid event page size.")
	}
	var after int64
	if cursor != "" {
		sequence, err := strconv.ParseInt(cursor, 10, 64)
		if err != nil || sequence < 1 || strconv.FormatInt(sequence, 10) != cursor {
			return SandboxEventPage{}, Invalid("Invalid event cursor.")
		}
		after = sequence
	}
	if _, err := readSandbox(ctx, s.pool, actor, id, false); err != nil {
		return SandboxEventPage{}, err
	}
	rows, err := s.pool.Query(ctx, `SELECT e.sequence,e.created_at,CASE WHEN $7::text='' THEN e.kind
			ELSE COALESCE(o.kind,e.kind) END,e.state,e.operation_id
		FROM runtime_sandboxes b JOIN projects p ON (p.tenant_id,p.id)=(b.tenant_id,b.project_id)
		LEFT JOIN workspaces w ON (w.tenant_id,w.id)=(b.tenant_id,b.workspace_id)
		JOIN event_outbox e ON (e.tenant_id,e.project_id)=(b.tenant_id,b.project_id)
		LEFT JOIN operations o ON (o.tenant_id,o.id)=(e.tenant_id,e.operation_id)
		WHERE b.tenant_id=$1 AND b.id=$4 AND p.state<>'deleted' AND `+readProjectPermission+` AND `+readPrivateWorkspace+`
		AND e.sequence>$5 AND (
			(e.operation_id IS NULL AND e.resource_id=b.id AND e.kind LIKE 'sandbox.%')
			OR (e.operation_id IS NOT NULL AND o.kind LIKE 'sandbox.%' AND o.payload->>'sandbox_id'=b.id
				AND (o.user_id=$2 OR $3::text='admin'))
		 ) AND ($8::timestamptz IS NULL OR e.created_at>=$8)
		AND ($7='' OR ($7='execution' AND o.kind='sandbox.exec') OR
			($7='lifecycle' AND coalesce(o.kind,e.kind) IN
			('sandbox.create','sandbox.start','sandbox.stop','sandbox.reboot','sandbox.extend_ttl','sandbox.pause','sandbox.resume','sandbox.hibernate_e2b','sandbox.resume_e2b','sandbox.policy_e2b',
			'sandbox.hibernate_native','sandbox.restore_native','sandbox.restore_native_explicit','sandbox.capture_native',
			'sandbox.kill','sandbox.destroy','sandbox.expire','sandbox.connect','sandbox.reconcile','sandbox.lifecycle_policy')))
		ORDER BY e.sequence LIMIT $6`, actor.TenantID, actor.UserID, actor.Role, id, after, limit+1, source, from)
	if err != nil {
		return SandboxEventPage{}, err
	}
	defer rows.Close()
	page := SandboxEventPage{Items: make([]SandboxEvent, 0, limit)}
	var last int64
	for rows.Next() {
		if len(page.Items) == limit {
			next := strconv.FormatInt(last, 10)
			page.NextCursor = &next
			break
		}
		var event SandboxEvent
		if err := rows.Scan(&last, &event.OccurredAt, &event.Type, &event.Message, &event.OperationID); err != nil {
			return SandboxEventPage{}, err
		}
		event.ID = "event-" + strconv.FormatInt(last, 10)
		page.Items = append(page.Items, event)
	}
	return page, rows.Err()
}

func (s *Service) Events(ctx context.Context, actor Actor, after int64) ([]Event, error) {
	if after < 0 {
		return nil, Invalid("Invalid event cursor.")
	}
	rows, err := s.pool.Query(ctx, `SELECT e.sequence,e.project_id,e.operation_id,e.kind,e.resource_id,e.state,e.created_at
		FROM event_outbox e WHERE e.tenant_id=$1 AND e.sequence>$4
		AND ($3='admin' OR e.kind NOT LIKE 'sandbox.%' OR EXISTS (
            SELECT 1 FROM runtime_sandboxes b WHERE b.tenant_id=e.tenant_id AND sandbox_principal(b)=$2
            AND b.id=CASE
              WHEN e.kind IN ('sandbox.file.download','sandbox.file.download.read') THEN
                 (SELECT x.sandbox_id FROM runtime_file_exports x WHERE x.tenant_id=e.tenant_id AND x.id=e.resource_id AND x.owner_id=$2)
              WHEN e.kind='sandbox.debug.start' THEN
                 (SELECT d.sandbox_id FROM runtime_debug_sessions d WHERE d.tenant_id=e.tenant_id AND d.id=e.resource_id AND d.owner_id=$2)
              ELSE e.resource_id END))
        AND NOT EXISTS (SELECT 1 FROM agent_tasks t WHERE t.tenant_id=e.tenant_id AND t.id=e.resource_id AND t.owner_id<>$2)
		AND NOT EXISTS (SELECT 1 FROM agent_runs r JOIN agent_tasks t ON (t.tenant_id,t.id)=(r.tenant_id,r.task_id)
			WHERE r.tenant_id=e.tenant_id AND r.id=e.resource_id AND t.owner_id<>$2)
		AND NOT EXISTS(SELECT 1 FROM workspaces w WHERE w.tenant_id=e.tenant_id AND w.private_owner_id<>$2 AND w.id=e.resource_id)
		AND NOT EXISTS(SELECT 1 FROM runtime_sandboxes b JOIN workspaces w ON (w.tenant_id,w.id)=(b.tenant_id,b.workspace_id)
			WHERE b.tenant_id=e.tenant_id AND b.id=e.resource_id AND w.private_owner_id<>$2)
		AND NOT EXISTS(SELECT 1 FROM workspace_checkpoints c JOIN workspaces w ON (w.tenant_id,w.id)=(c.tenant_id,c.workspace_id)
			WHERE c.tenant_id=e.tenant_id AND c.id=e.resource_id AND w.private_owner_id<>$2)
		AND (
			(e.operation_id IS NOT NULL AND EXISTS (SELECT 1 FROM operations o WHERE o.tenant_id=e.tenant_id AND o.id=e.operation_id AND `+readOperationPermission+`)) OR
			(e.operation_id IS NULL AND e.project_id IS NOT NULL AND EXISTS (SELECT 1 FROM projects p
				WHERE p.tenant_id=e.tenant_id AND p.id=e.project_id AND `+readProjectPermission+`)) OR
			(e.operation_id IS NULL AND e.project_id IS NULL AND $3='admin')
		) ORDER BY e.sequence LIMIT 100`, actor.TenantID, actor.UserID, actor.Role, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := make([]Event, 0)
	for rows.Next() {
		var event Event
		if err := rows.Scan(&event.Sequence, &event.ProjectID, &event.OperationID, &event.Kind, &event.ResourceID, &event.State, &event.CreatedAt); err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

type AuditEntry struct {
	ID         string    `json:"audit_id"`
	ActorID    string    `json:"actor_id"`
	Action     string    `json:"action"`
	ResourceID string    `json:"resource_id"`
	RequestID  string    `json:"request_id"`
	Outcome    string    `json:"outcome"`
	CreatedAt  time.Time `json:"created_at"`
}

type AuditPage struct {
	Items      []AuditEntry `json:"items"`
	NextCursor *string      `json:"next_cursor"`
}

type OperationCount struct {
	State string
	Count int64
}

func (s *Service) OperationCounts(ctx context.Context, actor Actor) ([]OperationCount, error) {
	if actor.Role != "admin" {
		return nil, Forbidden()
	}
	rows, err := s.pool.Query(ctx, `SELECT status,count(*) FROM operations WHERE tenant_id=$1 GROUP BY status ORDER BY status`, actor.TenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var counts []OperationCount
	for rows.Next() {
		var count OperationCount
		if err := rows.Scan(&count.State, &count.Count); err != nil {
			return nil, err
		}
		counts = append(counts, count)
	}
	return counts, rows.Err()
}

func (s *Service) Audit(ctx context.Context, actor Actor, cursor string, limit int) (AuditPage, error) {
	if actor.Role != "admin" {
		return AuditPage{}, Forbidden()
	}
	if limit < 1 || limit > 200 || (cursor != "" && !ValidID(cursor)) {
		return AuditPage{}, Invalid("Invalid audit filters.")
	}
	rows, err := s.pool.Query(ctx, `SELECT id,actor_id,action,resource_id,request_id,outcome,created_at
		FROM audit_logs WHERE tenant_id=$1 AND ($2='' OR (created_at,id)<(
			SELECT created_at,id FROM audit_logs WHERE tenant_id=$1 AND id=$2))
		ORDER BY created_at DESC,id DESC LIMIT $3`, actor.TenantID, cursor, limit+1)
	if err != nil {
		return AuditPage{}, err
	}
	defer rows.Close()
	page := AuditPage{Items: make([]AuditEntry, 0, limit)}
	for rows.Next() {
		if len(page.Items) == limit {
			next := page.Items[len(page.Items)-1].ID
			page.NextCursor = &next
			break
		}
		var entry AuditEntry
		if err := rows.Scan(&entry.ID, &entry.ActorID, &entry.Action, &entry.ResourceID, &entry.RequestID, &entry.Outcome, &entry.CreatedAt); err != nil {
			return AuditPage{}, err
		}
		page.Items = append(page.Items, entry)
	}
	return page, rows.Err()
}
