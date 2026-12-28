package im

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"regexp"

	"github.com/jackc/pgx/v5/pgxpool"

	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
)

var everyoneMentionRe = regexp.MustCompile(`(?i)(^|\s)@(everyone|all)(\b|$)`)

func (s *Service) SetPolicyService(p *perm.Service) {
	s.wiringMu.Lock()
	s.policySvc = p
	s.wiringMu.Unlock()
}

func (s *Service) getPolicyService() *perm.Service {
	s.wiringMu.RLock()
	p := s.policySvc
	s.wiringMu.RUnlock()
	return p
}

func (s *Service) lookupConversationSpaceID(ctx context.Context, channelID, convID string) string {
	if pgProv, ok := s.store.(interface{ Pool() *pgxpool.Pool }); ok && pgProv.Pool() != nil {
		var sid sql.NullString
		if err := pgProv.Pool().QueryRow(ctx, `SELECT space_id FROM conversations WHERE id = $1 AND channel_id = $2`, convID, channelID).Scan(&sid); err == nil {
			return sid.String
		}
		return ""
	}
	if sqProv, ok := s.store.(interface{ DB() *sql.DB }); ok && sqProv.DB() != nil {
		var sid sql.NullString
		if err := sqProv.DB().QueryRowContext(ctx, `SELECT space_id FROM conversations WHERE id = ? AND channel_id = ?`, convID, channelID).Scan(&sid); err == nil {
			return sid.String
		}
	}
	return ""
}

func (s *Service) enforceIMReadPolicy(ctx context.Context, channelID, actorID string, conv protocol.ConversationDto) error {
	ps := s.getPolicyService()
	if ps == nil {
		return nil
	}
	spaceID := s.lookupConversationSpaceID(ctx, channelID, conv.ID)
	res, err := ps.CheckIMRead(ctx, channelID, actorID, conv.ID, spaceID)
	if err != nil {
		return err
	}
	if !res.Allowed {
		return newIMError(res.HTTPStatus, res.ReasonCode, res.Explanation, nil)
	}
	return nil
}

func (s *Service) enforceIMSendPolicy(ctx context.Context, channelID, actorID string, conv protocol.ConversationDto, bodyText string) error {
	ps := s.getPolicyService()
	if ps == nil {
		return nil
	}
	spaceID := s.lookupConversationSpaceID(ctx, channelID, conv.ID)
	mentionsEveryone := everyoneMentionRe.MatchString(bodyText)
	res, err := ps.CheckIMSend(ctx, channelID, actorID, conv.ID, spaceID, mentionsEveryone)
	if err != nil {
		return err
	}
	if !res.Allowed {
		return newIMError(res.HTTPStatus, res.ReasonCode, res.Explanation, nil)
	}
	if res.SlowmodeSeconds > 0 {
		lastMs, ok := s.lastHumanMessageTimeMs(ctx, channelID, conv.ID, actorID)
		if ok && lastMs > 0 {
			nowMs := s.clock()
			cooldownMs := int64(res.SlowmodeSeconds) * 1000
			elapsed := nowMs - lastMs
			if elapsed >= 0 && elapsed < cooldownMs {
				retryAfterMs := cooldownMs - elapsed
				return newIMError(
					http.StatusTooManyRequests,
					"slowmode_active",
					fmt.Sprintf("Slowmode is active; please wait %ds before sending another message", (retryAfterMs+999)/1000),
					nil,
				)
			}
		}
	}
	return nil
}

func (s *Service) enforceIMAttachmentPolicy(ctx context.Context, channelID, actorID string, scopeKind protocol.AttachmentScopeKind, scopeID string) error {
	ps := s.getPolicyService()
	if ps == nil {
		return nil
	}
	res, err := ps.CheckIMAttachment(ctx, channelID, actorID, string(scopeKind), scopeID)
	if err != nil {
		return err
	}
	if !res.Allowed {
		return newIMError(res.HTTPStatus, res.ReasonCode, res.Explanation, nil)
	}
	return nil
}

func (s *Service) lastHumanMessageTimeMs(ctx context.Context, channelID, convID, actorID string) (int64, bool) {
	if pgProv, ok := s.store.(interface{ Pool() *pgxpool.Pool }); ok && pgProv.Pool() != nil {
		var ts sql.NullInt64
		if err := pgProv.Pool().QueryRow(ctx, `
			SELECT MAX(created_at)
			FROM messages
			WHERE channel_id = $1 AND conversation_id = $2 AND sender_id = $3 AND sender_kind = 'user' AND recalled_at IS NULL`,
			channelID, convID, actorID,
		).Scan(&ts); err == nil && ts.Valid {
			return ts.Int64, true
		}
		return 0, false
	}
	if sqProv, ok := s.store.(interface{ DB() *sql.DB }); ok && sqProv.DB() != nil {
		var ts sql.NullInt64
		if err := sqProv.DB().QueryRowContext(ctx, `
			SELECT MAX(created_at)
			FROM messages
			WHERE channel_id = ? AND conversation_id = ? AND sender_id = ? AND sender_kind = 'user' AND recalled_at IS NULL`,
			channelID, convID, actorID,
		).Scan(&ts); err == nil && ts.Valid {
			return ts.Int64, true
		}
	}
	return 0, false
}
