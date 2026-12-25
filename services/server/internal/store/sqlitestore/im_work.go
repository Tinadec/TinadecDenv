package sqlitestore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// --- IMStore ---

func (s *SQLiteStore) ListConversations(ctx context.Context, channelID, userID string) ([]protocol.ConversationDto, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT c.id, c.channel_id, c.kind, c.title, c.avatar_url, c.visibility,
		       c.last_seq, c.last_message_at, c.last_preview_text, c.created_at, c.updated_at,
		       COALESCE(cm.read_seq, 0), COALESCE(cm.mention_unread, 0),
		       COALESCE(cm.pinned, 0), COALESCE(cm.muted, 0),
		       COALESCE(NULLIF(cm.notification_pref, ''), CASE WHEN COALESCE(cm.muted, 0) != 0 THEN 'muted' ELSE 'all' END)
		FROM conversations c
		LEFT JOIN conversation_members cm
		  ON cm.conversation_id = c.id AND cm.member_kind = 'user' AND cm.member_id = ?
		WHERE c.channel_id = ?
		ORDER BY c.last_message_at DESC, c.created_at ASC`, userID, channelID)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	defer rows.Close()

	out := []protocol.ConversationDto{}
	for rows.Next() {
		dto, err := scanConversationDto(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, dto)
	}
	return out, rows.Err()
}

func scanConversationDto(row interface{ Scan(...any) error }) (protocol.ConversationDto, error) {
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
		return protocol.ConversationDto{}, mapSQLiteErr(err)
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

func (s *SQLiteStore) CreateConversation(ctx context.Context, conv store.ConversationRecord, members []store.ConversationMemberRecord) (protocol.ConversationDto, error) {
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

	err = s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO conversations (
				id, channel_id, kind, title, avatar_url, visibility,
				autonomous_agent_ids_json, last_seq, last_message_at,
				last_preview_text, created_by, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			conv.ID, conv.ChannelID, string(conv.Kind), conv.Title, conv.AvatarURL,
			string(conv.Visibility), autoJSON, conv.LastSeq, conv.LastMessageAt,
			conv.LastPreviewText, conv.CreatedBy, conv.CreatedAt, conv.UpdatedAt,
		); err != nil {
			return mapSQLiteErr(err)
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
			if _, err := tx.ExecContext(ctx, `
				INSERT OR IGNORE INTO conversation_members (
					conversation_id, member_kind, member_id, role,
					read_seq, mention_unread, pinned, muted, joined_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				conv.ID, string(m.MemberKind), m.MemberID, m.Role,
				m.ReadSeq, m.MentionUnread, pinned, muted, m.JoinedAt,
			); err != nil {
				return mapSQLiteErr(err)
			}
		}
		return nil
	})
	if err != nil {
		return protocol.ConversationDto{}, err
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

func (s *SQLiteStore) GetConversation(ctx context.Context, channelID, convID, userID string) (protocol.ConversationDto, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT c.id, c.channel_id, c.kind, c.title, c.avatar_url, c.visibility,
		       c.last_seq, c.last_message_at, c.last_preview_text, c.created_at, c.updated_at,
		       COALESCE(cm.read_seq, 0), COALESCE(cm.mention_unread, 0),
		       COALESCE(cm.pinned, 0), COALESCE(cm.muted, 0),
		       COALESCE(NULLIF(cm.notification_pref, ''), CASE WHEN COALESCE(cm.muted, 0) != 0 THEN 'muted' ELSE 'all' END)
		FROM conversations c
		LEFT JOIN conversation_members cm
		  ON cm.conversation_id = c.id AND cm.member_kind = 'user' AND cm.member_id = ?
		WHERE c.channel_id = ? AND c.id = ?`, userID, channelID, convID)
	return scanConversationDto(row)
}

func (s *SQLiteStore) IsConversationMember(ctx context.Context, convID string, memberKind protocol.PrincipalKind, memberID string) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM conversation_members
		WHERE conversation_id = ? AND member_kind = ? AND member_id = ?`,
		convID, string(memberKind), memberID,
	).Scan(&count)
	if err != nil {
		return false, mapSQLiteErr(err)
	}
	return count > 0, nil
}

func (s *SQLiteStore) ListUserConversationMemberships(ctx context.Context, channelID, userID string) (map[string]struct{}, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT cm.conversation_id
		FROM conversation_members cm
		JOIN conversations c ON c.id = cm.conversation_id
		WHERE c.channel_id = ? AND cm.member_kind = 'user' AND cm.member_id = ?`,
		channelID, userID,
	)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	defer rows.Close()

	memberships := make(map[string]struct{})
	for rows.Next() {
		var conversationID string
		if err := rows.Scan(&conversationID); err != nil {
			return nil, mapSQLiteErr(err)
		}
		memberships[conversationID] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, mapSQLiteErr(err)
	}
	return memberships, nil
}

func scanMessageDto(row interface{ Scan(...any) error }) (protocol.MessageDto, error) {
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
		return protocol.MessageDto{}, mapSQLiteErr(err)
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

func (s *SQLiteStore) InsertMessageIdempotent(ctx context.Context, msg store.MessageRecord, mentionedUserIDs []string) (protocol.MessageDto, bool, error) {
	var out protocol.MessageDto
	var deduplicated bool

	payloadStr, err := store.MarshalJSONString(msg.PayloadJSON, "{}")
	if err != nil {
		return protocol.MessageDto{}, false, err
	}
	if msg.Kind == "" {
		msg.Kind = protocol.MessageKindText
	}

	err = s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		// 1. Check idempotency key (conversation_id, sender_id, client_msg_id)
		existingRow := tx.QueryRowContext(ctx, `
			SELECT id, channel_id, conversation_id, seq, sender_kind, sender_id,
			       client_msg_id, thread_root_id, reply_to_id, kind, body_text,
			       payload_json, created_at, edited_at, recalled_at
			FROM messages
			WHERE conversation_id = ? AND sender_id = ? AND client_msg_id = ?`,
			msg.ConversationID, msg.SenderID, msg.ClientMsgID,
		)
		existing, gErr := scanMessageDto(existingRow)
		if gErr == nil {
			out = existing
			deduplicated = true
			return nil
		}
		if !errors.Is(gErr, store.ErrNotFound) {
			return gErr
		}

		// 2. Atomically increment conversations.last_seq
		var nextSeq int64
		var convChannelID string
		if err := tx.QueryRowContext(ctx, `SELECT channel_id, last_seq + 1 FROM conversations WHERE id = ?`, msg.ConversationID).Scan(&convChannelID, &nextSeq); err != nil {
			return mapSQLiteErr(err)
		}
		if msg.ChannelID == "" {
			msg.ChannelID = convChannelID
		} else if msg.ChannelID != convChannelID {
			return store.ErrNotFound
		}

		preview := store.PreviewText(msg.BodyText, 120)
		if _, err := tx.ExecContext(ctx, `
			UPDATE conversations
			SET last_seq = ?, last_message_at = ?, last_preview_text = ?, updated_at = ?
			WHERE id = ?`,
			nextSeq, msg.CreatedAt, preview, msg.CreatedAt, msg.ConversationID,
		); err != nil {
			return mapSQLiteErr(err)
		}

		msg.Seq = nextSeq
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO messages (
				conversation_id, seq, id, channel_id, sender_kind, sender_id,
				client_msg_id, thread_root_id, reply_to_id, kind, body_text,
				payload_json, created_at, edited_at, recalled_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			msg.ConversationID, msg.Seq, msg.ID, msg.ChannelID, string(msg.SenderKind), msg.SenderID,
			msg.ClientMsgID, msg.ThreadRootID, msg.ReplyToID, string(msg.Kind), msg.BodyText,
			payloadStr, msg.CreatedAt, msg.EditedAt, msg.RecalledAt,
		); err != nil {
			return mapSQLiteErr(err)
		}

		// A sender already caught up to the previous message must not gain
		// an unread badge from their own send. Never skip an unread gap.
		if msg.SenderKind == protocol.MessageSenderKindUser {
			if _, err := tx.ExecContext(ctx, `UPDATE conversation_members SET read_seq = ?
				WHERE conversation_id = ? AND member_kind = 'user' AND member_id = ? AND read_seq = ?`,
				msg.Seq, msg.ConversationID, msg.SenderID, msg.Seq-1); err != nil {
				return mapSQLiteErr(err)
			}
		}

		for _, dispatch := range msg.Dispatches {
			if _, err := tx.ExecContext(ctx, store.InsertDispatch, dispatch.Args(msg)...); err != nil {
				return mapSQLiteErr(err)
			}
		}

		for _, uid := range store.NormalizeStringsSet(mentionedUserIDs) {
			if uid == msg.SenderID {
				continue
			}
			_, _ = tx.ExecContext(ctx, `
				UPDATE conversation_members
				SET mention_unread = mention_unread + 1
				WHERE conversation_id = ? AND member_kind = 'user' AND member_id = ?
				  AND muted = 0 AND COALESCE(notification_pref, 'all') != 'muted'`,
				msg.ConversationID, uid,
			)
		}

		out = msg.ToDto()
		return nil
	})
	return out, deduplicated, err
}

func (s *SQLiteStore) ListMessages(ctx context.Context, channelID, convID string, afterSeq, beforeSeq *int64, limit int) (protocol.MessagesPageResponse, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}

	var args []any
	var query string
	desc := false
	if afterSeq != nil {
		query = `
			SELECT id, channel_id, conversation_id, seq, sender_kind, sender_id,
			       client_msg_id, thread_root_id, reply_to_id, kind, body_text,
			       payload_json, created_at, edited_at, recalled_at
			FROM messages
			WHERE channel_id = ? AND conversation_id = ? AND seq > ?
			ORDER BY seq ASC LIMIT ?`
		args = []any{channelID, convID, *afterSeq, limit + 1}
	} else if beforeSeq != nil {
		desc = true
		query = `
			SELECT id, channel_id, conversation_id, seq, sender_kind, sender_id,
			       client_msg_id, thread_root_id, reply_to_id, kind, body_text,
			       payload_json, created_at, edited_at, recalled_at
			FROM messages
			WHERE channel_id = ? AND conversation_id = ? AND seq < ?
			ORDER BY seq DESC LIMIT ?`
		args = []any{channelID, convID, *beforeSeq, limit + 1}
	} else {
		desc = true
		query = `
			SELECT id, channel_id, conversation_id, seq, sender_kind, sender_id,
			       client_msg_id, thread_root_id, reply_to_id, kind, body_text,
			       payload_json, created_at, edited_at, recalled_at
			FROM messages
			WHERE channel_id = ? AND conversation_id = ?
			ORDER BY seq DESC LIMIT ?`
		args = []any{channelID, convID, limit + 1}
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return protocol.MessagesPageResponse{}, mapSQLiteErr(err)
	}
	defer rows.Close()

	items := []protocol.MessageDto{}
	for rows.Next() {
		m, err := scanMessageDto(rows)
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
			var olderExists int
			_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM messages WHERE channel_id = ? AND conversation_id = ? AND seq < ?)`, channelID, convID, items[0].Seq).Scan(&olderExists)
			hmBefore := olderExists != 0
			resp.HasMoreBefore = &hmBefore
		}
	} else {
		hmBefore := hasMore
		resp.HasMoreBefore = &hmBefore
		if len(items) > 0 {
			var newerExists int
			_ = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM messages WHERE channel_id = ? AND conversation_id = ? AND seq > ?)`, channelID, convID, items[len(items)-1].Seq).Scan(&newerExists)
			hmAfter := newerExists != 0
			resp.HasMoreAfter = &hmAfter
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

func (s *SQLiteStore) ListMessagesAroundSeq(ctx context.Context, channelID, convID string, aroundSeq int64, limit int) (protocol.MessagesPageResponse, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	beforeLimit := limit / 2
	afterLimit := limit - beforeLimit
	if afterLimit <= 0 {
		afterLimit = 1
	}

	// Fetch strictly ordered older slice (seq < aroundSeq)
	beforeRows, err := s.db.QueryContext(ctx, `
		SELECT id, channel_id, conversation_id, seq, sender_kind, sender_id,
		       client_msg_id, thread_root_id, reply_to_id, kind, body_text,
		       payload_json, created_at, edited_at, recalled_at
		FROM messages
		WHERE channel_id = ? AND conversation_id = ? AND seq < ?
		ORDER BY seq DESC LIMIT ?`, channelID, convID, aroundSeq, beforeLimit+1)
	if err != nil {
		return protocol.MessagesPageResponse{}, mapSQLiteErr(err)
	}
	defer beforeRows.Close()
	beforeItems := []protocol.MessageDto{}
	for beforeRows.Next() {
		m, err := scanMessageDto(beforeRows)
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

	// Fetch strictly ordered target+newer slice (seq >= aroundSeq)
	afterRows, err := s.db.QueryContext(ctx, `
		SELECT id, channel_id, conversation_id, seq, sender_kind, sender_id,
		       client_msg_id, thread_root_id, reply_to_id, kind, body_text,
		       payload_json, created_at, edited_at, recalled_at
		FROM messages
		WHERE channel_id = ? AND conversation_id = ? AND seq >= ?
		ORDER BY seq ASC LIMIT ?`, channelID, convID, aroundSeq, afterLimit+1)
	if err != nil {
		return protocol.MessagesPageResponse{}, mapSQLiteErr(err)
	}
	defer afterRows.Close()
	afterItems := []protocol.MessageDto{}
	for afterRows.Next() {
		m, err := scanMessageDto(afterRows)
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

func (s *SQLiteStore) GetMessageByID(ctx context.Context, channelID, msgID string) (protocol.MessageDto, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, channel_id, conversation_id, seq, sender_kind, sender_id,
		       client_msg_id, thread_root_id, reply_to_id, kind, body_text,
		       payload_json, created_at, edited_at, recalled_at
		FROM messages WHERE channel_id = ? AND id = ?`, channelID, msgID)
	return scanMessageDto(row)
}

func (s *SQLiteStore) UpdateMessageBody(ctx context.Context, channelID, msgID, bodyText string, payloadJSON map[string]json.RawMessage, editedAt int64) (protocol.MessageDto, error) {
	payloadStr, err := store.MarshalJSONString(payloadJSON, "{}")
	if err != nil {
		return protocol.MessageDto{}, err
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE messages SET body_text = ?, payload_json = ?, edited_at = ?
		WHERE channel_id = ? AND id = ? AND recalled_at IS NULL`,
		bodyText, payloadStr, editedAt, channelID, msgID,
	)
	if err != nil {
		return protocol.MessageDto{}, mapSQLiteErr(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return protocol.MessageDto{}, store.ErrNotFound
	}
	return s.GetMessageByID(ctx, channelID, msgID)
}

func (s *SQLiteStore) UpdateMessagePayload(ctx context.Context, channelID, msgID string, payloadJSON map[string]json.RawMessage) (protocol.MessageDto, error) {
	payloadStr, err := store.MarshalJSONString(payloadJSON, "{}")
	if err != nil {
		return protocol.MessageDto{}, err
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE messages SET payload_json = ?
		WHERE channel_id = ? AND id = ? AND recalled_at IS NULL`,
		payloadStr, channelID, msgID,
	)
	if err != nil {
		return protocol.MessageDto{}, mapSQLiteErr(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return protocol.MessageDto{}, store.ErrNotFound
	}
	return s.GetMessageByID(ctx, channelID, msgID)
}

func (s *SQLiteStore) RecallMessage(ctx context.Context, channelID, msgID string, recalledAt int64) (protocol.MessageDto, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE messages SET recalled_at = ?, body_text = '', payload_json = '{}'
		WHERE channel_id = ? AND id = ?`,
		recalledAt, channelID, msgID,
	)
	if err != nil {
		return protocol.MessageDto{}, mapSQLiteErr(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return protocol.MessageDto{}, store.ErrNotFound
	}
	return s.GetMessageByID(ctx, channelID, msgID)
}

func (s *SQLiteStore) ListMessageReactions(ctx context.Context, channelID string, ids []string) (store.MessageReactions, error) {
	return store.ListMessageReactions(ctx, s.db, channelID, ids)
}

func (s *SQLiteStore) ToggleMessageReaction(ctx context.Context, channelID, messageID, userID, emoji string, now int64) (protocol.ReactionToggleDto, error) {
	var out protocol.ReactionToggleDto
	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE channel_id = ? AND id = ? AND recalled_at IS NULL`, channelID, messageID).Scan(&exists); err != nil {
			return mapSQLiteErr(err)
		}
		if exists == 0 {
			return store.ErrNotFound
		}

		var has int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM message_reactions WHERE message_id = ? AND user_id = ? AND emoji = ?`, messageID, userID, emoji).Scan(&has); err != nil {
			return mapSQLiteErr(err)
		}
		added := false
		if has > 0 {
			if _, err := tx.ExecContext(ctx, `DELETE FROM message_reactions WHERE message_id = ? AND user_id = ? AND emoji = ?`, messageID, userID, emoji); err != nil {
				return mapSQLiteErr(err)
			}
		} else {
			if _, err := tx.ExecContext(ctx, `INSERT INTO message_reactions (message_id, user_id, emoji, created_at) VALUES (?, ?, ?, ?)`, messageID, userID, emoji, now); err != nil {
				return mapSQLiteErr(err)
			}
			added = true
		}

		counts := make(map[string]int32)
		rows, err := tx.QueryContext(ctx, `SELECT emoji, COUNT(*) FROM message_reactions WHERE message_id = ? GROUP BY emoji`, messageID)
		if err != nil {
			return mapSQLiteErr(err)
		}
		defer rows.Close()
		for rows.Next() {
			var em string
			var cnt int32
			if err := rows.Scan(&em, &cnt); err != nil {
				return err
			}
			counts[em] = cnt
		}
		if err := rows.Err(); err != nil {
			return err
		}

		out = protocol.ReactionToggleDto{
			MessageID: messageID,
			Emoji:     emoji,
			UserID:    userID,
			Added:     added,
			Counts:    counts,
		}
		return nil
	})
	return out, err
}

func (s *SQLiteStore) UpdateReadAck(ctx context.Context, convID string, memberKind protocol.PrincipalKind, memberID string, readSeq int64) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO conversation_members (
			conversation_id, member_kind, member_id, role,
			read_seq, mention_unread, pinned, muted, notification_pref, joined_at
		) VALUES (?, ?, ?, 'member', ?, 0, 0, 0, 'all', 0)
		ON CONFLICT (conversation_id, member_kind, member_id) DO UPDATE SET
			read_seq = CASE WHEN excluded.read_seq > conversation_members.read_seq THEN excluded.read_seq ELSE conversation_members.read_seq END,
			mention_unread = CASE
				WHEN MAX(conversation_members.read_seq, excluded.read_seq) >= (SELECT last_seq FROM conversations WHERE id = conversation_members.conversation_id) THEN 0
				ELSE conversation_members.mention_unread
			END`,
		convID, string(memberKind), memberID, readSeq,
	)
	return mapSQLiteErr(err)
}

func (s *SQLiteStore) SetConversationNotificationPref(ctx context.Context, convID string, memberKind protocol.PrincipalKind, memberID, pref string, now int64) error {
	mutedInt := 0
	if pref == "muted" {
		mutedInt = 1
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO conversation_members (
			conversation_id, member_kind, member_id, role,
			read_seq, mention_unread, pinned, muted, notification_pref, joined_at
		) VALUES (?, ?, ?, 'member', 0, 0, 0, ?, ?, ?)
		ON CONFLICT (conversation_id, member_kind, member_id) DO UPDATE SET
			muted = excluded.muted,
			notification_pref = excluded.notification_pref,
			mention_unread = CASE WHEN excluded.notification_pref = 'muted' THEN 0 ELSE conversation_members.mention_unread END`,
		convID, string(memberKind), memberID, mutedInt, pref, now,
	)
	return mapSQLiteErr(err)
}

func (s *SQLiteStore) GetConversationNotificationPref(ctx context.Context, convID string, memberKind protocol.PrincipalKind, memberID string) (string, error) {
	var pref string
	var muted int
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(NULLIF(notification_pref, ''), 'all'), COALESCE(muted, 0)
		FROM conversation_members
		WHERE conversation_id = ? AND member_kind = ? AND member_id = ?`,
		convID, string(memberKind), memberID,
	).Scan(&pref, &muted)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "all", nil
		}
		return "all", mapSQLiteErr(err)
	}
	if muted != 0 || pref == "muted" {
		return "muted", nil
	}
	if pref == "mentions" {
		return "mentions", nil
	}
	return "all", nil
}

func (s *SQLiteStore) SetConversationPinned(ctx context.Context, convID string, memberKind protocol.PrincipalKind, memberID string, pinned bool, now int64) error {
	pinnedInt := 0
	if pinned {
		pinnedInt = 1
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO conversation_members (
			conversation_id, member_kind, member_id,
			read_seq, mention_unread, pinned, muted, notification_pref, joined_at
		) VALUES (?, ?, ?, 0, 0, ?, 0, 'all', ?)
		ON CONFLICT (conversation_id, member_kind, member_id) DO UPDATE SET
			pinned = excluded.pinned`,
		convID, string(memberKind), memberID, pinnedInt, now,
	)
	return mapSQLiteErr(err)
}

func (s *SQLiteStore) MarkInboxItemsRead(ctx context.Context, channelID, userID string, itemIDs []string, readAt int64) (int, error) {
	clean := store.NormalizeStringsSet(itemIDs)
	if len(clean) == 0 {
		return 0, nil
	}
	marked := 0
	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		for _, id := range clean {
			res, err := tx.ExecContext(ctx, `
				INSERT OR IGNORE INTO inbox_read_items (user_id, channel_id, item_id, read_at)
				VALUES (?, ?, ?, ?)`, userID, channelID, id, readAt)
			if err != nil {
				return mapSQLiteErr(err)
			}
			if n, _ := res.RowsAffected(); n > 0 {
				marked++
			}
		}
		return nil
	})
	return marked, err
}

func (s *SQLiteStore) ListReadInboxItemIDs(ctx context.Context, channelID, userID string) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT item_id, read_at FROM inbox_read_items WHERE channel_id = ? AND user_id = ?`, channelID, userID)
	if err != nil {
		return nil, mapSQLiteErr(err)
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

func (s *SQLiteStore) GetThread(ctx context.Context, channelID, convID, rootMsgID string, afterSeq *int64, limit int) (protocol.ThreadResponse, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rootRow := s.db.QueryRowContext(ctx, `
		SELECT id, channel_id, conversation_id, seq, sender_kind, sender_id,
		       client_msg_id, thread_root_id, reply_to_id, kind, body_text,
		       payload_json, created_at, edited_at, recalled_at
		FROM messages WHERE channel_id = ? AND conversation_id = ? AND id = ?`,
		channelID, convID, rootMsgID,
	)
	rootMsg, err := scanMessageDto(rootRow)
	if err != nil {
		return protocol.ThreadResponse{}, err
	}

	after := int64(0)
	if afterSeq != nil {
		after = *afterSeq
	}
	replyRows, err := s.db.QueryContext(ctx, `
		SELECT id, channel_id, conversation_id, seq, sender_kind, sender_id,
		       client_msg_id, thread_root_id, reply_to_id, kind, body_text,
		       payload_json, created_at, edited_at, recalled_at
		FROM messages
		WHERE channel_id = ? AND conversation_id = ? AND thread_root_id = ? AND seq > ?
		ORDER BY seq ASC LIMIT ?`,
		channelID, convID, rootMsgID, after, limit+1,
	)
	if err != nil {
		return protocol.ThreadResponse{}, mapSQLiteErr(err)
	}
	defer replyRows.Close()

	replies := []protocol.MessageDto{}
	for replyRows.Next() {
		m, err := scanMessageDto(replyRows)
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
	workRows, err := s.db.QueryContext(ctx, `
		WITH thread_ids(id) AS (
			SELECT ?3 UNION ALL SELECT id FROM messages
			WHERE channel_id = ?1 AND conversation_id = ?2 AND thread_root_id = ?3
		)
		SELECT id, channel_id, number, title, description_md, status, priority,
		       assignee_kind, assignee_id, reviewer_user_id, milestone_id,
		       start_at, due_at, progress_pct, board_order,
		       source_conversation_id, source_message_id, source_message_ids_json,
		       labels_json, created_by, created_at, updated_at
		FROM work_items
		WHERE channel_id = ?1 AND source_conversation_id = ?2 AND (
			source_message_id IN (SELECT id FROM thread_ids) OR EXISTS (
				SELECT 1 FROM json_each(source_message_ids_json) WHERE value IN (SELECT id FROM thread_ids)
			)
		)
		ORDER BY created_at ASC`, channelID, convID, rootMsgID)
	if err != nil {
		return protocol.ThreadResponse{}, mapSQLiteErr(err)
	}
	defer workRows.Close()

	linked := []protocol.WorkItemDto{}
	for workRows.Next() {
		w, err := scanWorkItemRecord(workRows)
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

func (s *SQLiteStore) SearchMessages(ctx context.Context, query store.SearchQuery) ([]protocol.MessageDto, error) {
	if query.RestrictConversations && len(query.AllowedConversationIDs) == 0 {
		return []protocol.MessageDto{}, nil
	}
	matchExpr := store.BuildFTS5MatchQuery(query.Query)
	if matchExpr == "" {
		return []protocol.MessageDto{}, nil
	}
	limit := query.Limit
	if limit <= 0 || limit > 101 {
		limit = 50
	}

	var b strings.Builder
	var args []any
	b.WriteString(`
		SELECT m.id, m.channel_id, m.conversation_id, m.seq, m.sender_kind, m.sender_id,
		       m.client_msg_id, m.thread_root_id, m.reply_to_id, m.kind, m.body_text,
		       m.payload_json, m.created_at, m.edited_at, m.recalled_at
		FROM messages m
		WHERE m.channel_id = ? AND m.recalled_at IS NULL`)
	args = append(args, query.ChannelID)

	if store.HasCJK(query.Query) {
		likePat := "%" + store.EscapeLikePattern(query.Query) + "%"
		b.WriteString(` AND (m.id IN (SELECT message_id FROM messages_fts WHERE messages_fts MATCH ?) OR m.body_text LIKE ? ESCAPE '\')`)
		args = append(args, matchExpr, likePat)
	} else {
		b.WriteString(` AND m.id IN (SELECT message_id FROM messages_fts WHERE messages_fts MATCH ?)`)
		args = append(args, matchExpr)
	}

	if query.RestrictConversations {
		placeholders := make([]string, len(query.AllowedConversationIDs))
		for i, cid := range query.AllowedConversationIDs {
			placeholders[i] = "?"
			args = append(args, cid)
		}
		b.WriteString(` AND m.conversation_id IN (` + strings.Join(placeholders, ",") + `)`)
	}

	b.WriteString(` ORDER BY m.created_at DESC, m.seq DESC, m.id DESC LIMIT ? OFFSET ?`)
	args = append(args, limit, query.Offset)

	rows, err := s.db.QueryContext(ctx, b.String(), args...)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	defer rows.Close()

	out := []protocol.MessageDto{}
	for rows.Next() {
		m, err := scanMessageDto(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) SearchWorkItems(ctx context.Context, query store.SearchQuery) ([]protocol.WorkItemDto, error) {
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
	args := []any{query.ChannelID, likePat, likePat}
	b.WriteString(`
		SELECT id, channel_id, number, title, description_md, status, priority,
		       assignee_kind, assignee_id, reviewer_user_id, milestone_id,
		       start_at, due_at, progress_pct, board_order,
		       source_conversation_id, source_message_id, source_message_ids_json,
		       labels_json, created_by, created_at, updated_at
		FROM work_items
		WHERE channel_id = ? AND (title LIKE ? ESCAPE '\' OR description_md LIKE ? ESCAPE '\')`)
	if query.RestrictWorkItems {
		placeholders := make([]string, len(query.AllowedWorkItemIDs))
		for i, wid := range query.AllowedWorkItemIDs {
			placeholders[i] = "?"
			args = append(args, wid)
		}
		b.WriteString(` AND id IN (` + strings.Join(placeholders, ",") + `)`)
	}
	b.WriteString(` ORDER BY updated_at DESC, id DESC LIMIT ? OFFSET ?`)
	args = append(args, limit, query.Offset)

	rows, err := s.db.QueryContext(ctx, b.String(), args...)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	defer rows.Close()

	out := []protocol.WorkItemDto{}
	for rows.Next() {
		w, err := scanWorkItemRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w.ToDto())
	}
	return out, rows.Err()
}

func (s *SQLiteStore) SearchAttachments(ctx context.Context, query store.SearchQuery) ([]protocol.AttachmentDto, error) {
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
	b.WriteString(`
		SELECT id, channel_id, uploader_id, file_name, mime_type, size_bytes,
		       sha256_hex, storage_backend, storage_key, external_url, scope_kind, scope_id, created_at
		FROM attachments
		WHERE channel_id = ? AND file_name LIKE ? ESCAPE '\'`)

	if query.RestrictConversations || query.RestrictWorkItems {
		var scopeConds []string
		if query.RestrictConversations {
			if len(query.AllowedConversationIDs) > 0 {
				ph := make([]string, len(query.AllowedConversationIDs))
				for i, cid := range query.AllowedConversationIDs {
					ph[i] = "?"
					args = append(args, cid)
				}
				scopeConds = append(scopeConds, `(scope_kind = 'conversation' AND scope_id IN (`+strings.Join(ph, ",")+`))`)
			}
		} else {
			scopeConds = append(scopeConds, `scope_kind = 'conversation'`)
		}
		if query.RestrictWorkItems {
			if len(query.AllowedWorkItemIDs) > 0 {
				ph := make([]string, len(query.AllowedWorkItemIDs))
				for i, wid := range query.AllowedWorkItemIDs {
					ph[i] = "?"
					args = append(args, wid)
				}
				scopeConds = append(scopeConds, `(scope_kind = 'work_item' AND scope_id IN (`+strings.Join(ph, ",")+`))`)
			}
		} else {
			scopeConds = append(scopeConds, `scope_kind = 'work_item'`)
		}
		if len(scopeConds) == 0 {
			return []protocol.AttachmentDto{}, nil
		}
		b.WriteString(` AND (` + strings.Join(scopeConds, " OR ") + `)`)
	}

	b.WriteString(` ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`)
	args = append(args, limit, query.Offset)

	rows, err := s.db.QueryContext(ctx, b.String(), args...)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	defer rows.Close()

	out := []protocol.AttachmentDto{}
	for rows.Next() {
		a, err := scanAttachmentRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a.ToDto())
	}
	return out, rows.Err()
}

func scanAttachmentRecord(row interface{ Scan(...any) error }) (store.AttachmentRecord, error) {
	var a store.AttachmentRecord
	var sk string
	err := row.Scan(
		&a.ID, &a.ChannelID, &a.UploaderID, &a.FileName, &a.MimeType,
		&a.SizeBytes, &a.SHA256Hex, &a.StorageBackend, &a.StorageKey, &a.ExternalURL, &sk, &a.ScopeID, &a.CreatedAt,
	)
	if err != nil {
		return store.AttachmentRecord{}, mapSQLiteErr(err)
	}
	if a.StorageBackend == "" {
		a.StorageBackend = "local"
	}
	a.ScopeKind = protocol.AttachmentScopeKind(sk)
	return a, nil
}

func (s *SQLiteStore) GetAttachmentBySHA256(ctx context.Context, channelID, sha256Hex string) (store.AttachmentRecord, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, channel_id, uploader_id, file_name, mime_type, size_bytes,
		       sha256_hex, storage_backend, storage_key, external_url, scope_kind, scope_id, created_at
		FROM attachments WHERE channel_id = ? AND sha256_hex = ? LIMIT 1`, channelID, sha256Hex)
	return scanAttachmentRecord(row)
}

func (s *SQLiteStore) CreateAttachment(ctx context.Context, att store.AttachmentRecord) (protocol.AttachmentDto, error) {
	if att.StorageBackend == "" {
		att.StorageBackend = "local"
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO attachments (
			id, channel_id, uploader_id, file_name, mime_type, size_bytes,
			sha256_hex, storage_backend, storage_key, external_url, scope_kind, scope_id, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		att.ID, att.ChannelID, att.UploaderID, att.FileName, att.MimeType,
		att.SizeBytes, att.SHA256Hex, att.StorageBackend, att.StorageKey, att.ExternalURL, string(att.ScopeKind), att.ScopeID, att.CreatedAt,
	)
	if err != nil {
		return protocol.AttachmentDto{}, mapSQLiteErr(err)
	}
	return att.ToDto(), nil
}

func (s *SQLiteStore) GetAttachmentByID(ctx context.Context, channelID, attID string) (store.AttachmentRecord, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, channel_id, uploader_id, file_name, mime_type, size_bytes,
		       sha256_hex, storage_backend, storage_key, external_url, scope_kind, scope_id, created_at
		FROM attachments WHERE channel_id = ? AND id = ?`, channelID, attID)
	return scanAttachmentRecord(row)
}

func (s *SQLiteStore) CreateMediaAvatar(ctx context.Context, rec store.MediaAvatarRecord) error {
	if rec.StorageBackend == "" {
		rec.StorageBackend = "local"
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO media_avatars (
			id, user_id, storage_backend, storage_key, external_url,
			content_type, size_bytes, width, height, sha256_hex, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.ID, rec.UserID, rec.StorageBackend, rec.StorageKey, rec.ExternalURL,
		rec.ContentType, rec.SizeBytes, rec.Width, rec.Height, rec.SHA256Hex, rec.CreatedAt,
	)
	return mapSQLiteErr(err)
}

func scanMediaAvatarRecord(row interface{ Scan(...any) error }) (store.MediaAvatarRecord, error) {
	var r store.MediaAvatarRecord
	err := row.Scan(
		&r.ID, &r.UserID, &r.StorageBackend, &r.StorageKey, &r.ExternalURL,
		&r.ContentType, &r.SizeBytes, &r.Width, &r.Height, &r.SHA256Hex, &r.CreatedAt,
	)
	if err != nil {
		return store.MediaAvatarRecord{}, mapSQLiteErr(err)
	}
	if r.StorageBackend == "" {
		r.StorageBackend = "local"
	}
	return r, nil
}

func (s *SQLiteStore) GetMediaAvatarByID(ctx context.Context, id string) (store.MediaAvatarRecord, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, user_id, storage_backend, storage_key, external_url,
		       content_type, size_bytes, width, height, sha256_hex, created_at
		FROM media_avatars WHERE id = ?`, id)
	return scanMediaAvatarRecord(row)
}

func (s *SQLiteStore) ListMediaAvatarsByUser(ctx context.Context, userID string) ([]store.MediaAvatarRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, user_id, storage_backend, storage_key, external_url,
		       content_type, size_bytes, width, height, sha256_hex, created_at
		FROM media_avatars WHERE user_id = ? ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	defer rows.Close()
	out := []store.MediaAvatarRecord{}
	for rows.Next() {
		r, err := scanMediaAvatarRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) DeleteMediaAvatar(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM media_avatars WHERE id = ?`, id)
	return mapSQLiteErr(err)
}

func (s *SQLiteStore) CreateAttachmentUpload(ctx context.Context, up store.AttachmentUploadRecord) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO attachment_uploads (
			upload_id, channel_id, uploader_id, file_name, mime_type,
			total_size, sha256_hex, received_bytes, temp_path, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		up.UploadID, up.ChannelID, up.UploaderID, up.FileName, up.MimeType,
		up.TotalSize, up.SHA256Hex, up.ReceivedBytes, up.TempPath, up.CreatedAt,
	)
	return mapSQLiteErr(err)
}

func (s *SQLiteStore) GetAttachmentUpload(ctx context.Context, channelID, uploadID string) (store.AttachmentUploadRecord, error) {
	var up store.AttachmentUploadRecord
	var sha sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT upload_id, channel_id, uploader_id, file_name, mime_type,
		       total_size, sha256_hex, received_bytes, temp_path, created_at
		FROM attachment_uploads WHERE channel_id = ? AND upload_id = ?`, channelID, uploadID,
	).Scan(&up.UploadID, &up.ChannelID, &up.UploaderID, &up.FileName, &up.MimeType,
		&up.TotalSize, &sha, &up.ReceivedBytes, &up.TempPath, &up.CreatedAt)
	if err != nil {
		return store.AttachmentUploadRecord{}, mapSQLiteErr(err)
	}
	if sha.Valid {
		v := sha.String
		up.SHA256Hex = &v
	}
	return up, nil
}

func (s *SQLiteStore) UpdateAttachmentUpload(ctx context.Context, uploadID string, receivedBytes int64, sha256Hex *string) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE attachment_uploads
		SET received_bytes = ?, sha256_hex = COALESCE(?, sha256_hex)
		WHERE upload_id = ?`, receivedBytes, sha256Hex, uploadID)
	if err != nil {
		return mapSQLiteErr(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *SQLiteStore) DeleteAttachmentUpload(ctx context.Context, uploadID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM attachment_uploads WHERE upload_id = ?`, uploadID)
	return mapSQLiteErr(err)
}

// --- WorkStore ---

func scanWorkItemRecord(row interface{ Scan(...any) error }) (store.WorkItemRecord, error) {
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
		return store.WorkItemRecord{}, mapSQLiteErr(err)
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

func (s *SQLiteStore) QueryWorkViews(ctx context.Context, channelID string, filter store.WorkViewsFilter) (store.WorkViewsResult, error) {
	res := store.WorkViewsResult{
		Items:        []protocol.WorkItemDto{},
		Milestones:   []protocol.WorkMilestoneDto{},
		Dependencies: []protocol.WorkItemDependencyDto{},
		SCMLinks:     []protocol.ScmWorkLinkDto{},
	}

	// Items
	if !filter.RestrictWorkItems || len(filter.AllowedWorkItemIDs) > 0 {
		var b strings.Builder
		args := []any{channelID}
		b.WriteString(`
			SELECT id, channel_id, number, title, description_md, status, priority,
			       assignee_kind, assignee_id, reviewer_user_id, milestone_id,
			       start_at, due_at, progress_pct, board_order,
			       source_conversation_id, source_message_id, source_message_ids_json,
			       labels_json, created_by, created_at, updated_at
			FROM work_items WHERE channel_id = ?`)
		if filter.Status != nil {
			b.WriteString(` AND status = ?`)
			args = append(args, string(*filter.Status))
		}
		if filter.AssigneeID != nil {
			b.WriteString(` AND assignee_id = ?`)
			args = append(args, *filter.AssigneeID)
		}
		if filter.MilestoneID != nil {
			b.WriteString(` AND milestone_id = ?`)
			args = append(args, *filter.MilestoneID)
		}
		if filter.FromTS != nil {
			b.WriteString(` AND (due_at IS NULL OR due_at >= ?)`)
			args = append(args, *filter.FromTS)
		}
		if filter.ToTS != nil {
			b.WriteString(` AND (start_at IS NULL OR start_at <= ?)`)
			args = append(args, *filter.ToTS)
		}
		if filter.RestrictWorkItems {
			ph := make([]string, len(filter.AllowedWorkItemIDs))
			for i, id := range filter.AllowedWorkItemIDs {
				ph[i] = "?"
				args = append(args, id)
			}
			b.WriteString(` AND id IN (` + strings.Join(ph, ",") + `)`)
		}
		b.WriteString(` ORDER BY board_order ASC, number ASC`)

		rows, err := s.db.QueryContext(ctx, b.String(), args...)
		if err != nil {
			return res, mapSQLiteErr(err)
		}
		defer rows.Close()
		visibleItemIDs := make(map[string]struct{})
		for rows.Next() {
			w, err := scanWorkItemRecord(rows)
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

		// Dependencies (filtered if guest restricted)
		depRows, err := s.db.QueryContext(ctx, `
			SELECT id, channel_id, predecessor_id, successor_id, relation_type, created_at
			FROM work_item_dependencies WHERE channel_id = ? ORDER BY created_at ASC`, channelID)
		if err != nil {
			return res, mapSQLiteErr(err)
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

		// SCM links
		scmRows, err := s.db.QueryContext(ctx, `
			SELECT id, channel_id, work_item_id, scm_connection_id, provider, link_kind,
			       external_number, external_url, external_state, ci_status, updated_at
			FROM scm_work_links WHERE channel_id = ? ORDER BY updated_at DESC`, channelID)
		if err != nil {
			return res, mapSQLiteErr(err)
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

	// Milestones
	if !filter.RestrictMilestones || len(filter.AllowedMilestoneIDs) > 0 {
		var mb strings.Builder
		margs := []any{channelID}
		mb.WriteString(`SELECT id, channel_id, title, target_date, state, created_at FROM work_milestones WHERE channel_id = ?`)
		if filter.RestrictMilestones {
			ph := make([]string, len(filter.AllowedMilestoneIDs))
			for i, id := range filter.AllowedMilestoneIDs {
				ph[i] = "?"
				margs = append(margs, id)
			}
			mb.WriteString(` AND id IN (` + strings.Join(ph, ",") + `)`)
		}
		mb.WriteString(` ORDER BY target_date ASC`)
		mRows, err := s.db.QueryContext(ctx, mb.String(), margs...)
		if err != nil {
			return res, mapSQLiteErr(err)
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

func (s *SQLiteStore) CreateWorkItemSequential(ctx context.Context, item store.WorkItemRecord) (protocol.WorkItemDto, error) {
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

	err = s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		var nextNum int32
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(number), 0) + 1 FROM work_items WHERE channel_id = ?`, item.ChannelID).Scan(&nextNum); err != nil {
			return mapSQLiteErr(err)
		}
		item.Number = nextNum
		var ak *string
		if item.AssigneeKind != nil {
			v := string(*item.AssigneeKind)
			ak = &v
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO work_items (
				id, channel_id, number, title, description_md, status, priority,
				assignee_kind, assignee_id, reviewer_user_id, milestone_id,
				start_at, due_at, progress_pct, board_order,
				source_conversation_id, source_message_id, source_message_ids_json,
				labels_json, created_by, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			item.ID, item.ChannelID, item.Number, item.Title, item.DescriptionMD,
			string(item.Status), string(item.Priority), ak, item.AssigneeID,
			item.ReviewerUserID, item.MilestoneID, item.StartAt, item.DueAt,
			item.ProgressPct, item.BoardOrder, item.SourceConversationID,
			item.SourceMessageID, srcIDsJSON, labelsJSON,
			item.CreatedBy, item.CreatedAt, item.UpdatedAt,
		); err != nil {
			return mapSQLiteErr(err)
		}
		return nil
	})
	if err != nil {
		return protocol.WorkItemDto{}, err
	}
	return item.ToDto(), nil
}

func (s *SQLiteStore) GetWorkItem(ctx context.Context, channelID, itemID string) (protocol.WorkItemDto, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, channel_id, number, title, description_md, status, priority,
		       assignee_kind, assignee_id, reviewer_user_id, milestone_id,
		       start_at, due_at, progress_pct, board_order,
		       source_conversation_id, source_message_id, source_message_ids_json,
		       labels_json, created_by, created_at, updated_at
		FROM work_items WHERE channel_id = ? AND id = ?`, channelID, itemID)
	w, err := scanWorkItemRecord(row)
	if err != nil {
		return protocol.WorkItemDto{}, err
	}
	return w.ToDto(), nil
}

func (s *SQLiteStore) PatchWorkItem(ctx context.Context, channelID, itemID string, patch store.WorkItemPatch, now int64) (protocol.WorkItemDto, error) {
	var out protocol.WorkItemDto
	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		row := tx.QueryRowContext(ctx, `
			SELECT id, channel_id, number, title, description_md, status, priority,
			       assignee_kind, assignee_id, reviewer_user_id, milestone_id,
			       start_at, due_at, progress_pct, board_order,
			       source_conversation_id, source_message_id, source_message_ids_json,
			       labels_json, created_by, created_at, updated_at
			FROM work_items WHERE channel_id = ? AND id = ?`, channelID, itemID)
		cur, err := scanWorkItemRecord(row)
		if err != nil {
			return err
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
			return err
		}
		var ak *string
		if cur.AssigneeKind != nil {
			v := string(*cur.AssigneeKind)
			ak = &v
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE work_items
			SET title = ?, description_md = ?, status = ?, priority = ?,
			    assignee_kind = ?, assignee_id = ?, reviewer_user_id = ?, milestone_id = ?,
			    start_at = ?, due_at = ?, progress_pct = ?, board_order = ?,
			    labels_json = ?, updated_at = ?
			WHERE channel_id = ? AND id = ?`,
			cur.Title, cur.DescriptionMD, string(cur.Status), string(cur.Priority),
			ak, cur.AssigneeID, cur.ReviewerUserID, cur.MilestoneID,
			cur.StartAt, cur.DueAt, cur.ProgressPct, cur.BoardOrder,
			labelsJSON, cur.UpdatedAt, channelID, itemID,
		); err != nil {
			return mapSQLiteErr(err)
		}
		out = cur.ToDto()
		return nil
	})
	return out, err
}

func (s *SQLiteStore) CreateWorkDependencyChecked(ctx context.Context, dep store.WorkDependencyRecord) (protocol.WorkItemDependencyDto, error) {
	if dep.RelationType == "" {
		dep.RelationType = protocol.DependencyRelationTypeFinishToStart
	}
	if dep.PredecessorID == dep.SuccessorID {
		return protocol.WorkItemDependencyDto{}, store.ErrDependencyCycle
	}

	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		var count int
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM work_items WHERE channel_id = ? AND id IN (?, ?)`,
			dep.ChannelID, dep.PredecessorID, dep.SuccessorID,
		).Scan(&count); err != nil {
			return mapSQLiteErr(err)
		}
		if count != 2 {
			return store.ErrNotFound
		}

		adj := make(map[string][]string)
		rows, err := tx.QueryContext(ctx, `
			SELECT predecessor_id, successor_id FROM work_item_dependencies WHERE channel_id = ?`,
			dep.ChannelID,
		)
		if err != nil {
			return mapSQLiteErr(err)
		}
		defer rows.Close()
		for rows.Next() {
			var p, sc string
			if err := rows.Scan(&p, &sc); err != nil {
				return err
			}
			adj[p] = append(adj[p], sc)
		}
		if err := rows.Err(); err != nil {
			return err
		}

		if store.HasCycleFromSuccessor(adj, dep.PredecessorID, dep.SuccessorID) {
			return store.ErrDependencyCycle
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO work_item_dependencies (
				id, channel_id, predecessor_id, successor_id, relation_type, created_at
			) VALUES (?, ?, ?, ?, ?, ?)`,
			dep.ID, dep.ChannelID, dep.PredecessorID, dep.SuccessorID, string(dep.RelationType), dep.CreatedAt,
		); err != nil {
			return mapSQLiteErr(err)
		}
		return nil
	})
	if err != nil {
		return protocol.WorkItemDependencyDto{}, err
	}
	return dep.ToDto(), nil
}

func (s *SQLiteStore) DeleteWorkDependency(ctx context.Context, channelID, depID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM work_item_dependencies WHERE channel_id = ? AND id = ?`, channelID, depID)
	if err != nil {
		return mapSQLiteErr(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *SQLiteStore) ListWorkMilestones(ctx context.Context, channelID string) ([]protocol.WorkMilestoneDto, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, channel_id, title, target_date, state, created_at
		FROM work_milestones WHERE channel_id = ? ORDER BY target_date ASC`, channelID)
	if err != nil {
		return nil, mapSQLiteErr(err)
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

func (s *SQLiteStore) CreateWorkMilestone(ctx context.Context, m store.WorkMilestoneRecord) (protocol.WorkMilestoneDto, error) {
	if m.State == "" {
		m.State = protocol.MilestoneStateOpen
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO work_milestones (id, channel_id, title, target_date, state, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		m.ID, m.ChannelID, m.Title, m.TargetDate, string(m.State), m.CreatedAt,
	)
	if err != nil {
		return protocol.WorkMilestoneDto{}, mapSQLiteErr(err)
	}
	return m.ToDto(), nil
}

// --- ExecStore ---

func scanTaskExecution(row interface{ Scan(...any) error }) (store.TaskExecutionRecord, error) {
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
		return store.TaskExecutionRecord{}, mapSQLiteErr(err)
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

const sqliteExecSelectCols = `
	id, channel_id, work_item_id, conversation_id, trigger_message_id, parent_execution_id,
	agent_id, worker_device_id, requester_user_id, approval_target,
	lease_id, lease_token, phase, status, core_session_id, core_run_id,
	progress_pct, prompt, workspace_hint, result_summary_md, error_code, error_message,
	lease_expires_at, delivered_to_worker_at, created_at, updated_at`

func (s *SQLiteStore) CreateTaskExecution(ctx context.Context, exec store.TaskExecutionRecord) (protocol.TaskExecutionDto, error) {
	if exec.ApprovalTarget == "" {
		exec.ApprovalTarget = protocol.ApprovalTargetOwner
	}
	if exec.Phase == "" {
		exec.Phase = protocol.ExecutionPhasePlanning
	}
	if exec.Status == "" {
		exec.Status = protocol.ExecutionStatusQueued
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO task_executions (
			id, channel_id, work_item_id, conversation_id, trigger_message_id, parent_execution_id,
			agent_id, worker_device_id, requester_user_id, approval_target,
			lease_id, lease_token, phase, status, core_session_id, core_run_id,
			progress_pct, prompt, workspace_hint, result_summary_md, error_code, error_message,
			lease_expires_at, delivered_to_worker_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		exec.ID, exec.ChannelID, exec.WorkItemID, exec.ConversationID, exec.TriggerMessageID, exec.ParentExecutionID,
		exec.AgentID, exec.WorkerDeviceID, exec.RequesterUserID, string(exec.ApprovalTarget),
		exec.LeaseID, exec.LeaseToken, string(exec.Phase), string(exec.Status), exec.CoreSessionID, exec.CoreRunID,
		exec.ProgressPct, exec.Prompt, exec.WorkspaceHint, exec.ResultSummaryMD, exec.ErrorCode, exec.ErrorMessage,
		exec.LeaseExpiresAt, exec.DeliveredToWorkerAt, exec.CreatedAt, exec.UpdatedAt,
	)
	if err != nil {
		return protocol.TaskExecutionDto{}, mapSQLiteErr(err)
	}
	return exec.ToDto(), nil
}

func (s *SQLiteStore) GetTaskExecution(ctx context.Context, channelID, execID string) (store.TaskExecutionRecord, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+sqliteExecSelectCols+` FROM task_executions WHERE channel_id = ? AND id = ?`, channelID, execID)
	return scanTaskExecution(row)
}

func (s *SQLiteStore) GetExecutionAncestors(ctx context.Context, channelID, execID string) ([]store.TaskExecutionRecord, error) {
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

func (s *SQLiteStore) ListPendingExecutionsForWorker(ctx context.Context, channelID, workerDeviceID string) ([]store.TaskExecutionRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+sqliteExecSelectCols+`
		FROM task_executions
		WHERE channel_id = ? AND worker_device_id = ? AND status IN ('queued', 'running', 'awaiting_approval')
		ORDER BY created_at ASC`, channelID, workerDeviceID)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	defer rows.Close()

	out := []store.TaskExecutionRecord{}
	for rows.Next() {
		rec, err := scanTaskExecution(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) MarkExecutionDeliveredToWorker(ctx context.Context, execID string, deliveredAt int64) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE task_executions
		SET delivered_to_worker_at = COALESCE(delivered_to_worker_at, ?),
		    status = CASE WHEN status = 'queued' THEN 'running' ELSE status END,
		    updated_at = ?
		WHERE id = ?`, deliveredAt, deliveredAt, execID)
	if err != nil {
		return mapSQLiteErr(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *SQLiteStore) RenewExecutionLease(ctx context.Context, execID, leaseToken string, phase protocol.ExecutionPhase, coreSessionID, coreRunID *string, progressPct *int32, newExpiresAt, now int64) (store.TaskExecutionRecord, error) {
	var out store.TaskExecutionRecord
	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		row := tx.QueryRowContext(ctx, `SELECT `+sqliteExecSelectCols+` FROM task_executions WHERE id = ?`, execID)
		cur, err := scanTaskExecution(row)
		if err != nil {
			return err
		}
		if cur.LeaseToken != leaseToken || (cur.Status != protocol.ExecutionStatusQueued && cur.LeaseExpiresAt > 0 && cur.LeaseExpiresAt < now) {
			return store.ErrLeaseMismatch
		}
		if cur.Status == protocol.ExecutionStatusCompleted || cur.Status == protocol.ExecutionStatusFailed || cur.Status == protocol.ExecutionStatusCancelled {
			return store.ErrInvalidState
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

		if _, err := tx.ExecContext(ctx, `
			UPDATE task_executions
			SET phase = ?, status = ?, core_session_id = ?, core_run_id = ?,
			    progress_pct = ?, lease_expires_at = ?, updated_at = ?, delivered_to_worker_at = COALESCE(delivered_to_worker_at, ?)
			WHERE id = ?`,
			string(cur.Phase), string(cur.Status), cur.CoreSessionID, cur.CoreRunID,
			cur.ProgressPct, cur.LeaseExpiresAt, cur.UpdatedAt, now, execID,
		); err != nil {
			return mapSQLiteErr(err)
		}
		out = cur
		return nil
	})
	return out, err
}

func (s *SQLiteStore) FinishTaskExecution(ctx context.Context, execID string, status protocol.ExecutionTerminalStatus, coreSessionID, coreRunID *string, resultSummaryMD string, errCode, errMsg *string, now int64) (store.TaskExecutionRecord, error) {
	var out store.TaskExecutionRecord
	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		row := tx.QueryRowContext(ctx, `SELECT `+sqliteExecSelectCols+` FROM task_executions WHERE id = ?`, execID)
		cur, err := scanTaskExecution(row)
		if err != nil {
			return err
		}
		if protocol.ExecutionTerminalStatus(cur.Status).Valid() {
			return store.ErrInvalidState
		}
		if status == protocol.ExecutionTerminalStatusCompleted {
			var blocked bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM approval_requests WHERE execution_id=? AND status <> 'approved')`, execID).Scan(&blocked); err != nil {
				return err
			}
			if blocked {
				return store.ErrInvalidState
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

		if _, err := tx.ExecContext(ctx, `
			UPDATE task_executions
			SET status = ?, core_session_id = ?, core_run_id = ?, progress_pct = ?,
			    result_summary_md = ?, error_code = ?, error_message = ?, updated_at = ?
			WHERE id = ?`,
			string(cur.Status), cur.CoreSessionID, cur.CoreRunID, cur.ProgressPct,
			cur.ResultSummaryMD, cur.ErrorCode, cur.ErrorMessage, cur.UpdatedAt, execID,
		); err != nil {
			return mapSQLiteErr(err)
		}
		out = cur
		return nil
	})
	return out, err
}

func (s *SQLiteStore) SweepExpiredLeases(ctx context.Context, now int64) ([]store.TaskExecutionRecord, error) {
	var expired []store.TaskExecutionRecord
	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT `+sqliteExecSelectCols+`
			FROM task_executions
			WHERE status = 'running' AND lease_expires_at > 0 AND lease_expires_at < ?`, now)
		if err != nil {
			return mapSQLiteErr(err)
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanTaskExecution(rows)
			if err != nil {
				return err
			}
			expired = append(expired, rec)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(expired) > 0 {
			if _, err := tx.ExecContext(ctx, `
				UPDATE task_executions
				SET status = 'failed', error_code = 'lease_expired', error_message = 'worker lease expired', updated_at = ?
				WHERE status = 'running' AND lease_expires_at > 0 AND lease_expires_at < ?`, now, now); err != nil {
				return mapSQLiteErr(err)
			}
			for i := range expired {
				expired[i].Status = protocol.ExecutionStatusFailed
				code := "lease_expired"
				msg := "worker lease expired"
				expired[i].ErrorCode = &code
				expired[i].ErrorMessage = &msg
				expired[i].UpdatedAt = now
			}
		}
		return nil
	})
	return expired, err
}

const sqliteApprovalSelectCols = `
	id, channel_id, execution_id, conversation_id, work_item_id, card_message_id,
	core_permission_req_id, core_approval_id, tool_name, params_summary_json,
	risk_level, eligible_approvers_json, status, decision, decision_scope,
	decision_reason, decided_by_user_id, decision_idempotency_key, decided_at,
	delivered_to_worker_at, created_at`

func scanApprovalRecord(row interface{ Scan(...any) error }) (store.ApprovalRequestRecord, error) {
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
		return store.ApprovalRequestRecord{}, mapSQLiteErr(err)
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

func (s *SQLiteStore) CreateApprovalRequest(ctx context.Context, req store.ApprovalRequestRecord) (protocol.ApprovalRequestDto, error) {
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

	err = s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO approval_requests (
				id, execution_id, channel_id, conversation_id, work_item_id,
				card_message_id, core_permission_req_id, core_approval_id, tool_name,
				params_summary_json, risk_level, eligible_approvers_json, status,
				decision, decision_scope, decision_reason, decided_by_user_id,
				decision_idempotency_key, decided_at, delivered_to_worker_at, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, NULL, NULL, NULL, NULL, NULL, NULL, ?)`,
			req.ID, req.ExecutionID, req.ChannelID, req.ConversationID, req.WorkItemID,
			req.CardMessageID, req.CorePermissionReqID, req.CoreApprovalID, req.ToolName,
			paramsJSON, string(req.RiskLevel), eligJSON, string(req.Status), req.CreatedAt,
		); err != nil {
			return mapSQLiteErr(err)
		}
		res, err := tx.ExecContext(ctx, `
			UPDATE task_executions SET status = 'awaiting_approval', phase = 'awaiting_approval', updated_at = ?
			WHERE id = ? AND status IN ('queued','running','awaiting_approval')`, req.CreatedAt, req.ExecutionID)
		if err != nil {
			return mapSQLiteErr(err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrInvalidState
		}
		return nil
	})
	if err != nil {
		return protocol.ApprovalRequestDto{}, err
	}
	return req.ToDto(), nil
}

func (s *SQLiteStore) GetApprovalRequest(ctx context.Context, channelID, approvalID string) (store.ApprovalRequestRecord, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+sqliteApprovalSelectCols+` FROM approval_requests WHERE channel_id = ? AND id = ?`, channelID, approvalID)
	return scanApprovalRecord(row)
}

func (s *SQLiteStore) ListUndeliveredApprovalsForWorker(ctx context.Context, channelID, workerDeviceID string) ([]store.ApprovalRequestRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT a.id, a.channel_id, a.execution_id, a.conversation_id, a.work_item_id, a.card_message_id,
		       a.core_permission_req_id, a.core_approval_id, a.tool_name, a.params_summary_json,
		       a.risk_level, a.eligible_approvers_json, a.status, a.decision, a.decision_scope,
		       a.decision_reason, a.decided_by_user_id, a.decision_idempotency_key, a.decided_at,
		       a.delivered_to_worker_at, a.created_at
		FROM approval_requests a
		JOIN task_executions e ON e.id = a.execution_id
		WHERE a.channel_id = ? AND e.worker_device_id = ?
		  AND a.decision IS NOT NULL AND a.delivered_to_worker_at IS NULL
		ORDER BY a.created_at ASC`, channelID, workerDeviceID)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	defer rows.Close()

	out := []store.ApprovalRequestRecord{}
	for rows.Next() {
		a, err := scanApprovalRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) DecideApprovalIdempotent(ctx context.Context, channelID, approvalID string, decision protocol.ApprovalDecisionValue, scope *protocol.ApprovalScopeValue, reason *string, idempotencyKey, decidedBy string, now int64) (store.ApprovalRequestRecord, bool, error) {
	var out store.ApprovalRequestRecord
	var deduplicated bool

	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		row := tx.QueryRowContext(ctx, `SELECT `+sqliteApprovalSelectCols+` FROM approval_requests WHERE channel_id = ? AND id = ?`, channelID, approvalID)
		cur, err := scanApprovalRecord(row)
		if err != nil {
			return err
		}
		if cur.DecisionIdempotencyKey != nil && *cur.DecisionIdempotencyKey == idempotencyKey && idempotencyKey != "" {
			out = cur
			deduplicated = true
			return nil
		}
		if cur.Status != protocol.ApprovalStatusValuePending {
			return fmt.Errorf("%w: approval %s already %s", store.ErrConflict, approvalID, cur.Status)
		}

		var ds *string
		if scope != nil {
			v := string(*scope)
			ds = &v
		}
		decStr := string(decision)
		newStatus := protocol.ApprovalStatusValue(decStr)
		if _, err := tx.ExecContext(ctx, `
			UPDATE approval_requests
			SET status = ?, decision = ?, decision_scope = ?, decision_reason = ?,
			    decided_by_user_id = ?, decision_idempotency_key = ?, decided_at = ?
			WHERE channel_id = ? AND id = ?`,
			string(newStatus), decStr, ds, reason, decidedBy, idempotencyKey, now, channelID, approvalID,
		); err != nil {
			return mapSQLiteErr(err)
		}

		res, err := tx.ExecContext(ctx, `
			UPDATE task_executions
			SET status = CASE WHEN status = 'awaiting_approval' THEN 'running' ELSE status END,
			    phase = CASE WHEN phase = 'awaiting_approval' THEN 'executing' ELSE phase END,
			    lease_expires_at = ?, updated_at = ?
			WHERE id = ? AND status IN ('queued','running','awaiting_approval')`, now+int64(protocol.WireProtocolDefaultLeaseSec)*1000, now, cur.ExecutionID)
		if err != nil {
			return mapSQLiteErr(err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrInvalidState
		}

		cur.Status = newStatus
		cur.Decision = &decision
		cur.DecisionScope = scope
		cur.DecisionReason = reason
		cur.DecidedByUserID = &decidedBy
		cur.DecisionIdempotencyKey = &idempotencyKey
		cur.DecidedAt = &now
		out = cur
		return nil
	})
	return out, deduplicated, err
}

func (s *SQLiteStore) MarkApprovalDeliveredToWorker(ctx context.Context, approvalID string, deliveredAt int64) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE approval_requests
		SET delivered_to_worker_at = COALESCE(delivered_to_worker_at, ?)
		WHERE id = ?`, deliveredAt, approvalID)
	if err != nil {
		return mapSQLiteErr(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return nil
}
