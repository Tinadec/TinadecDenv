package shared

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"

	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

var (
	p1SchemaOnce sync.Map // map[*sql.DB]*sync.Once
)

var p1MgmtDDL = []string{
	`CREATE TABLE IF NOT EXISTS conversation_join_requests (
		id TEXT PRIMARY KEY,
		channel_id TEXT NOT NULL,
		conversation_id TEXT NOT NULL,
		user_id TEXT NOT NULL,
		invite_id TEXT NOT NULL DEFAULT '',
		note TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'pending',
		decided_by TEXT NOT NULL DEFAULT '',
		reason TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL,
		decided_at BIGINT NOT NULL DEFAULT 0
	);`,
	`CREATE INDEX IF NOT EXISTS idx_conv_join_req_conv ON conversation_join_requests(channel_id, conversation_id, status);`,

	`CREATE TABLE IF NOT EXISTS user_hidden_conversations (
		channel_id TEXT NOT NULL,
		user_id TEXT NOT NULL,
		conversation_id TEXT NOT NULL,
		hidden_at BIGINT NOT NULL,
		PRIMARY KEY (channel_id, user_id, conversation_id)
	);`,

	`CREATE TABLE IF NOT EXISTS channel_member_nicknames (
		channel_id TEXT NOT NULL,
		user_id TEXT NOT NULL,
		nickname TEXT NOT NULL DEFAULT '',
		updated_at BIGINT NOT NULL,
		PRIMARY KEY (channel_id, user_id)
	);`,

	`CREATE TABLE IF NOT EXISTS conversation_invite_scopes (
		invite_id TEXT PRIMARY KEY,
		conversation_id TEXT NOT NULL
	);`,

	`CREATE TABLE IF NOT EXISTS user_preferences (
		user_id TEXT PRIMARY KEY,
		prefs_json TEXT NOT NULL DEFAULT '{}',
		updated_at BIGINT NOT NULL
	);`,

	`CREATE TABLE IF NOT EXISTS user_blocks (
		blocker_user_id TEXT NOT NULL,
		blocked_user_id TEXT NOT NULL,
		reason TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL,
		PRIMARY KEY (blocker_user_id, blocked_user_id)
	);`,

	`CREATE TABLE IF NOT EXISTS user_presence (
		user_id TEXT PRIMARY KEY,
		status TEXT NOT NULL DEFAULT 'online',
		status_text TEXT NOT NULL DEFAULT '',
		updated_at BIGINT NOT NULL
	);`,
}

func (s *Server) ensureP1MgmtSchema(ctx context.Context) error {
	db := s.socialDB()
	if db == nil {
		return nil
	}
	var err error
	onceAny, _ := p1SchemaOnce.LoadOrStore(db.db, &sync.Once{})
	onceAny.(*sync.Once).Do(func() {
		for _, stmt := range p1MgmtDDL {
			if _, e := db.ExecContext(ctx, stmt); e != nil {
				err = e
				return
			}
		}
	})
	return err
}

func (s *Server) isUserBannedFromChannel(ctx context.Context, channelID, userID string) (bool, string) {
	if s.permSvc == nil {
		return false, ""
	}
	items, err := s.permSvc.ListSanctions(ctx, channelID, userID, userID, false)
	if err != nil {
		// ListSanctions may require admin; check DB directly for self-redeem guard.
		db := s.socialDB()
		if db == nil {
			return false, ""
		}
		var reason string
		qErr := db.QueryRowContext(ctx, `
			SELECT reason FROM perm_member_sanctions
			WHERE channel_id = ? AND user_id = ? AND kind = 'ban'
			  AND (scope_kind = 'space' OR scope_id = '' OR scope_id = ?)
			  AND revoked_at = 0 AND (expires_at = 0 OR expires_at > ?)
			ORDER BY created_at DESC LIMIT 1`,
			channelID, userID, channelID, s.clock(),
		).Scan(&reason)
		if qErr == nil {
			return true, reason
		}
		return false, ""
	}
	nowMs := s.clock()
	for _, sn := range items {
		if sn.Kind == "ban" && sn.RevokedAt == 0 && (sn.ExpiresAt == 0 || sn.ExpiresAt > nowMs) &&
			(sn.ScopeKind == "space" || sn.ScopeID == "" || sn.ScopeID == channelID) {
			return true, sn.Reason
		}
	}
	return false, ""
}

func (s *Server) hiddenConversationSet(ctx context.Context, channelID, userID string) map[string]bool {
	out := map[string]bool{}
	if err := s.ensureP1MgmtSchema(ctx); err != nil {
		return out
	}
	db := s.socialDB()
	if db == nil {
		return out
	}
	rows, err := db.QueryContext(ctx, `SELECT conversation_id FROM user_hidden_conversations WHERE channel_id = ? AND user_id = ?`, channelID, userID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var cid string
		if rows.Scan(&cid) == nil {
			out[cid] = true
		}
	}
	return out
}

func (s *Server) handleConversationInviteScopeOnRedeem(ctx context.Context, channelID, inviteID, userID, note string, requireApproval bool) (string, bool) {
	if err := s.ensureP1MgmtSchema(ctx); err != nil {
		return "", false
	}
	db := s.socialDB()
	if db == nil {
		return "", false
	}
	var convID string
	if err := db.QueryRowContext(ctx, `SELECT conversation_id FROM conversation_invite_scopes WHERE invite_id = ?`, inviteID).Scan(&convID); err != nil || convID == "" {
		return "", false
	}
	nowMs := s.clock()
	if requireApproval {
		_, _ = db.ExecContext(ctx, `
			INSERT INTO conversation_join_requests (id, channel_id, conversation_id, user_id, invite_id, note, status, created_at)
			VALUES (?, ?, ?, ?, ?, ?, 'pending', ?)`,
			protocol.NewID("cjr_"), channelID, convID, userID, inviteID, note, nowMs,
		)
		return convID, true
	}
	_ = s.withSocialTx(ctx, func(tx socialQuerier) error {
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM conversation_members WHERE conversation_id = ? AND member_kind = 'user' AND member_id = ?`, convID, userID).Scan(&exists); err == nil && exists == 0 {
			_, err = tx.ExecContext(ctx, `
				INSERT INTO conversation_members (conversation_id, member_kind, member_id, role, joined_at)
				VALUES (?, 'user', ?, 'member', ?)`, convID, userID, nowMs)
			return err
		}
		return nil
	})
	_, _ = db.ExecContext(ctx, `DELETE FROM user_hidden_conversations WHERE channel_id = ? AND user_id = ? AND conversation_id = ?`, channelID, userID, convID)
	s.notifyConversationMembers(channelID, convID, "")
	return convID, false
}

func (s *Server) adminHasCapOrUnrestricted(ctx context.Context, cctx ChannelContext, capKey string) bool {
	if cctx.Member.BaseRole == protocol.BaseRoleOwner {
		return true
	}
	dto, err := s.permSvc.GetAdminCapabilities(ctx, cctx.ChannelID, cctx.Principal.UserID)
	if err != nil {
		return true
	}
	// Legacy unrestricted admin: no explicit granular capability profile configured yet.
	if dto.UpdatedAt == 0 && len(dto.Capabilities) == 0 {
		return true
	}
	for _, c := range dto.Capabilities {
		if c == "*" || c == capKey {
			return true
		}
	}
	return false
}

func (s *Server) lookupConversationRole(ctx context.Context, convID, userID string) string {
	db := s.socialDB()
	if db == nil {
		return ""
	}
	var role string
	if err := db.QueryRowContext(ctx, `SELECT role FROM conversation_members WHERE conversation_id = ? AND member_kind = 'user' AND member_id = ?`, convID, userID).Scan(&role); err == nil {
		return strings.ToLower(strings.TrimSpace(role))
	}
	return ""
}

func registerP1SocialRoutes(mux *http.ServeMux, s *Server) {
	// ============================================================
	// GROUP MANAGEMENT P1
	// ============================================================

	// Promote / demote group admin <-> member
	mux.HandleFunc("PATCH /api/v1/conversations/{id}/members/{memberId}", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		convID := strings.TrimSpace(r.PathValue("id"))
		targetID := strings.TrimSpace(r.PathValue("memberId"))
		if !s.canManageConversation(ctx, cctx, convID) {
			WriteProblem(w, http.StatusForbidden, "forbidden", "group owner, group admin, or channel admin required", GetRequestID(ctx), nil)
			return
		}
		var req struct {
			Role string `json:"role"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		nextRole := strings.ToLower(strings.TrimSpace(req.Role))
		if nextRole != "admin" && nextRole != "member" {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "role must be admin or member (use transfer-ownership for owner)", GetRequestID(ctx), nil)
			return
		}
		db := s.socialDB()
		if db == nil {
			WriteProblem(w, http.StatusNotImplemented, "not_implemented", "SQL store required", GetRequestID(ctx), nil)
			return
		}
		var curRole string
		if err := db.QueryRowContext(ctx, `SELECT role FROM conversation_members WHERE conversation_id = ? AND member_kind = 'user' AND member_id = ?`, convID, targetID).Scan(&curRole); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				WriteProblem(w, http.StatusNotFound, "not_found", "group member not found", GetRequestID(ctx), nil)
				return
			}
			WriteProblemDetails(w, r, err)
			return
		}
		if strings.EqualFold(curRole, "owner") {
			WriteProblem(w, http.StatusForbidden, "cannot_change_owner_role", "use transfer-ownership to change the group owner", GetRequestID(ctx), nil)
			return
		}
		if _, err := db.ExecContext(ctx, `UPDATE conversation_members SET role = ? WHERE conversation_id = ? AND member_kind = 'user' AND member_id = ?`, nextRole, convID, targetID); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.notifyConversationMembers(cctx.ChannelID, convID, "")
		s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
			ChannelID: cctx.ChannelID, ActorUserID: cctx.Principal.UserID, ActorHandle: cctx.Principal.Handle, ActorIP: s.ClientIPString(r),
			Action: "conversation.member_role_updated", ResourceType: "conversation", ResourceID: convID, Status: "ok", RequestID: GetRequestID(ctx),
			Metadata: map[string]any{"conversation_id": convID, "target_user_id": targetID, "old_role": curRole, "new_role": nextRole},
		})
		WriteJSON(w, http.StatusOK, map[string]any{"conversation_id": convID, "member_id": targetID, "role": nextRole})
	}))

	// Transfer group ownership (solves group owner trapped-in-group deadlock)
	mux.HandleFunc("POST /api/v1/conversations/{id}/transfer-ownership", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		convID := strings.TrimSpace(r.PathValue("id"))
		var req struct {
			NewOwnerUserID string `json:"new_owner_user_id"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		newOwner := strings.TrimSpace(req.NewOwnerUserID)
		if newOwner == "" || newOwner == cctx.Principal.UserID {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "a different target group member is required", GetRequestID(ctx), nil)
			return
		}
		callerRole := s.lookupConversationRole(ctx, convID, cctx.Principal.UserID)
		isChanAdmin := cctx.Member != nil && (cctx.Member.BaseRole == protocol.BaseRoleOwner || cctx.Member.BaseRole == protocol.BaseRoleAdmin)
		if callerRole != "owner" && !isChanAdmin {
			WriteProblem(w, http.StatusForbidden, "forbidden", "only the group owner or channel admin can transfer group ownership", GetRequestID(ctx), nil)
			return
		}
		targetChanMem, err := s.store.GetChannelMember(ctx, cctx.ChannelID, newOwner)
		if err != nil || targetChanMem.BaseRole == protocol.BaseRoleGuest {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "target must be a non-guest channel member", GetRequestID(ctx), nil)
			return
		}
		db := s.socialDB()
		if db == nil {
			WriteProblem(w, http.StatusNotImplemented, "not_implemented", "SQL store required", GetRequestID(ctx), nil)
			return
		}
		err = s.withSocialTx(ctx, func(tx socialQuerier) error {
			var kind string
			if e := tx.QueryRowContext(ctx, `SELECT kind FROM conversations WHERE id = ? AND channel_id = ?`, convID, cctx.ChannelID).Scan(&kind); e != nil {
				return NewHTTPError(http.StatusNotFound, "not_found", "conversation not found", nil, e)
			}
			if kind != string(protocol.ConversationKindGroup) && kind != string(protocol.ConversationKindAnnouncement) {
				return NewHTTPError(http.StatusBadRequest, "validation_error", "only group or announcement conversations support ownership transfer", nil, nil)
			}
			var targetConvRole string
			if e := tx.QueryRowContext(ctx, `SELECT role FROM conversation_members WHERE conversation_id = ? AND member_kind = 'user' AND member_id = ?`, convID, newOwner).Scan(&targetConvRole); e != nil {
				return NewHTTPError(http.StatusNotFound, "not_found", "target user is not a member of this group", nil, e)
			}
			if _, e := tx.ExecContext(ctx, `UPDATE conversation_members SET role = 'admin' WHERE conversation_id = ? AND member_kind = 'user' AND role = 'owner'`, convID); e != nil {
				return e
			}
			if _, e := tx.ExecContext(ctx, `UPDATE conversation_members SET role = 'owner' WHERE conversation_id = ? AND member_kind = 'user' AND member_id = ?`, convID, newOwner); e != nil {
				return e
			}
			return nil
		})
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.notifyConversationMembers(cctx.ChannelID, convID, "")
		s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
			ChannelID: cctx.ChannelID, ActorUserID: cctx.Principal.UserID, ActorHandle: cctx.Principal.Handle, ActorIP: s.ClientIPString(r),
			Action: "conversation.ownership_transferred", ResourceType: "conversation", ResourceID: convID, Status: "ok", RequestID: GetRequestID(ctx),
			Metadata: map[string]any{"conversation_id": convID, "previous_owner_id": cctx.Principal.UserID, "new_owner_id": newOwner},
		})
		WriteJSON(w, http.StatusOK, map[string]any{"transferred": true, "conversation_id": convID, "new_owner_user_id": newOwner})
	}))

	// Full pinned messages list (fixes 50-message pagination blind spot)
	mux.HandleFunc("GET /api/v1/conversations/{id}/pinned", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		convID := strings.TrimSpace(r.PathValue("id"))
		conv, err := s.store.GetConversation(ctx, cctx.ChannelID, convID, cctx.Principal.UserID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		canRead, err := s.permSvc.Evaluator().CanReadConversation(ctx, cctx.ChannelID, cctx.Principal.UserID, conv)
		if err != nil || !canRead {
			WriteProblem(w, http.StatusForbidden, "forbidden", "cannot read conversation", GetRequestID(ctx), nil)
			return
		}
		db := s.socialDB()
		if db == nil {
			WriteJSON(w, http.StatusOK, map[string]any{"items": []protocol.MessageDto{}})
			return
		}
		rows, err := db.QueryContext(ctx, `
			SELECT id FROM messages
			WHERE channel_id = ? AND conversation_id = ? AND recalled_at IS NULL AND payload_json LIKE '%"pinned":true%'
			ORDER BY seq DESC LIMIT 200`, cctx.ChannelID, convID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		var ids []string
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil {
				ids = append(ids, id)
			}
		}
		rows.Close()
		items := make([]protocol.MessageDto, 0, len(ids))
		type pinnedEntry struct {
			msg      protocol.MessageDto
			pinnedAt int64
		}
		entries := make([]pinnedEntry, 0, len(ids))
		for _, id := range ids {
			m, mErr := s.store.GetMessageByID(ctx, cctx.ChannelID, id)
			if mErr != nil || m.RecalledAt != nil {
				continue
			}
			var pinned bool
			var pinnedAt int64
			if raw, ok := m.PayloadJSON["pinned"]; ok {
				_ = json.Unmarshal(raw, &pinned)
			}
			if !pinned {
				continue
			}
			if raw, ok := m.PayloadJSON["pinned_at"]; ok {
				_ = json.Unmarshal(raw, &pinnedAt)
			}
			entries = append(entries, pinnedEntry{msg: m, pinnedAt: pinnedAt})
		}
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].pinnedAt != entries[j].pinnedAt {
				return entries[i].pinnedAt > entries[j].pinnedAt
			}
			return entries[i].msg.Seq > entries[j].msg.Seq
		})
		for _, e := range entries {
			items = append(items, e.msg)
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	// Group archived listing accessible to group owners & channel admins
	mux.HandleFunc("GET /api/v1/conversations/archived", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		items, err := s.listAdminConversations(ctx, cctx.ChannelID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		isChanAdmin := cctx.Member != nil && (cctx.Member.BaseRole == protocol.BaseRoleOwner || cctx.Member.BaseRole == protocol.BaseRoleAdmin)
		out := make([]AdminConversationDTO, 0)
		for _, it := range items {
			if !it.Archived {
				continue
			}
			if isChanAdmin || s.canManageConversation(ctx, cctx, it.ID) {
				out = append(out, it)
			}
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	}))

	// Hide / unhide left public group so it does not resurrect on refresh
	mux.HandleFunc("POST /api/v1/conversations/{id}/hide", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		if err := s.ensureP1MgmtSchema(ctx); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		convID := strings.TrimSpace(r.PathValue("id"))
		db := s.socialDB()
		if db == nil {
			WriteJSON(w, http.StatusOK, map[string]any{"hidden": true})
			return
		}
		if _, err := db.ExecContext(ctx, `
			INSERT INTO user_hidden_conversations (channel_id, user_id, conversation_id, hidden_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT (channel_id, user_id, conversation_id) DO UPDATE SET hidden_at = EXCLUDED.hidden_at`,
			cctx.ChannelID, cctx.Principal.UserID, convID, s.clock(),
		); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"hidden": true, "conversation_id": convID})
	}))

	mux.HandleFunc("DELETE /api/v1/conversations/{id}/hide", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		if err := s.ensureP1MgmtSchema(ctx); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		convID := strings.TrimSpace(r.PathValue("id"))
		if db := s.socialDB(); db != nil {
			_, _ = db.ExecContext(ctx, `DELETE FROM user_hidden_conversations WHERE channel_id = ? AND user_id = ? AND conversation_id = ?`, cctx.ChannelID, cctx.Principal.UserID, convID)
		}
		WriteJSON(w, http.StatusOK, map[string]any{"hidden": false, "conversation_id": convID})
	}))

	// Group-scoped invite creation
	mux.HandleFunc("POST /api/v1/conversations/{id}/invites", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		convID := strings.TrimSpace(r.PathValue("id"))
		if !s.canManageConversation(ctx, cctx, convID) {
			WriteProblem(w, http.StatusForbidden, "forbidden", "group manager required to create group invite links", GetRequestID(ctx), nil)
			return
		}
		if err := s.ensureP1MgmtSchema(ctx); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		var req struct {
			ExpiresInHours  *int64 `json:"expires_in_hours"`
			MaxUses         *int32 `json:"max_uses"`
			RequireApproval bool   `json:"require_approval"`
			Label           string `json:"label"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		db := s.socialDB()
		if db == nil {
			WriteProblem(w, http.StatusNotImplemented, "not_implemented", "SQL store required", GetRequestID(ctx), nil)
			return
		}
		var spaceID string
		if err := db.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(space_id,''), channel_id) FROM conversations WHERE id = ? AND channel_id = ?`, convID, cctx.ChannelID).Scan(&spaceID); err != nil {
			WriteProblem(w, http.StatusNotFound, "not_found", "conversation not found", GetRequestID(ctx), nil)
			return
		}
		token, err := randomHexToken(16)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		code, err := randomSixDigitCode()
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		invID := protocol.NewID("inv_")
		nowMs := s.clock()
		var expiresAt sql.NullInt64
		if req.ExpiresInHours != nil && *req.ExpiresInHours > 0 {
			expiresAt = sql.NullInt64{Int64: nowMs + *req.ExpiresInHours*3600*1000, Valid: true}
		}
		var maxUses sql.NullInt64
		if req.MaxUses != nil && *req.MaxUses > 0 {
			maxUses = sql.NullInt64{Int64: int64(*req.MaxUses), Valid: true}
		}
		reqAppr := 0
		if req.RequireApproval {
			reqAppr = 1
		}
		if err := s.withSocialTx(ctx, func(tx socialQuerier) error {
			if _, e := tx.ExecContext(ctx, `
				INSERT INTO invites (id, channel_id, space_id, token, code, default_role, max_uses, uses_count, expires_at, require_approval, label, created_by, created_at)
				VALUES (?, ?, ?, ?, ?, 'member', ?, 0, ?, ?, ?, ?, ?)`,
				invID, cctx.ChannelID, spaceID, token, code, maxUses, expiresAt, reqAppr, strings.TrimSpace(req.Label), cctx.Principal.UserID, nowMs,
			); e != nil {
				return e
			}
			_, e := tx.ExecContext(ctx, `INSERT INTO conversation_invite_scopes (invite_id, conversation_id) VALUES (?, ?)`, invID, convID)
			return e
		}); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		dto, err := s.getSocialInviteDTO(ctx, invID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
			ChannelID: cctx.ChannelID, ActorUserID: cctx.Principal.UserID, ActorHandle: cctx.Principal.Handle, ActorIP: s.ClientIPString(r),
			Action: "conversation.invite_created", ResourceType: "invite", ResourceID: invID, Status: "ok", RequestID: GetRequestID(ctx),
			Metadata: map[string]any{"conversation_id": convID, "invite_id": invID},
		})
		WriteJSON(w, http.StatusCreated, map[string]any{"invite": dto, "conversation_id": convID})
	}))

	// Group join requests queue
	mux.HandleFunc("GET /api/v1/conversations/{id}/join-requests", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		convID := strings.TrimSpace(r.PathValue("id"))
		if !s.canManageConversation(ctx, cctx, convID) {
			WriteProblem(w, http.StatusForbidden, "forbidden", "group manager required", GetRequestID(ctx), nil)
			return
		}
		if err := s.ensureP1MgmtSchema(ctx); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		db := s.socialDB()
		rows, err := db.QueryContext(ctx, `
			SELECT id, user_id, invite_id, note, status, decided_by, reason, created_at, decided_at
			FROM conversation_join_requests
			WHERE channel_id = ? AND conversation_id = ?
			ORDER BY created_at DESC LIMIT 200`, cctx.ChannelID, convID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		defer rows.Close()
		items := make([]map[string]any, 0)
		for rows.Next() {
			var id, uid, invID, note, status, decBy, reason string
			var cat, dat int64
			if rows.Scan(&id, &uid, &invID, &note, &status, &decBy, &reason, &cat, &dat) == nil {
				displayName := uid
				if m, mErr := s.store.GetChannelMember(ctx, cctx.ChannelID, uid); mErr == nil {
					displayName = firstNonEmpty(m.DisplayName, m.Handle, uid)
				}
				items = append(items, map[string]any{
					"id": id, "user_id": uid, "display_name": displayName, "invite_id": invID,
					"note": note, "status": status, "decided_by": decBy, "reason": reason,
					"created_at": cat, "decided_at": dat,
				})
			}
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	}))

	mux.HandleFunc("POST /api/v1/conversations/{id}/join-requests", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		convID := strings.TrimSpace(r.PathValue("id"))
		if err := s.ensureP1MgmtSchema(ctx); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		var req struct {
			Note string `json:"note"`
		}
		_ = decodeJSONBody(r, &req, 64<<10)
		id := protocol.NewID("cjr_")
		nowMs := s.clock()
		db := s.socialDB()
		if _, err := db.ExecContext(ctx, `
			INSERT INTO conversation_join_requests (id, channel_id, conversation_id, user_id, note, status, created_at)
			VALUES (?, ?, ?, ?, ?, 'pending', ?)`, id, cctx.ChannelID, convID, cctx.Principal.UserID, strings.TrimSpace(req.Note), nowMs); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, map[string]any{"id": id, "status": "pending", "conversation_id": convID})
	}))

	decideJoinReq := func(approve bool) http.HandlerFunc {
		return s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
			ctx := r.Context()
			convID := strings.TrimSpace(r.PathValue("id"))
			reqID := strings.TrimSpace(r.PathValue("reqId"))
			if !s.canManageConversation(ctx, cctx, convID) {
				WriteProblem(w, http.StatusForbidden, "forbidden", "group manager required", GetRequestID(ctx), nil)
				return
			}
			var body struct {
				Reason string `json:"reason"`
			}
			if raw, _ := readRawBody(r, 64<<10); len(strings.TrimSpace(string(raw))) > 0 {
				_ = decodeRawJSON(raw, &body)
			}
			db := s.socialDB()
			var uid, curStatus string
			if err := db.QueryRowContext(ctx, `SELECT user_id, status FROM conversation_join_requests WHERE id = ? AND channel_id = ? AND conversation_id = ?`, reqID, cctx.ChannelID, convID).Scan(&uid, &curStatus); err != nil {
				WriteProblem(w, http.StatusNotFound, "not_found", "join request not found", GetRequestID(ctx), nil)
				return
			}
			if curStatus != "pending" {
				WriteProblem(w, http.StatusConflict, "already_decided", "join request already "+curStatus, GetRequestID(ctx), nil)
				return
			}
			nextStatus := "rejected"
			if approve {
				nextStatus = "approved"
			}
			nowMs := s.clock()
			if err := s.withSocialTx(ctx, func(tx socialQuerier) error {
				if _, e := tx.ExecContext(ctx, `UPDATE conversation_join_requests SET status = ?, decided_by = ?, reason = ?, decided_at = ? WHERE id = ?`, nextStatus, cctx.Principal.UserID, strings.TrimSpace(body.Reason), nowMs, reqID); e != nil {
					return e
				}
				if approve {
					var exists int
					if e := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM conversation_members WHERE conversation_id = ? AND member_kind = 'user' AND member_id = ?`, convID, uid).Scan(&exists); e == nil && exists == 0 {
						if _, e := tx.ExecContext(ctx, `INSERT INTO conversation_members (conversation_id, member_kind, member_id, role, joined_at) VALUES (?, 'user', ?, 'member', ?)`, convID, uid, nowMs); e != nil {
							return e
						}
					}
					_, _ = tx.ExecContext(ctx, `DELETE FROM user_hidden_conversations WHERE channel_id = ? AND user_id = ? AND conversation_id = ?`, cctx.ChannelID, uid, convID)
				}
				return nil
			}); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
			if approve {
				s.notifyConversationMembers(cctx.ChannelID, convID, "")
			}
			WriteJSON(w, http.StatusOK, map[string]any{"id": reqID, "status": nextStatus, "user_id": uid})
		})
	}
	mux.HandleFunc("POST /api/v1/conversations/{id}/join-requests/{reqId}/approve", decideJoinReq(true))
	mux.HandleFunc("POST /api/v1/conversations/{id}/join-requests/{reqId}/reject", decideJoinReq(false))

	// Unified AI governance policy per conversation (companion_policy + allowlist + autonomous_agent_ids)
	mux.HandleFunc("GET /api/v1/conversations/{id}/ai-policy", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		convID := strings.TrimSpace(r.PathValue("id"))
		db := s.socialDB()
		if db == nil {
			WriteJSON(w, http.StatusOK, map[string]any{"companion_policy": "all", "allowed_companion_ids": []string{}, "autonomous_agent_ids": []string{}})
			return
		}
		var pol, rawAllowed, rawAuto string
		if err := db.QueryRowContext(ctx, `
			SELECT COALESCE(NULLIF(companion_policy,''),'all'), COALESCE(allowed_companion_ids_json,'[]'), COALESCE(autonomous_agent_ids_json,'[]')
			FROM conversations WHERE id = ? AND channel_id = ?`, convID, cctx.ChannelID).Scan(&pol, &rawAllowed, &rawAuto); err != nil {
			WriteProblem(w, http.StatusNotFound, "not_found", "conversation not found", GetRequestID(ctx), nil)
			return
		}
		var allowed, auto []string
		_ = json.Unmarshal([]byte(rawAllowed), &allowed)
		_ = json.Unmarshal([]byte(rawAuto), &auto)
		if allowed == nil {
			allowed = []string{}
		}
		if auto == nil {
			auto = []string{}
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"conversation_id":       convID,
			"companion_policy":      pol,
			"allowed_companion_ids": allowed,
			"autonomous_agent_ids":  auto,
		})
	}))

	mux.HandleFunc("PUT /api/v1/conversations/{id}/ai-policy", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		convID := strings.TrimSpace(r.PathValue("id"))
		if !s.canManageConversation(ctx, cctx, convID) {
			WriteProblem(w, http.StatusForbidden, "forbidden", "group manager required", GetRequestID(ctx), nil)
			return
		}
		var req struct {
			CompanionPolicy     *string   `json:"companion_policy,omitempty"`
			AllowedCompanionIDs *[]string `json:"allowed_companion_ids,omitempty"`
			AutonomousAgentIDs  *[]string `json:"autonomous_agent_ids,omitempty"`
		}
		if err := decodeJSONBody(r, &req, 256<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		db := s.socialDB()
		if db == nil {
			WriteProblem(w, http.StatusNotImplemented, "not_implemented", "SQL store required", GetRequestID(ctx), nil)
			return
		}
		sets := make([]string, 0, 4)
		args := make([]any, 0, 6)
		if req.CompanionPolicy != nil {
			p := strings.TrimSpace(*req.CompanionPolicy)
			if p != "all" && p != "allowlist" && p != "none" {
				WriteProblem(w, http.StatusBadRequest, "validation_error", "companion_policy must be all, allowlist, or none", GetRequestID(ctx), nil)
				return
			}
			sets = append(sets, "companion_policy = ?")
			args = append(args, p)
		}
		if req.AllowedCompanionIDs != nil {
			raw, _ := store.MarshalJSONString(store.NormalizeStringsSet(*req.AllowedCompanionIDs), "[]")
			sets = append(sets, "allowed_companion_ids_json = ?")
			args = append(args, raw)
		}
		if req.AutonomousAgentIDs != nil {
			raw, _ := store.MarshalJSONString(store.NormalizeStringsSet(*req.AutonomousAgentIDs), "[]")
			sets = append(sets, "autonomous_agent_ids_json = ?")
			args = append(args, raw)
		}
		if len(sets) == 0 {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "no fields to update", GetRequestID(ctx), nil)
			return
		}
		sets = append(sets, "updated_at = ?")
		args = append(args, s.clock(), convID, cctx.ChannelID)
		if _, err := db.ExecContext(ctx, "UPDATE conversations SET "+strings.Join(sets, ", ")+" WHERE id = ? AND channel_id = ?", args...); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if updated, uErr := s.getConversationDetail(ctx, cctx.ChannelID, convID, cctx.Principal.UserID); uErr == nil && s.hub != nil {
			s.hub.BroadcastConversationSignal(cctx.ChannelID, convID, "conversation.updated", map[string]any{"conversation": updated.shared()})
		}
		s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
			ChannelID: cctx.ChannelID, ActorUserID: cctx.Principal.UserID, ActorHandle: cctx.Principal.Handle, ActorIP: s.ClientIPString(r),
			Action: "conversation.ai_policy_updated", ResourceType: "conversation", ResourceID: convID, Status: "ok", RequestID: GetRequestID(ctx),
			Metadata: map[string]any{"conversation_id": convID},
		})
		WriteJSON(w, http.StatusOK, map[string]any{"updated": true, "conversation_id": convID})
	}))

	// ============================================================
	// CHANNEL MANAGEMENT P1
	// ============================================================

	// Leave channel (blocks last owner)
	mux.HandleFunc("POST /api/v1/channel/leave", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		db := s.socialDB()
		if db == nil {
			WriteProblem(w, http.StatusNotImplemented, "not_implemented", "SQL store required", GetRequestID(ctx), nil)
			return
		}
		err := s.withSocialTx(ctx, func(tx socialQuerier) error {
			if cctx.Member != nil && cctx.Member.BaseRole == protocol.BaseRoleOwner {
				var otherOwners int
				if e := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM channel_members WHERE channel_id = ? AND base_role = 'owner' AND user_id != ?`, cctx.ChannelID, cctx.Principal.UserID).Scan(&otherOwners); e != nil {
					return e
				}
				if otherOwners == 0 {
					return NewHTTPError(http.StatusConflict, "last_owner_cannot_leave", "transfer channel ownership or dissolve the channel before leaving", nil, nil)
				}
			}
			_, _ = tx.ExecContext(ctx, `DELETE FROM conversation_members WHERE member_kind = 'user' AND member_id = ? AND conversation_id IN (SELECT id FROM conversations WHERE channel_id = ?)`, cctx.Principal.UserID, cctx.ChannelID)
			_, _ = tx.ExecContext(ctx, `DELETE FROM member_role_tags WHERE channel_id = ? AND user_id = ?`, cctx.ChannelID, cctx.Principal.UserID)
			if _, e := tx.ExecContext(ctx, `DELETE FROM channel_members WHERE channel_id = ? AND user_id = ?`, cctx.ChannelID, cctx.Principal.UserID); e != nil {
				return e
			}
			return nil
		})
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
			ChannelID: cctx.ChannelID, ActorUserID: cctx.Principal.UserID, ActorHandle: cctx.Principal.Handle, ActorIP: s.ClientIPString(r),
			Action: "channel.member_left", ResourceType: "channel", ResourceID: cctx.ChannelID, Status: "ok", RequestID: GetRequestID(ctx),
			Metadata: map[string]any{"target_user_id": cctx.Principal.UserID},
		})
		WriteJSON(w, http.StatusOK, map[string]any{"left": true, "channel_id": cctx.ChannelID})
	}))

	// Dissolve channel (owner only; blocked on selfhost singleton)
	mux.HandleFunc("DELETE /api/v1/channel", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		if s.mode == protocol.HostModeSelfhost {
			WriteProblem(w, http.StatusConflict, "selfhost_singleton_cannot_delete", "self-hosted singleton channels cannot be deleted via API", GetRequestID(ctx), nil)
			return
		}
		if cctx.Member == nil || cctx.Member.BaseRole != protocol.BaseRoleOwner {
			WriteProblem(w, http.StatusForbidden, "forbidden", "only the channel owner can dissolve this channel", GetRequestID(ctx), nil)
			return
		}
		var req struct {
			ConfirmName string `json:"confirm_name"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		ch, err := s.store.GetChannel(ctx, cctx.ChannelID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if strings.TrimSpace(req.ConfirmName) != strings.TrimSpace(ch.Name) {
			WriteProblem(w, http.StatusBadRequest, "confirm_name_mismatch", "confirm_name must exactly match the channel name", GetRequestID(ctx), nil)
			return
		}
		db := s.socialDB()
		if db == nil {
			WriteProblem(w, http.StatusNotImplemented, "not_implemented", "SQL store required", GetRequestID(ctx), nil)
			return
		}
		if err := s.withSocialTx(ctx, func(tx socialQuerier) error {
			for _, q := range []string{
				`DELETE FROM conversation_members WHERE conversation_id IN (SELECT id FROM conversations WHERE channel_id = ?)`,
				`DELETE FROM conversations WHERE channel_id = ?`,
				`DELETE FROM invites WHERE channel_id = ?`,
				`DELETE FROM member_role_tags WHERE channel_id = ?`,
				`DELETE FROM channel_members WHERE channel_id = ?`,
				`DELETE FROM spaces WHERE channel_id = ?`,
				`DELETE FROM channels WHERE id = ?`,
			} {
				if _, e := tx.ExecContext(ctx, q, cctx.ChannelID); e != nil {
					return e
				}
			}
			return nil
		}); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
			ChannelID: cctx.ChannelID, ActorUserID: cctx.Principal.UserID, ActorHandle: cctx.Principal.Handle, ActorIP: s.ClientIPString(r),
			Action: "channel.deleted", ResourceType: "channel", ResourceID: cctx.ChannelID, Status: "ok", RequestID: GetRequestID(ctx),
		})
		WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "channel_id": cctx.ChannelID})
	}))

	// Single-channel kick (preserves user's global account for multi-channel deployments)
	mux.HandleFunc("DELETE /api/v1/admin/members/{id}", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		if !s.adminHasCapOrUnrestricted(ctx, cctx, "manage_members") {
			WriteProblem(w, http.StatusForbidden, "admin_capability_required", "missing granular admin capability: manage_members", GetRequestID(ctx), nil)
			return
		}
		targetID := strings.TrimSpace(r.PathValue("id"))
		if targetID == "" || targetID == cctx.Principal.UserID {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "cannot kick yourself", GetRequestID(ctx), nil)
			return
		}
		targetMem, err := s.store.GetChannelMember(ctx, cctx.ChannelID, targetID)
		if err != nil {
			WriteProblem(w, http.StatusNotFound, "not_found", "member not found", GetRequestID(ctx), nil)
			return
		}
		if targetMem.BaseRole == protocol.BaseRoleOwner && cctx.Member.BaseRole != protocol.BaseRoleOwner {
			WriteProblem(w, http.StatusForbidden, "forbidden", "only an owner can remove an owner", GetRequestID(ctx), nil)
			return
		}
		db := s.socialDB()
		if db == nil {
			WriteProblem(w, http.StatusNotImplemented, "not_implemented", "SQL store required", GetRequestID(ctx), nil)
			return
		}
		if err := s.withSocialTx(ctx, func(tx socialQuerier) error {
			if targetMem.BaseRole == protocol.BaseRoleOwner {
				var otherOwners int
				if e := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM channel_members WHERE channel_id = ? AND base_role = 'owner' AND user_id != ?`, cctx.ChannelID, targetID).Scan(&otherOwners); e != nil {
					return e
				}
				if otherOwners == 0 {
					return NewHTTPError(http.StatusConflict, "last_owner_cannot_be_removed", "cannot remove the last owner", nil, nil)
				}
			}
			_, _ = tx.ExecContext(ctx, `DELETE FROM conversation_members WHERE member_kind = 'user' AND member_id = ? AND conversation_id IN (SELECT id FROM conversations WHERE channel_id = ?)`, targetID, cctx.ChannelID)
			_, _ = tx.ExecContext(ctx, `DELETE FROM member_role_tags WHERE channel_id = ? AND user_id = ?`, cctx.ChannelID, targetID)
			_, e := tx.ExecContext(ctx, `DELETE FROM channel_members WHERE channel_id = ? AND user_id = ?`, cctx.ChannelID, targetID)
			return e
		}); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
			ChannelID: cctx.ChannelID, ActorUserID: cctx.Principal.UserID, ActorHandle: cctx.Principal.Handle, ActorIP: s.ClientIPString(r),
			Action: "admin.member.kicked", ResourceType: "member", ResourceID: targetID, Status: "ok", RequestID: GetRequestID(ctx),
			Metadata: map[string]any{"target_user_id": targetID},
		})
		WriteJSON(w, http.StatusOK, map[string]any{"removed": true, "user_id": targetID, "channel_id": cctx.ChannelID})
	}))

	// Channel ban list (backed by perm_member_sanctions kind='ban' scope_kind='space')
	mux.HandleFunc("GET /api/v1/admin/bans", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		items, err := s.permSvc.ListSanctions(r.Context(), cctx.ChannelID, cctx.Principal.UserID, "", false)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		nowMs := s.clock()
		bans := make([]perm.MemberSanctionDto, 0)
		for _, sn := range items {
			if sn.Kind == "ban" && (sn.ScopeKind == "space" || sn.ScopeID == "" || sn.ScopeID == cctx.ChannelID) && (sn.ExpiresAt == 0 || sn.ExpiresAt > nowMs) {
				bans = append(bans, sn)
			}
		}
		WriteJSON(w, http.StatusOK, map[string]any{"items": bans})
	}))

	mux.HandleFunc("POST /api/v1/admin/bans", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		if !s.adminHasCapOrUnrestricted(r.Context(), cctx, "ban_users") {
			WriteProblem(w, http.StatusForbidden, "admin_capability_required", "missing granular admin capability: ban_users", GetRequestID(r.Context()), nil)
			return
		}
		var req struct {
			UserID    string `json:"user_id"`
			Reason    string `json:"reason"`
			ExpiresAt int64  `json:"expires_at"`
			Kick      bool   `json:"kick"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		uid := strings.TrimSpace(req.UserID)
		if uid == "" || uid == cctx.Principal.UserID {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "valid target user_id required", GetRequestID(r.Context()), nil)
			return
		}
		dto, err := s.permSvc.CreateSanction(r.Context(), cctx.ChannelID, cctx.Principal.UserID, perm.MemberSanctionDto{
			UserID:    uid,
			ScopeKind: "space",
			ScopeID:   cctx.ChannelID,
			Kind:      "ban",
			Reason:    strings.TrimSpace(req.Reason),
			ExpiresAt: req.ExpiresAt,
		})
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		if req.Kick {
			if db := s.socialDB(); db != nil {
				_, _ = db.ExecContext(r.Context(), `DELETE FROM conversation_members WHERE member_kind = 'user' AND member_id = ? AND conversation_id IN (SELECT id FROM conversations WHERE channel_id = ?)`, uid, cctx.ChannelID)
				_, _ = db.ExecContext(r.Context(), `DELETE FROM channel_members WHERE channel_id = ? AND user_id = ? AND base_role <> 'owner'`, cctx.ChannelID, uid)
			}
		}
		s.appendSelfhostAudit(r.Context(), SelfhostAuditEntry{
			ChannelID: cctx.ChannelID, ActorUserID: cctx.Principal.UserID, ActorHandle: cctx.Principal.Handle, ActorIP: s.ClientIPString(r),
			Action: "admin.member.banned", ResourceType: "member", ResourceID: uid, Status: "ok", RequestID: GetRequestID(r.Context()),
			Metadata: map[string]any{"target_user_id": uid, "sanction_kind": "ban", "reason": strings.TrimSpace(req.Reason)},
		})
		WriteJSON(w, http.StatusCreated, dto)
	}))

	mux.HandleFunc("DELETE /api/v1/admin/bans/{userId}", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		if !s.adminHasCapOrUnrestricted(ctx, cctx, "ban_users") {
			WriteProblem(w, http.StatusForbidden, "admin_capability_required", "missing granular admin capability: ban_users", GetRequestID(ctx), nil)
			return
		}
		targetID := strings.TrimSpace(r.PathValue("userId"))
		items, err := s.permSvc.ListSanctions(ctx, cctx.ChannelID, cctx.Principal.UserID, targetID, false)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		revoked := 0
		for _, sn := range items {
			if sn.Kind == "ban" && (sn.ScopeKind == "space" || sn.ScopeID == "" || sn.ScopeID == cctx.ChannelID) {
				if _, rErr := s.permSvc.RevokeSanction(ctx, cctx.ChannelID, cctx.Principal.UserID, sn.ID); rErr == nil {
					revoked++
				}
			}
		}
		s.appendSelfhostAudit(ctx, SelfhostAuditEntry{
			ChannelID: cctx.ChannelID, ActorUserID: cctx.Principal.UserID, ActorHandle: cctx.Principal.Handle, ActorIP: s.ClientIPString(r),
			Action: "admin.member.unbanned", ResourceType: "member", ResourceID: targetID, Status: "ok", RequestID: GetRequestID(ctx),
			Metadata: map[string]any{"target_user_id": targetID, "revoked_count": revoked},
		})
		WriteJSON(w, http.StatusOK, map[string]any{"unbanned": true, "user_id": targetID, "revoked": revoked})
	}))

	// Channel-scoped nickname (isolated from global users.display_name)
	mux.HandleFunc("GET /api/v1/channel/me/profile", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		ctx := r.Context()
		_ = s.ensureP1MgmtSchema(ctx)
		nick := ""
		if db := s.socialDB(); db != nil {
			_ = db.QueryRowContext(ctx, `SELECT nickname FROM channel_member_nicknames WHERE channel_id = ? AND user_id = ?`, cctx.ChannelID, cctx.Principal.UserID).Scan(&nick)
		}
		WriteJSON(w, http.StatusOK, map[string]any{"channel_id": cctx.ChannelID, "user_id": cctx.Principal.UserID, "nickname": nick})
	}))

	updateNickname := func(w http.ResponseWriter, r *http.Request, cctx ChannelContext, targetID string) {
		ctx := r.Context()
		if err := s.ensureP1MgmtSchema(ctx); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		var req struct {
			Nickname string `json:"nickname"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		nick := strings.TrimSpace(req.Nickname)
		if len([]rune(nick)) > 64 {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "nickname exceeds 64 characters", GetRequestID(ctx), nil)
			return
		}
		db := s.socialDB()
		if db == nil {
			WriteProblem(w, http.StatusNotImplemented, "not_implemented", "SQL store required", GetRequestID(ctx), nil)
			return
		}
		if _, err := db.ExecContext(ctx, `
			INSERT INTO channel_member_nicknames (channel_id, user_id, nickname, updated_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT (channel_id, user_id) DO UPDATE SET nickname = EXCLUDED.nickname, updated_at = EXCLUDED.updated_at`,
			cctx.ChannelID, targetID, nick, s.clock(),
		); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"channel_id": cctx.ChannelID, "user_id": targetID, "nickname": nick})
	}
	mux.HandleFunc("PATCH /api/v1/channel/me/profile", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		updateNickname(w, r, cctx, cctx.Principal.UserID)
	}))
	mux.HandleFunc("PATCH /api/v1/admin/members/{id}/nickname", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		updateNickname(w, r, cctx, strings.TrimSpace(r.PathValue("id")))
	}))
}
