package pgstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// --- IMStore ---

func (s *PGStore) ListConversations(ctx context.Context, channelID, userID string) ([]protocol.ConversationDto, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT c.id, c.channel_id, c.kind, c.title, c.avatar_url, c.visibility,
		       c.last_seq, c.last_message_at, c.last_preview_text, c.created_at, c.updated_at,
		       COALESCE(cm.read_seq, 0), COALESCE(cm.mention_unread, 0),
		       COALESCE(cm.pinned, 0), COALESCE(cm.muted, 0),
		       COALESCE(NULLIF(cm.notification_pref, ''), CASE WHEN COALESCE(cm.muted, 0) != 0 THEN 'muted' ELSE 'all' END)
		FROM conversations c
		LEFT JOIN conversation_members cm
		  ON cm.conversation_id = c.id AND cm.member_kind = 'user' AND cm.member_id = $1
		WHERE c.channel_id = $2
		ORDER BY c.last_message_at DESC, c.created_at ASC`, userID, channelID)
	if err != nil {
		return nil, mapPGErr(err)
	}
	defer rows.Close()

	out := []protocol.ConversationDto{}
	for rows.Next() {
		dto, err := scanPGConversationDto(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, dto)
	}
	return out, rows.Err()
}

func scanPGConversationDto(row pgx.Row) (protocol.ConversationDto, error) {
	var dto protocol.ConversationDto
	var kind, vis, avatarURL, preview, notifPref string
	var lastMsgAt int64
	var pinned, muted int
	err := row.Scan(
		&dto.ID, &dto.ChannelID, &kind, &dto.Title, &avatarURL, &vis,
		&dto.LastSeq, &lastMsgAt, &preview, &dto.CreatedAt, &dto.UpdatedAt,
		&dto.ReadSeq, &dto.MentionUnread, &pinned, &muted, &notifPref,
	)
	if err != nil {
		return protocol.ConversationDto{}, mapPGErr(err)
	}
	dto.Kind = protocol.ConversationKind(kind)
	dto.Visibility = protocol.ConversationVisibility(vis)
	if avatarURL != "" {
		dto.AvatarURL = &avatarURL
	}
	if preview != "" {
		dto.LastPreviewText = &preview
	}
	if lastMsgAt > 0 {
		dto.LastMessageAt = &lastMsgAt
	}
	dto.Pinned = pinned != 0
	if notifPref == "" {
		if muted != 0 {
			notifPref = "muted"
		} else {
			notifPref = "all"
		}
	}
	dto.Muted = muted != 0 || notifPref == "muted"
	if dto.Muted {
		notifPref = "muted"
		dto.MentionUnread = 0
	}
	dto.NotificationPref = &notifPref
	return dto, nil
}

func (s *PGStore) CreateConversation(ctx context.Context, conv store.ConversationRecord, members []store.ConversationMemberRecord) (protocol.ConversationDto, error) {
	if conv.Visibility == "" {
		conv.Visibility = protocol.ConversationVisibilityMembers
	}
	if conv.UpdatedAt == 0 {
		conv.UpdatedAt = conv.CreatedAt
	}
	autoJSON, err := store.MarshalJSONString(store.NormalizeStringsSet(conv.AutonomousAgentIDs), "[]")
	if err != nil {
		return protocol.ConversationDto{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return protocol.ConversationDto{}, mapPGErr(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	if _, err := tx.Exec(ctx, `
		INSERT INTO conversations (
			id, channel_id, kind, title, avatar_url, visibility,
			autonomous_agent_ids_json, last_seq, last_message_at,
			last_preview_text, created_by, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		conv.ID, conv.ChannelID, string(conv.Kind), conv.Title, conv.AvatarURL,
		string(conv.Visibility), autoJSON, conv.LastSeq, conv.LastMessageAt,
		conv.LastPreviewText, conv.CreatedBy, conv.CreatedAt, conv.UpdatedAt,
	); err != nil {
		return protocol.ConversationDto{}, mapPGErr(err)
	}

	for _, m := range members {
		if m.Role == "" {
			m.Role = "member"
		}
		var pinned, muted int
		if m.Pinned {
			pinned = 1
		}
		if m.Muted {
			muted = 1
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO conversation_members (
				conversation_id, member_kind, member_id, role,
				read_seq, mention_unread, pinned, muted, joined_at
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (conversation_id, member_kind, member_id) DO NOTHING`,
			conv.ID, string(m.MemberKind), m.MemberID, m.Role,
			m.ReadSeq, m.MentionUnread, pinned, muted, m.JoinedAt,
		); err != nil {
			return protocol.ConversationDto{}, mapPGErr(err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return protocol.ConversationDto{}, mapPGErr(err)
	}

	dto := protocol.ConversationDto{
		ID:         conv.ID,
		ChannelID:  conv.ChannelID,
		Kind:       conv.Kind,
		Title:      conv.Title,
		Visibility: conv.Visibility,
		LastSeq:    conv.LastSeq,
		CreatedAt:  conv.CreatedAt,
		UpdatedAt:  conv.UpdatedAt,
	}
	if conv.AvatarURL != "" {
		dto.AvatarURL = &conv.AvatarURL
	}
	return dto, nil
}

func (s *PGStore) GetConversation(ctx context.Context, channelID, convID, userID string) (protocol.ConversationDto, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT c.id, c.channel_id, c.kind, c.title, c.avatar_url, c.visibility,
		       c.last_seq, c.last_message_at, c.last_preview_text, c.created_at, c.updated_at,
		       COALESCE(cm.read_seq, 0), COALESCE(cm.mention_unread, 0),
		       COALESCE(cm.pinned, 0), COALESCE(cm.muted, 0),
		       COALESCE(NULLIF(cm.notification_pref, ''), CASE WHEN COALESCE(cm.muted, 0) != 0 THEN 'muted' ELSE 'all' END)
		FROM conversations c
		LEFT JOIN conversation_members cm
		  ON cm.conversation_id = c.id AND cm.member_kind = 'user' AND cm.member_id = $1
		WHERE c.channel_id = $2 AND c.id = $3`, userID, channelID, convID)
	return scanPGConversationDto(row)
}

func (s *PGStore) IsConversationMember(ctx context.Context, convID string, memberKind protocol.PrincipalKind, memberID string) (bool, error) {
	var count int
	err := s.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM conversation_members
		WHERE conversation_id = $1 AND member_kind = $2 AND member_id = $3`,
		convID, string(memberKind), memberID,
	).Scan(&count)
	if err != nil {
		return false, mapPGErr(err)
	}
	return count > 0, nil
}

func (s *PGStore) ListUserConversationMemberships(ctx context.Context, channelID, userID string) (map[string]struct{}, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT cm.conversation_id
		FROM conversation_members cm
		JOIN conversations c ON c.id = cm.conversation_id
		WHERE c.channel_id = $1 AND cm.member_kind = 'user' AND cm.member_id = $2`,
		channelID, userID,
	)
	if err != nil {
		return nil, mapPGErr(err)
	}
	defer rows.Close()

	memberships := make(map[string]struct{})
	for rows.Next() {
		var conversationID string
		if err := rows.Scan(&conversationID); err != nil {
			return nil, mapPGErr(err)
		}
		memberships[conversationID] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, mapPGErr(err)
	}
	return memberships, nil
}

func scanPGMessageDto(row pgx.Row) (protocol.MessageDto, error) {
	var m store.MessageRecord
	var sk, kind, payloadStr string
	var threadRoot, replyTo sql.NullString
	var edited, recalled sql.NullInt64
	err := row.Scan(
		&m.ID, &m.ChannelID, &m.ConversationID, &m.Seq, &sk, &m.SenderID,
		&m.ClientMsgID, &threadRoot, &replyTo, &kind, &m.BodyText, &payloadStr,
		&m.CreatedAt, &edited, &recalled,
	)
	if err != nil {
		return protocol.MessageDto{}, mapPGErr(err)
	}
	m.SenderKind = protocol.MessageSenderKind(sk)
	m.Kind = protocol.MessageKind(kind)
	if threadRoot.Valid {
		v := threadRoot.String
		m.ThreadRootID = &v
	}
	if replyTo.Valid {
		v := replyTo.String
		m.ReplyToID = &v
	}
	if edited.Valid {
		v := edited.Int64
		m.EditedAt = &v
	}
	if recalled.Valid {
		v := recalled.Int64
		m.RecalledAt = &v
	}
	if err := store.UnmarshalJSONString(payloadStr, &m.PayloadJSON); err != nil {
		return protocol.MessageDto{}, err
	}
	return m.ToDto(), nil
}

func (s *PGStore) InsertMessageIdempotent(ctx context.Context, msg store.MessageRecord, mentionedUserIDs []string) (protocol.MessageDto, bool, error) {
	payloadStr, err := store.MarshalJSONString(msg.PayloadJSON, "{}")
	if err != nil {
		return protocol.MessageDto{}, false, err
	}
	if msg.Kind == "" {
		msg.Kind = protocol.MessageKindText
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return protocol.MessageDto{}, false, mapPGErr(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var convChannelID string
	var curSeq int64
	if err := tx.QueryRow(ctx, `SELECT channel_id, last_seq FROM conversations WHERE id = $1 FOR UPDATE`, msg.ConversationID).Scan(&convChannelID, &curSeq); err != nil {
		return protocol.MessageDto{}, false, mapPGErr(err)
	}
	if msg.ChannelID == "" {
		msg.ChannelID = convChannelID
	} else if msg.ChannelID != convChannelID {
		return protocol.MessageDto{}, false, store.ErrNotFound
	}

	existing, gErr := scanPGMessageDto(tx.QueryRow(ctx, `
		SELECT id, channel_id, conversation_id, seq, sender_kind, sender_id,
		       client_msg_id, thread_root_id, reply_to_id, kind, body_text,
		       payload_json, created_at, edited_at, recalled_at
		FROM messages
		WHERE conversation_id = $1 AND sender_id = $2 AND client_msg_id = $3`,
		msg.ConversationID, msg.SenderID, msg.ClientMsgID,
	))
	if gErr == nil {
		if err := tx.Commit(ctx); err != nil {
			return protocol.MessageDto{}, false, mapPGErr(err)
		}
		return existing, true, nil
	}
	if !errors.Is(gErr, store.ErrNotFound) {
		return protocol.MessageDto{}, false, gErr
	}

	nextSeq := curSeq + 1
	preview := store.PreviewText(msg.BodyText, 120)
	if _, err := tx.Exec(ctx, `
		UPDATE conversations
		SET last_seq = $1, last_message_at = $2, last_preview_text = $3, updated_at = $2
		WHERE id = $4`,
		nextSeq, msg.CreatedAt, preview, msg.ConversationID,
	); err != nil {
		return protocol.MessageDto{}, false, mapPGErr(err)
	}

	msg.Seq = nextSeq
	if _, err := tx.Exec(ctx, `
		INSERT INTO messages (
			conversation_id, seq, id, channel_id, sender_kind, sender_id,
			client_msg_id, thread_root_id, reply_to_id, kind, body_text,
			payload_json, created_at, edited_at, recalled_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)`,
		msg.ConversationID, msg.Seq, msg.ID, msg.ChannelID, string(msg.SenderKind), msg.SenderID,
		msg.ClientMsgID, msg.ThreadRootID, msg.ReplyToID, string(msg.Kind), msg.BodyText,
		payloadStr, msg.CreatedAt, msg.EditedAt, msg.RecalledAt,
	); err != nil {
		return protocol.MessageDto{}, false, mapPGErr(err)
	}

	// Advance over the sender's own message, never over an unread gap.
	if msg.SenderKind == protocol.MessageSenderKindUser {
		if _, err := tx.Exec(ctx, `UPDATE conversation_members SET read_seq = $1
			WHERE conversation_id = $2 AND member_kind = 'user' AND member_id = $3 AND read_seq = $4`,
			msg.Seq, msg.ConversationID, msg.SenderID, msg.Seq-1); err != nil {
			return protocol.MessageDto{}, false, mapPGErr(err)
		}
	}

	for _, dispatch := range msg.Dispatches {
		if _, err := tx.Exec(ctx, store.InsertDispatch, dispatch.Args(msg)...); err != nil {
			return protocol.MessageDto{}, false, mapPGErr(err)
		}
	}

	for _, uid := range store.NormalizeStringsSet(mentionedUserIDs) {
		if uid == msg.SenderID {
			continue
		}
		_, _ = tx.Exec(ctx, `
			UPDATE conversation_members
			SET mention_unread = mention_unread + 1
			WHERE conversation_id = $1 AND member_kind = 'user' AND member_id = $2
			  AND muted = 0 AND COALESCE(notification_pref, 'all') != 'muted'`,
			msg.ConversationID, uid,
		)
	}

	if err := tx.Commit(ctx); err != nil {
		return protocol.MessageDto{}, false, mapPGErr(err)
	}
	return msg.ToDto(), false, nil
}

func (s *PGStore) ListMessages(ctx context.Context, channelID, convID string, afterSeq, beforeSeq *int64, limit int) (protocol.MessagesPageResponse, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}

	var rows pgx.Rows
	var err error
	desc := false
	if afterSeq != nil {
		rows, err = s.pool.Query(ctx, `
			SELECT id, channel_id, conversation_id, seq, sender_kind, sender_id,
			       client_msg_id, thread_root_id, reply_to_id, kind, body_text,
			       payload_json, created_at, edited_at, recalled_at
			FROM messages
			WHERE channel_id = $1 AND conversation_id = $2 AND seq > $3
			ORDER BY seq ASC LIMIT $4`, channelID, convID, *afterSeq, limit+1)
	} else if beforeSeq != nil {
		desc = true
		rows, err = s.pool.Query(ctx, `
			SELECT id, channel_id, conversation_id, seq, sender_kind, sender_id,
			       client_msg_id, thread_root_id, reply_to_id, kind, body_text,
			       payload_json, created_at, edited_at, recalled_at
			FROM messages
			WHERE channel_id = $1 AND conversation_id = $2 AND seq < $3
			ORDER BY seq DESC LIMIT $4`, channelID, convID, *beforeSeq, limit+1)
	} else {
		desc = true
		rows, err = s.pool.Query(ctx, `
			SELECT id, channel_id, conversation_id, seq, sender_kind, sender_id,
			       client_msg_id, thread_root_id, reply_to_id, kind, body_text,
			       payload_json, created_at, edited_at, recalled_at
			FROM messages
			WHERE channel_id = $1 AND conversation_id = $2
			ORDER BY seq DESC LIMIT $3`, channelID, convID, limit+1)
	}
	if err != nil {
		return protocol.MessagesPageResponse{}, mapPGErr(err)
	}
	defer rows.Close()

	items := []protocol.MessageDto{}
	for rows.Next() {
		m, err := scanPGMessageDto(rows)
		if err != nil {
			return protocol.MessagesPageResponse{}, err
		}
		items = append(items, m)
	}
	if err := rows.Err(); err != nil {
		return protocol.MessagesPageResponse{}, err
	}

	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	if desc && len(items) > 1 {
		for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
			items[i], items[j] = items[j], items[i]
		}
	}

	resp := protocol.MessagesPageResponse{
		Items:   items,
		HasMore: hasMore,
	}
	if afterSeq != nil {
		hmAfter := hasMore
		resp.HasMoreAfter = &hmAfter
		if len(items) > 0 {
			var olderExists bool
			_ = s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM messages WHERE channel_id = $1 AND conversation_id = $2 AND seq < $3)`, channelID, convID, items[0].Seq).Scan(&olderExists)
			resp.HasMoreBefore = &olderExists
		}
	} else {
		hmBefore := hasMore
		resp.HasMoreBefore = &hmBefore
		if len(items) > 0 {
			var newerExists bool
			_ = s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM messages WHERE channel_id = $1 AND conversation_id = $2 AND seq > $3)`, channelID, convID, items[len(items)-1].Seq).Scan(&newerExists)
			resp.HasMoreAfter = &newerExists
		}
	}
	if len(items) > 0 {
		first := items[0].Seq
		last := items[len(items)-1].Seq
		resp.NextAfterSeq = &last
		resp.NextBeforeSeq = &first
	}
	return resp, nil
}

func (s *PGStore) ListMessagesAroundSeq(ctx context.Context, channelID, convID string, aroundSeq int64, limit int) (protocol.MessagesPageResponse, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	beforeLimit := limit / 2
	afterLimit := limit - beforeLimit
	if afterLimit <= 0 {
		afterLimit = 1
	}

	beforeRows, err := s.pool.Query(ctx, `
		SELECT id, channel_id, conversation_id, seq, sender_kind, sender_id,
		       client_msg_id, thread_root_id, reply_to_id, kind, body_text,
		       payload_json, created_at, edited_at, recalled_at
		FROM messages
		WHERE channel_id = $1 AND conversation_id = $2 AND seq < $3
		ORDER BY seq DESC LIMIT $4`, channelID, convID, aroundSeq, beforeLimit+1)
	if err != nil {
		return protocol.MessagesPageResponse{}, mapPGErr(err)
	}
	defer beforeRows.Close()
	beforeItems := []protocol.MessageDto{}
	for beforeRows.Next() {
		m, err := scanPGMessageDto(beforeRows)
		if err != nil {
			return protocol.MessagesPageResponse{}, err
		}
		beforeItems = append(beforeItems, m)
	}
	if err := beforeRows.Err(); err != nil {
		return protocol.MessagesPageResponse{}, err
	}
	hasMoreBefore := len(beforeItems) > beforeLimit
	if hasMoreBefore {
		beforeItems = beforeItems[:beforeLimit]
	}
	for i, j := 0, len(beforeItems)-1; i < j; i, j = i+1, j-1 {
		beforeItems[i], beforeItems[j] = beforeItems[j], beforeItems[i]
	}

	afterRows, err := s.pool.Query(ctx, `
		SELECT id, channel_id, conversation_id, seq, sender_kind, sender_id,
		       client_msg_id, thread_root_id, reply_to_id, kind, body_text,
		       payload_json, created_at, edited_at, recalled_at
		FROM messages
		WHERE channel_id = $1 AND conversation_id = $2 AND seq >= $3
		ORDER BY seq ASC LIMIT $4`, channelID, convID, aroundSeq, afterLimit+1)
	if err != nil {
		return protocol.MessagesPageResponse{}, mapPGErr(err)
	}
	defer afterRows.Close()
	afterItems := []protocol.MessageDto{}
	for afterRows.Next() {
		m, err := scanPGMessageDto(afterRows)
		if err != nil {
			return protocol.MessagesPageResponse{}, err
		}
		afterItems = append(afterItems, m)
	}
	if err := afterRows.Err(); err != nil {
		return protocol.MessagesPageResponse{}, err
	}
	hasMoreAfter := len(afterItems) > afterLimit
	if hasMoreAfter {
		afterItems = afterItems[:afterLimit]
	}

	items := make([]protocol.MessageDto, 0, len(beforeItems)+len(afterItems))
	items = append(items, beforeItems...)
	items = append(items, afterItems...)

	targetStatus := "not_found"
	for _, it := range afterItems {
		if it.Seq == aroundSeq {
			if it.RecalledAt != nil {
				targetStatus = "recalled"
			} else {
				targetStatus = "found"
			}
			break
		}
	}

	tSeq := aroundSeq
	resp := protocol.MessagesPageResponse{
		Items:         items,
		HasMore:       hasMoreBefore || hasMoreAfter,
		HasMoreBefore: &hasMoreBefore,
		HasMoreAfter:  &hasMoreAfter,
		TargetSeq:     &tSeq,
		TargetStatus:  &targetStatus,
	}
	if len(items) > 0 {
		first := items[0].Seq
		last := items[len(items)-1].Seq
		resp.NextBeforeSeq = &first
		resp.NextAfterSeq = &last
	}
	return resp, nil
}

func (s *PGStore) GetMessageByID(ctx context.Context, channelID, msgID string) (protocol.MessageDto, error) {
	return scanPGMessageDto(s.pool.QueryRow(ctx, `
		SELECT id, channel_id, conversation_id, seq, sender_kind, sender_id,
		       client_msg_id, thread_root_id, reply_to_id, kind, body_text,
		       payload_json, created_at, edited_at, recalled_at
		FROM messages WHERE channel_id = $1 AND id = $2`, channelID, msgID))
}

func (s *PGStore) UpdateMessageBody(ctx context.Context, channelID, msgID, bodyText string, payloadJSON map[string]json.RawMessage, editedAt int64) (protocol.MessageDto, error) {
	payloadStr, err := store.MarshalJSONString(payloadJSON, "{}")
	if err != nil {
		return protocol.MessageDto{}, err
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE messages SET body_text = $1, payload_json = $2, edited_at = $3
		WHERE channel_id = $4 AND id = $5 AND recalled_at IS NULL`,
		bodyText, payloadStr, editedAt, channelID, msgID,
	)
	if err != nil {
		return protocol.MessageDto{}, mapPGErr(err)
	}
	if tag.RowsAffected() == 0 {
		return protocol.MessageDto{}, store.ErrNotFound
	}
	return s.GetMessageByID(ctx, channelID, msgID)
}

func (s *PGStore) UpdateMessagePayload(ctx context.Context, channelID, msgID string, payloadJSON map[string]json.RawMessage) (protocol.MessageDto, error) {
	payloadStr, err := store.MarshalJSONString(payloadJSON, "{}")
	if err != nil {
		return protocol.MessageDto{}, err
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE messages SET payload_json = $1
		WHERE channel_id = $2 AND id = $3 AND recalled_at IS NULL`,
		payloadStr, channelID, msgID,
	)
	if err != nil {
		return protocol.MessageDto{}, mapPGErr(err)
	}
	if tag.RowsAffected() == 0 {
		return protocol.MessageDto{}, store.ErrNotFound
	}
	return s.GetMessageByID(ctx, channelID, msgID)
}

func (s *PGStore) RecallMessage(ctx context.Context, channelID, msgID string, recalledAt int64) (protocol.MessageDto, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE messages SET recalled_at = $1, body_text = '', payload_json = '{}'
		WHERE channel_id = $2 AND id = $3`,
		recalledAt, channelID, msgID,
	)
	if err != nil {
		return protocol.MessageDto{}, mapPGErr(err)
	}
	if tag.RowsAffected() == 0 {
		return protocol.MessageDto{}, store.ErrNotFound
	}
	return s.GetMessageByID(ctx, channelID, msgID)
}

func (s *PGStore) ListMessageReactions(ctx context.Context, channelID string, ids []string) (store.MessageReactions, error) {
	return store.ListMessageReactions(ctx, s.sqlDB, channelID, ids)
}

func (s *PGStore) ToggleMessageReaction(ctx context.Context, channelID, messageID, userID, emoji string, now int64) (protocol.ReactionToggleDto, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return protocol.ReactionToggleDto{}, mapPGErr(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	// Serialize toggles on one message, including simultaneous first reactions.
	var exists int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM messages WHERE channel_id = $1 AND id = $2 AND recalled_at IS NULL FOR UPDATE`, channelID, messageID).Scan(&exists); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return protocol.ReactionToggleDto{}, store.ErrNotFound
		}
		return protocol.ReactionToggleDto{}, mapPGErr(err)
	}

	var has int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM message_reactions WHERE message_id = $1 AND user_id = $2 AND emoji = $3`, messageID, userID, emoji).Scan(&has); err != nil {
		return protocol.ReactionToggleDto{}, mapPGErr(err)
	}
	added := false
	if has > 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM message_reactions WHERE message_id = $1 AND user_id = $2 AND emoji = $3`, messageID, userID, emoji); err != nil {
			return protocol.ReactionToggleDto{}, mapPGErr(err)
		}
	} else {
		if _, err := tx.Exec(ctx, `INSERT INTO message_reactions (message_id, user_id, emoji, created_at) VALUES ($1, $2, $3, $4)`, messageID, userID, emoji, now); err != nil {
			return protocol.ReactionToggleDto{}, mapPGErr(err)
		}
		added = true
	}

	counts := make(map[string]int32)
	rows, err := tx.Query(ctx, `SELECT emoji, COUNT(*) FROM message_reactions WHERE message_id = $1 GROUP BY emoji`, messageID)
	if err != nil {
		return protocol.ReactionToggleDto{}, mapPGErr(err)
	}
	defer rows.Close()
	for rows.Next() {
		var em string
		var cnt int32
		if err := rows.Scan(&em, &cnt); err != nil {
			return protocol.ReactionToggleDto{}, err
		}
		counts[em] = cnt
	}
	if err := rows.Err(); err != nil {
		return protocol.ReactionToggleDto{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return protocol.ReactionToggleDto{}, mapPGErr(err)
	}
	return protocol.ReactionToggleDto{
		MessageID: messageID,
		Emoji:     emoji,
		UserID:    userID,
		Added:     added,
		Counts:    counts,
	}, nil
}

func (s *PGStore) UpdateReadAck(ctx context.Context, convID string, memberKind protocol.PrincipalKind, memberID string, readSeq int64) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO conversation_members (
			conversation_id, member_kind, member_id, role,
			read_seq, mention_unread, pinned, muted, notification_pref, joined_at
		) VALUES ($1, $2, $3, 'member', $4, 0, 0, 0, 'all', 0)
		ON CONFLICT (conversation_id, member_kind, member_id) DO UPDATE SET
			read_seq = GREATEST(conversation_members.read_seq, EXCLUDED.read_seq),
			mention_unread = CASE
				WHEN GREATEST(conversation_members.read_seq, EXCLUDED.read_seq) >= (SELECT last_seq FROM conversations WHERE id = conversation_members.conversation_id) THEN 0
				ELSE conversation_members.mention_unread
			END`,
		convID, string(memberKind), memberID, readSeq,
	)
	return mapPGErr(err)
}

func (s *PGStore) SetConversationNotificationPref(ctx context.Context, convID string, memberKind protocol.PrincipalKind, memberID, pref string, now int64) error {
	mutedInt := 0
	if pref == "muted" {
		mutedInt = 1
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO conversation_members (
			conversation_id, member_kind, member_id, role,
			read_seq, mention_unread, pinned, muted, notification_pref, joined_at
		) VALUES ($1, $2, $3, 'member', 0, 0, 0, $4, $5, $6)
		ON CONFLICT (conversation_id, member_kind, member_id) DO UPDATE SET
			muted = EXCLUDED.muted,
			notification_pref = EXCLUDED.notification_pref,
			mention_unread = CASE WHEN EXCLUDED.notification_pref = 'muted' THEN 0 ELSE conversation_members.mention_unread END`,
		convID, string(memberKind), memberID, mutedInt, pref, now,
	)
	return mapPGErr(err)
}

func (s *PGStore) GetConversationNotificationPref(ctx context.Context, convID string, memberKind protocol.PrincipalKind, memberID string) (string, error) {
	var pref string
	var muted int
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(NULLIF(notification_pref, ''), 'all'), COALESCE(muted, 0)
		FROM conversation_members
		WHERE conversation_id = $1 AND member_kind = $2 AND member_id = $3`,
		convID, string(memberKind), memberID,
	).Scan(&pref, &muted)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "all", nil
		}
		return "all", mapPGErr(err)
	}
	if muted != 0 || pref == "muted" {
		return "muted", nil
	}
	if pref == "mentions" {
		return "mentions", nil
	}
	return "all", nil
}

func (s *PGStore) SetConversationPinned(ctx context.Context, convID string, memberKind protocol.PrincipalKind, memberID string, pinned bool, now int64) error {
	pinnedInt := 0
	if pinned {
		pinnedInt = 1
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO conversation_members (
			conversation_id, member_kind, member_id,
			read_seq, mention_unread, pinned, muted, notification_pref, joined_at
		) VALUES ($1, $2, $3, 0, 0, $4, 0, 'all', $5)
		ON CONFLICT (conversation_id, member_kind, member_id) DO UPDATE SET
			pinned = EXCLUDED.pinned`,
		convID, string(memberKind), memberID, pinnedInt, now,
	)
	return mapPGErr(err)
}

func (s *PGStore) MarkInboxItemsRead(ctx context.Context, channelID, userID string, itemIDs []string, readAt int64) (int, error) {
	clean := store.NormalizeStringsSet(itemIDs)
	if len(clean) == 0 {
		return 0, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, mapPGErr(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	marked := 0
	for _, id := range clean {
		tag, err := tx.Exec(ctx, `
			INSERT INTO inbox_read_items (user_id, channel_id, item_id, read_at)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (user_id, channel_id, item_id) DO NOTHING`, userID, channelID, id, readAt)
		if err != nil {
			return 0, mapPGErr(err)
		}
		if tag.RowsAffected() > 0 {
			marked++
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, mapPGErr(err)
	}
	return marked, nil
}

func (s *PGStore) ListReadInboxItemIDs(ctx context.Context, channelID, userID string) (map[string]int64, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT item_id, read_at FROM inbox_read_items WHERE channel_id = $1 AND user_id = $2`, channelID, userID)
	if err != nil {
		return nil, mapPGErr(err)
	}
	defer rows.Close()
	out := make(map[string]int64)
	for rows.Next() {
		var id string
		var ts int64
		if err := rows.Scan(&id, &ts); err != nil {
			return nil, err
		}
		out[id] = ts
	}
	return out, rows.Err()
}

func (s *PGStore) GetThread(ctx context.Context, channelID, convID, rootMsgID string, afterSeq *int64, limit int) (protocol.ThreadResponse, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rootMsg, err := scanPGMessageDto(s.pool.QueryRow(ctx, `
		SELECT id, channel_id, conversation_id, seq, sender_kind, sender_id,
		       client_msg_id, thread_root_id, reply_to_id, kind, body_text,
		       payload_json, created_at, edited_at, recalled_at
		FROM messages WHERE channel_id = $1 AND conversation_id = $2 AND id = $3`,
		channelID, convID, rootMsgID,
	))
	if err != nil {
		return protocol.ThreadResponse{}, err
	}

	after := int64(0)
	if afterSeq != nil {
		after = *afterSeq
	}
	replyRows, err := s.pool.Query(ctx, `
		SELECT id, channel_id, conversation_id, seq, sender_kind, sender_id,
		       client_msg_id, thread_root_id, reply_to_id, kind, body_text,
		       payload_json, created_at, edited_at, recalled_at
		FROM messages
		WHERE channel_id = $1 AND conversation_id = $2 AND thread_root_id = $3 AND seq > $4
		ORDER BY seq ASC LIMIT $5`,
		channelID, convID, rootMsgID, after, limit+1,
	)
	if err != nil {
		return protocol.ThreadResponse{}, mapPGErr(err)
	}
	defer replyRows.Close()

	replies := []protocol.MessageDto{}
	for replyRows.Next() {
		m, err := scanPGMessageDto(replyRows)
		if err != nil {
			return protocol.ThreadResponse{}, err
		}
		replies = append(replies, m)
	}
	if err := replyRows.Err(); err != nil {
		return protocol.ThreadResponse{}, err
	}
	hasMore := len(replies) > limit
	if hasMore {
		replies = replies[:limit]
	}

	// Include tasks created from replies, even outside the requested page.
	workRows, err := s.pool.Query(ctx, `
		WITH thread_ids(id) AS (
			SELECT $3::text UNION ALL SELECT id FROM messages
			WHERE channel_id = $1 AND conversation_id = $2 AND thread_root_id = $3
		)
		SELECT id, channel_id, number, title, description_md, status, priority,
		       assignee_kind, assignee_id, reviewer_user_id, milestone_id,
		       start_at, due_at, progress_pct, board_order,
		       source_conversation_id, source_message_id, source_message_ids_json,
		       labels_json, created_by, created_at, updated_at
		FROM work_items
		WHERE channel_id = $1 AND source_conversation_id = $2 AND (
			source_message_id IN (SELECT id FROM thread_ids) OR EXISTS (
				SELECT 1 FROM json_array_elements_text(source_message_ids_json::json) WHERE value IN (SELECT id FROM thread_ids)
			)
		)
		ORDER BY created_at ASC`, channelID, convID, rootMsgID)
	if err != nil {
		return protocol.ThreadResponse{}, mapPGErr(err)
	}
	defer workRows.Close()

	linked := []protocol.WorkItemDto{}
	for workRows.Next() {
		w, err := scanPGWorkItemRecord(workRows)
		if err != nil {
			return protocol.ThreadResponse{}, err
		}
		linked = append(linked, w.ToDto())
	}
	if err := workRows.Err(); err != nil {
		return protocol.ThreadResponse{}, err
	}

	return protocol.ThreadResponse{
		RootMessage:     rootMsg,
		Replies:         replies,
		LinkedWorkItems: linked,
		HasMore:         hasMore,
	}, nil
}

func (s *PGStore) SearchMessages(ctx context.Context, query store.SearchQuery) ([]protocol.MessageDto, error) {
	if query.RestrictConversations && len(query.AllowedConversationIDs) == 0 {
		return []protocol.MessageDto{}, nil
	}
	trimmed := strings.TrimSpace(query.Query)
	if trimmed == "" {
		return []protocol.MessageDto{}, nil
	}
	limit := query.Limit
	if limit <= 0 || limit > 101 {
		limit = 50
	}

	likePat := "%" + store.EscapeLikePattern(trimmed) + "%"
	var b strings.Builder
	args := []any{query.ChannelID, trimmed, likePat}
	b.WriteString(`
		SELECT id, channel_id, conversation_id, seq, sender_kind, sender_id,
		       client_msg_id, thread_root_id, reply_to_id, kind, body_text,
		       payload_json, created_at, edited_at, recalled_at
		FROM messages
		WHERE channel_id = $1 AND recalled_at IS NULL
		  AND (to_tsvector('simple', body_text) @@ plainto_tsquery('simple', $2) OR body_text ILIKE $3 ESCAPE '\')`)

	idx := 4
	if query.RestrictConversations {
		b.WriteString(fmt.Sprintf(` AND conversation_id = ANY($%d)`, idx))
		args = append(args, query.AllowedConversationIDs)
		idx++
	}
	b.WriteString(fmt.Sprintf(` ORDER BY created_at DESC, seq DESC, id DESC LIMIT $%d OFFSET $%d`, idx, idx+1))
	args = append(args, limit, query.Offset)

	rows, err := s.pool.Query(ctx, b.String(), args...)
	if err != nil {
		return nil, mapPGErr(err)
	}
	defer rows.Close()

	out := []protocol.MessageDto{}
	for rows.Next() {
		m, err := scanPGMessageDto(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *PGStore) SearchWorkItems(ctx context.Context, query store.SearchQuery) ([]protocol.WorkItemDto, error) {
	if query.RestrictWorkItems && len(query.AllowedWorkItemIDs) == 0 {
		return []protocol.WorkItemDto{}, nil
	}
	trimmed := strings.TrimSpace(query.Query)
	if trimmed == "" {
		return []protocol.WorkItemDto{}, nil
	}
	limit := query.Limit
	if limit <= 0 || limit > 101 {
		limit = 50
	}
	likePat := "%" + store.EscapeLikePattern(trimmed) + "%"
	var b strings.Builder
	args := []any{query.ChannelID, trimmed, likePat}
	b.WriteString(`
		SELECT id, channel_id, number, title, description_md, status, priority,
		       assignee_kind, assignee_id, reviewer_user_id, milestone_id,
		       start_at, due_at, progress_pct, board_order,
		       source_conversation_id, source_message_id, source_message_ids_json,
		       labels_json, created_by, created_at, updated_at
		FROM work_items
		WHERE channel_id = $1
		  AND (to_tsvector('simple', title || ' ' || description_md) @@ plainto_tsquery('simple', $2)
		       OR title ILIKE $3 ESCAPE '\' OR description_md ILIKE $3 ESCAPE '\')`)
	idx := 4
	if query.RestrictWorkItems {
		b.WriteString(fmt.Sprintf(` AND id = ANY($%d)`, idx))
		args = append(args, query.AllowedWorkItemIDs)
		idx++
	}
	b.WriteString(fmt.Sprintf(` ORDER BY updated_at DESC, id DESC LIMIT $%d OFFSET $%d`, idx, idx+1))
	args = append(args, limit, query.Offset)

	rows, err := s.pool.Query(ctx, b.String(), args...)
	if err != nil {
		return nil, mapPGErr(err)
	}
	defer rows.Close()

	out := []protocol.WorkItemDto{}
	for rows.Next() {
		w, err := scanPGWorkItemRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w.ToDto())
	}
	return out, rows.Err()
}

func (s *PGStore) SearchAttachments(ctx context.Context, query store.SearchQuery) ([]protocol.AttachmentDto, error) {
	trimmed := strings.TrimSpace(query.Query)
	if trimmed == "" {
		return []protocol.AttachmentDto{}, nil
	}
	if query.RestrictConversations && len(query.AllowedConversationIDs) == 0 &&
		query.RestrictWorkItems && len(query.AllowedWorkItemIDs) == 0 {
		return []protocol.AttachmentDto{}, nil
	}
	limit := query.Limit
	if limit <= 0 || limit > 101 {
		limit = 50
	}
	likePat := "%" + store.EscapeLikePattern(trimmed) + "%"
	var b strings.Builder
	args := []any{query.ChannelID, likePat}
	idx := 3
	b.WriteString(`
		SELECT id, channel_id, uploader_id, file_name, mime_type, size_bytes,
		       sha256_hex, storage_backend, storage_key, external_url, scope_kind, scope_id, created_at
		FROM attachments
		WHERE channel_id = $1 AND file_name ILIKE $2 ESCAPE '\'`)

	if query.RestrictConversations || query.RestrictWorkItems {
		var scopeConds []string
		if query.RestrictConversations {
			if len(query.AllowedConversationIDs) > 0 {
				scopeConds = append(scopeConds, fmt.Sprintf(`(scope_kind = 'conversation' AND scope_id = ANY($%d))`, idx))
				args = append(args, query.AllowedConversationIDs)
				idx++
			}
		} else {
			scopeConds = append(scopeConds, `scope_kind = 'conversation'`)
		}
		if query.RestrictWorkItems {
			if len(query.AllowedWorkItemIDs) > 0 {
				scopeConds = append(scopeConds, fmt.Sprintf(`(scope_kind = 'work_item' AND scope_id = ANY($%d))`, idx))
				args = append(args, query.AllowedWorkItemIDs)
				idx++
			}
		} else {
			scopeConds = append(scopeConds, `scope_kind = 'work_item'`)
		}
		if len(scopeConds) == 0 {
			return []protocol.AttachmentDto{}, nil
		}
		b.WriteString(` AND (` + strings.Join(scopeConds, " OR ") + `)`)
	}

	b.WriteString(fmt.Sprintf(` ORDER BY created_at DESC, id DESC LIMIT $%d OFFSET $%d`, idx, idx+1))
	args = append(args, limit, query.Offset)

	rows, err := s.pool.Query(ctx, b.String(), args...)
	if err != nil {
		return nil, mapPGErr(err)
	}
	defer rows.Close()

	out := []protocol.AttachmentDto{}
	for rows.Next() {
		a, err := scanPGAttachmentRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a.ToDto())
	}
	return out, rows.Err()
}

func scanPGAttachmentRecord(row pgx.Row) (store.AttachmentRecord, error) {
	var a store.AttachmentRecord
	var sk string
	err := row.Scan(
		&a.ID, &a.ChannelID, &a.UploaderID, &a.FileName, &a.MimeType,
		&a.SizeBytes, &a.SHA256Hex, &a.StorageBackend, &a.StorageKey, &a.ExternalURL, &sk, &a.ScopeID, &a.CreatedAt,
	)
	if err != nil {
		return store.AttachmentRecord{}, mapPGErr(err)
	}
	if a.StorageBackend == "" {
		a.StorageBackend = "local"
	}
	a.ScopeKind = protocol.AttachmentScopeKind(sk)
	return a, nil
}

func (s *PGStore) GetAttachmentBySHA256(ctx context.Context, channelID, sha256Hex string) (store.AttachmentRecord, error) {
	return scanPGAttachmentRecord(s.pool.QueryRow(ctx, `
		SELECT id, channel_id, uploader_id, file_name, mime_type, size_bytes,
		       sha256_hex, storage_backend, storage_key, external_url, scope_kind, scope_id, created_at
		FROM attachments WHERE channel_id = $1 AND sha256_hex = $2 LIMIT 1`, channelID, sha256Hex))
}

func (s *PGStore) CreateAttachment(ctx context.Context, att store.AttachmentRecord) (protocol.AttachmentDto, error) {
	if att.StorageBackend == "" {
		att.StorageBackend = "local"
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO attachments (
			id, channel_id, uploader_id, file_name, mime_type, size_bytes,
			sha256_hex, storage_backend, storage_key, external_url, scope_kind, scope_id, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		att.ID, att.ChannelID, att.UploaderID, att.FileName, att.MimeType,
		att.SizeBytes, att.SHA256Hex, att.StorageBackend, att.StorageKey, att.ExternalURL, string(att.ScopeKind), att.ScopeID, att.CreatedAt,
	)
	if err != nil {
		return protocol.AttachmentDto{}, mapPGErr(err)
	}
	return att.ToDto(), nil
}

func (s *PGStore) GetAttachmentByID(ctx context.Context, channelID, attID string) (store.AttachmentRecord, error) {
	return scanPGAttachmentRecord(s.pool.QueryRow(ctx, `
		SELECT id, channel_id, uploader_id, file_name, mime_type, size_bytes,
		       sha256_hex, storage_backend, storage_key, external_url, scope_kind, scope_id, created_at
		FROM attachments WHERE channel_id = $1 AND id = $2`, channelID, attID))
}

func (s *PGStore) CreateMediaAvatar(ctx context.Context, rec store.MediaAvatarRecord) error {
	if rec.StorageBackend == "" {
		rec.StorageBackend = "local"
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO media_avatars (
			id, user_id, storage_backend, storage_key, external_url,
			content_type, size_bytes, width, height, sha256_hex, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		rec.ID, rec.UserID, rec.StorageBackend, rec.StorageKey, rec.ExternalURL,
		rec.ContentType, rec.SizeBytes, rec.Width, rec.Height, rec.SHA256Hex, rec.CreatedAt,
	)
	return mapPGErr(err)
}

func scanPGMediaAvatarRecord(row pgx.Row) (store.MediaAvatarRecord, error) {
	var r store.MediaAvatarRecord
	err := row.Scan(
		&r.ID, &r.UserID, &r.StorageBackend, &r.StorageKey, &r.ExternalURL,
		&r.ContentType, &r.SizeBytes, &r.Width, &r.Height, &r.SHA256Hex, &r.CreatedAt,
	)
	if err != nil {
		return store.MediaAvatarRecord{}, mapPGErr(err)
	}
	if r.StorageBackend == "" {
		r.StorageBackend = "local"
	}
	return r, nil
}

func (s *PGStore) GetMediaAvatarByID(ctx context.Context, id string) (store.MediaAvatarRecord, error) {
	return scanPGMediaAvatarRecord(s.pool.QueryRow(ctx, `
		SELECT id, user_id, storage_backend, storage_key, external_url,
		       content_type, size_bytes, width, height, sha256_hex, created_at
		FROM media_avatars WHERE id = $1`, id))
}

func (s *PGStore) ListMediaAvatarsByUser(ctx context.Context, userID string) ([]store.MediaAvatarRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, user_id, storage_backend, storage_key, external_url,
		       content_type, size_bytes, width, height, sha256_hex, created_at
		FROM media_avatars WHERE user_id = $1 ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, mapPGErr(err)
	}
	defer rows.Close()
	out := []store.MediaAvatarRecord{}
	for rows.Next() {
		r, err := scanPGMediaAvatarRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *PGStore) DeleteMediaAvatar(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM media_avatars WHERE id = $1`, id)
	return mapPGErr(err)
}

func (s *PGStore) CreateAttachmentUpload(ctx context.Context, up store.AttachmentUploadRecord) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO attachment_uploads (
			upload_id, channel_id, uploader_id, file_name, mime_type,
			total_size, sha256_hex, received_bytes, temp_path, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		up.UploadID, up.ChannelID, up.UploaderID, up.FileName, up.MimeType,
		up.TotalSize, up.SHA256Hex, up.ReceivedBytes, up.TempPath, up.CreatedAt,
	)
	return mapPGErr(err)
}

func (s *PGStore) GetAttachmentUpload(ctx context.Context, channelID, uploadID string) (store.AttachmentUploadRecord, error) {
	var up store.AttachmentUploadRecord
	var sha sql.NullString
	err := s.pool.QueryRow(ctx, `
		SELECT upload_id, channel_id, uploader_id, file_name, mime_type,
		       total_size, sha256_hex, received_bytes, temp_path, created_at
		FROM attachment_uploads WHERE channel_id = $1 AND upload_id = $2`, channelID, uploadID,
	).Scan(&up.UploadID, &up.ChannelID, &up.UploaderID, &up.FileName, &up.MimeType,
		&up.TotalSize, &sha, &up.ReceivedBytes, &up.TempPath, &up.CreatedAt)
	if err != nil {
		return store.AttachmentUploadRecord{}, mapPGErr(err)
	}
	if sha.Valid {
		v := sha.String
		up.SHA256Hex = &v
	}
	return up, nil
}

func (s *PGStore) UpdateAttachmentUpload(ctx context.Context, uploadID string, receivedBytes int64, sha256Hex *string) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE attachment_uploads
		SET received_bytes = $1, sha256_hex = COALESCE($2, sha256_hex)
		WHERE upload_id = $3`, receivedBytes, sha256Hex, uploadID)
	if err != nil {
		return mapPGErr(err)
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *PGStore) DeleteAttachmentUpload(ctx context.Context, uploadID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM attachment_uploads WHERE upload_id = $1`, uploadID)
	return mapPGErr(err)
}

// --- WorkStore ---

func scanPGWorkItemRecord(row pgx.Row) (store.WorkItemRecord, error) {
	var w store.WorkItemRecord
	var status, priority, srcIDsJSON, labelsJSON string
	var assigneeKind, assigneeID, reviewer, milestoneID, srcConv, srcMsg sql.NullString
	var startAt, dueAt sql.NullInt64

	err := row.Scan(
		&w.ID, &w.ChannelID, &w.Number, &w.Title, &w.DescriptionMD, &status, &priority,
		&assigneeKind, &assigneeID, &reviewer, &milestoneID,
		&startAt, &dueAt, &w.ProgressPct, &w.BoardOrder,
		&srcConv, &srcMsg, &srcIDsJSON, &labelsJSON,
		&w.CreatedBy, &w.CreatedAt, &w.UpdatedAt,
	)
	if err != nil {
		return store.WorkItemRecord{}, mapPGErr(err)
	}
	w.Status = protocol.WorkItemStatus(status)
	w.Priority = protocol.WorkItemPriority(priority)
	if assigneeKind.Valid && assigneeKind.String != "" {
		v := protocol.PrincipalKind(assigneeKind.String)
		w.AssigneeKind = &v
	}
	if assigneeID.Valid {
		v := assigneeID.String
		w.AssigneeID = &v
	}
	if reviewer.Valid {
		v := reviewer.String
		w.ReviewerUserID = &v
	}
	if milestoneID.Valid {
		v := milestoneID.String
		w.MilestoneID = &v
	}
	if startAt.Valid {
		v := startAt.Int64
		w.StartAt = &v
	}
	if dueAt.Valid {
		v := dueAt.Int64
		w.DueAt = &v
	}
	if srcConv.Valid {
		v := srcConv.String
		w.SourceConversationID = &v
	}
	if srcMsg.Valid {
		v := srcMsg.String
		w.SourceMessageID = &v
	}
	if err := store.UnmarshalJSONString(srcIDsJSON, &w.SourceMessageIDs); err != nil {
		return store.WorkItemRecord{}, err
	}
	if err := store.UnmarshalJSONString(labelsJSON, &w.Labels); err != nil {
		return store.WorkItemRecord{}, err
	}
	return w, nil
}

func (s *PGStore) QueryWorkViews(ctx context.Context, channelID string, filter store.WorkViewsFilter) (store.WorkViewsResult, error) {
	res := store.WorkViewsResult{
		Items:        []protocol.WorkItemDto{},
		Milestones:   []protocol.WorkMilestoneDto{},
		Dependencies: []protocol.WorkItemDependencyDto{},
		SCMLinks:     []protocol.ScmWorkLinkDto{},
	}

	if !filter.RestrictWorkItems || len(filter.AllowedWorkItemIDs) > 0 {
		var b strings.Builder
		args := []any{channelID}
		idx := 2
		b.WriteString(`
			SELECT id, channel_id, number, title, description_md, status, priority,
			       assignee_kind, assignee_id, reviewer_user_id, milestone_id,
			       start_at, due_at, progress_pct, board_order,
			       source_conversation_id, source_message_id, source_message_ids_json,
			       labels_json, created_by, created_at, updated_at
			FROM work_items WHERE channel_id = $1`)
		if filter.Status != nil {
			b.WriteString(fmt.Sprintf(` AND status = $%d`, idx))
			args = append(args, string(*filter.Status))
			idx++
		}
		if filter.AssigneeID != nil {
			b.WriteString(fmt.Sprintf(` AND assignee_id = $%d`, idx))
			args = append(args, *filter.AssigneeID)
			idx++
		}
		if filter.MilestoneID != nil {
			b.WriteString(fmt.Sprintf(` AND milestone_id = $%d`, idx))
			args = append(args, *filter.MilestoneID)
			idx++
		}
		if filter.FromTS != nil {
			b.WriteString(fmt.Sprintf(` AND (due_at IS NULL OR due_at >= $%d)`, idx))
			args = append(args, *filter.FromTS)
			idx++
		}
		if filter.ToTS != nil {
			b.WriteString(fmt.Sprintf(` AND (start_at IS NULL OR start_at <= $%d)`, idx))
			args = append(args, *filter.ToTS)
			idx++
		}
		if filter.RestrictWorkItems {
			b.WriteString(fmt.Sprintf(` AND id = ANY($%d)`, idx))
			args = append(args, filter.AllowedWorkItemIDs)
		}
		b.WriteString(` ORDER BY board_order ASC, number ASC`)

		rows, err := s.pool.Query(ctx, b.String(), args...)
		if err != nil {
			return res, mapPGErr(err)
		}
		defer rows.Close()
		visibleItemIDs := make(map[string]struct{})
		for rows.Next() {
			w, err := scanPGWorkItemRecord(rows)
			if err != nil {
				return res, err
			}
			if filter.Label != nil {
				hasLabel := false
				for _, l := range w.Labels {
					if l == *filter.Label {
						hasLabel = true
						break
					}
				}
				if !hasLabel {
					continue
				}
			}
			visibleItemIDs[w.ID] = struct{}{}
			res.Items = append(res.Items, w.ToDto())
		}
		if err := rows.Err(); err != nil {
			return res, err
		}

		depRows, err := s.pool.Query(ctx, `
			SELECT id, channel_id, predecessor_id, successor_id, relation_type, created_at
			FROM work_item_dependencies WHERE channel_id = $1 ORDER BY created_at ASC`, channelID)
		if err != nil {
			return res, mapPGErr(err)
		}
		defer depRows.Close()
		for depRows.Next() {
			var d store.WorkDependencyRecord
			var rt string
			if err := depRows.Scan(&d.ID, &d.ChannelID, &d.PredecessorID, &d.SuccessorID, &rt, &d.CreatedAt); err != nil {
				return res, err
			}
			d.RelationType = protocol.DependencyRelationType(rt)
			if filter.RestrictWorkItems {
				_, okPred := visibleItemIDs[d.PredecessorID]
				_, okSucc := visibleItemIDs[d.SuccessorID]
				if !okPred || !okSucc {
					continue
				}
			}
			res.Dependencies = append(res.Dependencies, d.ToDto())
		}
		if err := depRows.Err(); err != nil {
			return res, err
		}

		scmRows, err := s.pool.Query(ctx, `
			SELECT id, channel_id, work_item_id, scm_connection_id, provider, link_kind,
			       external_number, external_url, external_state, ci_status, updated_at
			FROM scm_work_links WHERE channel_id = $1 ORDER BY updated_at DESC`, channelID)
		if err != nil {
			return res, mapPGErr(err)
		}
		defer scmRows.Close()
		for scmRows.Next() {
			var l protocol.ScmWorkLinkDto
			var prov, lk string
			var ci sql.NullString
			if err := scmRows.Scan(&l.ID, &l.ChannelID, &l.WorkItemID, &l.SCMConnectionID, &prov, &lk,
				&l.ExternalNumber, &l.ExternalURL, &l.ExternalState, &ci, &l.UpdatedAt); err != nil {
				return res, err
			}
			l.Provider = protocol.ScmProvider(prov)
			l.LinkKind = protocol.ScmLinkKind(lk)
			if ci.Valid {
				v := ci.String
				l.CIStatus = &v
			}
			if filter.RestrictWorkItems {
				if _, ok := visibleItemIDs[l.WorkItemID]; !ok {
					continue
				}
			}
			res.SCMLinks = append(res.SCMLinks, l)
		}
		if err := scmRows.Err(); err != nil {
			return res, err
		}
	}

	if !filter.RestrictMilestones || len(filter.AllowedMilestoneIDs) > 0 {
		var mb strings.Builder
		margs := []any{channelID}
		mb.WriteString(`SELECT id, channel_id, title, target_date, state, created_at FROM work_milestones WHERE channel_id = $1`)
		if filter.RestrictMilestones {
			mb.WriteString(` AND id = ANY($2)`)
			margs = append(margs, filter.AllowedMilestoneIDs)
		}
		mb.WriteString(` ORDER BY target_date ASC`)
		mRows, err := s.pool.Query(ctx, mb.String(), margs...)
		if err != nil {
			return res, mapPGErr(err)
		}
		defer mRows.Close()
		for mRows.Next() {
			var m store.WorkMilestoneRecord
			var st string
			if err := mRows.Scan(&m.ID, &m.ChannelID, &m.Title, &m.TargetDate, &st, &m.CreatedAt); err != nil {
				return res, err
			}
			m.State = protocol.MilestoneState(st)
			res.Milestones = append(res.Milestones, m.ToDto())
		}
		if err := mRows.Err(); err != nil {
			return res, err
		}
	}

	return res, nil
}

func (s *PGStore) CreateWorkItemSequential(ctx context.Context, item store.WorkItemRecord) (protocol.WorkItemDto, error) {
	if item.Status == "" {
		item.Status = protocol.WorkItemStatusTodo
	}
	if item.Priority == "" {
		item.Priority = protocol.WorkItemPriorityMedium
	}
	if item.SourceMessageID == nil && len(item.SourceMessageIDs) > 0 {
		first := item.SourceMessageIDs[0]
		item.SourceMessageID = &first
	}
	srcIDsJSON, err := store.MarshalJSONString(item.SourceMessageIDs, "[]")
	if err != nil {
		return protocol.WorkItemDto{}, err
	}
	labelsJSON, err := store.MarshalJSONString(store.NormalizeStringsSet(item.Labels), "[]")
	if err != nil {
		return protocol.WorkItemDto{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return protocol.WorkItemDto{}, mapPGErr(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	_, _ = tx.Exec(ctx, `SELECT id FROM channels WHERE id = $1 FOR UPDATE`, item.ChannelID)

	var nextNum int32
	if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(number), 0) + 1 FROM work_items WHERE channel_id = $1`, item.ChannelID).Scan(&nextNum); err != nil {
		return protocol.WorkItemDto{}, mapPGErr(err)
	}
	item.Number = nextNum
	var ak *string
	if item.AssigneeKind != nil {
		v := string(*item.AssigneeKind)
		ak = &v
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO work_items (
			id, channel_id, number, title, description_md, status, priority,
			assignee_kind, assignee_id, reviewer_user_id, milestone_id,
			start_at, due_at, progress_pct, board_order,
			source_conversation_id, source_message_id, source_message_ids_json,
			labels_json, created_by, created_at, updated_at
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7,
			$8, $9, $10, $11,
			$12, $13, $14, $15,
			$16, $17, $18,
			$19, $20, $21, $22
		)`,
		item.ID, item.ChannelID, item.Number, item.Title, item.DescriptionMD,
		string(item.Status), string(item.Priority), ak, item.AssigneeID,
		item.ReviewerUserID, item.MilestoneID, item.StartAt, item.DueAt,
		item.ProgressPct, item.BoardOrder, item.SourceConversationID,
		item.SourceMessageID, srcIDsJSON, labelsJSON,
		item.CreatedBy, item.CreatedAt, item.UpdatedAt,
	); err != nil {
		return protocol.WorkItemDto{}, mapPGErr(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return protocol.WorkItemDto{}, mapPGErr(err)
	}
	return item.ToDto(), nil
}

func (s *PGStore) GetWorkItem(ctx context.Context, channelID, itemID string) (protocol.WorkItemDto, error) {
	w, err := scanPGWorkItemRecord(s.pool.QueryRow(ctx, `
		SELECT id, channel_id, number, title, description_md, status, priority,
		       assignee_kind, assignee_id, reviewer_user_id, milestone_id,
		       start_at, due_at, progress_pct, board_order,
		       source_conversation_id, source_message_id, source_message_ids_json,
		       labels_json, created_by, created_at, updated_at
		FROM work_items WHERE channel_id = $1 AND id = $2`, channelID, itemID))
	if err != nil {
		return protocol.WorkItemDto{}, err
	}
	return w.ToDto(), nil
}

func (s *PGStore) PatchWorkItem(ctx context.Context, channelID, itemID string, patch store.WorkItemPatch, now int64) (protocol.WorkItemDto, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return protocol.WorkItemDto{}, mapPGErr(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	cur, err := scanPGWorkItemRecord(tx.QueryRow(ctx, `
		SELECT id, channel_id, number, title, description_md, status, priority,
		       assignee_kind, assignee_id, reviewer_user_id, milestone_id,
		       start_at, due_at, progress_pct, board_order,
		       source_conversation_id, source_message_id, source_message_ids_json,
		       labels_json, created_by, created_at, updated_at
		FROM work_items WHERE channel_id = $1 AND id = $2 FOR UPDATE`, channelID, itemID))
	if err != nil {
		return protocol.WorkItemDto{}, err
	}
	if patch.Title != nil {
		cur.Title = *patch.Title
	}
	if patch.DescriptionMD != nil {
		cur.DescriptionMD = *patch.DescriptionMD
	}
	if patch.Status != nil {
		cur.Status = *patch.Status
	}
	if patch.Priority != nil {
		cur.Priority = *patch.Priority
	}
	if patch.AssigneeKind != nil {
		cur.AssigneeKind = patch.AssigneeKind
	}
	if patch.AssigneeID != nil {
		cur.AssigneeID = patch.AssigneeID
	}
	if patch.ReviewerUserID != nil {
		cur.ReviewerUserID = patch.ReviewerUserID
	}
	if patch.MilestoneID != nil {
		cur.MilestoneID = patch.MilestoneID
	}
	if patch.StartAt != nil {
		cur.StartAt = patch.StartAt
	}
	if patch.DueAt != nil {
		cur.DueAt = patch.DueAt
	}
	if patch.ProgressPct != nil {
		cur.ProgressPct = *patch.ProgressPct
	}
	if patch.BoardOrder != nil {
		cur.BoardOrder = *patch.BoardOrder
	}
	if patch.Labels != nil {
		cur.Labels = store.NormalizeStringsSet(*patch.Labels)
	}
	cur.UpdatedAt = now
	labelsJSON, err := store.MarshalJSONString(cur.Labels, "[]")
	if err != nil {
		return protocol.WorkItemDto{}, err
	}
	var ak *string
	if cur.AssigneeKind != nil {
		v := string(*cur.AssigneeKind)
		ak = &v
	}
	if _, err := tx.Exec(ctx, `
		UPDATE work_items
		SET title = $1, description_md = $2, status = $3, priority = $4,
		    assignee_kind = $5, assignee_id = $6, reviewer_user_id = $7, milestone_id = $8,
		    start_at = $9, due_at = $10, progress_pct = $11, board_order = $12,
		    labels_json = $13, updated_at = $14
		WHERE channel_id = $15 AND id = $16`,
		cur.Title, cur.DescriptionMD, string(cur.Status), string(cur.Priority),
		ak, cur.AssigneeID, cur.ReviewerUserID, cur.MilestoneID,
		cur.StartAt, cur.DueAt, cur.ProgressPct, cur.BoardOrder,
		labelsJSON, cur.UpdatedAt, channelID, itemID,
	); err != nil {
		return protocol.WorkItemDto{}, mapPGErr(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return protocol.WorkItemDto{}, mapPGErr(err)
	}
	return cur.ToDto(), nil
}

func (s *PGStore) CreateWorkDependencyChecked(ctx context.Context, dep store.WorkDependencyRecord) (protocol.WorkItemDependencyDto, error) {
	if dep.RelationType == "" {
		dep.RelationType = protocol.DependencyRelationTypeFinishToStart
	}
	if dep.PredecessorID == dep.SuccessorID {
		return protocol.WorkItemDependencyDto{}, store.ErrDependencyCycle
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return protocol.WorkItemDependencyDto{}, mapPGErr(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	_, _ = tx.Exec(ctx, `SELECT id FROM channels WHERE id = $1 FOR UPDATE`, dep.ChannelID)

	var count int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM work_items WHERE channel_id = $1 AND id IN ($2, $3)`,
		dep.ChannelID, dep.PredecessorID, dep.SuccessorID,
	).Scan(&count); err != nil {
		return protocol.WorkItemDependencyDto{}, mapPGErr(err)
	}
	if count != 2 {
		return protocol.WorkItemDependencyDto{}, store.ErrNotFound
	}

	adj := make(map[string][]string)
	rows, err := tx.Query(ctx, `
		SELECT predecessor_id, successor_id FROM work_item_dependencies WHERE channel_id = $1`,
		dep.ChannelID,
	)
	if err != nil {
		return protocol.WorkItemDependencyDto{}, mapPGErr(err)
	}
	defer rows.Close()
	for rows.Next() {
		var p, sc string
		if err := rows.Scan(&p, &sc); err != nil {
			return protocol.WorkItemDependencyDto{}, err
		}
		adj[p] = append(adj[p], sc)
	}
	if err := rows.Err(); err != nil {
		return protocol.WorkItemDependencyDto{}, err
	}

	if store.HasCycleFromSuccessor(adj, dep.PredecessorID, dep.SuccessorID) {
		return protocol.WorkItemDependencyDto{}, store.ErrDependencyCycle
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO work_item_dependencies (
			id, channel_id, predecessor_id, successor_id, relation_type, created_at
		) VALUES ($1, $2, $3, $4, $5, $6)`,
		dep.ID, dep.ChannelID, dep.PredecessorID, dep.SuccessorID, string(dep.RelationType), dep.CreatedAt,
	); err != nil {
		return protocol.WorkItemDependencyDto{}, mapPGErr(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return protocol.WorkItemDependencyDto{}, mapPGErr(err)
	}
	return dep.ToDto(), nil
}

func (s *PGStore) DeleteWorkDependency(ctx context.Context, channelID, depID string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM work_item_dependencies WHERE channel_id = $1 AND id = $2`, channelID, depID)
	if err != nil {
		return mapPGErr(err)
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *PGStore) ListWorkMilestones(ctx context.Context, channelID string) ([]protocol.WorkMilestoneDto, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, channel_id, title, target_date, state, created_at
		FROM work_milestones WHERE channel_id = $1 ORDER BY target_date ASC`, channelID)
	if err != nil {
		return nil, mapPGErr(err)
	}
	defer rows.Close()

	out := []protocol.WorkMilestoneDto{}
	for rows.Next() {
		var m store.WorkMilestoneRecord
		var st string
		if err := rows.Scan(&m.ID, &m.ChannelID, &m.Title, &m.TargetDate, &st, &m.CreatedAt); err != nil {
			return nil, err
		}
		m.State = protocol.MilestoneState(st)
		out = append(out, m.ToDto())
	}
	return out, rows.Err()
}

func (s *PGStore) CreateWorkMilestone(ctx context.Context, m store.WorkMilestoneRecord) (protocol.WorkMilestoneDto, error) {
	if m.State == "" {
		m.State = protocol.MilestoneStateOpen
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO work_milestones (id, channel_id, title, target_date, state, created_at)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		m.ID, m.ChannelID, m.Title, m.TargetDate, string(m.State), m.CreatedAt,
	)
	if err != nil {
		return protocol.WorkMilestoneDto{}, mapPGErr(err)
	}
	return m.ToDto(), nil
}

// --- ExecStore ---

const pgExecSelectCols = `
	id, channel_id, work_item_id, conversation_id, trigger_message_id, parent_execution_id,
	agent_id, worker_device_id, requester_user_id, approval_target,
	lease_id, lease_token, phase, status, core_session_id, core_run_id,
	progress_pct, prompt, workspace_hint, result_summary_md, error_code, error_message,
	lease_expires_at, delivered_to_worker_at, created_at, updated_at`

func scanPGTaskExecution(row pgx.Row) (store.TaskExecutionRecord, error) {
	var e store.TaskExecutionRecord
	var workID, trigID, parentID, coreSess, coreRun, wsHint, resMD, errCode, errMsg sql.NullString
	var delivered sql.NullInt64
	var approvalTarget, phase, status string

	err := row.Scan(
		&e.ID, &e.ChannelID, &workID, &e.ConversationID, &trigID, &parentID,
		&e.AgentID, &e.WorkerDeviceID, &e.RequesterUserID, &approvalTarget,
		&e.LeaseID, &e.LeaseToken, &phase, &status, &coreSess, &coreRun,
		&e.ProgressPct, &e.Prompt, &wsHint, &resMD, &errCode, &errMsg,
		&e.LeaseExpiresAt, &delivered, &e.CreatedAt, &e.UpdatedAt,
	)
	if err != nil {
		return store.TaskExecutionRecord{}, mapPGErr(err)
	}
	e.ApprovalTarget = protocol.ApprovalTarget(approvalTarget)
	e.Phase = protocol.ExecutionPhase(phase)
	e.Status = protocol.ExecutionStatus(status)
	if workID.Valid {
		v := workID.String
		e.WorkItemID = &v
	}
	if trigID.Valid {
		v := trigID.String
		e.TriggerMessageID = &v
	}
	if parentID.Valid {
		v := parentID.String
		e.ParentExecutionID = &v
	}
	if coreSess.Valid {
		v := coreSess.String
		e.CoreSessionID = &v
	}
	if coreRun.Valid {
		v := coreRun.String
		e.CoreRunID = &v
	}
	if wsHint.Valid {
		v := wsHint.String
		e.WorkspaceHint = &v
	}
	if resMD.Valid {
		v := resMD.String
		e.ResultSummaryMD = &v
	}
	if errCode.Valid {
		v := errCode.String
		e.ErrorCode = &v
	}
	if errMsg.Valid {
		v := errMsg.String
		e.ErrorMessage = &v
	}
	if delivered.Valid {
		v := delivered.Int64
		e.DeliveredToWorkerAt = &v
	}
	return e, nil
}

func (s *PGStore) CreateTaskExecution(ctx context.Context, exec store.TaskExecutionRecord) (protocol.TaskExecutionDto, error) {
	if exec.ApprovalTarget == "" {
		exec.ApprovalTarget = protocol.ApprovalTargetOwner
	}
	if exec.Phase == "" {
		exec.Phase = protocol.ExecutionPhasePlanning
	}
	if exec.Status == "" {
		exec.Status = protocol.ExecutionStatusQueued
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO task_executions (
			id, channel_id, work_item_id, conversation_id, trigger_message_id, parent_execution_id,
			agent_id, worker_device_id, requester_user_id, approval_target,
			lease_id, lease_token, phase, status, core_session_id, core_run_id,
			progress_pct, prompt, workspace_hint, result_summary_md, error_code, error_message,
			lease_expires_at, delivered_to_worker_at, created_at, updated_at
		) VALUES (
			$1, $2, $3, $4, $5, $6,
			$7, $8, $9, $10,
			$11, $12, $13, $14, $15, $16,
			$17, $18, $19, $20, $21, $22,
			$23, $24, $25, $26
		)`,
		exec.ID, exec.ChannelID, exec.WorkItemID, exec.ConversationID, exec.TriggerMessageID, exec.ParentExecutionID,
		exec.AgentID, exec.WorkerDeviceID, exec.RequesterUserID, string(exec.ApprovalTarget),
		exec.LeaseID, exec.LeaseToken, string(exec.Phase), string(exec.Status), exec.CoreSessionID, exec.CoreRunID,
		exec.ProgressPct, exec.Prompt, exec.WorkspaceHint, exec.ResultSummaryMD, exec.ErrorCode, exec.ErrorMessage,
		exec.LeaseExpiresAt, exec.DeliveredToWorkerAt, exec.CreatedAt, exec.UpdatedAt,
	)
	if err != nil {
		return protocol.TaskExecutionDto{}, mapPGErr(err)
	}
	return exec.ToDto(), nil
}

func (s *PGStore) GetTaskExecution(ctx context.Context, channelID, execID string) (store.TaskExecutionRecord, error) {
	return scanPGTaskExecution(s.pool.QueryRow(ctx, `SELECT `+pgExecSelectCols+` FROM task_executions WHERE channel_id = $1 AND id = $2`, channelID, execID))
}

func (s *PGStore) GetExecutionAncestors(ctx context.Context, channelID, execID string) ([]store.TaskExecutionRecord, error) {
	var ancestors []store.TaskExecutionRecord
	seen := make(map[string]struct{})
	currID := execID
	for currID != "" {
		if _, ok := seen[currID]; ok {
			break
		}
		seen[currID] = struct{}{}
		rec, err := s.GetTaskExecution(ctx, channelID, currID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				break
			}
			return nil, err
		}
		ancestors = append(ancestors, rec)
		if rec.ParentExecutionID == nil {
			break
		}
		currID = *rec.ParentExecutionID
	}
	return ancestors, nil
}

func (s *PGStore) ListPendingExecutionsForWorker(ctx context.Context, channelID, workerDeviceID string) ([]store.TaskExecutionRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+pgExecSelectCols+`
		FROM task_executions
		WHERE channel_id = $1 AND worker_device_id = $2 AND status IN ('queued', 'running', 'awaiting_approval')
		ORDER BY created_at ASC`, channelID, workerDeviceID)
	if err != nil {
		return nil, mapPGErr(err)
	}
	defer rows.Close()

	out := []store.TaskExecutionRecord{}
	for rows.Next() {
		rec, err := scanPGTaskExecution(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *PGStore) MarkExecutionDeliveredToWorker(ctx context.Context, execID string, deliveredAt int64) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE task_executions
		SET delivered_to_worker_at = COALESCE(delivered_to_worker_at, $1),
		    status = CASE WHEN status = 'queued' THEN 'running' ELSE status END,
		    updated_at = $1
		WHERE id = $2`, deliveredAt, execID)
	if err != nil {
		return mapPGErr(err)
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *PGStore) RenewExecutionLease(ctx context.Context, execID, leaseToken string, phase protocol.ExecutionPhase, coreSessionID, coreRunID *string, progressPct *int32, newExpiresAt, now int64) (store.TaskExecutionRecord, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return store.TaskExecutionRecord{}, mapPGErr(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	cur, err := scanPGTaskExecution(tx.QueryRow(ctx, `SELECT `+pgExecSelectCols+` FROM task_executions WHERE id = $1 FOR UPDATE`, execID))
	if err != nil {
		return store.TaskExecutionRecord{}, err
	}
	if cur.LeaseToken != leaseToken || (cur.Status != protocol.ExecutionStatusQueued && cur.LeaseExpiresAt > 0 && cur.LeaseExpiresAt < now) {
		return store.TaskExecutionRecord{}, store.ErrLeaseMismatch
	}
	if cur.Status == protocol.ExecutionStatusCompleted || cur.Status == protocol.ExecutionStatusFailed || cur.Status == protocol.ExecutionStatusCancelled {
		return store.TaskExecutionRecord{}, store.ErrInvalidState
	}

	cur.Phase = phase
	if phase == protocol.ExecutionPhaseAwaitingApproval {
		cur.Status = protocol.ExecutionStatusAwaitingApproval
	} else {
		cur.Status = protocol.ExecutionStatusRunning
	}
	if coreSessionID != nil {
		cur.CoreSessionID = coreSessionID
	}
	if coreRunID != nil {
		cur.CoreRunID = coreRunID
	}
	if progressPct != nil {
		cur.ProgressPct = *progressPct
	}
	cur.LeaseExpiresAt = newExpiresAt
	cur.UpdatedAt = now

	if _, err := tx.Exec(ctx, `
		UPDATE task_executions
		SET phase = $1, status = $2, core_session_id = $3, core_run_id = $4,
		    progress_pct = $5, lease_expires_at = $6, updated_at = $7, delivered_to_worker_at = COALESCE(delivered_to_worker_at, $7)
		WHERE id = $8`,
		string(cur.Phase), string(cur.Status), cur.CoreSessionID, cur.CoreRunID,
		cur.ProgressPct, cur.LeaseExpiresAt, cur.UpdatedAt, execID,
	); err != nil {
		return store.TaskExecutionRecord{}, mapPGErr(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return store.TaskExecutionRecord{}, mapPGErr(err)
	}
	return cur, nil
}

func (s *PGStore) FinishTaskExecution(ctx context.Context, execID string, status protocol.ExecutionTerminalStatus, coreSessionID, coreRunID *string, resultSummaryMD string, errCode, errMsg *string, now int64) (store.TaskExecutionRecord, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return store.TaskExecutionRecord{}, mapPGErr(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	cur, err := scanPGTaskExecution(tx.QueryRow(ctx, `SELECT `+pgExecSelectCols+` FROM task_executions WHERE id = $1 FOR UPDATE`, execID))
	if err != nil {
		return store.TaskExecutionRecord{}, err
	}
	if protocol.ExecutionTerminalStatus(cur.Status).Valid() {
		return store.TaskExecutionRecord{}, store.ErrInvalidState
	}
	if status == protocol.ExecutionTerminalStatusCompleted {
		var blocked bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM approval_requests WHERE execution_id=$1 AND status <> 'approved')`, execID).Scan(&blocked); err != nil {
			return store.TaskExecutionRecord{}, err
		}
		if blocked {
			return store.TaskExecutionRecord{}, store.ErrInvalidState
		}
	}
	cur.Status = protocol.ExecutionStatus(status)
	if coreSessionID != nil {
		cur.CoreSessionID = coreSessionID
	}
	if coreRunID != nil {
		cur.CoreRunID = coreRunID
	}
	cur.ResultSummaryMD = &resultSummaryMD
	cur.ErrorCode = errCode
	cur.ErrorMessage = errMsg
	if status == protocol.ExecutionTerminalStatusCompleted {
		cur.ProgressPct = 100
	}
	cur.UpdatedAt = now

	if _, err := tx.Exec(ctx, `
		UPDATE task_executions
		SET status = $1, core_session_id = $2, core_run_id = $3, progress_pct = $4,
		    result_summary_md = $5, error_code = $6, error_message = $7, updated_at = $8
		WHERE id = $9`,
		string(cur.Status), cur.CoreSessionID, cur.CoreRunID, cur.ProgressPct,
		cur.ResultSummaryMD, cur.ErrorCode, cur.ErrorMessage, cur.UpdatedAt, execID,
	); err != nil {
		return store.TaskExecutionRecord{}, mapPGErr(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return store.TaskExecutionRecord{}, mapPGErr(err)
	}
	return cur, nil
}

func (s *PGStore) SweepExpiredLeases(ctx context.Context, now int64) ([]store.TaskExecutionRecord, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, mapPGErr(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	rows, err := tx.Query(ctx, `
		UPDATE task_executions
		SET status = 'failed', error_code = 'lease_expired', error_message = 'worker lease expired', updated_at = $1
		WHERE status = 'running' AND lease_expires_at > 0 AND lease_expires_at < $1
		RETURNING `+pgExecSelectCols, now)
	if err != nil {
		return nil, mapPGErr(err)
	}
	defer rows.Close()

	var expired []store.TaskExecutionRecord
	for rows.Next() {
		rec, err := scanPGTaskExecution(rows)
		if err != nil {
			return nil, err
		}
		expired = append(expired, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapPGErr(err)
	}
	return expired, nil
}

const pgApprovalSelectCols = `
	id, channel_id, execution_id, conversation_id, work_item_id, card_message_id,
	core_permission_req_id, core_approval_id, tool_name, params_summary_json,
	risk_level, eligible_approvers_json, status, decision, decision_scope,
	decision_reason, decided_by_user_id, decision_idempotency_key, decided_at,
	delivered_to_worker_at, created_at`

func scanPGApprovalRecord(row pgx.Row) (store.ApprovalRequestRecord, error) {
	var a store.ApprovalRequestRecord
	var workID, coreAppr, dec, decScope, decReason, decBy, decKey sql.NullString
	var decAt, delivAt sql.NullInt64
	var paramsJSON, eligJSON, risk, status string

	err := row.Scan(
		&a.ID, &a.ChannelID, &a.ExecutionID, &a.ConversationID, &workID, &a.CardMessageID,
		&a.CorePermissionReqID, &coreAppr, &a.ToolName, &paramsJSON,
		&risk, &eligJSON, &status, &dec, &decScope,
		&decReason, &decBy, &decKey, &decAt, &delivAt, &a.CreatedAt,
	)
	if err != nil {
		return store.ApprovalRequestRecord{}, mapPGErr(err)
	}
	a.RiskLevel = protocol.ApprovalRiskLevel(risk)
	a.Status = protocol.ApprovalStatusValue(status)
	if workID.Valid {
		v := workID.String
		a.WorkItemID = &v
	}
	if coreAppr.Valid {
		v := coreAppr.String
		a.CoreApprovalID = &v
	}
	if dec.Valid && dec.String != "" {
		v := protocol.ApprovalDecisionValue(dec.String)
		a.Decision = &v
	}
	if decScope.Valid && decScope.String != "" {
		v := protocol.ApprovalScopeValue(decScope.String)
		a.DecisionScope = &v
	}
	if decReason.Valid {
		v := decReason.String
		a.DecisionReason = &v
	}
	if decBy.Valid {
		v := decBy.String
		a.DecidedByUserID = &v
	}
	if decKey.Valid {
		v := decKey.String
		a.DecisionIdempotencyKey = &v
	}
	if decAt.Valid {
		v := decAt.Int64
		a.DecidedAt = &v
	}
	if delivAt.Valid {
		v := delivAt.Int64
		a.DeliveredToWorkerAt = &v
	}
	if err := store.UnmarshalJSONString(paramsJSON, &a.ParamsSummary); err != nil {
		return store.ApprovalRequestRecord{}, err
	}
	if err := store.UnmarshalJSONString(eligJSON, &a.EligibleApproverIDs); err != nil {
		return store.ApprovalRequestRecord{}, err
	}
	return a, nil
}

func (s *PGStore) CreateApprovalRequest(ctx context.Context, req store.ApprovalRequestRecord) (protocol.ApprovalRequestDto, error) {
	if req.Status == "" {
		req.Status = protocol.ApprovalStatusValuePending
	}
	paramsJSON, err := store.MarshalJSONString(req.ParamsSummary, "{}")
	if err != nil {
		return protocol.ApprovalRequestDto{}, err
	}
	eligJSON, err := store.MarshalJSONString(store.NormalizeStringsSet(req.EligibleApproverIDs), "[]")
	if err != nil {
		return protocol.ApprovalRequestDto{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return protocol.ApprovalRequestDto{}, mapPGErr(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	if _, err := tx.Exec(ctx, `
		INSERT INTO approval_requests (
			id, execution_id, channel_id, conversation_id, work_item_id,
			card_message_id, core_permission_req_id, core_approval_id, tool_name,
			params_summary_json, risk_level, eligible_approvers_json, status,
			decision, decision_scope, decision_reason, decided_by_user_id,
			decision_idempotency_key, decided_at, delivered_to_worker_at, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, NULL, NULL, NULL, NULL, NULL, NULL, NULL, $14)`,
		req.ID, req.ExecutionID, req.ChannelID, req.ConversationID, req.WorkItemID,
		req.CardMessageID, req.CorePermissionReqID, req.CoreApprovalID, req.ToolName,
		paramsJSON, string(req.RiskLevel), eligJSON, string(req.Status), req.CreatedAt,
	); err != nil {
		return protocol.ApprovalRequestDto{}, mapPGErr(err)
	}

	tag, err := tx.Exec(ctx, `
		UPDATE task_executions SET status = 'awaiting_approval', phase = 'awaiting_approval', updated_at = $1
		WHERE id = $2 AND status IN ('queued','running','awaiting_approval')`, req.CreatedAt, req.ExecutionID)
	if err != nil {
		return protocol.ApprovalRequestDto{}, mapPGErr(err)
	}
	if tag.RowsAffected() == 0 {
		return protocol.ApprovalRequestDto{}, store.ErrInvalidState
	}

	if err := tx.Commit(ctx); err != nil {
		return protocol.ApprovalRequestDto{}, mapPGErr(err)
	}
	return req.ToDto(), nil
}

func (s *PGStore) GetApprovalRequest(ctx context.Context, channelID, approvalID string) (store.ApprovalRequestRecord, error) {
	return scanPGApprovalRecord(s.pool.QueryRow(ctx, `SELECT `+pgApprovalSelectCols+` FROM approval_requests WHERE channel_id = $1 AND id = $2`, channelID, approvalID))
}

func (s *PGStore) ListUndeliveredApprovalsForWorker(ctx context.Context, channelID, workerDeviceID string) ([]store.ApprovalRequestRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT a.id, a.channel_id, a.execution_id, a.conversation_id, a.work_item_id, a.card_message_id,
		       a.core_permission_req_id, a.core_approval_id, a.tool_name, a.params_summary_json,
		       a.risk_level, a.eligible_approvers_json, a.status, a.decision, a.decision_scope,
		       a.decision_reason, a.decided_by_user_id, a.decision_idempotency_key, a.decided_at,
		       a.delivered_to_worker_at, a.created_at
		FROM approval_requests a
		JOIN task_executions e ON e.id = a.execution_id
		WHERE a.channel_id = $1 AND e.worker_device_id = $2
		  AND a.decision IS NOT NULL AND a.delivered_to_worker_at IS NULL
		ORDER BY a.created_at ASC`, channelID, workerDeviceID)
	if err != nil {
		return nil, mapPGErr(err)
	}
	defer rows.Close()

	out := []store.ApprovalRequestRecord{}
	for rows.Next() {
		a, err := scanPGApprovalRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *PGStore) DecideApprovalIdempotent(ctx context.Context, channelID, approvalID string, decision protocol.ApprovalDecisionValue, scope *protocol.ApprovalScopeValue, reason *string, idempotencyKey, decidedBy string, now int64) (store.ApprovalRequestRecord, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return store.ApprovalRequestRecord{}, false, mapPGErr(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	cur, err := scanPGApprovalRecord(tx.QueryRow(ctx, `SELECT `+pgApprovalSelectCols+` FROM approval_requests WHERE channel_id = $1 AND id = $2 FOR UPDATE`, channelID, approvalID))
	if err != nil {
		return store.ApprovalRequestRecord{}, false, err
	}
	if cur.DecisionIdempotencyKey != nil && *cur.DecisionIdempotencyKey == idempotencyKey && idempotencyKey != "" {
		if err := tx.Commit(ctx); err != nil {
			return store.ApprovalRequestRecord{}, false, mapPGErr(err)
		}
		return cur, true, nil
	}
	if cur.Status != protocol.ApprovalStatusValuePending {
		return store.ApprovalRequestRecord{}, false, fmt.Errorf("%w: approval %s already %s", store.ErrConflict, approvalID, cur.Status)
	}

	var ds *string
	if scope != nil {
		v := string(*scope)
		ds = &v
	}
	decStr := string(decision)
	newStatus := protocol.ApprovalStatusValue(decStr)
	if _, err := tx.Exec(ctx, `
		UPDATE approval_requests
		SET status = $1, decision = $2, decision_scope = $3, decision_reason = $4,
		    decided_by_user_id = $5, decision_idempotency_key = $6, decided_at = $7
		WHERE channel_id = $8 AND id = $9`,
		string(newStatus), decStr, ds, reason, decidedBy, idempotencyKey, now, channelID, approvalID,
	); err != nil {
		return store.ApprovalRequestRecord{}, false, mapPGErr(err)
	}

	tag, err := tx.Exec(ctx, `
		UPDATE task_executions
		SET status = CASE WHEN status = 'awaiting_approval' THEN 'running' ELSE status END,
		    phase = CASE WHEN phase = 'awaiting_approval' THEN 'executing' ELSE phase END,
		    lease_expires_at = $3, updated_at = $1
		WHERE id = $2 AND status IN ('queued','running','awaiting_approval')`, now, cur.ExecutionID, now+int64(protocol.WireProtocolDefaultLeaseSec)*1000)
	if err != nil {
		return store.ApprovalRequestRecord{}, false, mapPGErr(err)
	}
	if tag.RowsAffected() == 0 {
		return store.ApprovalRequestRecord{}, false, store.ErrInvalidState
	}

	if err := tx.Commit(ctx); err != nil {
		return store.ApprovalRequestRecord{}, false, mapPGErr(err)
	}
	cur.Status = newStatus
	cur.Decision = &decision
	cur.DecisionScope = scope
	cur.DecisionReason = reason
	cur.DecidedByUserID = &decidedBy
	cur.DecisionIdempotencyKey = &idempotencyKey
	cur.DecidedAt = &now
	return cur, false, nil
}

func (s *PGStore) MarkApprovalDeliveredToWorker(ctx context.Context, approvalID string, deliveredAt int64) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE approval_requests
		SET delivered_to_worker_at = COALESCE(delivered_to_worker_at, $1)
		WHERE id = $2`, deliveredAt, approvalID)
	if err != nil {
		return mapPGErr(err)
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	return nil
}
