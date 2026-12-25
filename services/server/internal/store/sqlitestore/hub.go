package sqlitestore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

func normalizePair(u1, u2 string) (string, string) {
	if u1 < u2 {
		return u1, u2
	}
	return u2, u1
}

func (s *SQLiteStore) ListFriends(ctx context.Context, userID string) (store.FriendsListData, error) {
	res := store.FriendsListData{
		Friends:          []protocol.FriendItemDto{},
		IncomingRequests: []protocol.FriendRequestDto{},
		OutgoingRequests: []protocol.FriendRequestDto{},
		Blocked:          []protocol.UserSummaryDto{},
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT f.id, f.user_a_id, f.user_b_id, f.requester_id, f.blocked_by_user_id,
		       f.state, f.created_at, f.updated_at,
		       COALESCE(u.id, CASE WHEN f.user_a_id = ? THEN f.user_b_id ELSE f.user_a_id END),
		       COALESCE(u.handle, CASE WHEN f.user_a_id = ? THEN f.user_b_id ELSE f.user_a_id END),
		       COALESCE(u.display_name, COALESCE(u.handle, CASE WHEN f.user_a_id = ? THEN f.user_b_id ELSE f.user_a_id END)),
		       COALESCE(u.avatar_url, ''),
		       COALESCE(u.status_text, ''),
		       dc.id
		FROM friendships f
		LEFT JOIN local_users u ON u.id = CASE WHEN f.user_a_id = ? THEN f.user_b_id ELSE f.user_a_id END
		LEFT JOIN dm_conversations dc ON dc.pair_key = f.user_a_id || ':' || f.user_b_id
		WHERE f.user_a_id = ? OR f.user_b_id = ?
		ORDER BY f.updated_at DESC`, userID, userID, userID, userID, userID, userID)
	if err != nil {
		return res, mapSQLiteErr(err)
	}
	defer rows.Close()

	for rows.Next() {
		var fid, ua, ub, reqID, st string
		var blockedBy, statusText, dmID sql.NullString
		var createdAt, updatedAt int64
		var peerID, peerHandle, peerDisplay, peerAvatar string
		if err := rows.Scan(
			&fid, &ua, &ub, &reqID, &blockedBy, &st, &createdAt, &updatedAt,
			&peerID, &peerHandle, &peerDisplay, &peerAvatar, &statusText, &dmID,
		); err != nil {
			return res, err
		}
		var stPtr *string
		if statusText.Valid && statusText.String != "" {
			v := statusText.String
			stPtr = &v
		}
		peerSummary := protocol.UserSummaryDto{
			ID:          peerID,
			Handle:      peerHandle,
			DisplayName: peerDisplay,
			AvatarURL:   peerAvatar,
			StatusText:  stPtr,
		}
		targetID := ub
		if reqID == ub {
			targetID = ua
		}

		switch protocol.FriendRequestState(st) {
		case protocol.FriendRequestStateAccepted:
			var dmPtr *string
			if dmID.Valid {
				v := dmID.String
				dmPtr = &v
			}
			res.Friends = append(res.Friends, protocol.FriendItemDto{
				User:             peerSummary,
				DMConversationID: dmPtr,
				SinceAt:          updatedAt,
			})
		case protocol.FriendRequestStatePending:
			dto := protocol.FriendRequestDto{
				ID:           fid,
				RequesterID:  reqID,
				TargetUserID: targetID,
				State:        protocol.FriendRequestStatePending,
				User:         peerSummary,
				CreatedAt:    createdAt,
				UpdatedAt:    updatedAt,
			}
			if reqID == userID {
				res.OutgoingRequests = append(res.OutgoingRequests, dto)
			} else {
				res.IncomingRequests = append(res.IncomingRequests, dto)
			}
		case protocol.FriendRequestStateBlocked:
			if !blockedBy.Valid || blockedBy.String == userID {
				res.Blocked = append(res.Blocked, peerSummary)
			}
		}
	}
	return res, rows.Err()
}

func (s *SQLiteStore) CreateOrDedupFriendRequest(ctx context.Context, requesterID, targetUserID, newReqID string, now int64) (protocol.FriendRequestDto, bool, error) {
	if requesterID == targetUserID {
		return protocol.FriendRequestDto{}, false, store.ErrCannotFriendSelf
	}
	userA, userB := normalizePair(requesterID, targetUserID)

	var out protocol.FriendRequestDto
	var dedup bool

	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		targetUser, err := scanLocalUser(tx.QueryRowContext(ctx, `
			SELECT id, handle, email, email_verified, password_hash,
			       display_name, avatar_url, status_text, state, created_at, updated_at
			FROM local_users WHERE id = ?`, targetUserID))
		if err != nil {
			return err
		}

		var existingID, existingReqID, existingState string
		var createdAt, updatedAt int64
		err = tx.QueryRowContext(ctx, `
			SELECT id, requester_id, state, created_at, updated_at
			FROM friendships WHERE user_a_id = ? AND user_b_id = ?`,
			userA, userB,
		).Scan(&existingID, &existingReqID, &existingState, &createdAt, &updatedAt)
		if err == nil {
			switch protocol.FriendRequestState(existingState) {
			case protocol.FriendRequestStateBlocked:
				return store.ErrUserBlocked
			case protocol.FriendRequestStateAccepted:
				return store.ErrDuplicate
			case protocol.FriendRequestStatePending:
				targetID := userB
				if existingReqID == userB {
					targetID = userA
				}
				out = protocol.FriendRequestDto{
					ID:           existingID,
					RequesterID:  existingReqID,
					TargetUserID: targetID,
					State:        protocol.FriendRequestStatePending,
					User:         targetUser.ToSummary(),
					CreatedAt:    createdAt,
					UpdatedAt:    updatedAt,
				}
				dedup = true
				return nil
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return mapSQLiteErr(err)
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO friendships (
				id, user_a_id, user_b_id, requester_id, blocked_by_user_id,
				state, created_at, updated_at
			) VALUES (?, ?, ?, ?, NULL, 'pending', ?, ?)`,
			newReqID, userA, userB, requesterID, now, now,
		); err != nil {
			return mapSQLiteErr(err)
		}

		out = protocol.FriendRequestDto{
			ID:           newReqID,
			RequesterID:  requesterID,
			TargetUserID: targetUserID,
			State:        protocol.FriendRequestStatePending,
			User:         targetUser.ToSummary(),
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		return nil
	})
	return out, dedup, err
}

func (s *SQLiteStore) UpdateFriendRequest(ctx context.Context, reqID, actorUserID string, action protocol.FriendRequestAction, now int64) (protocol.FriendRequestDto, error) {
	var out protocol.FriendRequestDto
	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		var userA, userB, requesterID, curState string
		var createdAt, updatedAt int64
		err := tx.QueryRowContext(ctx, `
			SELECT user_a_id, user_b_id, requester_id, state, created_at, updated_at
			FROM friendships WHERE id = ?`, reqID,
		).Scan(&userA, &userB, &requesterID, &curState, &createdAt, &updatedAt)
		if err != nil {
			return mapSQLiteErr(err)
		}
		if actorUserID != userA && actorUserID != userB {
			return store.ErrNotFound
		}
		targetUserID := userB
		if requesterID == userB {
			targetUserID = userA
		}
		peerID := userB
		if actorUserID == userB {
			peerID = userA
		}
		peerUser, err := scanLocalUser(tx.QueryRowContext(ctx, `
			SELECT id, handle, email, email_verified, password_hash,
			       display_name, avatar_url, status_text, state, created_at, updated_at
			FROM local_users WHERE id = ?`, peerID))
		if err != nil {
			return err
		}

		var outState protocol.FriendRequestState
		switch action {
		case protocol.FriendRequestActionAccept:
			if actorUserID != targetUserID {
				return store.ErrConflict
			}
			if curState == string(protocol.FriendRequestStateBlocked) {
				return store.ErrUserBlocked
			}
			if _, err := tx.ExecContext(ctx, `UPDATE friendships SET state = 'accepted', updated_at = ? WHERE id = ?`, now, reqID); err != nil {
				return mapSQLiteErr(err)
			}
			outState = protocol.FriendRequestStateAccepted
		case protocol.FriendRequestActionReject:
			if actorUserID != targetUserID {
				return store.ErrConflict
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM friendships WHERE id = ?`, reqID); err != nil {
				return mapSQLiteErr(err)
			}
			outState = protocol.FriendRequestStatePending
		case protocol.FriendRequestActionBlock:
			if _, err := tx.ExecContext(ctx, `
				UPDATE friendships SET state = 'blocked', blocked_by_user_id = ?, updated_at = ? WHERE id = ?`,
				actorUserID, now, reqID,
			); err != nil {
				return mapSQLiteErr(err)
			}
			outState = protocol.FriendRequestStateBlocked
		default:
			return fmt.Errorf("%w: invalid action %s", store.ErrConflict, action)
		}

		out = protocol.FriendRequestDto{
			ID:           reqID,
			RequesterID:  requesterID,
			TargetUserID: targetUserID,
			State:        outState,
			User:         peerUser.ToSummary(),
			CreatedAt:    createdAt,
			UpdatedAt:    now,
		}
		return nil
	})
	return out, err
}

func (s *SQLiteStore) CreateDmConversationIdempotent(ctx context.Context, kind protocol.DmKind, memberIDs []string, newDmID string, now int64) (protocol.DmConversationDto, bool, error) {
	members := store.NormalizeStringsSet(memberIDs)
	if kind == "" {
		kind = protocol.DmKindDirect
	}

	var out protocol.DmConversationDto
	var dedup bool

	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		var pairKey *string
		if kind == protocol.DmKindDirect {
			if len(members) != 2 {
				return fmt.Errorf("%w: direct DM requires 2 unique members", store.ErrConflict)
			}
			uA, uB := normalizePair(members[0], members[1])
			var fState string
			err := tx.QueryRowContext(ctx, `SELECT state FROM friendships WHERE user_a_id = ? AND user_b_id = ?`, uA, uB).Scan(&fState)
			if err == nil && fState == string(protocol.FriendRequestStateBlocked) {
				return store.ErrUserBlocked
			} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return mapSQLiteErr(err)
			}

			pk := uA + ":" + uB
			pairKey = &pk
			var existingID string
			err = tx.QueryRowContext(ctx, `SELECT id FROM dm_conversations WHERE pair_key = ?`, pk).Scan(&existingID)
			if err == nil {
				dto, gErr := s.getDmConversationQ(ctx, tx, existingID)
				if gErr != nil {
					return gErr
				}
				out = dto
				dedup = true
				return nil
			} else if !errors.Is(err, sql.ErrNoRows) {
				return mapSQLiteErr(err)
			}
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO dm_conversations (id, kind, pair_key, last_seq, updated_at, created_at)
			VALUES (?, ?, ?, 0, ?, ?)`,
			newDmID, string(kind), pairKey, now, now,
		); err != nil {
			return mapSQLiteErr(err)
		}
		for _, uid := range members {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO dm_members (dm_id, user_id, read_seq, pinned, muted, joined_at)
				VALUES (?, ?, 0, 0, 0, ?)`,
				newDmID, uid, now,
			); err != nil {
				return mapSQLiteErr(err)
			}
		}

		dto, err := s.getDmConversationQ(ctx, tx, newDmID)
		if err != nil {
			return err
		}
		out = dto
		return nil
	})
	return out, dedup, err
}

func (s *SQLiteStore) getDmConversationQ(ctx context.Context, q querier, dmID string) (protocol.DmConversationDto, error) {
	var dto protocol.DmConversationDto
	var kind string
	var pk sql.NullString
	err := q.QueryRowContext(ctx, `
		SELECT id, kind, pair_key, last_seq, updated_at, created_at
		FROM dm_conversations WHERE id = ?`, dmID,
	).Scan(&dto.ID, &kind, &pk, &dto.LastSeq, &dto.UpdatedAt, &dto.CreatedAt)
	if err != nil {
		return protocol.DmConversationDto{}, mapSQLiteErr(err)
	}
	dto.Kind = protocol.DmKind(kind)
	if pk.Valid {
		v := pk.String
		dto.PairKey = &v
	}

	mRows, err := q.QueryContext(ctx, `
		SELECT m.user_id, m.joined_at, m.read_seq,
		       COALESCE(u.handle, m.user_id),
		       COALESCE(u.display_name, COALESCE(u.handle, m.user_id)),
		       COALESCE(u.avatar_url, ''),
		       COALESCE(u.status_text, '')
		FROM dm_members m
		LEFT JOIN local_users u ON u.id = m.user_id
		WHERE m.dm_id = ? ORDER BY m.joined_at ASC`, dmID)
	if err != nil {
		return protocol.DmConversationDto{}, mapSQLiteErr(err)
	}
	defer mRows.Close()

	dto.Members = []protocol.DmMemberDto{}
	for mRows.Next() {
		var mem protocol.DmMemberDto
		var h, dn, av, st string
		if err := mRows.Scan(&mem.UserID, &mem.JoinedAt, &mem.ReadSeq, &h, &dn, &av, &st); err != nil {
			return protocol.DmConversationDto{}, err
		}
		var stPtr *string
		if st != "" {
			stPtr = &st
		}
		mem.User = &protocol.UserSummaryDto{
			ID:          mem.UserID,
			Handle:      h,
			DisplayName: dn,
			AvatarURL:   av,
			StatusText:  stPtr,
		}
		dto.Members = append(dto.Members, mem)
	}
	if err := mRows.Err(); err != nil {
		return protocol.DmConversationDto{}, err
	}

	if dto.LastSeq > 0 {
		msgRow := q.QueryRowContext(ctx, `
			SELECT id, dm_id, seq, sender_id, client_msg_id, kind, body_json,
			       created_at, edited_at, recalled_at
			FROM dm_messages WHERE dm_id = ? AND seq = ?`, dmID, dto.LastSeq)
		lm, lErr := scanSQLiteDmMessage(msgRow)
		if lErr == nil {
			dto.LastMessage = &lm
		}
	}

	return dto, nil
}

func (s *SQLiteStore) GetDmConversation(ctx context.Context, dmID string) (protocol.DmConversationDto, error) {
	return s.getDmConversationQ(ctx, s.db, dmID)
}

func (s *SQLiteStore) ListDmConversations(ctx context.Context, userID string) ([]protocol.DmConversationDto, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT dc.id FROM dm_conversations dc
		JOIN dm_members dm ON dm.dm_id = dc.id
		WHERE dm.user_id = ?
		ORDER BY dc.updated_at DESC`, userID)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	out := make([]protocol.DmConversationDto, 0, len(ids))
	for _, id := range ids {
		dto, err := s.getDmConversationQ(ctx, s.db, id)
		if err != nil {
			return nil, err
		}
		out = append(out, dto)
	}
	return out, nil
}

func (s *SQLiteStore) IsDmMember(ctx context.Context, dmID, userID string) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dm_members WHERE dm_id = ? AND user_id = ?`, dmID, userID).Scan(&count)
	if err != nil {
		return false, mapSQLiteErr(err)
	}
	return count > 0, nil
}

func scanSQLiteDmMessage(row interface{ Scan(...any) error }) (protocol.DmMessageDto, error) {
	var m protocol.DmMessageDto
	var kind, bodyStr string
	var edited, recalled sql.NullInt64
	err := row.Scan(
		&m.ID, &m.DMID, &m.Seq, &m.SenderID, &m.ClientMsgID,
		&kind, &bodyStr, &m.CreatedAt, &edited, &recalled,
	)
	if err != nil {
		return protocol.DmMessageDto{}, mapSQLiteErr(err)
	}
	m.Kind = protocol.DmMessageKind(kind)
	if edited.Valid {
		v := edited.Int64
		m.EditedAt = &v
	}
	if recalled.Valid {
		v := recalled.Int64
		m.RecalledAt = &v
	}
	if err := store.UnmarshalJSONString(bodyStr, &m.BodyJSON); err != nil {
		return protocol.DmMessageDto{}, err
	}
	return m, nil
}

func (s *SQLiteStore) InsertDmMessageIdempotent(ctx context.Context, msg store.DMMessageRecord) (protocol.DmMessageDto, bool, error) {
	bodyStr, err := store.MarshalJSONString(msg.BodyJSON, "{}")
	if err != nil {
		return protocol.DmMessageDto{}, false, err
	}
	if len(bodyStr) > store.DMMessageBodyMaxBytes {
		return protocol.DmMessageDto{}, false, store.ErrPayloadTooLarge
	}
	if msg.Kind == "" {
		msg.Kind = protocol.DmMessageKindText
	}

	var out protocol.DmMessageDto
	var dedup bool

	err = s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		existing, gErr := scanSQLiteDmMessage(tx.QueryRowContext(ctx, `
			SELECT id, dm_id, seq, sender_id, client_msg_id, kind, body_json,
			       created_at, edited_at, recalled_at
			FROM dm_messages
			WHERE dm_id = ? AND sender_id = ? AND client_msg_id = ?`,
			msg.DMID, msg.SenderID, msg.ClientMsgID,
		))
		if gErr == nil {
			out = existing
			dedup = true
			return nil
		}
		if !errors.Is(gErr, store.ErrNotFound) {
			return gErr
		}

		var pairKey sql.NullString
		var nextSeq int64
		if err := tx.QueryRowContext(ctx, `
			SELECT pair_key, last_seq + 1 FROM dm_conversations WHERE id = ?`, msg.DMID,
		).Scan(&pairKey, &nextSeq); err != nil {
			return mapSQLiteErr(err)
		}

		if pairKey.Valid && pairKey.String != "" {
			parts := strings.SplitN(pairKey.String, ":", 2)
			if len(parts) == 2 {
				var fState string
				fErr := tx.QueryRowContext(ctx, `
					SELECT state FROM friendships WHERE user_a_id = ? AND user_b_id = ?`,
					parts[0], parts[1],
				).Scan(&fState)
				if fErr == nil && fState == string(protocol.FriendRequestStateBlocked) {
					return store.ErrUserBlocked
				} else if fErr != nil && !errors.Is(fErr, sql.ErrNoRows) {
					return mapSQLiteErr(fErr)
				}
			}
		}

		if _, err := tx.ExecContext(ctx, `
			UPDATE dm_conversations SET last_seq = ?, updated_at = ? WHERE id = ?`,
			nextSeq, msg.CreatedAt, msg.DMID,
		); err != nil {
			return mapSQLiteErr(err)
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO dm_messages (
				dm_id, seq, id, sender_id, client_msg_id, kind, body_json,
				created_at, edited_at, recalled_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			msg.DMID, nextSeq, msg.ID, msg.SenderID, msg.ClientMsgID,
			string(msg.Kind), bodyStr, msg.CreatedAt, msg.EditedAt, msg.RecalledAt,
		); err != nil {
			return mapSQLiteErr(err)
		}

		// Sending only reads our own message if there was no unread gap.
		if _, err := tx.ExecContext(ctx, `
			UPDATE dm_members SET read_seq = ?
			WHERE dm_id = ? AND user_id = ? AND read_seq = ?`,
			nextSeq, msg.DMID, msg.SenderID, nextSeq-1,
		); err != nil {
			return mapSQLiteErr(err)
		}

		out = protocol.DmMessageDto{
			ID:          msg.ID,
			DMID:        msg.DMID,
			Seq:         nextSeq,
			SenderID:    msg.SenderID,
			ClientMsgID: msg.ClientMsgID,
			Kind:        msg.Kind,
			BodyJSON:    msg.BodyJSON,
			CreatedAt:   msg.CreatedAt,
			EditedAt:    msg.EditedAt,
			RecalledAt:  msg.RecalledAt,
		}
		return nil
	})
	return out, dedup, err
}

func (s *SQLiteStore) ListDmMessages(ctx context.Context, dmID string, afterSeq, beforeSeq *int64, limit int) (protocol.DmMessagesPageResponse, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}

	var query string
	var args []any
	desc := false
	if afterSeq != nil {
		query = `
			SELECT id, dm_id, seq, sender_id, client_msg_id, kind, body_json,
			       created_at, edited_at, recalled_at
			FROM dm_messages WHERE dm_id = ? AND seq > ?
			ORDER BY seq ASC LIMIT ?`
		args = []any{dmID, *afterSeq, limit + 1}
	} else if beforeSeq != nil {
		query = `
			SELECT id, dm_id, seq, sender_id, client_msg_id, kind, body_json,
			       created_at, edited_at, recalled_at
			FROM dm_messages WHERE dm_id = ? AND seq < ?
			ORDER BY seq DESC LIMIT ?`
		args = []any{dmID, *beforeSeq, limit + 1}
		desc = true
	} else {
		query = `
			SELECT id, dm_id, seq, sender_id, client_msg_id, kind, body_json,
			       created_at, edited_at, recalled_at
			FROM dm_messages WHERE dm_id = ?
			ORDER BY seq DESC LIMIT ?`
		args = []any{dmID, limit + 1}
		desc = true
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return protocol.DmMessagesPageResponse{}, mapSQLiteErr(err)
	}
	defer rows.Close()

	items := []protocol.DmMessageDto{}
	for rows.Next() {
		m, err := scanSQLiteDmMessage(rows)
		if err != nil {
			return protocol.DmMessagesPageResponse{}, err
		}
		items = append(items, m)
	}
	if err := rows.Err(); err != nil {
		return protocol.DmMessagesPageResponse{}, err
	}

	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	if desc {
		for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
			items[i], items[j] = items[j], items[i]
		}
	}

	resp := protocol.DmMessagesPageResponse{
		Items:   items,
		HasMore: hasMore,
	}
	if len(items) > 0 {
		last := items[len(items)-1].Seq
		first := items[0].Seq
		resp.NextAfterSeq = &last
		resp.NextBeforeSeq = &first
	}
	return resp, nil
}

func (s *SQLiteStore) UpdateDmReadAck(ctx context.Context, dmID, userID string, readSeq int64) (int64, error) {
	var saved int64
	err := s.db.QueryRowContext(ctx, `
		UPDATE dm_members SET read_seq = MAX(read_seq, MIN(?, (SELECT last_seq FROM dm_conversations WHERE id = ?)))
		WHERE dm_id = ? AND user_id = ? RETURNING read_seq`,
		readSeq, dmID, dmID, userID,
	).Scan(&saved)
	return saved, mapSQLiteErr(err)
}
