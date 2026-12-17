package platform

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"strconv"
	"strings"

	"runisle/internal/nativeguest"
)

// Cursors describe a byte position, not an authorization grant. Every page is
// selected with the current principal, project and private workspace rights.
type ExecutionPage struct {
	Stream     string `json:"stream"`
	Offset     int    `json:"offset"`
	Data       string `json:"data_base64"`
	Size       int    `json:"size_bytes"`
	Next       string `json:"next_cursor"`
	EOF        bool   `json:"eof"`
	Truncated  bool   `json:"truncated"`
	Incomplete bool   `json:"incomplete"`
}

func executionCursor(a Actor, id, stream string, offset int) string {
	pos := strconv.Itoa(offset)
	sum := sha256.Sum256([]byte(strings.Join([]string{"execution/v1", a.TenantID, a.UserID, id, stream, pos}, "\x00")))
	return pos + "." + base64.RawURLEncoding.EncodeToString(sum[:])
}

const visibleExecution = ` FROM runtime_executions e
 JOIN operations o ON e.tenant_id=o.tenant_id AND e.operation_id=o.id
 JOIN runtime_sandboxes own ON own.tenant_id=e.tenant_id AND own.id=e.sandbox_id
 LEFT JOIN workspaces w ON (w.tenant_id,w.id)=(own.tenant_id,own.workspace_id)
 LEFT JOIN runtime_execution_outputs x ON (x.tenant_id,x.execution_id)=(e.tenant_id,e.id)
 WHERE sandbox_principal(own)=$2 AND e.tenant_id=$1 AND e.id=$4 AND ($5='' OR e.sandbox_id=$5)
 AND (own.workspace_id IS NULL OR w.id IS NOT NULL) AND ` + readPrivateWorkspace + ` AND ` + readOperationPermission

const outputMode = `CASE WHEN x.execution_id IS NULL THEN 'legacy'
 WHEN x.purged OR o.completed_at<=statement_timestamp()-interval '24 hours' THEN 'expired' ELSE 'live' END`

func (s *Service) GetExecutionPage(ctx context.Context, a Actor, box, id, stream, cursor string, limit int) (Execution, error) {
	if (stream != "stdout" && stream != "stderr") || limit < 1 || limit > nativeguest.OutputChunk || !ValidID(id) || box != "" && !ValidID(box) {
		return Execution{}, Invalid("Select stdout or stderr and a byte limit from 1 through 262144.")
	}
	page := ExecutionPage{Stream: stream}
	if cursor != "" {
		pos, _, _ := strings.Cut(cursor, ".")
		start, err := strconv.Atoi(pos)
		if err != nil || start < 0 || start > nativeguest.MaxExecutionStream || cursor != executionCursor(a, id, stream, start) {
			return Execution{}, Invalid("The cursor is not valid for this execution and stream.")
		}
		page.Offset = start
	}
	// The header and chunk range must describe the same committed prefix.
	var e Execution
	var length int
	var end, dispatched bool
	var data []byte
	err := s.pool.QueryRow(ctx, `SELECT `+executionFields+`,e.dispatched,
  coalesce(CASE WHEN $6='stdout' THEN x.out_size ELSE x.err_size END,0),
  coalesce(CASE WHEN $6='stdout' THEN x.out_end ELSE x.err_end END,false),
  coalesce(CASE WHEN $6='stdout' THEN x.out_cut ELSE x.err_cut END,false),
  CASE WHEN (`+outputMode+`)='live' THEN
   (SELECT string_agg(substring(c.data FROM greatest(1,$7-c.start_byte+1) FOR least(octet_length(c.data)+c.start_byte,$8)-greatest(c.start_byte,$7)),''::bytea ORDER BY c.start_byte)
    FROM runtime_execution_chunks c WHERE c.tenant_id=e.tenant_id AND c.execution_id=e.id AND c.stream=$6
    AND c.start_byte<$8 AND c.start_byte+octet_length(c.data)>$7) END`+visibleExecution,
		a.TenantID, a.UserID, a.Role, id, box, stream, page.Offset, page.Offset+limit).
		Scan(&e.ID, &e.OperationID, &e.State, &e.ExitCode, &e.OperationState, &e.ErrorCode, &e.OutputMode, &e.Truncated, &dispatched, &length, &end, &page.Truncated, &data)
	if err != nil {
		return Execution{}, visibleError(err)
	}
	if e.OutputMode == "legacy" {
		return Execution{}, Unsupported("This execution has bounded text only. Omit output_stream to read it.")
	}
	if e.OutputMode == "expired" {
		return Execution{}, &Error{Code: "EXECUTION_OUTPUT_EXPIRED", Status: 410, Message: "Execution output retention has elapsed."}
	}
	if page.Offset > length || len(data) != min(limit, length-page.Offset) {
		return Execution{}, conflicts("OUTPUT_UNVERIFIED", "The recorded output prefix could not be verified.")
	}
	e.Outcome = executionOutcome(e)
	terminal := e.State != "pending" && e.State != "running"
	page.Size = len(data)
	page.Data = base64.StdEncoding.EncodeToString(data)
	page.Next = executionCursor(a, id, stream, page.Offset+page.Size)
	page.Incomplete = terminal && dispatched && !end
	page.EOF = terminal && !page.Incomplete && page.Offset+page.Size == length
	e.Page = &page
	return e, nil
}
