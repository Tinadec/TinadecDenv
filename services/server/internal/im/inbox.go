package im

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// InboxItemDto represents a unified actionable item in GET /api/v1/inbox.
type InboxItemDto struct {
	ItemID            string `json:"item_id"`
	SourceType        string `json:"source_type"` // mention | reply | approval | diff_approval | interaction_gate | admission | task
	SourceID          string `json:"source_id"`
	Category          string `json:"category"` // mentions | replies | approvals | tasks
	ChannelID         string `json:"channel_id"`
	SpaceID           string `json:"space_id,omitempty"`
	ConversationID    string `json:"conversation_id,omitempty"`
	ConversationTitle string `json:"conversation_title,omitempty"`
	ThreadID          string `json:"thread_id,omitempty"`
	GateKind          string `json:"gate_kind,omitempty"`
	MessageID         string `json:"message_id,omitempty"`
	MessageSeq        int64  `json:"message_seq,omitempty"`
	WorkItemID        string `json:"work_item_id,omitempty"`
	ApprovalID        string `json:"approval_id,omitempty"`
	Title             string `json:"title"`
	Preview           string `json:"preview"`
	ActorID           string `json:"actor_id,omitempty"`
	ActorName         string `json:"actor_name,omitempty"`
	Read              bool   `json:"read"`
	ReadAt            *int64 `json:"read_at,omitempty"`
	CreatedAt         int64  `json:"created_at"`
}

// InboxResponse is the canonical response for GET /api/v1/inbox.
type InboxResponse struct {
	Items            []InboxItemDto `json:"items"`
	UnreadCount      int            `json:"unread_count"`
	CountsByCategory map[string]int `json:"counts_by_category"`
	NextCursor       string         `json:"next_cursor,omitempty"`
}

// InboxQuery filters GET /api/v1/inbox.
type InboxQuery struct {
	Filter     string // all | mentions | replies | approvals | tasks
	UnreadOnly bool
	Cursor     string
	Limit      int
}

type inboxCursor struct {
	CreatedAt int64  `json:"t"`
	ItemID    string `json:"id"`
}

func encodeInboxCursor(createdAt int64, itemID string) string {
	raw, _ := json.Marshal(inboxCursor{CreatedAt: createdAt, ItemID: itemID})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeInboxCursor(raw string) (inboxCursor, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return inboxCursor{}, false
	}
	b, err := base64.RawURLEncoding.DecodeString(trimmed)
	if err != nil {
		return inboxCursor{}, false
	}
	var c inboxCursor
	if err := json.Unmarshal(b, &c); err != nil || c.ItemID == "" {
		return inboxCursor{}, false
	}
	return c, true
}

// ListInbox aggregates mentions, replies, pending approvals, and assigned open tasks
// strictly enforcing caller's current channel/conversation/space ACLs, excluding recalled messages & muted conversations.
func (s *Service) ListInbox(ctx context.Context, channelID, actorID string, q InboxQuery) (InboxResponse, error) {
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return InboxResponse{}, err
	}
	member, err := s.store.GetChannelMember(ctx, cid, actorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return InboxResponse{}, ErrForbidden
		}
		return InboxResponse{}, err
	}
	isAdmin := member.BaseRole == protocol.BaseRoleOwner || member.BaseRole == protocol.BaseRoleAdmin

	filter := strings.ToLower(strings.TrimSpace(q.Filter))
	if filter == "" {
		filter = "all"
	}
	switch filter {
	case "all", "mentions", "replies", "approvals", "tasks":
	default:
		return InboxResponse{}, newIMError(ErrValidation.HTTPStatus, ErrValidation.Code, "invalid inbox filter", nil)
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 30
	} else if limit > 100 {
		limit = 100
	}

	allItems, err := s.collectUnifiedInboxItems(ctx, cid, actorID, member, member.Handle, isAdmin)
	if err != nil {
		return InboxResponse{}, err
	}

	readMap, err := s.store.ListReadInboxItemIDs(ctx, cid, actorID)
	if err != nil {
		return InboxResponse{}, err
	}

	counts := map[string]int{
		"mentions":  0,
		"replies":   0,
		"approvals": 0,
		"tasks":     0,
	}
	unreadTotal := 0

	filtered := make([]InboxItemDto, 0, len(allItems))
	for i := range allItems {
		if readTs, ok := readMap[allItems[i].ItemID]; ok {
			allItems[i].Read = true
			ts := readTs
			allItems[i].ReadAt = &ts
		} else {
			unreadTotal++
			counts[allItems[i].Category]++
		}
		if filter != "all" && allItems[i].Category != filter {
			continue
		}
		if q.UnreadOnly && allItems[i].Read {
			continue
		}
		filtered = append(filtered, allItems[i])
	}

	// Deterministic descending order by (created_at DESC, item_id DESC)
	sort.Slice(filtered, func(i, j int) bool {
		if filtered[i].CreatedAt != filtered[j].CreatedAt {
			return filtered[i].CreatedAt > filtered[j].CreatedAt
		}
		return filtered[i].ItemID > filtered[j].ItemID
	})

	if cur, hasCur := decodeInboxCursor(q.Cursor); hasCur {
		start := 0
		for start < len(filtered) {
			it := filtered[start]
			if it.CreatedAt < cur.CreatedAt || (it.CreatedAt == cur.CreatedAt && it.ItemID < cur.ItemID) {
				break
			}
			start++
		}
		filtered = filtered[start:]
	}

	nextCursor := ""
	if len(filtered) > limit {
		filtered = filtered[:limit]
		last := filtered[len(filtered)-1]
		nextCursor = encodeInboxCursor(last.CreatedAt, last.ItemID)
	}

	return InboxResponse{
		Items:            filtered,
		UnreadCount:      unreadTotal,
		CountsByCategory: counts,
		NextCursor:       nextCursor,
	}, nil
}

// MarkInboxRead idempotently marks specific inbox items (or all matching a category) as read.
func (s *Service) MarkInboxRead(ctx context.Context, channelID, actorID string, itemIDs []string, markAll bool, category string) (int, int, error) {
	cid, err := s.resolveChannelID(ctx, channelID)
	if err != nil {
		return 0, 0, err
	}
	member, err := s.store.GetChannelMember(ctx, cid, actorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return 0, 0, ErrForbidden
		}
		return 0, 0, err
	}
	isAdmin := member.BaseRole == protocol.BaseRoleOwner || member.BaseRole == protocol.BaseRoleAdmin

	targets := store.NormalizeStringsSet(itemIDs)
	if markAll {
		cat := strings.ToLower(strings.TrimSpace(category))
		allItems, err := s.collectUnifiedInboxItems(ctx, cid, actorID, member, member.Handle, isAdmin)
		if err != nil {
			return 0, 0, err
		}
		for _, it := range allItems {
			if cat != "" && cat != "all" && it.Category != cat {
				continue
			}
			targets = append(targets, it.ItemID)
		}
	}

	marked, err := s.store.MarkInboxItemsRead(ctx, cid, actorID, targets, s.clock())
	if err != nil {
		return 0, 0, err
	}
	summary, err := s.ListInbox(ctx, cid, actorID, InboxQuery{Limit: 1})
	if err != nil {
		return marked, 0, nil
	}
	return marked, summary.UnreadCount, nil
}

func (s *Service) collectUnifiedInboxItems(ctx context.Context, cid, actorID string, member store.ChannelMemberRecord, actorHandle string, isAdmin bool) ([]InboxItemDto, error) {
	// 1. Resolve readable, non-muted, non-archived conversations for caller
	allConvs, err := s.store.ListConversations(ctx, cid, actorID)
	if err != nil {
		return nil, err
	}
	visConvs, err := s.eval.FilterVisibleConversationsForMember(ctx, cid, member, allConvs)
	if err != nil {
		return nil, err
	}

	archivedConvs, archivedSpaces, convSpaces := s.loadSQLiteArchivedAndSpaceMaps(ctx, cid)

	allowedConvs := make(map[string]protocol.ConversationDto, len(visConvs))
	allowedConvIDs := make([]string, 0, len(visConvs))
	for _, c := range visConvs {
		if c.Muted || (c.NotificationPref != nil && *c.NotificationPref == "muted") {
			continue
		}
		if archivedConvs[c.ID] {
			continue
		}
		if spID := convSpaces[c.ID]; spID != "" && archivedSpaces[spID] {
			continue
		}
		allowedConvs[c.ID] = c
		allowedConvIDs = append(allowedConvIDs, c.ID)
	}

	// Build member display-name map
	memberNames := make(map[string]string)
	if members, mErr := s.store.ListChannelMembers(ctx, cid); mErr == nil {
		for _, m := range members {
			name := m.DisplayName
			if name == "" {
				name = m.Handle
			}
			memberNames[m.UserID] = name
		}
	}

	seen := make(map[string]struct{})
	items := make([]InboxItemDto, 0, 32)
	addItem := func(it InboxItemDto) {
		if _, dup := seen[it.ItemID]; dup {
			return
		}
		seen[it.ItemID] = struct{}{}
		items = append(items, it)
	}

	// 2. Mentions & Thread/Direct Replies from readable, non-muted conversations (excluding recalled messages!)
	if len(allowedConvIDs) > 0 {
		msgs, err := s.queryRecentMessagesForInbox(ctx, cid, allowedConvIDs, actorID)
		if err == nil {
			handleLower := strings.ToLower(strings.TrimSpace(actorHandle))
			for _, m := range msgs {
				conv := allowedConvs[m.ConversationID]
				actorName := memberNames[m.SenderID]
				if actorName == "" {
					actorName = m.SenderID
				}
				if messageMentionsUser(m.MessageDto, actorID, handleLower) {
					addItem(InboxItemDto{
						ItemID:            "mention:" + m.ID,
						SourceType:        "mention",
						SourceID:          m.ID,
						Category:          "mentions",
						ChannelID:         cid,
						SpaceID:           convSpaces[m.ConversationID],
						ConversationID:    m.ConversationID,
						ConversationTitle: conv.Title,
						MessageID:         m.ID,
						MessageSeq:        m.Seq,
						Title:             actorName + " mentioned you in " + conv.Title,
						Preview:           store.PreviewText(m.BodyText, 160),
						ActorID:           m.SenderID,
						ActorName:         actorName,
						CreatedAt:         m.CreatedAt,
					})
				} else if m.IsReplyToActor {
					addItem(InboxItemDto{
						ItemID:            "reply:" + m.ID,
						SourceType:        "reply",
						SourceID:          m.ID,
						Category:          "replies",
						ChannelID:         cid,
						SpaceID:           convSpaces[m.ConversationID],
						ConversationID:    m.ConversationID,
						ConversationTitle: conv.Title,
						MessageID:         m.ID,
						MessageSeq:        m.Seq,
						Title:             actorName + " replied to you in " + conv.Title,
						Preview:           store.PreviewText(m.BodyText, 160),
						ActorID:           m.SenderID,
						ActorName:         actorName,
						CreatedAt:         m.CreatedAt,
					})
				}
			}
		}
	}

	// 3. Pending Approvals (Work/Tool approvals, Office Diff approvals, Unified Interaction Gates, and Admin Member Admissions)
	isGuest := member.BaseRole == protocol.BaseRoleGuest
	for _, ap := range s.queryPendingApprovalsForInbox(ctx, cid, actorID, isAdmin, isGuest, allowedConvs, convSpaces, archivedSpaces) {
		addItem(ap)
	}

	// 4. Assigned Open WorkItems (including AI Meeting Notes action items converted to WorkItems)
	workRes, err := s.store.QueryWorkViews(ctx, cid, store.WorkViewsFilter{
		AssigneeID: &actorID,
	})
	if err == nil {
		visWork, vErr := s.eval.FilterVisibleWorkItems(ctx, cid, actorID, workRes.Items)
		if vErr == nil {
			for _, w := range visWork {
				if w.Status == protocol.WorkItemStatusDone || w.Status == protocol.WorkItemStatusCancelled {
					continue
				}
				if w.AssigneeKind != nil && *w.AssigneeKind != protocol.PrincipalKindUser {
					continue
				}
				convID := ""
				convTitle := ""
				if w.SourceConversationID != nil {
					convID = *w.SourceConversationID
					if c, ok := allowedConvs[convID]; ok {
						convTitle = c.Title
					}
				}
				addItem(InboxItemDto{
					ItemID:            "task:" + w.ID,
					SourceType:        "task",
					SourceID:          w.ID,
					Category:          "tasks",
					ChannelID:         cid,
					SpaceID:           convSpaces[convID],
					ConversationID:    convID,
					ConversationTitle: convTitle,
					WorkItemID:        w.ID,
					Title:             w.Title,
					Preview:           store.PreviewText(w.DescriptionMD, 160),
					ActorID:           w.CreatedBy,
					ActorName:         memberNames[w.CreatedBy],
					CreatedAt:         w.UpdatedAt,
				})
			}
		}
	}

	return items, nil
}

type inboxMessageRow struct {
	protocol.MessageDto
	IsReplyToActor bool
}

func messageMentionsUser(m protocol.MessageDto, userID, handleLower string) bool {
	if raw, ok := m.PayloadJSON["mentions"]; ok && len(raw) > 0 {
		var mentions []protocol.MessageMentionDto
		if json.Unmarshal(raw, &mentions) == nil {
			for _, mn := range mentions {
				if mn.Kind == protocol.PrincipalKindUser && mn.ID == userID {
					return true
				}
			}
		}
	}
	if handleLower != "" && strings.Contains(m.BodyText, "@") {
		for _, match := range mentionHandleRegex.FindAllStringSubmatch(m.BodyText, -1) {
			if len(match) >= 2 && strings.ToLower(match[1]) == handleLower {
				return true
			}
		}
	}
	return false
}

func (s *Service) loadSQLiteArchivedAndSpaceMaps(ctx context.Context, cid string) (archivedConvs map[string]bool, archivedSpaces map[string]bool, convSpaces map[string]string) {
	archivedConvs = make(map[string]bool)
	archivedSpaces = make(map[string]bool)
	convSpaces = make(map[string]string)
	sq, ok := s.store.(interface{ DB() *sql.DB })
	if !ok || sq.DB() == nil {
		return archivedConvs, archivedSpaces, convSpaces
	}
	db := sq.DB()
	if rows, err := db.QueryContext(ctx, `SELECT id, COALESCE(space_id, ''), COALESCE(archived, 0) FROM conversations WHERE channel_id = ?`, cid); err == nil {
		defer rows.Close()
		for rows.Next() {
			var id, spID string
			var arch int
			if rows.Scan(&id, &spID, &arch) == nil {
				if spID != "" {
					convSpaces[id] = spID
				}
				if arch != 0 {
					archivedConvs[id] = true
				}
			}
		}
	}
	if rows, err := db.QueryContext(ctx, `SELECT id FROM spaces WHERE channel_id = ? AND archived != 0`, cid); err == nil {
		defer rows.Close()
		for rows.Next() {
			var spID string
			if rows.Scan(&spID) == nil {
				archivedSpaces[spID] = true
			}
		}
	}
	return archivedConvs, archivedSpaces, convSpaces
}

func (s *Service) queryRecentMessagesForInbox(ctx context.Context, cid string, convIDs []string, actorID string) ([]inboxMessageRow, error) {
	if len(convIDs) == 0 {
		return nil, nil
	}
	out := make([]inboxMessageRow, 0, 32)
	if sq, ok := s.store.(interface{ DB() *sql.DB }); ok && sq.DB() != nil {
		ph := make([]string, len(convIDs))
		args := make([]any, 0, len(convIDs)+4)
		args = append(args, actorID, actorID, cid, actorID)
		for i, id := range convIDs {
			ph[i] = "?"
			args = append(args, id)
		}
		q := `
			SELECT m.id, m.channel_id, m.conversation_id, m.seq, m.sender_kind, m.sender_id,
			       m.client_msg_id, m.thread_root_id, m.reply_to_id, m.kind, m.body_text,
			       m.payload_json, m.created_at,
			       CASE
			         WHEN (m.reply_to_id IS NOT NULL AND EXISTS (SELECT 1 FROM messages p WHERE p.id = m.reply_to_id AND p.sender_id = ? AND p.recalled_at IS NULL))
			           OR (m.thread_root_id IS NOT NULL AND EXISTS (SELECT 1 FROM messages r WHERE r.id = m.thread_root_id AND r.sender_id = ? AND r.recalled_at IS NULL))
			         THEN 1 ELSE 0
			       END AS is_reply
			FROM messages m
			WHERE m.channel_id = ? AND m.recalled_at IS NULL AND m.sender_id != ?
			  AND m.conversation_id IN (` + strings.Join(ph, ",") + `)
			ORDER BY m.created_at DESC LIMIT 200`
		rows, err := sq.DB().QueryContext(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var r inboxMessageRow
			var sk, kind, payloadStr string
			var threadRoot, replyTo sql.NullString
			var isReply int
			if err := rows.Scan(
				&r.ID, &r.ChannelID, &r.ConversationID, &r.Seq, &sk, &r.SenderID,
				&r.ClientMsgID, &threadRoot, &replyTo, &kind, &r.BodyText, &payloadStr, &r.CreatedAt, &isReply,
			); err != nil {
				return nil, err
			}
			r.SenderKind = protocol.MessageSenderKind(sk)
			r.Kind = protocol.MessageKind(kind)
			if threadRoot.Valid {
				v := threadRoot.String
				r.ThreadRootID = &v
			}
			if replyTo.Valid {
				v := replyTo.String
				r.ReplyToID = &v
			}
			_ = store.UnmarshalJSONString(payloadStr, &r.PayloadJSON)
			r.IsReplyToActor = isReply != 0
			out = append(out, r)
		}
		return out, rows.Err()
	}

	if pg, ok := s.store.(interface{ Pool() *pgxpool.Pool }); ok && pg.Pool() != nil {
		rows, err := pg.Pool().Query(ctx, `
			SELECT m.id, m.channel_id, m.conversation_id, m.seq, m.sender_kind, m.sender_id,
			       m.client_msg_id, m.thread_root_id, m.reply_to_id, m.kind, m.body_text,
			       m.payload_json, m.created_at,
			       CASE
			         WHEN (m.reply_to_id IS NOT NULL AND EXISTS (SELECT 1 FROM messages p WHERE p.id = m.reply_to_id AND p.sender_id = $1 AND p.recalled_at IS NULL))
			           OR (m.thread_root_id IS NOT NULL AND EXISTS (SELECT 1 FROM messages r WHERE r.id = m.thread_root_id AND r.sender_id = $1 AND r.recalled_at IS NULL))
			         THEN TRUE ELSE FALSE
			       END AS is_reply
			FROM messages m
			WHERE m.channel_id = $2 AND m.recalled_at IS NULL AND m.sender_id != $1
			  AND m.conversation_id = ANY($3)
			ORDER BY m.created_at DESC LIMIT 200`, actorID, cid, convIDs)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var r inboxMessageRow
			var sk, kind, payloadStr string
			var threadRoot, replyTo sql.NullString
			if err := rows.Scan(
				&r.ID, &r.ChannelID, &r.ConversationID, &r.Seq, &sk, &r.SenderID,
				&r.ClientMsgID, &threadRoot, &replyTo, &kind, &r.BodyText, &payloadStr, &r.CreatedAt, &r.IsReplyToActor,
			); err != nil {
				return nil, err
			}
			r.SenderKind = protocol.MessageSenderKind(sk)
			r.Kind = protocol.MessageKind(kind)
			if threadRoot.Valid {
				v := threadRoot.String
				r.ThreadRootID = &v
			}
			if replyTo.Valid {
				v := replyTo.String
				r.ReplyToID = &v
			}
			_ = store.UnmarshalJSONString(payloadStr, &r.PayloadJSON)
			out = append(out, r)
		}
		return out, rows.Err()
	}
	return out, nil
}

func (s *Service) queryPendingApprovalsForInbox(
	ctx context.Context,
	cid, actorID string,
	isAdmin bool,
	isGuest bool,
	allowedConvs map[string]protocol.ConversationDto,
	convSpaces map[string]string,
	archivedSpaces map[string]bool,
) []InboxItemDto {
	out := []InboxItemDto{}
	nowMs := s.clock()

	checkEligible := func(eligibleJSON string) bool {
		if isAdmin {
			return true
		}
		var ids []string
		if json.Unmarshal([]byte(eligibleJSON), &ids) == nil {
			for _, id := range ids {
				if id == actorID {
					return true
				}
			}
		}
		return false
	}

	if sq, ok := s.store.(interface{ DB() *sql.DB }); ok && sq.DB() != nil {
		db := sq.DB()
		// 1. Tool / Execution approval requests
		if rows, err := db.QueryContext(ctx, `
			SELECT id, conversation_id, tool_name, risk_level, eligible_approvers_json, created_at
			FROM approval_requests
			WHERE channel_id = ? AND status = 'pending'
			ORDER BY created_at DESC LIMIT 100`, cid); err == nil {
			defer rows.Close()
			for rows.Next() {
				var id, convID, toolName, risk, eligJSON string
				var createdAt int64
				if rows.Scan(&id, &convID, &toolName, &risk, &eligJSON, &createdAt) != nil {
					continue
				}
				if !checkEligible(eligJSON) {
					continue
				}
				conv, ok := allowedConvs[convID]
				if convID != "" && !ok {
					continue
				}
				out = append(out, InboxItemDto{
					ItemID:            "approval:" + id,
					SourceType:        "approval",
					SourceID:          id,
					Category:          "approvals",
					ChannelID:         cid,
					SpaceID:           convSpaces[convID],
					ConversationID:    convID,
					ConversationTitle: conv.Title,
					ApprovalID:        id,
					Title:             "Approval required: " + toolName,
					Preview:           "Risk level: " + risk,
					CreatedAt:         createdAt,
				})
			}
		}

		// 2. Office Diff approvals (if office_diff_approvals table exists)
		if rows, err := db.QueryContext(ctx, `
			SELECT approval_id, space_id, conversation_id, file_path, risk_level, summary, created_at
			FROM office_diff_approvals
			WHERE channel_id = ? AND decision = 'pending' AND expires_at > ?
			ORDER BY created_at DESC LIMIT 100`, cid, nowMs); err == nil {
			defer rows.Close()
			for rows.Next() {
				var apID, spID, convID, filePath, risk, summary string
				var createdAt int64
				if rows.Scan(&apID, &spID, &convID, &filePath, &risk, &summary, &createdAt) != nil {
					continue
				}
				if archivedSpaces[spID] {
					continue
				}
				conv, ok := allowedConvs[convID]
				if convID != "" && !ok {
					continue
				}
				preview := summary
				if preview == "" {
					preview = filePath + " (" + risk + ")"
				}
				out = append(out, InboxItemDto{
					ItemID:            "diff_approval:" + apID,
					SourceType:        "diff_approval",
					SourceID:          apID,
					Category:          "approvals",
					ChannelID:         cid,
					SpaceID:           spID,
					ConversationID:    convID,
					ConversationTitle: conv.Title,
					ApprovalID:        apID,
					Title:             "Diff approval: " + filePath,
					Preview:           store.PreviewText(preview, 160),
					CreatedAt:         createdAt,
				})
			}
		}

		// 2b. Unified Interaction Gates (schema v4, strictly zero-visibility for guests)
		if !isGuest {
			spaceSet := map[string]bool{cid: true}
			if spRows, spErr := db.QueryContext(ctx, `SELECT id FROM spaces WHERE channel_id = ?`, cid); spErr == nil {
				for spRows.Next() {
					var sid string
					if spRows.Scan(&sid) == nil && sid != "" {
						spaceSet[sid] = true
					}
				}
				spRows.Close()
			}
			if rows, err := db.QueryContext(ctx, `
				SELECT gate_id, space_id, conversation_id, thread_id, gate_kind, title, summary, created_at
				FROM office_interaction_gates
				WHERE decision = 'pending' AND expires_at > ?
				ORDER BY created_at DESC LIMIT 100`, nowMs); err == nil {
				defer rows.Close()
				for rows.Next() {
					var gateID, spID, convID, threadID, gateKind, title, summary string
					var createdAt int64
					if rows.Scan(&gateID, &spID, &convID, &threadID, &gateKind, &title, &summary, &createdAt) != nil {
						continue
					}
					if !spaceSet[spID] || archivedSpaces[spID] {
						continue
					}
					conv, ok := allowedConvs[convID]
					if convID != "" && !ok {
						continue
					}
					preview := summary
					if preview == "" {
						preview = gateKind
					}
					out = append(out, InboxItemDto{
						ItemID:            "interaction_gate:" + gateID,
						SourceType:        "interaction_gate",
						SourceID:          gateID,
						Category:          "approvals",
						ChannelID:         cid,
						SpaceID:           spID,
						ConversationID:    convID,
						ConversationTitle: conv.Title,
						ThreadID:          threadID,
						GateKind:          gateKind,
						ApprovalID:        gateID,
						Title:             title,
						Preview:           store.PreviewText(preview, 160),
						CreatedAt:         createdAt,
					})
				}
			}
		}

		// 3. Pending member admissions (admin/owner only)
		if isAdmin {
			if rows, err := db.QueryContext(ctx, `
				SELECT id, space_id, display_name, handle, note, created_at
				FROM member_admissions
				WHERE channel_id = ? AND status = 'pending'
				ORDER BY created_at DESC LIMIT 50`, cid); err == nil {
				defer rows.Close()
				for rows.Next() {
					var id, spID, dn, handle, note string
					var createdAt int64
					if rows.Scan(&id, &spID, &dn, &handle, &note, &createdAt) != nil {
						continue
					}
					if archivedSpaces[spID] {
						continue
					}
					out = append(out, InboxItemDto{
						ItemID:     "admission:" + id,
						SourceType: "admission",
						SourceID:   id,
						Category:   "approvals",
						ChannelID:  cid,
						SpaceID:    spID,
						ApprovalID: id,
						Title:      "Join request from " + dn + " (@" + handle + ")",
						Preview:    store.PreviewText(note, 160),
						CreatedAt:  createdAt,
					})
				}
			}
		}
		return out
	}

	if pg, ok := s.store.(interface{ Pool() *pgxpool.Pool }); ok && pg.Pool() != nil {
		pool := pg.Pool()
		if rows, err := pool.Query(ctx, `
			SELECT id, conversation_id, tool_name, risk_level, eligible_approvers_json, created_at
			FROM approval_requests
			WHERE channel_id = $1 AND status = 'pending'
			ORDER BY created_at DESC LIMIT 100`, cid); err == nil {
			defer rows.Close()
			for rows.Next() {
				var id, convID, toolName, risk, eligJSON string
				var createdAt int64
				if rows.Scan(&id, &convID, &toolName, &risk, &eligJSON, &createdAt) != nil {
					continue
				}
				if !checkEligible(eligJSON) {
					continue
				}
				conv, ok := allowedConvs[convID]
				if convID != "" && !ok {
					continue
				}
				out = append(out, InboxItemDto{
					ItemID:            "approval:" + id,
					SourceType:        "approval",
					SourceID:          id,
					Category:          "approvals",
					ChannelID:         cid,
					ConversationID:    convID,
					ConversationTitle: conv.Title,
					ApprovalID:        id,
					Title:             "Approval required: " + toolName,
					Preview:           "Risk level: " + risk,
					CreatedAt:         createdAt,
				})
			}
		}
		if rows, err := pool.Query(ctx, `
			SELECT approval_id, space_id, conversation_id, file_path, risk_level, summary, created_at
			FROM office_diff_approvals
			WHERE channel_id = $1 AND decision = 'pending' AND expires_at > $2
			ORDER BY created_at DESC LIMIT 100`, cid, nowMs); err == nil {
			defer rows.Close()
			for rows.Next() {
				var apID, spID, convID, filePath, risk, summary string
				var createdAt int64
				if rows.Scan(&apID, &spID, &convID, &filePath, &risk, &summary, &createdAt) != nil {
					continue
				}
				conv, ok := allowedConvs[convID]
				if convID != "" && !ok {
					continue
				}
				preview := summary
				if preview == "" {
					preview = filePath + " (" + risk + ")"
				}
				out = append(out, InboxItemDto{
					ItemID:            "diff_approval:" + apID,
					SourceType:        "diff_approval",
					SourceID:          apID,
					Category:          "approvals",
					ChannelID:         cid,
					SpaceID:           spID,
					ConversationID:    convID,
					ConversationTitle: conv.Title,
					ApprovalID:        apID,
					Title:             "Diff approval: " + filePath,
					Preview:           store.PreviewText(preview, 160),
					CreatedAt:         createdAt,
				})
			}
		}
		if !isGuest {
			spaceSet := map[string]bool{cid: true}
			if spRows, spErr := pool.Query(ctx, `SELECT id FROM spaces WHERE channel_id = $1`, cid); spErr == nil {
				for spRows.Next() {
					var sid string
					if spRows.Scan(&sid) == nil && sid != "" {
						spaceSet[sid] = true
					}
				}
				spRows.Close()
			}
			if rows, err := pool.Query(ctx, `
				SELECT gate_id, space_id, conversation_id, thread_id, gate_kind, title, summary, created_at
				FROM office_interaction_gates
				WHERE decision = 'pending' AND expires_at > $1
				ORDER BY created_at DESC LIMIT 100`, nowMs); err == nil {
				defer rows.Close()
				for rows.Next() {
					var gateID, spID, convID, threadID, gateKind, title, summary string
					var createdAt int64
					if rows.Scan(&gateID, &spID, &convID, &threadID, &gateKind, &title, &summary, &createdAt) != nil {
						continue
					}
					if !spaceSet[spID] || archivedSpaces[spID] {
						continue
					}
					conv, ok := allowedConvs[convID]
					if convID != "" && !ok {
						continue
					}
					preview := summary
					if preview == "" {
						preview = gateKind
					}
					out = append(out, InboxItemDto{
						ItemID:            "interaction_gate:" + gateID,
						SourceType:        "interaction_gate",
						SourceID:          gateID,
						Category:          "approvals",
						ChannelID:         cid,
						SpaceID:           spID,
						ConversationID:    convID,
						ConversationTitle: conv.Title,
						ThreadID:          threadID,
						GateKind:          gateKind,
						ApprovalID:        gateID,
						Title:             title,
						Preview:           store.PreviewText(preview, 160),
						CreatedAt:         createdAt,
					})
				}
			}
		}
	}
	return out
}
