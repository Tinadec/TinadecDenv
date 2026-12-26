package store

import (
	"context"
	"database/sql"
	"errors"

	"tinadec.dev/denv/server/internal/protocol"
)

// Office companions are scoped to a space, not protocol agent profiles.
const ConversationCompanion protocol.PrincipalKind = "companion"

var ErrConversationMemberDenied = errors.New("store: conversation member unavailable in this scope")

// Shared eligibility for grants and connectors, including on legacy databases.
const GroupTarget = `c.kind IN ('group', 'announcement')`
const ActiveGroupTarget = GroupTarget + ` AND c.archived = 0`
const ActiveGroupLookup = `SELECT 1 FROM conversations c WHERE c.channel_id = $1 AND c.id = $2 AND ` + ActiveGroupTarget

// An existing archived grant may be retained, but not added back after revocation.
const GuestGroupLookup = `SELECT 1 FROM conversations c WHERE c.channel_id = $1 AND c.id = $2 AND ` + GroupTarget + ` AND (
	c.archived = 0 OR EXISTS (SELECT 1 FROM permission_grants p
		WHERE p.channel_id = c.channel_id AND p.subject_kind = 'user' AND p.subject_id = $3
			AND p.resource_kind = 'conversation' AND p.resource_id = c.id))`

func CheckConversationTarget(row interface{ Scan(...any) error }) error {
	var found int
	err := row.Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConversationMemberDenied
	}
	return err
}

const GuestVisibilityQuery = `SELECT resource_kind, resource_id,
	resource_kind <> 'conversation' OR EXISTS (SELECT 1 FROM conversations c
		WHERE c.channel_id = p.channel_id AND c.id = p.resource_id AND ` + GroupTarget + `)
	FROM permission_grants p
	WHERE channel_id = $1 AND subject_kind = 'user' AND subject_id = $2
		AND resource_kind IN ('conversation', 'work_item', 'milestone')`

// InsertConversationDeletions snapshots CanReadConversationForMember under the
// group lock, before grants and members disappear. Guest cursors survive revocation.
const InsertConversationDeletions = `INSERT INTO conversation_deletions (channel_id, user_id, conversation_id)
	SELECT c.channel_id, cm.user_id, c.id
	FROM conversations c JOIN channel_members cm ON cm.channel_id = c.channel_id
	WHERE c.channel_id = $1 AND c.id = $2 AND ` + GroupTarget + ` AND (
		(cm.base_role = 'guest' AND EXISTS (
			SELECT 1 FROM permission_grants p WHERE p.channel_id = c.channel_id
			AND p.subject_kind = 'user' AND p.subject_id = cm.user_id
			AND p.resource_kind = 'conversation' AND p.resource_id = c.id))
		OR (cm.base_role <> 'guest' AND (cm.base_role IN ('owner', 'admin') OR c.visibility = 'members'
			OR EXISTS (SELECT 1 FROM conversation_members m WHERE m.conversation_id = c.id
				AND m.member_kind = 'user' AND m.member_id = cm.user_id)))
	) ON CONFLICT (channel_id, user_id, conversation_id) DO NOTHING`

const InsertGuestMember = `INSERT INTO conversation_members (
	conversation_id, member_kind, member_id, role, read_seq, mention_unread, pinned, muted, joined_at
	) VALUES ($1, 'user', $2, 'guest', 0, 0, 0, 0, $3)
	ON CONFLICT (conversation_id, member_kind, member_id) DO NOTHING`

type ConversationMetadata struct {
	SpaceID             string
	Topic               string
	Description         string
	AllowedCompanionIDs []string
	CompanionPolicy     string
}

type conversationTx interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

const InsertGuestGrant = `INSERT INTO permission_grants (
	id, channel_id, subject_kind, subject_id, resource_kind, resource_id,
	actions_json, constraints_json, source_prompt, created_by, created_at
) VALUES ($1, $2, 'user', $3, $4, $5, '["view","chat"]', '{}', NULL, $6, $7)`

// GuestVisibilityUpdate describes the committed policy and its audience changes.
// Retained grants (including archived groups) do not produce membership events.
type GuestVisibilityUpdate struct {
	GuestVisibilityRecord
	Added, Removed []string
}

func InsertWhitelistGrant(ctx context.Context, tx conversationTx, channelID, userID string, kind protocol.PermissionResourceKind, id, actor string, now int64) error {
	_, err := tx.ExecContext(ctx, InsertGuestGrant, protocol.NewID(protocol.IdPrefixPermissionGrant), channelID, userID, string(kind), id, actor, now)
	if err == nil && kind == protocol.PermissionResourceKindConversation {
		_, err = tx.ExecContext(ctx, InsertGuestMember, id, userID, now)
	}
	return err
}

// ApplyGuestVisibility compares the old and new lists under the same guest lock.
// A concurrent save cannot change the receipt or make us miss a revocation.
func ApplyGuestVisibility(ctx context.Context, tx conversationTx, pg bool, channelID, userID string, convIDs, workItemIDs, milestoneIDs []string, actor string, now int64) (GuestVisibilityUpdate, error) {
	guest := `SELECT 1 FROM channel_members WHERE channel_id = $1 AND user_id = $2 AND base_role = 'guest'`
	target := GuestGroupLookup
	if pg {
		guest += ` FOR UPDATE`
		target += ` FOR SHARE OF c`
	}
	if err := CheckConversationTarget(tx.QueryRowContext(ctx, guest, channelID, userID)); err != nil {
		return GuestVisibilityUpdate{}, err
	}
	change := GuestVisibilityUpdate{GuestVisibilityRecord: GuestVisibilityRecord{
		UserID: userID, ConversationIDs: NormalizeStringsSet(convIDs),
		WorkItemIDs: NormalizeStringsSet(workItemIDs), MilestoneIDs: NormalizeStringsSet(milestoneIDs),
	}}
	rows, err := tx.QueryContext(ctx, `SELECT p.resource_id FROM permission_grants p
		JOIN conversations c ON c.id = p.resource_id AND c.channel_id = p.channel_id
		WHERE p.channel_id = $1 AND p.subject_kind = 'user' AND p.subject_id = $2
		AND p.resource_kind = 'conversation' AND `+GroupTarget, channelID, userID)
	if err != nil {
		return GuestVisibilityUpdate{}, err
	}
	defer rows.Close()
	previous := make(map[string]struct{})
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return GuestVisibilityUpdate{}, err
		}
		previous[id] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return GuestVisibilityUpdate{}, err
	}
	for _, id := range change.ConversationIDs {
		if err := CheckConversationTarget(tx.QueryRowContext(ctx, target, channelID, id, userID)); err != nil {
			return GuestVisibilityUpdate{}, err
		}
		if _, ok := previous[id]; !ok {
			change.Added = append(change.Added, id)
		}
		delete(previous, id)
	}
	for id := range previous {
		change.Removed = append(change.Removed, id)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM permission_grants
		WHERE channel_id = $1 AND subject_kind = 'user' AND subject_id = $2
		AND resource_kind IN ('conversation', 'work_item', 'milestone')`, channelID, userID); err != nil {
		return GuestVisibilityUpdate{}, err
	}
	for _, grants := range [...]struct {
		kind protocol.PermissionResourceKind
		ids  []string
	}{
		{protocol.PermissionResourceKindConversation, change.ConversationIDs},
		{protocol.PermissionResourceKindWorkItem, change.WorkItemIDs},
		{protocol.PermissionResourceKindMilestone, change.MilestoneIDs},
	} {
		for _, id := range grants.ids {
			if err := InsertWhitelistGrant(ctx, tx, channelID, userID, grants.kind, id, actor, now); err != nil {
				return GuestVisibilityUpdate{}, err
			}
		}
	}
	return change, nil
}

func conversationUsersTable(pg bool) string {
	if pg {
		return "users"
	}
	return "local_users"
}

// A cursor or preference may be the first write for a channel-wide reader.
// Never let a delayed private write recreate membership after removal.
const ConversationStateAudience = ` FROM conversations c
	JOIN channel_members cm ON cm.channel_id = c.channel_id AND cm.user_id = $3
	WHERE c.id = $1 AND $2 = 'user' AND (
		(cm.base_role <> 'guest' AND c.kind NOT IN ('member_dm', 'agent_dm') AND (c.visibility = 'members' OR cm.base_role IN ('owner','admin')))
		OR (cm.base_role = 'guest' AND c.kind NOT IN ('member_dm','agent_dm') AND EXISTS (
			SELECT 1 FROM permission_grants p WHERE p.channel_id = c.channel_id AND p.resource_kind = 'conversation' AND p.resource_id = c.id
			AND p.subject_kind = 'user' AND p.subject_id = cm.user_id))
		OR (cm.base_role <> 'guest' AND EXISTS (SELECT 1 FROM conversation_members m
			WHERE m.conversation_id = c.id AND m.member_kind = $2 AND m.member_id = $3`

const SQLiteStateAudience = ConversationStateAudience + `))) `
const PostgresStateAudience = ConversationStateAudience + ` FOR UPDATE OF m))) `

// InsertConversationMember is shared by creation and batch admission. Validate under
// the same transaction as the write, including when the caller supplies a duplicate.
func InsertConversationMember(ctx context.Context, tx conversationTx, pg bool, channelID, spaceID string, m ConversationMemberRecord) (bool, error) {
	var query string
	args := []any{channelID, m.MemberID}
	switch m.MemberKind {
	case protocol.PrincipalKindUser:
		// Federated channel users need not have a local account. A guest needs
		// a separate visibility grant; membership alone never grants guest access.
		query = `SELECT 1 FROM channel_members cm
			LEFT JOIN ` + conversationUsersTable(pg) + ` u ON u.id = cm.user_id
			WHERE cm.channel_id = $1 AND cm.user_id = $2 AND COALESCE(u.state, 'active') = 'active'
			AND (cm.base_role IN ('owner', 'admin', 'member') OR (cm.base_role = 'guest' AND EXISTS (
				SELECT 1 FROM permission_grants g WHERE g.channel_id = cm.channel_id
				AND g.subject_kind = 'user' AND g.subject_id = cm.user_id
				AND g.resource_kind = 'conversation' AND g.resource_id = $3)))`
		args = append(args, m.ConversationID)
		if pg {
			query += ` FOR SHARE OF cm`
		}
	case protocol.PrincipalKindAgent:
		query = `SELECT 1 FROM agent_profiles WHERE channel_id = $1 AND id = $2 AND state = 'active'`
		if pg {
			query += ` FOR SHARE`
		}
	case ConversationCompanion:
		args[0] = spaceID
		query = `SELECT 1 FROM office_bridge_companions c JOIN office_bridge_nodes n
			ON n.node_id = c.node_id AND n.space_id = c.space_id
			WHERE c.space_id = $1 AND c.companion_id = $2 AND c.sync_enabled = 1 AND n.revoked_at = 0`
		if pg {
			query += ` FOR SHARE`
		}
	default:
		return false, ErrConversationMemberDenied
	}
	var found int
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&found); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, ErrConversationMemberDenied
		}
		return false, err
	}
	if m.Role == "" {
		m.Role = "member"
	}
	pinned, muted := 0, 0
	if m.Pinned {
		pinned = 1
	}
	if m.Muted {
		muted = 1
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO conversation_members (
		conversation_id, member_kind, member_id, role, read_seq, mention_unread, pinned, muted, joined_at
	) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	ON CONFLICT (conversation_id, member_kind, member_id) DO NOTHING`,
		m.ConversationID, string(m.MemberKind), m.MemberID, m.Role, m.ReadSeq, m.MentionUnread, pinned, muted, m.JoinedAt)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 0 {
		return n > 0, err
	}
	// A skipped insert is only a success if this exact membership already exists.
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM conversation_members
		WHERE conversation_id = $1 AND member_kind = $2 AND member_id = $3`,
		m.ConversationID, string(m.MemberKind), m.MemberID).Scan(&found)
	return false, err
}

// InsertConversation persists metadata, explicit members and public read-state
// seeds in one transaction on both SQL backends.
func InsertConversation(ctx context.Context, tx conversationTx, pg bool, conv ConversationRecord, members []ConversationMemberRecord) (protocol.ConversationDto, error) {
	if conv.Visibility == "" {
		conv.Visibility = protocol.ConversationVisibilityMembers
	}
	if conv.UpdatedAt == 0 {
		conv.UpdatedAt = conv.CreatedAt
	}
	if conv.SpaceID == "" {
		conv.SpaceID = conv.ChannelID
	}
	if conv.SpaceID != conv.ChannelID {
		query := `SELECT 1 FROM spaces WHERE id = $1 AND channel_id = $2`
		if pg {
			query += ` FOR SHARE`
		}
		var found int
		if err := tx.QueryRowContext(ctx, query, conv.SpaceID, conv.ChannelID).Scan(&found); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return protocol.ConversationDto{}, ErrConversationMemberDenied
			}
			return protocol.ConversationDto{}, err
		}
	}
	if conv.CompanionPolicy == "" {
		conv.CompanionPolicy = "all"
	}
	autoJSON, err := MarshalJSONString(NormalizeStringsSet(conv.AutonomousAgentIDs), "[]")
	if err != nil {
		return protocol.ConversationDto{}, err
	}
	allowedJSON, err := MarshalJSONString(NormalizeStringsSet(conv.AllowedCompanionIDs), "[]")
	if err != nil {
		return protocol.ConversationDto{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO conversations (
		id, channel_id, kind, title, avatar_url, visibility, autonomous_agent_ids_json,
		last_seq, last_message_at, last_preview_text, created_by, created_at, updated_at,
		space_id, topic, description, allowed_companion_ids_json, companion_policy
	) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18)`,
		conv.ID, conv.ChannelID, string(conv.Kind), conv.Title, conv.AvatarURL, string(conv.Visibility), autoJSON,
		conv.LastSeq, conv.LastMessageAt, conv.LastPreviewText, conv.CreatedBy, conv.CreatedAt, conv.UpdatedAt,
		conv.SpaceID, conv.Topic, conv.Description, allowedJSON, conv.CompanionPolicy); err != nil {
		return protocol.ConversationDto{}, err
	}
	for _, m := range members {
		m.ConversationID = conv.ID
		if _, err := InsertConversationMember(ctx, tx, pg, conv.ChannelID, conv.SpaceID, m); err != nil {
			return protocol.ConversationDto{}, err
		}
	}
	if conv.SeedChannelMembers && conv.Visibility == protocol.ConversationVisibilityMembers {
		if _, err := tx.ExecContext(ctx, `INSERT INTO conversation_members (conversation_id, member_kind, member_id, role, joined_at)
			SELECT $1, 'user', cm.user_id, 'member', $2 FROM channel_members cm
			LEFT JOIN `+conversationUsersTable(pg)+` u ON u.id = cm.user_id
			WHERE cm.channel_id = $3 AND cm.base_role IN ('owner', 'admin', 'member') AND COALESCE(u.state, 'active') = 'active'
			ON CONFLICT (conversation_id, member_kind, member_id) DO NOTHING`, conv.ID, conv.CreatedAt, conv.ChannelID); err != nil {
			return protocol.ConversationDto{}, err
		}
	}
	dto := protocol.ConversationDto{
		ID: conv.ID, ChannelID: conv.ChannelID, Kind: conv.Kind, Title: conv.Title,
		Visibility: conv.Visibility, LastSeq: conv.LastSeq, CreatedAt: conv.CreatedAt, UpdatedAt: conv.UpdatedAt,
	}
	if conv.AvatarURL != "" {
		dto.AvatarURL = &conv.AvatarURL
	}
	return dto, nil
}
