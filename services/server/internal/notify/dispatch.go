package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"tinadec.dev/denv/server/internal/protocol"
)

var mentionHandleRegex = regexp.MustCompile(`@([a-zA-Z0-9_.-]{2,32})`)

type dispatchTarget struct {
	Kind           string // "mention", "approval", "work_assigned", "work_due_soon"
	ChannelID      string
	UserID         string
	ConversationID string
	MessageID      string
	MessageSeq     int64
	ThreadRootID   string
	ApprovalID     string
	WorkItemID     string
	RiskLevel      protocol.ApprovalRiskLevel
	Title          string
	BodyPreview    string
	Delay          time.Duration
}

// OnMessageCreated implements im.DomainHooks.
// Enforces per-user conversation notification_pref:
// - "muted": skip both WebPush and delayed email
// - "mentions": notify only mentioned users (WebPush + delayed email)
// - "all": mentioned users get WebPush + delayed email; other readable members get WebPush only
func (s *Service) OnMessageCreated(ctx context.Context, msg protocol.MessageDto) {
	if msg.RecalledAt != nil {
		return
	}
	mentioned := s.extractMentionedUsers(ctx, msg)
	mentionedSet := make(map[string]struct{}, len(mentioned))
	for _, uid := range mentioned {
		if uid != "" {
			mentionedSet[uid] = struct{}{}
		}
	}
	conv, err := s.store.GetConversation(ctx, msg.ChannelID, msg.ConversationID, msg.SenderID)
	if err != nil {
		return
	}
	rootID := msg.ID
	if msg.ThreadRootID != nil && strings.TrimSpace(*msg.ThreadRootID) != "" {
		rootID = strings.TrimSpace(*msg.ThreadRootID)
	}
	preview := truncatePreview(msg.BodyText, 160)

	notified := make(map[string]struct{}, len(mentioned))
	dispatchForUser := func(uid, kind, title string, skipEmail bool) {
		if uid == "" || uid == msg.SenderID {
			return
		}
		if _, dup := notified[uid]; dup {
			return
		}
		pref, pErr := s.store.GetConversationNotificationPref(ctx, msg.ConversationID, protocol.PrincipalKindUser, uid)
		if pErr == nil {
			if pref == "muted" {
				return
			}
			if kind == "message" && pref != "all" {
				return
			}
		}
		canRead, rErr := s.eval.CanReadConversation(ctx, msg.ChannelID, uid, conv)
		if rErr != nil || !canRead {
			return
		}
		notified[uid] = struct{}{}
		target := dispatchTarget{
			Kind:           kind,
			ChannelID:      msg.ChannelID,
			UserID:         uid,
			ConversationID: msg.ConversationID,
			MessageID:      msg.ID,
			MessageSeq:     msg.Seq,
			ThreadRootID:   rootID,
			Title:          title,
			BodyPreview:    preview,
			Delay:          s.cfg.MentionEmailDelay,
		}
		if skipEmail {
			// Tier 1 + Tier 2 only (do not flood email inboxes for non-mention "all" messages).
			if target.ConversationID != "" && s.isFocused(target.ChannelID, target.UserID, target.ConversationID) {
				return
			}
			pushCtx := ctx
			if pushCtx == nil {
				pushCtx = context.Background()
			}
			s.dispatchWebPush(pushCtx, target.ChannelID, target.UserID, webPushPayload{
				Type:           target.Kind,
				ChannelID:      target.ChannelID,
				ConversationID: target.ConversationID,
				MessageID:      target.MessageID,
				Title:          target.Title,
				Body:           target.BodyPreview,
				CreatedAt:      s.clock(),
			})
			return
		}
		s.dispatchThreeTier(ctx, target)
	}

	for _, uid := range mentioned {
		dispatchForUser(uid, "mention", "You were mentioned in "+conv.Title, false)
	}

	members, mErr := s.store.ListChannelMembers(ctx, msg.ChannelID)
	if mErr != nil {
		return
	}
	for _, m := range members {
		if _, already := mentionedSet[m.UserID]; already {
			continue
		}
		dispatchForUser(m.UserID, "message", "New message in "+conv.Title, true)
	}
}

// OnApprovalRequested implements work.DomainHooks.
func (s *Service) OnApprovalRequested(ctx context.Context, approval protocol.ApprovalRequestDto) {
	if approval.Status != protocol.ApprovalStatusValuePending {
		return
	}
	seen := make(map[string]struct{}, len(approval.EligibleApproverIds))
	for _, uid := range approval.EligibleApproverIds {
		uid = strings.TrimSpace(uid)
		if uid == "" {
			continue
		}
		if _, dup := seen[uid]; dup {
			continue
		}
		seen[uid] = struct{}{}

		workID := ""
		if approval.WorkItemID != nil {
			workID = *approval.WorkItemID
		}
		s.dispatchThreeTier(ctx, dispatchTarget{
			Kind:           "approval",
			ChannelID:      approval.ChannelID,
			UserID:         uid,
			ConversationID: approval.ConversationID,
			ApprovalID:     approval.ID,
			WorkItemID:     workID,
			RiskLevel:      approval.RiskLevel,
			Title:          fmt.Sprintf("[Approval Required - %s] %s", approval.RiskLevel, approval.ToolName),
			BodyPreview:    fmt.Sprintf("Tool %s requires your %s-risk approval in Denv.", approval.ToolName, approval.RiskLevel),
			Delay:          s.cfg.ApprovalEmailDelay,
		})
	}
}

// OnWorkItemChanged implements work.DomainHooks (notifies newly assigned users & due-soon items).
func (s *Service) OnWorkItemChanged(ctx context.Context, item protocol.WorkItemDto, _ bool, _ *string) {
	if item.Status == protocol.WorkItemStatusDone || item.Status == protocol.WorkItemStatusCancelled {
		return
	}
	convID := ""
	if item.SourceConversationID != nil {
		convID = strings.TrimSpace(*item.SourceConversationID)
	}

	if item.AssigneeKind != nil && *item.AssigneeKind == protocol.PrincipalKindUser && item.AssigneeID != nil {
		assignee := strings.TrimSpace(*item.AssigneeID)
		if assignee != "" {
			dedupKey := fmt.Sprintf("assign:%s:%s:%s", item.ChannelID, item.ID, assignee)
			if s.markOnce(dedupKey) {
				s.dispatchThreeTier(ctx, dispatchTarget{
					Kind:           "work_assigned",
					ChannelID:      item.ChannelID,
					UserID:         assignee,
					ConversationID: convID,
					WorkItemID:     item.ID,
					Title:          "Assigned Task: " + item.Title,
					BodyPreview:    fmt.Sprintf("You were assigned work item %q (status: %s).", item.Title, item.Status),
					Delay:          s.cfg.MentionEmailDelay,
				})
			}
		}
	}

	if item.DueAt != nil {
		nowMs := s.clock()
		deadline := nowMs + s.cfg.WorkDueSoonThreshold.Milliseconds()
		if *item.DueAt > nowMs && *item.DueAt <= deadline {
			s.notifyWorkItemDueSoon(ctx, item.ChannelID, item.ID, item.Title, *item.DueAt, item.AssigneeKind, item.AssigneeID, item.ReviewerUserID, convID)
		}
	}
}

// OnPresenceChanged implements gateway.PresenceHook (cancels delayed emails when user focuses the conversation).
func (s *Service) OnPresenceChanged(_ context.Context, channelID, userID string, isOnline bool, activeConvID string) {
	if !isOnline || strings.TrimSpace(activeConvID) == "" {
		return
	}
	s.cancelTimersForFocus(channelID, userID, activeConvID)
}

// SweepDueSoonWorkItems checks for work items due within WorkDueSoonThreshold (< 4h default)
// and dispatches notifications once per (workItemID, dueAt).
func (s *Service) SweepDueSoonWorkItems(ctx context.Context) error {
	nowMs := s.clock()
	deadlineMs := nowMs + s.cfg.WorkDueSoonThreshold.Milliseconds()
	rows, err := s.listDueSoonWorkItems(ctx, nowMs, deadlineMs)
	if err != nil {
		return err
	}
	for _, r := range rows {
		uk := protocol.PrincipalKindUser
		aid := r.AssigneeID
		convID := ""
		if r.SourceConvID != nil {
			convID = *r.SourceConvID
		}
		s.notifyWorkItemDueSoon(ctx, r.ChannelID, r.ID, r.Title, r.DueAt, &uk, &aid, r.ReviewerUserID, convID)
	}
	return nil
}

func (s *Service) notifyWorkItemDueSoon(
	ctx context.Context,
	channelID, workItemID, title string,
	dueAt int64,
	assigneeKind *protocol.PrincipalKind,
	assigneeID, reviewerID *string,
	convID string,
) {
	recipients := make([]string, 0, 2)
	if assigneeKind != nil && *assigneeKind == protocol.PrincipalKindUser && assigneeID != nil && strings.TrimSpace(*assigneeID) != "" {
		recipients = append(recipients, strings.TrimSpace(*assigneeID))
	}
	if reviewerID != nil && strings.TrimSpace(*reviewerID) != "" && (len(recipients) == 0 || recipients[0] != strings.TrimSpace(*reviewerID)) {
		recipients = append(recipients, strings.TrimSpace(*reviewerID))
	}
	for _, uid := range recipients {
		dedupKey := fmt.Sprintf("duesoon:%s:%s:%s:%d", channelID, workItemID, uid, dueAt)
		if !s.markOnce(dedupKey) {
			continue
		}
		s.dispatchThreeTier(ctx, dispatchTarget{
			Kind:           "work_due_soon",
			ChannelID:      channelID,
			UserID:         uid,
			ConversationID: convID,
			WorkItemID:     workItemID,
			Title:          "Work Item Due Soon: " + title,
			BodyPreview:    fmt.Sprintf("Task %q is due soon (within %s).", title, s.cfg.WorkDueSoonThreshold),
			Delay:          s.cfg.MentionEmailDelay,
		})
	}
}

func (s *Service) markOnce(key string) bool {
	s.dedupMu.Lock()
	defer s.dedupMu.Unlock()
	if _, exists := s.notifiedSet[key]; exists {
		return false
	}
	s.notifiedSet[key] = struct{}{}
	return true
}

func (s *Service) extractMentionedUsers(ctx context.Context, msg protocol.MessageDto) []string {
	seen := make(map[string]struct{})
	var out []string
	add := func(uid string) {
		uid = strings.TrimSpace(uid)
		if uid == "" {
			return
		}
		if _, ok := seen[uid]; ok {
			return
		}
		seen[uid] = struct{}{}
		out = append(out, uid)
	}

	if rawMentions, ok := msg.PayloadJSON["mentions"]; ok && len(rawMentions) > 0 {
		var mentions []protocol.MessageMentionDto
		if json.Unmarshal(rawMentions, &mentions) == nil {
			for _, m := range mentions {
				if m.Kind == protocol.PrincipalKindUser {
					add(m.ID)
				}
			}
		}
	}

	matches := mentionHandleRegex.FindAllStringSubmatch(msg.BodyText, -1)
	if len(matches) > 0 {
		members, err := s.store.ListChannelMembers(ctx, msg.ChannelID)
		if err == nil {
			byHandle := make(map[string]string, len(members))
			for _, m := range members {
				if m.Handle != "" {
					byHandle[strings.ToLower(m.Handle)] = m.UserID
				}
			}
			for _, match := range matches {
				if len(match) < 2 {
					continue
				}
				if uid, ok := byHandle[strings.ToLower(match[1])]; ok {
					add(uid)
				}
			}
		}
	}
	return out
}

func (s *Service) dispatchThreeTier(ctx context.Context, target dispatchTarget) {
	// Tier 1: Suppress if user is currently focused on the conversation.
	if target.ConversationID != "" && s.isFocused(target.ChannelID, target.UserID, target.ConversationID) {
		return
	}

	// Tier 2: Immediate VAPID Web Push.
	pushCtx := ctx
	if pushCtx == nil {
		pushCtx = context.Background()
	}
	s.dispatchWebPush(pushCtx, target.ChannelID, target.UserID, webPushPayload{
		Type:           target.Kind,
		ChannelID:      target.ChannelID,
		ConversationID: target.ConversationID,
		MessageID:      target.MessageID,
		ApprovalID:     target.ApprovalID,
		WorkItemID:     target.WorkItemID,
		Title:          target.Title,
		Body:           target.BodyPreview,
		CreatedAt:      s.clock(),
	})

	// Tier 3: Delayed SMTP fallback.
	s.scheduleDelayedEmail(target)
}

func (s *Service) scheduleDelayedEmail(target dispatchTarget) {
	delay := target.Delay
	if delay <= 0 {
		delay = s.cfg.MentionEmailDelay
	}
	targetID := target.MessageID
	if targetID == "" {
		targetID = target.ApprovalID
	}
	if targetID == "" {
		targetID = target.WorkItemID
	}
	timerKey := fmt.Sprintf("%s:%s:%s:%s", target.Kind, target.ChannelID, target.UserID, targetID)

	timerCtx, cancel := context.WithCancel(context.Background())

	s.timersMu.Lock()
	if old, ok := s.timers[timerKey]; ok {
		if old.timer != nil {
			old.timer.Stop()
		}
		if old.cancel != nil {
			old.cancel()
		}
	}
	entry := &pendingEmailTimer{
		channelID: target.ChannelID,
		userID:    target.UserID,
		convID:    target.ConversationID,
		cancel:    cancel,
	}
	entry.timer = time.AfterFunc(delay, func() {
		defer cancel()
		s.timersMu.Lock()
		cur := s.timers[timerKey]
		if cur == entry {
			delete(s.timers, timerKey)
		}
		s.timersMu.Unlock()

		if timerCtx.Err() != nil {
			return
		}
		s.executeDelayedEmail(timerCtx, target)
	})
	s.timers[timerKey] = entry
	s.timersMu.Unlock()
}

func (s *Service) cancelTimersForFocus(channelID, userID, convID string) {
	s.timersMu.Lock()
	defer s.timersMu.Unlock()
	for k, pt := range s.timers {
		if pt.channelID == channelID && pt.userID == userID && pt.convID == convID {
			if pt.timer != nil {
				pt.timer.Stop()
			}
			if pt.cancel != nil {
				pt.cancel()
			}
			delete(s.timers, k)
		}
	}
}

func (s *Service) executeDelayedEmail(ctx context.Context, target dispatchTarget) {
	if target.ConversationID != "" && s.isFocused(target.ChannelID, target.UserID, target.ConversationID) {
		return
	}

	// Re-check DB state before sending delayed email.
	switch target.Kind {
	case "mention":
		if target.ConversationID != "" {
			if pref, pErr := s.store.GetConversationNotificationPref(ctx, target.ConversationID, protocol.PrincipalKindUser, target.UserID); pErr == nil && pref == "muted" {
				return
			}
			if target.MessageSeq > 0 {
				conv, err := s.store.GetConversation(ctx, target.ChannelID, target.ConversationID, target.UserID)
				if err == nil && conv.ReadSeq >= target.MessageSeq {
					return
				}
			}
		}
	case "approval":
		if target.ApprovalID != "" {
			apr, err := s.store.GetApprovalRequest(ctx, target.ChannelID, target.ApprovalID)
			if err == nil && apr.Status != protocol.ApprovalStatusValuePending {
				return
			}
		}
	case "work_assigned", "work_due_soon":
		if target.WorkItemID != "" {
			it, err := s.store.GetWorkItem(ctx, target.ChannelID, target.WorkItemID)
			if err == nil && (it.Status == protocol.WorkItemStatusDone || it.Status == protocol.WorkItemStatusCancelled) {
				return
			}
		}
	}

	settings, err := s.getEmailSettings(ctx, target.ChannelID)
	if err != nil || strings.TrimSpace(settings.SMTPHost) == "" {
		return
	}

	toAddr, err := s.resolveUserEmail(ctx, target.ChannelID, target.UserID)
	if err != nil || strings.TrimSpace(toAddr) == "" {
		return
	}

	domain := s.replyDomainFor(settings)
	refID := target.MessageID
	if refID == "" {
		refID = target.ApprovalID
	}
	if refID == "" {
		refID = target.WorkItemID
	}
	if refID == "" {
		refID = protocol.NewID("ntf_")
	}

	convForHeader := target.ConversationID
	if convForHeader == "" {
		convForHeader = "cnv_general"
	}
	msgIDVal := fmt.Sprintf("denv.%s.%s@%s", convForHeader, refID, domain)

	tok, err := s.mintReplyToken(ctx, replyTokenPayload{
		UserID:         target.UserID,
		ChannelID:      target.ChannelID,
		ConversationID: target.ConversationID,
		ThreadRootID:   target.ThreadRootID,
		ReplyToID:      target.MessageID,
		ApprovalID:     target.ApprovalID,
		WorkItemID:     target.WorkItemID,
		Kind:           target.Kind,
	})
	if err != nil {
		return
	}
	replyToAddr := fmt.Sprintf("reply+%s@%s", tok, domain)

	var body strings.Builder
	body.WriteString(target.BodyPreview)
	body.WriteString("\n\n")
	if target.Kind == "approval" {
		body.WriteString("Security Notice: High-risk approval decisions CANNOT be made by replying to this email. Please open the Denv web or desktop client to review and decide.\n")
	} else {
		body.WriteString("Reply directly to this email to post a threaded reply in TinadecDenv.\n")
	}
	if strings.TrimSpace(s.cfg.PublicURL) != "" {
		body.WriteString("Open in Denv: ")
		body.WriteString(strings.TrimRight(s.cfg.PublicURL, "/"))
		body.WriteString("\n")
	}

	_ = s.sendEmail(ctx, settings, toAddr, "[TinadecDenv] "+target.Title, body.String(), replyToAddr, msgIDVal, "")
}

func (s *Service) runDueSoonLoop(ctx context.Context) {
	ticker := time.NewTicker(s.cfg.DueSoonSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = s.SweepDueSoonWorkItems(ctx)
		}
	}
}

func truncatePreview(s string, max int) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "..."
}
