package perm

import (
	"context"
	"errors"
	"fmt"

	"tinadec.dev/denv/server/internal/store"
)

// DefaultSlowmodeSanctionSeconds is applied when an active member sanction has kind='slowmode'.
const DefaultSlowmodeSanctionSeconds = 30

// IMCheckResult reports whether an IM read/send/pin action is permitted by the unified policy engine.
type IMCheckResult struct {
	Allowed         bool
	HTTPStatus      int
	ReasonCode      string
	Explanation     string
	SlowmodeSeconds int
	RuleID          string
}

// CheckIMRead enforces active ban sanctions on conversation reads for non-admin members.
func (s *Service) CheckIMRead(ctx context.Context, channelID, userID, convID, spaceID string) (IMCheckResult, error) {
	if s == nil || s.orgDBHandle() == nil {
		return IMCheckResult{Allowed: true}, nil
	}
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return IMCheckResult{Allowed: true}, nil
	}
	member, err := s.channels.GetChannelMember(ctx, channelID, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return IMCheckResult{Allowed: true}, nil
		}
		return IMCheckResult{}, err
	}
	if IsAdminRole(member.BaseRole) {
		return IMCheckResult{Allowed: true}, nil
	}
	nowMs := s.clock()
	parentKind, parentID := "", ""
	if spaceID != "" {
		parentKind, parentID = "space", spaceID
	}
	chain := s.loadPolicyChain(ctx, channelID, "conversation", convID, parentKind, parentID)
	if sanction := s.findActiveSanction(ctx, channelID, userID, "conversation", convID, chain, nowMs); sanction != nil && sanction.Kind == "ban" {
		msg := "Blocked by active ban sanction"
		if sanction.Reason != "" {
			msg = fmt.Sprintf("Blocked by active ban sanction: %s", sanction.Reason)
		}
		return IMCheckResult{
			Allowed:     false,
			HTTPStatus:  403,
			ReasonCode:  "member_sanctioned_ban",
			Explanation: msg,
			RuleID:      sanction.ID,
		}, nil
	}
	return IMCheckResult{Allowed: true}, nil
}

// CheckIMSend enforces active sanctions (ban/mute/readonly/slowmode) and conversation resource policies
// (is_locked, allow_everyone_mention, slowmode_seconds) for non-admin human senders.
func (s *Service) CheckIMSend(ctx context.Context, channelID, userID, convID, spaceID string, mentionsEveryone bool) (IMCheckResult, error) {
	if s == nil || s.orgDBHandle() == nil {
		return IMCheckResult{Allowed: true}, nil
	}
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return IMCheckResult{Allowed: true}, nil
	}
	member, err := s.channels.GetChannelMember(ctx, channelID, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return IMCheckResult{Allowed: true}, nil
		}
		return IMCheckResult{}, err
	}
	if IsAdminRole(member.BaseRole) {
		return IMCheckResult{Allowed: true}, nil
	}
	nowMs := s.clock()
	parentKind, parentID := "", ""
	if spaceID != "" {
		parentKind, parentID = "space", spaceID
	}
	chain := s.loadPolicyChain(ctx, channelID, "conversation", convID, parentKind, parentID)
	slowmodeSeconds := 0

	if sanction := s.findActiveSanction(ctx, channelID, userID, "conversation", convID, chain, nowMs); sanction != nil {
		switch sanction.Kind {
		case "ban", "mute", "readonly":
			msg := fmt.Sprintf("Blocked by active %s sanction", sanction.Kind)
			if sanction.Reason != "" {
				msg = fmt.Sprintf("Blocked by active %s sanction: %s", sanction.Kind, sanction.Reason)
			}
			return IMCheckResult{
				Allowed:     false,
				HTTPStatus:  403,
				ReasonCode:  "member_sanctioned_" + sanction.Kind,
				Explanation: msg,
				RuleID:      sanction.ID,
			}, nil
		case "slowmode":
			slowmodeSeconds = DefaultSlowmodeSanctionSeconds
		}
	}

	if len(chain) > 0 && chain[0].ResourceKind == "conversation" && chain[0].ResourceID == convID {
		pol := chain[0]
		if pol.IsLocked {
			return IMCheckResult{
				Allowed:     false,
				HTTPStatus:  403,
				ReasonCode:  "resource_locked",
				Explanation: "This conversation is locked against new messages",
			}, nil
		}
		if mentionsEveryone && !pol.AllowEveryoneMention {
			return IMCheckResult{
				Allowed:     false,
				HTTPStatus:  403,
				ReasonCode:  "everyone_mention_forbidden",
				Explanation: "Mentioning @everyone or @all is disabled in this conversation",
			}, nil
		}
		if pol.SlowmodeSeconds > slowmodeSeconds {
			slowmodeSeconds = pol.SlowmodeSeconds
		}
	}

	return IMCheckResult{Allowed: true, SlowmodeSeconds: slowmodeSeconds}, nil
}

// CheckIMAttachment enforces active ban/mute/readonly sanctions on attachment uploads for non-admin members.
func (s *Service) CheckIMAttachment(ctx context.Context, channelID, userID, scopeKind, scopeID string) (IMCheckResult, error) {
	if s == nil || s.orgDBHandle() == nil {
		return IMCheckResult{Allowed: true}, nil
	}
	if err := s.EnsurePolicySchema(ctx); err != nil {
		return IMCheckResult{Allowed: true}, nil
	}
	member, err := s.channels.GetChannelMember(ctx, channelID, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return IMCheckResult{Allowed: true}, nil
		}
		return IMCheckResult{}, err
	}
	if IsAdminRole(member.BaseRole) {
		return IMCheckResult{Allowed: true}, nil
	}
	nowMs := s.clock()
	resKind, resID := scopeKind, scopeID
	if resKind == "" {
		resKind = "space"
	}
	chain := s.loadPolicyChain(ctx, channelID, resKind, resID, "", "")
	if sanction := s.findActiveSanction(ctx, channelID, userID, resKind, resID, chain, nowMs); sanction != nil {
		if sanction.Kind == "ban" || sanction.Kind == "mute" || sanction.Kind == "readonly" {
			msg := fmt.Sprintf("Blocked by active %s sanction", sanction.Kind)
			if sanction.Reason != "" {
				msg = fmt.Sprintf("Blocked by active %s sanction: %s", sanction.Kind, sanction.Reason)
			}
			return IMCheckResult{
				Allowed:     false,
				HTTPStatus:  403,
				ReasonCode:  "member_sanctioned_" + sanction.Kind,
				Explanation: msg,
				RuleID:      sanction.ID,
			}, nil
		}
	}
	return IMCheckResult{Allowed: true}, nil
}
