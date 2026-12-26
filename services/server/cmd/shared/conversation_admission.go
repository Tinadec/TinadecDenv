package shared

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// Keep typed references and the legacy ID lists additive. A policy allowlist is
// not a list of members, and a worker profile is distinct from an Office companion.
type conversationMemberInput struct {
	UserIDs       []string `json:"user_ids"`
	MemberUserIDs []string `json:"member_user_ids"`
	MemberIDs     []string `json:"member_ids"`
	AgentIDs      []string `json:"agent_ids"`
	CompanionIDs  []string `json:"companion_ids"`
	Members       []struct {
		Kind protocol.PrincipalKind `json:"kind"`
		ID   string                 `json:"id"`
		Role string                 `json:"role"`
	} `json:"members"`
}

func (in conversationMemberInput) references(refs []protocol.PrincipalRef) ([]protocol.PrincipalRef, error) {
	appendIDs := func(kind protocol.PrincipalKind, ids []string) {
		for _, id := range ids {
			refs = append(refs, protocol.PrincipalRef{Kind: kind, ID: id})
		}
	}
	appendIDs(protocol.PrincipalKindUser, in.UserIDs)
	appendIDs(protocol.PrincipalKindUser, in.MemberUserIDs)
	appendIDs(protocol.PrincipalKindUser, in.MemberIDs)
	appendIDs(protocol.PrincipalKindAgent, in.AgentIDs)
	appendIDs(store.ConversationCompanion, in.CompanionIDs)
	for _, m := range in.Members {
		if m.Kind == "" {
			m.Kind = protocol.PrincipalKindUser
		}
		// Membership admission cannot grant management privileges.
		if m.Role != "" && m.Role != "member" && !(m.Kind != protocol.PrincipalKindUser && m.Role == string(m.Kind)) {
			return nil, im.ErrValidation
		}
		refs = append(refs, protocol.PrincipalRef{Kind: m.Kind, ID: m.ID})
	}
	for i := range refs {
		ref := &refs[i]
		ref.ID = strings.TrimSpace(ref.ID)
		if ref.ID == "" || (!ref.Kind.Valid() && ref.Kind != store.ConversationCompanion) {
			return nil, im.ErrValidation
		}
	}
	return refs, nil
}

// Resolve the conversation's real space and check the manager in the write
// transaction, not against a client-provided channel, space, role or cached grant.
func admissionSpace(ctx context.Context, tx socialQuerier, pg bool, cctx ChannelContext, convID string, adding bool) (string, error) {
	target := store.GroupTarget
	if adding {
		target = store.ActiveGroupTarget
	}
	query := `SELECT COALESCE(NULLIF(c.space_id, ''), c.channel_id)
		FROM conversations c JOIN channel_members cm ON cm.channel_id = c.channel_id
		WHERE c.channel_id = ? AND c.id = ? AND cm.user_id = ? AND ` + target + ` AND (
			cm.base_role IN ('owner', 'admin') OR (cm.base_role = 'member' AND (
				c.created_by = cm.user_id OR EXISTS (
					SELECT 1 FROM conversation_members m WHERE m.conversation_id = c.id
					AND m.member_kind = 'user' AND m.member_id = cm.user_id AND m.role IN ('owner', 'admin')
				)
			))
		)`
	if pg {
		query += ` FOR UPDATE OF c FOR SHARE OF cm`
	}
	var spaceID string
	err := tx.QueryRowContext(ctx, query, cctx.ChannelID, convID, cctx.Principal.UserID).Scan(&spaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", im.ErrForbidden
	}
	if err != nil {
		return "", err
	}
	if spaceID != cctx.ChannelID {
		if err := validateSpaceOwnershipConn(ctx, tx, cctx.ChannelID, spaceID); err != nil {
			return "", err
		}
	}
	return spaceID, nil
}

func (s *Server) admitConversationMembers(ctx context.Context, cctx ChannelContext, convID string, refs []protocol.PrincipalRef) ([]protocol.PrincipalRef, []ConversationMemberDetailDTO, error) {
	if len(refs) == 0 {
		return nil, nil, im.ErrValidation
	}
	var added []protocol.PrincipalRef
	var members []ConversationMemberDetailDTO
	var spaceID string
	pg := s.socialDB().IsPG()
	err := s.withSocialTx(ctx, func(tx socialQuerier) error {
		var err error
		spaceID, err = admissionSpace(ctx, tx, pg, cctx, convID, true)
		if err != nil {
			return err
		}
		now := s.clock()
		seen := make(map[protocol.PrincipalRef]bool, len(refs))
		for _, ref := range refs {
			if seen[ref] {
				continue
			}
			seen[ref] = true
			role := "member"
			if ref.Kind != protocol.PrincipalKindUser {
				role = string(ref.Kind)
			}
			inserted, err := store.InsertConversationMember(ctx, tx, pg, cctx.ChannelID, spaceID, store.ConversationMemberRecord{
				ConversationID: convID, MemberKind: ref.Kind, MemberID: ref.ID, Role: role, JoinedAt: now,
			})
			if errors.Is(err, store.ErrConversationMemberDenied) {
				return im.ErrForbidden
			}
			if err != nil {
				return err
			}
			if inserted {
				added = append(added, ref)
			}
		}
		members, err = conversationMemberRows(ctx, tx, convID)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	s.enrichConversationMembers(ctx, cctx.ChannelID, spaceID, members)
	return added, members, nil
}
