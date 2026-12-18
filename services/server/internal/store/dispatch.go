package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"tinadec.dev/denv/server/internal/protocol"
)

const DispatchSchema = `CREATE TABLE IF NOT EXISTS agent_dispatches (
	id TEXT PRIMARY KEY, channel_id TEXT NOT NULL,
	message_id TEXT NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
	runtime TEXT NOT NULL, target_id TEXT NOT NULL, target_name TEXT NOT NULL,
	space_id TEXT NOT NULL, node_id TEXT NOT NULL, prompt TEXT NOT NULL,
	parent_execution_id TEXT, requested_tool TEXT, workspace_hint TEXT,
	execution_id TEXT NOT NULL UNIQUE, status TEXT NOT NULL DEFAULT 'pending',
	attempts INTEGER NOT NULL DEFAULT 0, error_code TEXT NOT NULL DEFAULT '',
	next_retry_at BIGINT NOT NULL DEFAULT 0, updated_at BIGINT NOT NULL, created_at BIGINT NOT NULL,
	UNIQUE (message_id, runtime, target_id)
)`

const DispatchDueIndex = `CREATE INDEX IF NOT EXISTS idx_dispatch_due ON agent_dispatches(status, next_retry_at)`

const InsertDispatch = `INSERT INTO agent_dispatches
	(id,channel_id,message_id,runtime,target_id,target_name,space_id,node_id,prompt,
	 parent_execution_id,requested_tool,workspace_hint,execution_id,updated_at,created_at)
	VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`

const (
	RuntimeOffice = "office"
	RuntimeWorker = "worker"
)

// Dispatch stores the original request independently of subsequent message edits.
type Dispatch struct {
	protocol.AgentDispatchDto
	ChannelID, SpaceID, NodeID, Prompt              string
	Disabled                                        bool // Preflight only, rechecked by the runtime at handoff.
	ParentExecutionID, RequestedTool, WorkspaceHint *string
}

func (d Dispatch) Args(m MessageRecord) []any {
	return []any{d.ID, m.ChannelID, m.ID, d.Runtime, d.TargetID, d.TargetName, d.SpaceID, d.NodeID, m.BodyText,
		d.ParentExecutionID, d.RequestedTool, d.WorkspaceHint, d.ExecutionID, m.CreatedAt, m.CreatedAt}
}

func NewExecutionID(runtime string) string {
	if runtime == RuntimeOffice {
		return protocol.NewID("dsp_")
	}
	return protocol.NewID(protocol.IdPrefixTaskExecution)
}

type DispatchQueue struct{ db *sql.DB }

type DispatchPolicy struct {
	SpaceID, Mode string
	Allowed       []string
	Members       map[string]string
}

func (q *DispatchQueue) Policy(ctx context.Context, conv protocol.ConversationDto) (DispatchPolicy, error) {
	var p DispatchPolicy
	var allowed string
	err := q.db.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(space_id,''),channel_id), companion_policy, allowed_companion_ids_json
		FROM conversations WHERE channel_id=$1 AND id=$2`, conv.ChannelID, conv.ID).Scan(&p.SpaceID, &p.Mode, &allowed)
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal([]byte(allowed), &p.Allowed); err != nil {
		return p, err
	}
	if conv.Kind != protocol.ConversationKindAgentDM && p.Mode != "allowlist" {
		return p, nil
	}
	rows, err := q.db.QueryContext(ctx, `SELECT member_id, member_kind FROM conversation_members
		WHERE conversation_id=$1 AND member_kind IN ('agent','companion')`, conv.ID)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	p.Members = make(map[string]string)
	for rows.Next() {
		var id, kind string
		if err := rows.Scan(&id, &kind); err != nil {
			return p, err
		}
		p.Members[id] = kind
	}
	return p, rows.Err()
}

func NewDispatchQueue(db *sql.DB) *DispatchQueue { return &DispatchQueue{db: db} }
func (q *DispatchQueue) Close() error            { return q.db.Close() }

// Both drivers accept numbered placeholders. Keep their first occurrences in order.
func (q *DispatchQueue) Due(ctx context.Context, now int64) ([]string, error) {
	rows, err := q.db.QueryContext(ctx, `SELECT id FROM agent_dispatches
		WHERE status IN ('pending','retrying','dispatching') AND next_retry_at <= $1
		ORDER BY next_retry_at, created_at LIMIT 64`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (q *DispatchQueue) Claim(ctx context.Context, id string, now int64) (Dispatch, error) {
	var d Dispatch
	err := q.db.QueryRowContext(ctx, `UPDATE agent_dispatches SET status='dispatching', attempts=attempts+1,
		updated_at=$1, next_retry_at=$2, error_code=''
		WHERE id=$3 AND status IN ('pending','retrying','dispatching') AND next_retry_at <= $1
		RETURNING channel_id,message_id,runtime,target_id,target_name,space_id,node_id,prompt,
		parent_execution_id,requested_tool,workspace_hint,execution_id,attempts`, now, now+60000, id).Scan(
		&d.ChannelID, &d.MessageID, &d.Runtime, &d.TargetID, &d.TargetName, &d.SpaceID, &d.NodeID, &d.Prompt,
		&d.ParentExecutionID, &d.RequestedTool, &d.WorkspaceHint, &d.ExecutionID, &d.Attempts)
	d.ID = id
	return d, err
}

func (q *DispatchQueue) FinishClaim(ctx context.Context, d Dispatch, status protocol.AgentDispatchStatus, code string, next, now int64) error {
	_, err := q.db.ExecContext(ctx, `UPDATE agent_dispatches SET status=$1, error_code=$2, next_retry_at=$3, updated_at=$4
		WHERE execution_id=$5 AND attempts=$6 AND status='dispatching'`, string(status), code, next, now, d.ExecutionID, d.Attempts)
	return err
}

// A fast Office reply may arrive before FinishClaim. Terminal states always win.
func (q *DispatchQueue) OfficeEvent(ctx context.Context, executionID string, status protocol.AgentDispatchStatus, code string, now int64) error {
	_, err := q.db.ExecContext(ctx, `UPDATE agent_dispatches SET status=$1, error_code=$2, next_retry_at=0, updated_at=$3
		WHERE runtime='office' AND execution_id=$4 AND status IN ('dispatching','queued','running','awaiting_approval')`,
		string(status), code, now, executionID)
	return err
}

// Reserve the handoff before writing to the socket. Once a write is possible,
// losing the server cannot safely be treated as an undelivered request.
func (q *DispatchQueue) ReserveOffice(ctx context.Context, executionID string, now int64) error {
	res, err := q.db.ExecContext(ctx, `UPDATE agent_dispatches SET status='queued', updated_at=$1, next_retry_at=0
		WHERE runtime='office' AND execution_id=$2 AND status='dispatching'`, now, executionID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrConflict
	}
	return err
}

// Reconcile handoffs whose bridge process vanished. Another server may still
// own a live socket, so renew live leases before expiring orphaned executions.
func (q *DispatchQueue) SweepOffice(ctx context.Context, active []string, now int64) error {
	if len(active) > 0 {
		args := []any{now + 60000}
		params := make([]string, len(active))
		for i, id := range active {
			args = append(args, id)
			params[i] = fmt.Sprintf("$%d", i+2)
		}
		if _, err := q.db.ExecContext(ctx, `UPDATE agent_dispatches SET next_retry_at=$1
			WHERE runtime='office' AND status IN ('queued','running','awaiting_approval')
			AND execution_id IN (`+strings.Join(params, ",")+`)`, args...); err != nil {
			return err
		}
	}
	const replied = `EXISTS (SELECT 1 FROM messages m JOIN messages original ON original.id=d.message_id
		WHERE m.conversation_id=original.conversation_id AND m.sender_id=d.target_id AND m.sender_kind='agent'
		AND m.client_msg_id='ob_' || d.execution_id)`
	_, err := q.db.ExecContext(ctx, `UPDATE agent_dispatches AS d SET
		status=CASE WHEN `+replied+` THEN 'completed' ELSE 'failed' END,
		error_code=CASE WHEN `+replied+` THEN '' ELSE 'office_interrupted' END, updated_at=$1
		WHERE runtime='office' AND status IN ('queued','running','awaiting_approval') AND next_retry_at <= $1 AND updated_at <= $2`, now, now-60000)
	return err
}

// Worker executions already persist their lifecycle, including offline replay and approval.
// Reading it directly avoids a second, potentially stale copy of the status.
func (q *DispatchQueue) List(ctx context.Context, channelID string, ids ...string) ([]protocol.AgentDispatchDto, error) {
	items := []protocol.AgentDispatchDto{}
	if len(ids) == 0 {
		return items, nil
	}
	args := []any{channelID}
	params := make([]string, len(ids))
	for i, id := range ids {
		args = append(args, id)
		params[i] = fmt.Sprintf("$%d", i+2)
	}
	rows, err := q.db.QueryContext(ctx, `SELECT d.id,d.message_id,d.target_id,d.target_name,d.runtime,
		COALESCE(e.status,d.status),d.execution_id,d.attempts,CASE WHEN e.id IS NULL THEN d.error_code ELSE COALESCE(e.error_code,'') END,
		CASE WHEN d.status='retrying' AND e.id IS NULL THEN d.next_retry_at ELSE 0 END,
		CASE WHEN e.updated_at > d.updated_at THEN e.updated_at ELSE d.updated_at END
		FROM agent_dispatches d LEFT JOIN task_executions e ON d.runtime='worker' AND e.id=d.execution_id AND e.channel_id=d.channel_id
		WHERE d.channel_id=$1 AND d.message_id IN (`+strings.Join(params, ",")+`) ORDER BY d.created_at,d.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item protocol.AgentDispatchDto
		if err := rows.Scan(&item.ID, &item.MessageID, &item.TargetID, &item.TargetName, &item.Runtime, &item.Status,
			&item.ExecutionID, &item.Attempts, &item.ErrorCode, &item.NextRetryAt, &item.UpdatedAt); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// Compare the previous execution ID so two retries cannot start two executions.
func (q *DispatchQueue) Retry(ctx context.Context, d protocol.AgentDispatchDto, now int64) error {
	res, err := q.db.ExecContext(ctx, `UPDATE agent_dispatches SET execution_id=$1, status='pending', attempts=0,
		error_code='', next_retry_at=0, updated_at=$2 WHERE id=$3 AND execution_id=$4 AND message_id=$5
		AND (status='failed' OR EXISTS(SELECT 1 FROM task_executions WHERE id=$4 AND status='failed'))`,
		NewExecutionID(d.Runtime), now, d.ID, d.ExecutionID, d.MessageID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrConflict
	}
	return err
}

func (q *DispatchQueue) ExistingMessage(ctx context.Context, channelID, convID, senderID, clientID string) (string, error) {
	var id string
	err := q.db.QueryRowContext(ctx, `SELECT id FROM messages WHERE channel_id=$1 AND conversation_id=$2 AND sender_id=$3 AND client_msg_id=$4`,
		channelID, convID, senderID, clientID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}
