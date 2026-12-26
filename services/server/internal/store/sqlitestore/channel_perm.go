package sqlitestore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// --- ChannelStore ---

func scanChannel(row interface{ Scan(...any) error }) (store.ChannelRecord, error) {
	var c store.ChannelRecord
	var style string
	err := row.Scan(
		&c.ID, &c.SingletonLock, &c.Name, &c.Description, &c.AvatarURL, &style,
		&c.OwnerUserID, &c.QuotaTokenJWT, &c.OfflineLicenseBlob,
		&c.LastOfficialSyncAt, &c.CreatedAt, &c.UpdatedAt,
	)
	if err != nil {
		return store.ChannelRecord{}, mapSQLiteErr(err)
	}
	c.DefaultChatStyle = protocol.ChatStyle(style)
	return c, nil
}

func (s *SQLiteStore) GetChannel(ctx context.Context, channelID string) (store.ChannelRecord, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, singleton_lock, name, description, COALESCE(avatar_url, ''), default_chat_style,
		       owner_user_id, quota_token_jwt, offline_license_blob,
		       last_official_sync_at, created_at, updated_at
		FROM channels WHERE id = ?`, channelID)
	return scanChannel(row)
}

func (s *SQLiteStore) GetSingletonChannel(ctx context.Context) (store.ChannelRecord, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, singleton_lock, name, description, COALESCE(avatar_url, ''), default_chat_style,
		       owner_user_id, quota_token_jwt, offline_license_blob,
		       last_official_sync_at, created_at, updated_at
		FROM channels LIMIT 1`)
	return scanChannel(row)
}

func (s *SQLiteStore) CreateChannelSingleton(ctx context.Context, params store.CreateSingletonChannelParams) (store.ChannelRecord, error) {
	ch := params.Channel
	ch.SingletonLock = 1
	if ch.DefaultChatStyle == "" {
		ch.DefaultChatStyle = protocol.ChatStyleBubble
	}
	convID := params.DefaultConversationID
	if convID == "" {
		convID = "cnv_general"
	}
	convTitle := params.DefaultConversation
	if convTitle == "" {
		convTitle = "General"
	}

	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		var existingCount int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM channels`).Scan(&existingCount); err != nil {
			return mapSQLiteErr(err)
		}
		if existingCount > 0 {
			return store.ErrSingletonLocked
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO channels (
				id, singleton_lock, name, description, avatar_url, default_chat_style,
				owner_user_id, quota_token_jwt, offline_license_blob,
				last_official_sync_at, created_at, updated_at
			) VALUES (?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			ch.ID, ch.Name, ch.Description, ch.AvatarURL, string(ch.DefaultChatStyle),
			ch.OwnerUserID, ch.QuotaTokenJWT, ch.OfflineLicenseBlob,
			ch.LastOfficialSyncAt, ch.CreatedAt, ch.UpdatedAt,
		); err != nil {
			mapped := mapSQLiteErr(err)
			if errors.Is(mapped, store.ErrDuplicate) || errors.Is(mapped, store.ErrConflict) {
				return store.ErrSingletonLocked
			}
			return mapped
		}

		owner := params.OwnerMember
		if owner.ChannelID == "" {
			owner.ChannelID = ch.ID
		}
		if owner.UserID == "" {
			owner.UserID = ch.OwnerUserID
		}
		convCreatedBy := owner.UserID
		if convCreatedBy == "" {
			convCreatedBy = "system"
		}
		if owner.UserID != "" {
			if owner.BaseRole == "" {
				owner.BaseRole = protocol.BaseRoleOwner
			}
			if owner.JoinedAt == 0 {
				owner.JoinedAt = ch.CreatedAt
			}
			if owner.UpdatedAt == 0 {
				owner.UpdatedAt = ch.UpdatedAt
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO channel_members (
					channel_id, user_id, handle, display_name, avatar_url,
					base_role, joined_at, updated_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
				owner.ChannelID, owner.UserID, owner.Handle, owner.DisplayName,
				owner.AvatarURL, string(owner.BaseRole), owner.JoinedAt, owner.UpdatedAt,
			); err != nil {
				return mapSQLiteErr(err)
			}
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO conversations (
				id, channel_id, kind, title, avatar_url, visibility,
				autonomous_agent_ids_json, last_seq, last_message_at,
				last_preview_text, created_by, created_at, updated_at
			) VALUES (?, ?, ?, ?, '', ?, '[]', 0, 0, '', ?, ?, ?)`,
			convID, ch.ID, string(protocol.ConversationKindGroup), convTitle,
			string(protocol.ConversationVisibilityMembers), convCreatedBy, ch.CreatedAt, ch.UpdatedAt,
		); err != nil {
			return mapSQLiteErr(err)
		}

		if owner.UserID != "" {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO conversation_members (
					conversation_id, member_kind, member_id, role,
					read_seq, mention_unread, pinned, muted, joined_at
				) VALUES (?, 'user', ?, 'owner', 0, 0, 0, 0, ?)`,
				convID, owner.UserID, owner.JoinedAt,
			); err != nil {
				return mapSQLiteErr(err)
			}
		}

		return nil
	})
	if err != nil {
		return store.ChannelRecord{}, err
	}
	return ch, nil
}

func (s *SQLiteStore) UpdateChannel(ctx context.Context, channelID string, patch store.ChannelPatch, now int64) (store.ChannelRecord, error) {
	var updated store.ChannelRecord
	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		row := tx.QueryRowContext(ctx, `
			SELECT id, singleton_lock, name, description, COALESCE(avatar_url, ''), default_chat_style,
			       owner_user_id, quota_token_jwt, offline_license_blob,
			       last_official_sync_at, created_at, updated_at
			FROM channels WHERE id = ?`, channelID)
		cur, err := scanChannel(row)
		if err != nil {
			return err
		}
		if patch.Name != nil {
			cur.Name = *patch.Name
		}
		if patch.Description != nil {
			cur.Description = *patch.Description
		}
		if patch.AvatarURL != nil {
			cur.AvatarURL = *patch.AvatarURL
		}
		if patch.DefaultChatStyle != nil {
			cur.DefaultChatStyle = *patch.DefaultChatStyle
		}
		cur.UpdatedAt = now
		if _, err := tx.ExecContext(ctx, `
			UPDATE channels SET name = ?, description = ?, avatar_url = ?, default_chat_style = ?, updated_at = ?
			WHERE id = ?`,
			cur.Name, cur.Description, cur.AvatarURL, string(cur.DefaultChatStyle), cur.UpdatedAt, channelID,
		); err != nil {
			return mapSQLiteErr(err)
		}
		updated = cur
		return nil
	})
	return updated, err
}

func (s *SQLiteStore) UpdateChannelLicenseState(ctx context.Context, channelID, quotaJWT, offlineLicenseBlob string, lastSyncAt, now int64) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE channels
		SET quota_token_jwt = ?, offline_license_blob = ?, last_official_sync_at = ?, updated_at = ?
		WHERE id = ?`,
		quotaJWT, offlineLicenseBlob, lastSyncAt, now, channelID,
	)
	if err != nil {
		return mapSQLiteErr(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *SQLiteStore) CreateInvite(ctx context.Context, inv store.ChannelInviteRecord) (store.ChannelInviteRecord, error) {
	inv.VisibleConversationIDs = store.NormalizeStringsSet(inv.VisibleConversationIDs)
	for _, cid := range inv.VisibleConversationIDs {
		if err := store.CheckConversationTarget(s.db.QueryRowContext(ctx, store.ActiveGroupLookup, inv.ChannelID, cid)); err != nil {
			return store.ChannelInviteRecord{}, err
		}
	}
	visConvJSON, err := store.MarshalJSONString(inv.VisibleConversationIDs, "[]")
	if err != nil {
		return store.ChannelInviteRecord{}, err
	}
	visWorkJSON, err := store.MarshalJSONString(store.NormalizeStringsSet(inv.VisibleWorkItemIDs), "[]")
	if err != nil {
		return store.ChannelInviteRecord{}, err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO channel_invites (
			id, channel_id, code, base_role, max_uses, uses_count, expires_at,
			visible_conversation_ids_json, visible_work_item_ids_json, created_by, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		inv.ID, inv.ChannelID, inv.Code, string(inv.BaseRole), inv.MaxUses, inv.UsesCount, inv.ExpiresAt,
		visConvJSON, visWorkJSON, inv.CreatedBy, inv.CreatedAt,
	)
	if err != nil {
		return store.ChannelInviteRecord{}, mapSQLiteErr(err)
	}
	return inv, nil
}

func scanInvite(row interface{ Scan(...any) error }) (store.ChannelInviteRecord, error) {
	var inv store.ChannelInviteRecord
	var role string
	var maxUses, expires sql.NullInt64
	var visConv, visWork string
	err := row.Scan(
		&inv.ID, &inv.ChannelID, &inv.Code, &role, &maxUses, &inv.UsesCount,
		&expires, &visConv, &visWork, &inv.CreatedBy, &inv.CreatedAt,
	)
	if err != nil {
		return store.ChannelInviteRecord{}, mapSQLiteErr(err)
	}
	inv.BaseRole = protocol.InviteRole(role)
	if maxUses.Valid {
		v := int32(maxUses.Int64)
		inv.MaxUses = &v
	}
	if expires.Valid {
		v := expires.Int64
		inv.ExpiresAt = &v
	}
	if err := store.UnmarshalJSONString(visConv, &inv.VisibleConversationIDs); err != nil {
		return store.ChannelInviteRecord{}, err
	}
	if err := store.UnmarshalJSONString(visWork, &inv.VisibleWorkItemIDs); err != nil {
		return store.ChannelInviteRecord{}, err
	}
	return inv, nil
}

func (s *SQLiteStore) GetInviteByCode(ctx context.Context, code string) (store.ChannelInviteRecord, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, channel_id, code, base_role, max_uses, uses_count, expires_at,
		       visible_conversation_ids_json, visible_work_item_ids_json, created_by, created_at
		FROM channel_invites WHERE code = ?`, code)
	return scanInvite(row)
}

func (s *SQLiteStore) JoinChannelWithQuotaCheck(ctx context.Context, channelID, inviteCode string, member store.ChannelMemberRecord, maxMembers int32, now int64) (store.ChannelMemberRecord, store.ChannelRecord, error) {
	var outMember store.ChannelMemberRecord
	var outChannel store.ChannelRecord

	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		chRow := tx.QueryRowContext(ctx, `
			SELECT id, singleton_lock, name, description, avatar_url, default_chat_style,
			       owner_user_id, quota_token_jwt, offline_license_blob,
			       last_official_sync_at, created_at, updated_at
			FROM channels WHERE id = ?`, channelID)
		ch, err := scanChannel(chRow)
		if err != nil {
			return err
		}
		outChannel = ch

		var inv store.ChannelInviteRecord
		hasInvite := inviteCode != ""
		if hasInvite {
			invRow := tx.QueryRowContext(ctx, `
				SELECT id, channel_id, code, base_role, max_uses, uses_count, expires_at,
				       visible_conversation_ids_json, visible_work_item_ids_json, created_by, created_at
				FROM channel_invites WHERE code = ? AND channel_id = ?`, inviteCode, channelID)
			inv, err = scanInvite(invRow)
			if err != nil {
				return err
			}
			if inv.ExpiresAt != nil && *inv.ExpiresAt < now {
				return store.ErrInviteExpired
			}
			if inv.MaxUses != nil && inv.UsesCount >= *inv.MaxUses {
				return store.ErrInviteExpired
			}
			if member.BaseRole == "" {
				member.BaseRole = protocol.BaseRole(inv.BaseRole)
			}
		}
		if member.BaseRole == "" {
			member.BaseRole = protocol.BaseRoleMember
		}

		// Idempotent if user is already a channel member
		existing, getErr := s.getChannelMemberQ(ctx, tx, channelID, member.UserID)
		if getErr == nil {
			outMember = existing
			return nil
		}
		if !errors.Is(getErr, store.ErrNotFound) {
			return getErr
		}

		var currentCount int32
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM channel_members WHERE channel_id = ?`, channelID).Scan(&currentCount); err != nil {
			return mapSQLiteErr(err)
		}
		if maxMembers > 0 && currentCount >= maxMembers {
			return store.ErrMemberQuotaExceeded
		}

		claimOwner := !hasInvite && ch.OwnerUserID == "" && currentCount == 0 && member.BaseRole != protocol.BaseRoleGuest
		if claimOwner {
			member.BaseRole = protocol.BaseRoleOwner
		}

		if member.JoinedAt == 0 {
			member.JoinedAt = now
		}
		if member.UpdatedAt == 0 {
			member.UpdatedAt = now
		}
		member.ChannelID = channelID
		if member.RoleTagIDs == nil {
			member.RoleTagIDs = []string{}
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO channel_members (
				channel_id, user_id, handle, display_name, avatar_url,
				base_role, joined_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			member.ChannelID, member.UserID, member.Handle, member.DisplayName,
			member.AvatarURL, string(member.BaseRole), member.JoinedAt, member.UpdatedAt,
		); err != nil {
			return mapSQLiteErr(err)
		}

		if claimOwner {
			if _, err := tx.ExecContext(ctx, `UPDATE channels SET owner_user_id = ?, updated_at = ? WHERE id = ?`, member.UserID, now, channelID); err != nil {
				return mapSQLiteErr(err)
			}
			outChannel.OwnerUserID = member.UserID
			outChannel.UpdatedAt = now
		}

		if hasInvite {
			if _, err := tx.ExecContext(ctx, `UPDATE channel_invites SET uses_count = uses_count + 1 WHERE id = ?`, inv.ID); err != nil {
				return mapSQLiteErr(err)
			}
		}

		if member.BaseRole == protocol.BaseRoleGuest {
			if hasInvite {
				for _, cid := range inv.VisibleConversationIDs {
					if err := store.CheckConversationTarget(tx.QueryRowContext(ctx, store.ActiveGroupLookup, channelID, cid)); err != nil {
						return err
					}
					if err := insertWhitelistGrantSQLite(ctx, tx, channelID, member.UserID, protocol.PermissionResourceKindConversation, cid, inv.CreatedBy, now); err != nil {
						return err
					}
				}
				for _, wid := range inv.VisibleWorkItemIDs {
					if err := insertWhitelistGrantSQLite(ctx, tx, channelID, member.UserID, protocol.PermissionResourceKindWorkItem, wid, inv.CreatedBy, now); err != nil {
						return err
					}
				}
			}
		} else {
			convRole := "member"
			if member.BaseRole == protocol.BaseRoleOwner {
				convRole = "owner"
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT OR IGNORE INTO conversation_members (
					conversation_id, member_kind, member_id, role,
					read_seq, mention_unread, pinned, muted, joined_at
				)
				SELECT id, 'user', ?, ?, 0, 0, 0, 0, ?
				FROM conversations c WHERE channel_id = ? AND visibility = 'members' AND `+store.ActiveGroupTarget,
				member.UserID, convRole, now, channelID,
			); err != nil {
				return mapSQLiteErr(err)
			}
		}

		outMember = member
		return nil
	})
	return outMember, outChannel, err
}

func insertWhitelistGrantSQLite(ctx context.Context, q querier, channelID, userID string, resKind protocol.PermissionResourceKind, resID, createdBy string, now int64) error {
	_, err := q.ExecContext(ctx, `
		INSERT INTO permission_grants (
			id, channel_id, subject_kind, subject_id, resource_kind,
			resource_id, actions_json, constraints_json, source_prompt,
			created_by, created_at
		) VALUES (?, ?, 'user', ?, ?, ?, '["view","chat"]', '{}', NULL, ?, ?)`,
		protocol.NewID(protocol.IdPrefixPermissionGrant), channelID, userID, string(resKind), resID, createdBy, now,
	)
	if err == nil && resKind == protocol.PermissionResourceKindConversation {
		_, err = q.ExecContext(ctx, store.InsertGuestMember, resID, userID, now)
	}
	return mapSQLiteErr(err)
}

func (s *SQLiteStore) getChannelMemberQ(ctx context.Context, q querier, channelID, userID string) (store.ChannelMemberRecord, error) {
	var m store.ChannelMemberRecord
	var role string
	err := q.QueryRowContext(ctx, `
		SELECT channel_id, user_id, handle, display_name, avatar_url,
		       base_role, joined_at, updated_at
		FROM channel_members WHERE channel_id = ? AND user_id = ?`,
		channelID, userID,
	).Scan(&m.ChannelID, &m.UserID, &m.Handle, &m.DisplayName, &m.AvatarURL, &role, &m.JoinedAt, &m.UpdatedAt)
	if err != nil {
		return store.ChannelMemberRecord{}, mapSQLiteErr(err)
	}
	m.BaseRole = protocol.BaseRole(role)
	m.RoleTagIDs = []string{}

	rows, err := q.QueryContext(ctx, `SELECT role_id FROM member_role_tags WHERE channel_id = ? AND user_id = ?`, channelID, userID)
	if err != nil {
		return store.ChannelMemberRecord{}, mapSQLiteErr(err)
	}
	defer rows.Close()
	for rows.Next() {
		var rid string
		if err := rows.Scan(&rid); err != nil {
			return store.ChannelMemberRecord{}, err
		}
		m.RoleTagIDs = append(m.RoleTagIDs, rid)
	}
	return m, rows.Err()
}

func (s *SQLiteStore) GetChannelMember(ctx context.Context, channelID, userID string) (store.ChannelMemberRecord, error) {
	return s.getChannelMemberQ(ctx, s.db, channelID, userID)
}

func (s *SQLiteStore) ListChannelMembers(ctx context.Context, channelID string) ([]store.ChannelMemberRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT channel_id, user_id, handle, display_name, avatar_url,
		       base_role, joined_at, updated_at
		FROM channel_members WHERE channel_id = ? ORDER BY joined_at ASC`, channelID)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	defer rows.Close()

	var members []store.ChannelMemberRecord
	idxByUser := make(map[string]int)
	for rows.Next() {
		var m store.ChannelMemberRecord
		var role string
		if err := rows.Scan(&m.ChannelID, &m.UserID, &m.Handle, &m.DisplayName, &m.AvatarURL, &role, &m.JoinedAt, &m.UpdatedAt); err != nil {
			return nil, err
		}
		m.BaseRole = protocol.BaseRole(role)
		m.RoleTagIDs = []string{}
		idxByUser[m.UserID] = len(members)
		members = append(members, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	tagRows, err := s.db.QueryContext(ctx, `SELECT user_id, role_id FROM member_role_tags WHERE channel_id = ?`, channelID)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	defer tagRows.Close()
	for tagRows.Next() {
		var uid, rid string
		if err := tagRows.Scan(&uid, &rid); err != nil {
			return nil, err
		}
		if idx, ok := idxByUser[uid]; ok {
			members[idx].RoleTagIDs = append(members[idx].RoleTagIDs, rid)
		}
	}
	return members, tagRows.Err()
}

func (s *SQLiteStore) CountChannelMembers(ctx context.Context, channelID string) (int32, error) {
	var count int32
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM channel_members WHERE channel_id = ?`, channelID).Scan(&count)
	return count, mapSQLiteErr(err)
}

// --- PermStore ---

func (s *SQLiteStore) ListRoleTags(ctx context.Context, channelID string) ([]protocol.RoleTagDto, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, channel_id, name, color_hex, permissions_json, sort_order, created_at
		FROM role_tags WHERE channel_id = ? ORDER BY sort_order ASC, created_at ASC`, channelID)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	defer rows.Close()

	out := []protocol.RoleTagDto{}
	for rows.Next() {
		var rec store.RoleTagRecord
		var permsJSON string
		if err := rows.Scan(&rec.ID, &rec.ChannelID, &rec.Name, &rec.ColorHex, &permsJSON, &rec.SortOrder, &rec.CreatedAt); err != nil {
			return nil, err
		}
		if err := store.UnmarshalJSONString(permsJSON, &rec.Permissions); err != nil {
			return nil, err
		}
		out = append(out, rec.ToDto())
	}
	return out, rows.Err()
}

func (s *SQLiteStore) CreateRoleTag(ctx context.Context, rec store.RoleTagRecord) (protocol.RoleTagDto, error) {
	rec.Permissions = store.NormalizeRolePerms(rec.Permissions)
	permsJSON, err := store.MarshalJSONString(rec.Permissions, "{}")
	if err != nil {
		return protocol.RoleTagDto{}, err
	}
	if rec.ColorHex == "" {
		rec.ColorHex = "#6366f1"
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO role_tags (id, channel_id, name, color_hex, permissions_json, sort_order, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		rec.ID, rec.ChannelID, rec.Name, rec.ColorHex, permsJSON, rec.SortOrder, rec.CreatedAt,
	)
	if err != nil {
		return protocol.RoleTagDto{}, mapSQLiteErr(err)
	}
	return rec.ToDto(), nil
}

func (s *SQLiteStore) PatchRoleTag(ctx context.Context, channelID, roleID string, patch store.RoleTagPatch) (protocol.RoleTagDto, error) {
	var out protocol.RoleTagDto
	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		var rec store.RoleTagRecord
		var permsJSON string
		err := tx.QueryRowContext(ctx, `
			SELECT id, channel_id, name, color_hex, permissions_json, sort_order, created_at
			FROM role_tags WHERE channel_id = ? AND id = ?`, channelID, roleID,
		).Scan(&rec.ID, &rec.ChannelID, &rec.Name, &rec.ColorHex, &permsJSON, &rec.SortOrder, &rec.CreatedAt)
		if err != nil {
			return mapSQLiteErr(err)
		}
		if err := store.UnmarshalJSONString(permsJSON, &rec.Permissions); err != nil {
			return err
		}
		if patch.Name != nil {
			rec.Name = *patch.Name
		}
		if patch.ColorHex != nil {
			rec.ColorHex = *patch.ColorHex
		}
		if patch.Permissions != nil {
			rec.Permissions = *patch.Permissions
		}
		if patch.SortOrder != nil {
			rec.SortOrder = *patch.SortOrder
		}
		rec.Permissions = store.NormalizeRolePerms(rec.Permissions)
		newPermsJSON, err := store.MarshalJSONString(rec.Permissions, "{}")
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE role_tags SET name = ?, color_hex = ?, permissions_json = ?, sort_order = ?
			WHERE channel_id = ? AND id = ?`,
			rec.Name, rec.ColorHex, newPermsJSON, rec.SortOrder, channelID, roleID,
		); err != nil {
			return mapSQLiteErr(err)
		}
		out = rec.ToDto()
		return nil
	})
	return out, err
}

func (s *SQLiteStore) AssignMemberRoleTags(ctx context.Context, channelID, userID string, roleIDs []string) error {
	clean := store.NormalizeStringsSet(roleIDs)
	return s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM member_role_tags WHERE channel_id = ? AND user_id = ?`, channelID, userID); err != nil {
			return mapSQLiteErr(err)
		}
		for _, rid := range clean {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO member_role_tags (channel_id, user_id, role_id) VALUES (?, ?, ?)`,
				channelID, userID, rid,
			); err != nil {
				return mapSQLiteErr(err)
			}
		}
		return nil
	})
}

func (s *SQLiteStore) ReplaceGuestVisibility(ctx context.Context, channelID, userID string, convIDs, workItemIDs, milestoneIDs []string, createdBy string, now int64) error {
	convs := store.NormalizeStringsSet(convIDs)
	works := store.NormalizeStringsSet(workItemIDs)
	miles := store.NormalizeStringsSet(milestoneIDs)

	return s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		if err := store.CheckConversationTarget(tx.QueryRowContext(ctx,
			`SELECT 1 FROM channel_members WHERE channel_id = $1 AND user_id = $2 AND base_role = 'guest'`, channelID, userID)); err != nil {
			return err
		}
		for _, cid := range convs {
			if err := store.CheckConversationTarget(tx.QueryRowContext(ctx, store.GuestGroupLookup, channelID, cid, userID)); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM permission_grants
			WHERE channel_id = ? AND subject_kind = 'user' AND subject_id = ?
			  AND resource_kind IN ('conversation', 'work_item', 'milestone')`,
			channelID, userID,
		); err != nil {
			return mapSQLiteErr(err)
		}

		for _, cid := range convs {
			if err := insertWhitelistGrantSQLite(ctx, tx, channelID, userID, protocol.PermissionResourceKindConversation, cid, createdBy, now); err != nil {
				return err
			}

		}
		for _, wid := range works {
			if err := insertWhitelistGrantSQLite(ctx, tx, channelID, userID, protocol.PermissionResourceKindWorkItem, wid, createdBy, now); err != nil {
				return err
			}
		}
		for _, mid := range miles {
			if err := insertWhitelistGrantSQLite(ctx, tx, channelID, userID, protocol.PermissionResourceKindMilestone, mid, createdBy, now); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *SQLiteStore) GetGuestVisibility(ctx context.Context, channelID, userID string) (store.GuestVisibilityRecord, error) {
	rows, err := s.db.QueryContext(ctx, store.GuestVisibilityQuery, channelID, userID)
	if err != nil {
		return store.GuestVisibilityRecord{}, mapSQLiteErr(err)
	}
	defer rows.Close()

	rec := store.GuestVisibilityRecord{
		UserID:          userID,
		ConversationIDs: []string{},
		WorkItemIDs:     []string{},
		MilestoneIDs:    []string{},
	}
	for rows.Next() {
		var kind, id string
		var available bool
		if err := rows.Scan(&kind, &id, &available); err != nil {
			return store.GuestVisibilityRecord{}, err
		}
		if !available {
			rec.UnavailableConversationIDs = append(rec.UnavailableConversationIDs, id)
			continue
		}
		switch protocol.PermissionResourceKind(kind) {
		case protocol.PermissionResourceKindConversation:
			rec.ConversationIDs = append(rec.ConversationIDs, id)
		case protocol.PermissionResourceKindWorkItem:
			rec.WorkItemIDs = append(rec.WorkItemIDs, id)
		case protocol.PermissionResourceKindMilestone:
			rec.MilestoneIDs = append(rec.MilestoneIDs, id)
		}
	}
	return rec, rows.Err()
}

func scanWorkerDevice(row interface{ Scan(...any) error }) (store.WorkerDeviceRecord, error) {
	var d store.WorkerDeviceRecord
	var roleLabelsJSON, capsJSON string
	var buddy sql.NullString
	var lastSeen sql.NullInt64
	var isOnline int
	err := row.Scan(
		&d.ID, &d.ChannelID, &d.OwnerUserID, &d.DisplayName, &d.OSPlatform,
		&roleLabelsJSON, &capsJSON, &buddy, &lastSeen, &isOnline, &d.CreatedAt,
	)
	if err != nil {
		return store.WorkerDeviceRecord{}, mapSQLiteErr(err)
	}
	if err := store.UnmarshalJSONString(roleLabelsJSON, &d.RoleLabels); err != nil {
		return store.WorkerDeviceRecord{}, err
	}
	if err := store.UnmarshalJSONString(capsJSON, &d.Capabilities); err != nil {
		return store.WorkerDeviceRecord{}, err
	}
	if buddy.Valid {
		v := buddy.String
		d.BuddyAgentID = &v
	}
	if lastSeen.Valid {
		v := lastSeen.Int64
		d.LastSeenAt = &v
	}
	d.IsOnline = isOnline != 0
	return d, nil
}

func (s *SQLiteStore) ListWorkerDevices(ctx context.Context, channelID string) ([]protocol.WorkerDeviceDto, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, channel_id, owner_user_id, display_name, os_platform,
		       role_labels_json, capabilities_json, buddy_agent_id,
		       last_seen_at, is_online, created_at
		FROM worker_devices WHERE channel_id = ? ORDER BY created_at ASC`, channelID)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	defer rows.Close()

	out := []protocol.WorkerDeviceDto{}
	for rows.Next() {
		d, err := scanWorkerDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d.ToDto())
	}
	return out, rows.Err()
}

func (s *SQLiteStore) CountWorkerDevices(ctx context.Context, channelID string) (int32, error) {
	var count int32
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM worker_devices WHERE channel_id = ?`, channelID).Scan(&count)
	return count, mapSQLiteErr(err)
}

func (s *SQLiteStore) RegisterWorkerDeviceWithQuotaCheck(ctx context.Context, dev store.WorkerDeviceRecord, maxWorkers int32) (protocol.WorkerDeviceDto, error) {
	roleLabelsJSON, err := store.MarshalJSONString(dev.RoleLabels, "[]")
	if err != nil {
		return protocol.WorkerDeviceDto{}, err
	}
	capsJSON, err := store.MarshalJSONString(dev.Capabilities, "{}")
	if err != nil {
		return protocol.WorkerDeviceDto{}, err
	}
	var isOnline int
	if dev.IsOnline {
		isOnline = 1
	}

	err = s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM worker_devices WHERE channel_id = ? AND id = ?`, dev.ChannelID, dev.ID).Scan(&exists); err != nil {
			return mapSQLiteErr(err)
		}
		if exists > 0 {
			if _, err := tx.ExecContext(ctx, `
				UPDATE worker_devices
				SET display_name = ?, os_platform = ?, role_labels_json = ?,
				    capabilities_json = ?, buddy_agent_id = ?, last_seen_at = ?, is_online = ?
				WHERE channel_id = ? AND id = ?`,
				dev.DisplayName, dev.OSPlatform, roleLabelsJSON, capsJSON,
				dev.BuddyAgentID, dev.LastSeenAt, isOnline, dev.ChannelID, dev.ID,
			); err != nil {
				return mapSQLiteErr(err)
			}
			return nil
		}

		var count int32
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM worker_devices WHERE channel_id = ?`, dev.ChannelID).Scan(&count); err != nil {
			return mapSQLiteErr(err)
		}
		if maxWorkers > 0 && count >= maxWorkers {
			return store.ErrWorkerQuotaExceeded
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO worker_devices (
				id, channel_id, owner_user_id, display_name, os_platform,
				role_labels_json, capabilities_json, buddy_agent_id,
				last_seen_at, is_online, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			dev.ID, dev.ChannelID, dev.OwnerUserID, dev.DisplayName, dev.OSPlatform,
			roleLabelsJSON, capsJSON, dev.BuddyAgentID, dev.LastSeenAt, isOnline, dev.CreatedAt,
		); err != nil {
			return mapSQLiteErr(err)
		}
		return nil
	})
	if err != nil {
		return protocol.WorkerDeviceDto{}, err
	}
	return dev.ToDto(), nil
}

func (s *SQLiteStore) DeleteWorkerDevice(ctx context.Context, channelID, deviceID string) error {
	return s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM worker_devices WHERE channel_id = ? AND id = ?`, channelID, deviceID)
		if err != nil {
			return mapSQLiteErr(err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrNotFound
		}
		nowMs := time.Now().UnixMilli()
		if _, err := tx.ExecContext(ctx, `
			UPDATE task_executions
			SET status = 'cancelled',
				error_code = 'device_deleted',
				error_message = 'worker device deleted',
				updated_at = ?
			WHERE channel_id = ? AND worker_device_id = ?
			  AND status IN ('queued', 'running', 'awaiting_approval')`,
			nowMs, channelID, deviceID,
		); err != nil {
			return mapSQLiteErr(err)
		}
		return nil
	})
}

func (s *SQLiteStore) UpdateWorkerDevicePresence(ctx context.Context, channelID, deviceID string, online bool, seenAt int64) error {
	var isOnline int
	if online {
		isOnline = 1
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE worker_devices SET is_online = ?, last_seen_at = ?
		WHERE channel_id = ? AND id = ?`, isOnline, seenAt, channelID, deviceID)
	if err != nil {
		return mapSQLiteErr(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func scanAgentProfile(row interface{ Scan(...any) error }) (store.AgentProfileRecord, error) {
	var a store.AgentProfileRecord
	var bioJSON, peersJSON, replyMode, approvalTarget, state string
	err := row.Scan(
		&a.ID, &a.ChannelID, &a.OwnerUserID, &a.WorkerDeviceID, &a.CoreAgentSlug,
		&a.Handle, &a.DisplayName, &a.AvatarPetKey, &bioJSON, &replyMode,
		&approvalTarget, &state, &peersJSON, &a.CreatedAt, &a.UpdatedAt,
	)
	if err != nil {
		return store.AgentProfileRecord{}, mapSQLiteErr(err)
	}
	if err := store.UnmarshalJSONString(bioJSON, &a.BioCard); err != nil {
		return store.AgentProfileRecord{}, err
	}
	if err := store.UnmarshalJSONString(peersJSON, &a.TrustedPeerIDs); err != nil {
		return store.AgentProfileRecord{}, err
	}
	a.DefaultReplyMode = protocol.AgentReplyMode(replyMode)
	a.ApprovalTarget = protocol.ApprovalTarget(approvalTarget)
	a.State = protocol.AgentState(state)
	return a, nil
}

func (s *SQLiteStore) ListAgentProfiles(ctx context.Context, channelID string) ([]protocol.AgentProfileDto, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, channel_id, owner_user_id, worker_device_id, core_agent_slug,
		       handle, display_name, avatar_pet_key, bio_card_json, default_reply_mode,
		       approval_target, state, trusted_peer_ids_json, created_at, updated_at
		FROM agent_profiles WHERE channel_id = ? ORDER BY created_at ASC`, channelID)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	defer rows.Close()

	out := []protocol.AgentProfileDto{}
	for rows.Next() {
		a, err := scanAgentProfile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a.ToDto())
	}
	return out, rows.Err()
}

func (s *SQLiteStore) GetAgentProfile(ctx context.Context, channelID, agentID string) (protocol.AgentProfileDto, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, channel_id, owner_user_id, worker_device_id, core_agent_slug,
		       handle, display_name, avatar_pet_key, bio_card_json, default_reply_mode,
		       approval_target, state, trusted_peer_ids_json, created_at, updated_at
		FROM agent_profiles WHERE channel_id = ? AND id = ?`, channelID, agentID)
	a, err := scanAgentProfile(row)
	if err != nil {
		return protocol.AgentProfileDto{}, err
	}
	return a.ToDto(), nil
}

func (s *SQLiteStore) GetAgentProfileByHandle(ctx context.Context, channelID, handle string) (protocol.AgentProfileDto, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, channel_id, owner_user_id, worker_device_id, core_agent_slug,
		       handle, display_name, avatar_pet_key, bio_card_json, default_reply_mode,
		       approval_target, state, trusted_peer_ids_json, created_at, updated_at
		FROM agent_profiles WHERE channel_id = ? AND LOWER(handle) = LOWER(?)`, channelID, handle)
	a, err := scanAgentProfile(row)
	if err != nil {
		return protocol.AgentProfileDto{}, err
	}
	return a.ToDto(), nil
}

func (s *SQLiteStore) CreateAgentProfile(ctx context.Context, rec store.AgentProfileRecord) (protocol.AgentProfileDto, error) {
	if rec.AvatarPetKey == "" {
		rec.AvatarPetKey = "default"
	}
	if rec.DefaultReplyMode == "" {
		rec.DefaultReplyMode = protocol.AgentReplyModeMentionOnly
	}
	if rec.ApprovalTarget == "" {
		rec.ApprovalTarget = protocol.ApprovalTargetOwner
	}
	if rec.State == "" {
		rec.State = protocol.AgentStateActive
	}
	bioJSON, err := store.MarshalJSONString(rec.BioCard, "{}")
	if err != nil {
		return protocol.AgentProfileDto{}, err
	}
	peersJSON, err := store.MarshalJSONString(rec.TrustedPeerIDs, "[]")
	if err != nil {
		return protocol.AgentProfileDto{}, err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO agent_profiles (
			id, channel_id, owner_user_id, worker_device_id, core_agent_slug,
			handle, display_name, avatar_pet_key, bio_card_json, default_reply_mode,
			approval_target, state, trusted_peer_ids_json, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.ID, rec.ChannelID, rec.OwnerUserID, rec.WorkerDeviceID, rec.CoreAgentSlug,
		rec.Handle, rec.DisplayName, rec.AvatarPetKey, bioJSON, string(rec.DefaultReplyMode),
		string(rec.ApprovalTarget), string(rec.State), peersJSON, rec.CreatedAt, rec.UpdatedAt,
	)
	if err != nil {
		return protocol.AgentProfileDto{}, mapSQLiteErr(err)
	}
	return rec.ToDto(), nil
}

func (s *SQLiteStore) PatchAgentProfile(ctx context.Context, channelID, agentID string, patch store.AgentProfilePatch, now int64) (protocol.AgentProfileDto, error) {
	var out protocol.AgentProfileDto
	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		row := tx.QueryRowContext(ctx, `
			SELECT id, channel_id, owner_user_id, worker_device_id, core_agent_slug,
			       handle, display_name, avatar_pet_key, bio_card_json, default_reply_mode,
			       approval_target, state, trusted_peer_ids_json, created_at, updated_at
			FROM agent_profiles WHERE channel_id = ? AND id = ?`, channelID, agentID)
		cur, err := scanAgentProfile(row)
		if err != nil {
			return err
		}
		if patch.DisplayName != nil {
			cur.DisplayName = *patch.DisplayName
		}
		if patch.AvatarPetKey != nil {
			cur.AvatarPetKey = *patch.AvatarPetKey
		}
		if patch.BioCard != nil {
			cur.BioCard = patch.BioCard
		}
		if patch.DefaultReplyMode != nil {
			cur.DefaultReplyMode = *patch.DefaultReplyMode
		}
		if patch.ApprovalTarget != nil {
			cur.ApprovalTarget = *patch.ApprovalTarget
		}
		if patch.TrustedPeerIDs != nil {
			cur.TrustedPeerIDs = *patch.TrustedPeerIDs
		}
		if patch.State != nil {
			cur.State = *patch.State
		}
		cur.UpdatedAt = now
		bioJSON, err := store.MarshalJSONString(cur.BioCard, "{}")
		if err != nil {
			return err
		}
		peersJSON, err := store.MarshalJSONString(cur.TrustedPeerIDs, "[]")
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE agent_profiles
			SET display_name = ?, avatar_pet_key = ?, bio_card_json = ?,
			    default_reply_mode = ?, approval_target = ?, state = ?,
			    trusted_peer_ids_json = ?, updated_at = ?
			WHERE channel_id = ? AND id = ?`,
			cur.DisplayName, cur.AvatarPetKey, bioJSON,
			string(cur.DefaultReplyMode), string(cur.ApprovalTarget), string(cur.State),
			peersJSON, cur.UpdatedAt, channelID, agentID,
		); err != nil {
			return mapSQLiteErr(err)
		}
		out = cur.ToDto()
		return nil
	})
	return out, err
}

func (s *SQLiteStore) ListPermissionGrants(ctx context.Context, channelID string, subjectKind *protocol.PermissionSubjectKind, subjectID *string) ([]protocol.PermissionGrantDto, error) {
	query := `
		SELECT id, channel_id, subject_kind, subject_id, resource_kind,
		       resource_id, actions_json, constraints_json, source_prompt,
		       created_by, created_at
		FROM permission_grants WHERE channel_id = ?`
	args := []any{channelID}
	if subjectKind != nil {
		query += ` AND subject_kind = ?`
		args = append(args, string(*subjectKind))
	}
	if subjectID != nil {
		query += ` AND subject_id = ?`
		args = append(args, *subjectID)
	}
	query += ` ORDER BY created_at ASC`

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, mapSQLiteErr(err)
	}
	defer rows.Close()

	out := []protocol.PermissionGrantDto{}
	for rows.Next() {
		var rec store.PermissionGrantRecord
		var sk, rk, actionsJSON, constraintsJSON string
		var srcPrompt sql.NullString
		if err := rows.Scan(
			&rec.ID, &rec.ChannelID, &sk, &rec.SubjectID, &rk, &rec.ResourceID,
			&actionsJSON, &constraintsJSON, &srcPrompt, &rec.CreatedBy, &rec.CreatedAt,
		); err != nil {
			return nil, err
		}
		rec.SubjectKind = protocol.PermissionSubjectKind(sk)
		rec.ResourceKind = protocol.PermissionResourceKind(rk)
		if err := store.UnmarshalJSONString(actionsJSON, &rec.Actions); err != nil {
			return nil, err
		}
		if err := store.UnmarshalJSONString(constraintsJSON, &rec.Constraints); err != nil {
			return nil, err
		}
		if srcPrompt.Valid {
			v := srcPrompt.String
			rec.SourcePrompt = &v
		}
		out = append(out, rec.ToDto())
	}
	return out, rows.Err()
}

func (s *SQLiteStore) ReplacePermissionGrants(ctx context.Context, channelID string, targetType protocol.PermissionTargetType, targetID string, sourcePrompt *string, grants []store.PermissionGrantRecord, createdBy string, now int64) ([]protocol.PermissionGrantDto, error) {
	out := make([]protocol.PermissionGrantDto, 0, len(grants))
	err := s.withImmediateTx(ctx, func(tx *sql.Conn) error {
		switch targetType {
		case protocol.PermissionTargetTypeRoleTag:
			if _, err := tx.ExecContext(ctx, `
				DELETE FROM permission_grants
				WHERE channel_id = ? AND subject_kind = 'role_tag' AND subject_id = ?`,
				channelID, targetID,
			); err != nil {
				return mapSQLiteErr(err)
			}
		case protocol.PermissionTargetTypeAgent:
			if _, err := tx.ExecContext(ctx, `
				DELETE FROM permission_grants
				WHERE channel_id = ? AND ((resource_kind = 'agent' AND resource_id = ?) OR (subject_kind = 'agent' AND subject_id = ?))`,
				channelID, targetID, targetID,
			); err != nil {
				return mapSQLiteErr(err)
			}
		default:
			return fmt.Errorf("%w: invalid target_type %s", store.ErrConflict, targetType)
		}

		for _, g := range grants {
			if g.ID == "" {
				g.ID = protocol.NewID(protocol.IdPrefixPermissionGrant)
			}
			g.ChannelID = channelID
			if g.SourcePrompt == nil {
				g.SourcePrompt = sourcePrompt
			}
			if g.CreatedBy == "" {
				g.CreatedBy = createdBy
			}
			if g.CreatedAt == 0 {
				g.CreatedAt = now
			}
			actionsJSON, err := store.MarshalJSONString(g.Actions, "[]")
			if err != nil {
				return err
			}
			constraintsJSON, err := store.MarshalJSONString(json.RawMessage(nil), "{}")
			if err == nil && g.Constraints != nil {
				constraintsJSON, err = store.MarshalJSONString(g.Constraints, "{}")
			}
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO permission_grants (
					id, channel_id, subject_kind, subject_id, resource_kind,
					resource_id, actions_json, constraints_json, source_prompt,
					created_by, created_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				g.ID, g.ChannelID, string(g.SubjectKind), g.SubjectID, string(g.ResourceKind),
				g.ResourceID, actionsJSON, constraintsJSON, g.SourcePrompt, g.CreatedBy, g.CreatedAt,
			); err != nil {
				return mapSQLiteErr(err)
			}
			out = append(out, g.ToDto())
		}
		return nil
	})
	return out, err
}
