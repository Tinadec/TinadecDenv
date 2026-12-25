package im

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

func (s *Service) companionRouter() CompanionRouter {
	s.wiringMu.RLock()
	defer s.wiringMu.RUnlock()
	return s.companions
}

func mentionsName(body, name string) bool {
	if name == "" {
		return false
	}
	word := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' }
	needle := "@" + strings.ToLower(name)
	for {
		before, after, found := strings.Cut(body, needle)
		if !found {
			return false
		}
		left, _ := utf8.DecodeLastRuneInString(before)
		right, _ := utf8.DecodeRuneInString(after)
		if !word(left) && !word(right) {
			return true
		}
		body = after
	}
}

func permitsTarget(p store.DispatchPolicy, direct bool, runtime, id string) bool {
	kind := "agent"
	if runtime == store.RuntimeOffice {
		kind = "companion"
	}
	member := p.Members[id] == kind
	if direct && !member {
		return false
	}
	return p.Mode == "all" || (p.Mode == "allowlist" && (member || slices.Contains(p.Allowed, id)))
}

func (s *Service) resolveClientTargets(ctx context.Context, conv protocol.ConversationDto, input SendMessageInput, validate func(protocol.AgentProfileDto) error) ([]store.Dispatch, error) {
	var ids []string
	if raw := input.PayloadJSON["mentioned_ids"]; len(raw) != 0 {
		if err := json.Unmarshal(raw, &ids); err != nil {
			return nil, ErrValidation
		}
	}
	for _, mention := range input.Mentions {
		if mention.Kind == protocol.PrincipalKindAgent {
			ids = append(ids, mention.ID)
		}
	}
	direct := conv.Kind == protocol.ConversationKindAgentDM
	if !direct && len(ids) == 0 && !strings.Contains(input.BodyText, "@") {
		return nil, nil
	}
	p, err := s.store.Dispatches().Policy(ctx, conv)
	if err != nil {
		return nil, err
	}
	var candidates []store.Dispatch
	if router := s.companionRouter(); router != nil && strings.TrimSpace(input.BodyText) != "" {
		candidates, err = router.ListOfficeTargets(ctx, p.SpaceID)
		if err != nil {
			return nil, err
		}
	}
	agents, err := s.store.ListAgentProfiles(ctx, conv.ChannelID)
	if err != nil {
		return nil, err
	}
	workers := make(map[string]protocol.AgentProfileDto, len(agents))
	for _, ag := range agents {
		workers[ag.ID] = ag
		candidates = append(candidates, store.Dispatch{AgentDispatchDto: protocol.AgentDispatchDto{
			Runtime: store.RuntimeWorker, TargetID: ag.ID, TargetName: ag.DisplayName,
		}})
	}
	var targets []store.Dispatch
	seen := make(map[string]bool)
	matchedNames := make(map[string]bool)
	body := strings.ToLower(input.BodyText)
	for _, d := range candidates {
		id := d.TargetID
		matched := slices.Contains(ids, id) || (direct && p.Members[id] != "")
		// Structured mentions are authoritative when display names collide.
		if !direct && len(ids) == 0 {
			for _, alias := range []string{id, d.TargetName, workers[id].Handle} {
				if !mentionsName(body, alias) {
					continue
				}
				key := strings.ToLower(alias)
				if matchedNames[key] {
					return nil, newIMError(409, "ambiguous_agent", "select an agent by ID", nil)
				}
				matchedNames[key], matched = true, true
				break
			}
		}
		if !matched {
			continue
		}
		if seen[id] {
			return nil, newIMError(409, "ambiguous_agent", "multiple agents have this ID", nil)
		}
		seen[id] = true
		if !permitsTarget(p, direct, d.Runtime, id) {
			return nil, ErrForbidden
		}
		if d.Disabled {
			return nil, ErrAgentDisabled
		}
		if d.Runtime == store.RuntimeWorker {
			if err := validate(workers[id]); err != nil {
				return nil, err
			}
		} else {
			targets = append(targets, d)
		}
	}
	for _, m := range input.Mentions {
		if m.Kind == protocol.PrincipalKindAgent && !seen[m.ID] {
			return nil, ErrAgentNotFound
		}
	}
	if direct && len(seen) == 0 && strings.TrimSpace(input.BodyText) != "" {
		return nil, ErrAgentNotFound
	}
	return targets, nil
}

func (s *Service) replayMessage(ctx context.Context, dto protocol.MessageDto, kind protocol.MessageKind, input SendMessageInput) (protocol.MessageDto, bool, error) {
	if !messageSendDigestMatches(dto, kind, input.BodyText, input.ThreadRootID, input.ReplyToID, input.Attachments) {
		return protocol.MessageDto{}, false, newIMError(409, "client_msg_id_conflict", "client_msg_id already used with different message content", nil)
	}
	dto.Dispatches, _ = s.store.Dispatches().List(ctx, dto.ChannelID, dto.ID)
	return dto, true, nil
}

func (s *Service) attachMessageDetails(ctx context.Context, channelID string, messages []protocol.MessageDto) error {
	index := make(map[string]int, len(messages))
	ids := make([]string, 0, len(messages))
	for i, msg := range messages {
		if msg.RecalledAt == nil {
			index[msg.ID] = i
			ids = append(ids, msg.ID)
		}
	}
	items, err := s.store.Dispatches().List(ctx, channelID, ids...)
	if err != nil {
		return err
	}
	for _, d := range items {
		msg := &messages[index[d.MessageID]]
		msg.Dispatches = append(msg.Dispatches, d)
	}
	reactions, err := s.store.ListMessageReactions(ctx, channelID, ids)
	if err != nil {
		return err
	}
	for i := range messages {
		msg := &messages[i]
		delete(msg.PayloadJSON, "reactions")
		if users := reactions[msg.ID]; len(users) > 0 {
			if msg.PayloadJSON == nil {
				msg.PayloadJSON = make(map[string]json.RawMessage)
			}
			msg.PayloadJSON["reactions"], err = json.Marshal(users)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) deliver(ctx context.Context, d store.Dispatch) error {
	if d.Runtime == store.RuntimeWorker {
		// The execution may have committed just before a crash. Worker reconnect
		// already replays queued executions, so never allocate a second task here.
		if _, err := s.store.GetTaskExecution(ctx, d.ChannelID, d.ExecutionID); err == nil {
			return nil
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
	}
	msg, err := s.store.GetMessageByID(ctx, d.ChannelID, d.MessageID)
	if err != nil {
		return err
	}
	if msg.RecalledAt != nil {
		return newIMError(409, "message_recalled", "message was recalled", nil)
	}
	if err := s.allowWrite(ctx); err != nil {
		return err
	}
	conv, err := s.store.GetConversation(ctx, d.ChannelID, msg.ConversationID, msg.SenderID)
	if err != nil {
		return err
	}
	if msg.SenderKind == protocol.MessageSenderKindUser {
		allowed, err := s.eval.CanWriteConversation(ctx, d.ChannelID, msg.SenderID, conv)
		if err != nil {
			return err
		}
		if !allowed {
			return ErrForbidden
		}
	}
	msg.BodyText = d.Prompt
	p, err := s.store.Dispatches().Policy(ctx, conv)
	if err != nil {
		return err
	}
	if !permitsTarget(p, conv.Kind == protocol.ConversationKindAgentDM, d.Runtime, d.TargetID) {
		return ErrForbidden
	}
	if d.Runtime == store.RuntimeOffice {
		if p.SpaceID != d.SpaceID {
			return ErrForbidden
		}
		router := s.companionRouter()
		if router == nil {
			return errors.New("companion router unavailable")
		}
		return router.DeliverCompanion(ctx, d, msg, conv)
	}
	ag, err := s.store.GetAgentProfile(ctx, d.ChannelID, d.TargetID)
	if errors.Is(err, store.ErrNotFound) {
		return ErrAgentNotFound
	}
	if err != nil {
		return err
	}
	trigger := s.getAgentTrigger()
	if trigger == nil {
		return errors.New("agent trigger unavailable")
	}
	return trigger.DispatchMentionedAgent(ctx, MentionDispatchParams{
		ExecutionID: d.ExecutionID, ChannelID: d.ChannelID, ConversationID: msg.ConversationID,
		TriggerMessage: msg, Agent: ag, RequesterUserID: msg.SenderID,
		ParentExecutionID: d.ParentExecutionID, RequestedTool: d.RequestedTool, WorkspaceHint: d.WorkspaceHint,
	})
}

func (s *Service) processDispatch(ctx context.Context, id string) {
	q := s.store.Dispatches()
	d, err := q.Claim(ctx, id, s.clock())
	if errors.Is(err, sql.ErrNoRows) {
		return
	}
	if err != nil {
		log.Printf("claim dispatch %s: %v", id, err)
		return
	}
	jobCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	err = s.deliver(jobCtx, d)
	cancel()
	status, code, next := protocol.AgentDispatchStatusQueued, "", int64(0)
	now := s.clock()
	if err != nil {
		code = "dispatch_failed"
		retry := true
		var problem interface {
			ToProblemDetails(string) protocol.ProblemDetails
		}
		if errors.As(err, &problem) {
			p := problem.ToProblemDetails("")
			code = p.Code
			retry = p.Status == nil || *p.Status >= 500 || *p.Status == 429
		}
		status = protocol.AgentDispatchStatusFailed
		if code == "message_recalled" {
			status = protocol.AgentDispatchStatusCancelled
		} else if retry && (d.Attempts < 5 || code == "office_node_offline") {
			status = protocol.AgentDispatchStatusRetrying
			next = now + min(int64(1000)<<min(d.Attempts, 6), 60000)
		}
	}
	finishCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	if err := q.FinishClaim(finishCtx, d, status, code, next, now); err != nil {
		log.Printf("record dispatch %s: %v", id, err)
	}
}

func (s *Service) StartDispatchWorker(ctx context.Context) {
	s.wiringMu.Lock()
	defer s.wiringMu.Unlock()
	if s.dispatchWake != nil {
		return
	}
	s.dispatchWake = make(chan struct{}, 1)
	go s.runDispatchWorker(ctx, s.dispatchWake)
}

func (s *Service) scheduleDispatches(ctx context.Context, items []protocol.AgentDispatchDto) {
	s.wiringMu.RLock()
	wake := s.dispatchWake
	s.wiringMu.RUnlock()
	if wake == nil {
		// Embedded callers can use the IM service without a background worker.
		for _, d := range items {
			s.processDispatch(ctx, d.ID)
		}
		return
	}
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (s *Service) runDispatchWorker(ctx context.Context, wake <-chan struct{}) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	slots := make(chan struct{}, 4)
	var jobs sync.WaitGroup
	defer jobs.Wait()
	for ctx.Err() == nil {
		ids, err := s.store.Dispatches().Due(ctx, s.clock())
		if err != nil {
			log.Printf("load pending dispatches: %v", err)
		}
		for _, id := range ids {
			if ctx.Err() != nil {
				return
			}
			slots <- struct{}{}
			jobs.Add(1)
			go func() {
				defer jobs.Done()
				defer func() { <-slots }()
				s.processDispatch(ctx, id)
			}()
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-ticker.C:
		}
	}
}

func (s *Service) MessageDispatches(ctx context.Context, channelID, actorID, messageID, retryID string) (protocol.AgentDispatchList, error) {
	var result protocol.AgentDispatchList
	msg, err := s.GetMessageByID(ctx, channelID, messageID)
	if err != nil {
		return result, err
	}
	conv, err := s.store.GetConversation(ctx, channelID, msg.ConversationID, actorID)
	if err != nil {
		return result, err
	}
	allowed, err := s.eval.CanReadConversation(ctx, channelID, actorID, conv)
	if err != nil {
		return result, err
	}
	if !allowed || msg.RecalledAt != nil {
		return result, ErrForbidden
	}
	q := s.store.Dispatches()
	result.Items = msg.Dispatches
	if retryID == "" {
		return result, nil
	}
	if msg.SenderID != actorID || msg.SenderKind != protocol.MessageSenderKindUser {
		return result, ErrForbidden
	}
	allowed, err = s.eval.CanWriteConversation(ctx, channelID, actorID, conv)
	if err != nil {
		return result, err
	}
	if !allowed {
		return result, ErrForbidden
	}
	for _, d := range result.Items {
		if d.ID != retryID {
			continue
		}
		if d.Status != protocol.AgentDispatchStatusFailed {
			return result, newIMError(409, "dispatch_not_failed", "only failed dispatches can be retried", nil)
		}
		if err := s.allowWrite(ctx); err != nil {
			return result, err
		}
		if err := q.Retry(ctx, d, s.clock()); err != nil {
			if errors.Is(err, store.ErrConflict) {
				return result, newIMError(409, "dispatch_not_failed", "dispatch already retried", nil)
			}
			return result, err
		}
		s.scheduleDispatches(ctx, []protocol.AgentDispatchDto{d})
		result.Items, err = q.List(ctx, channelID, messageID)
		return result, err
	}
	return result, newIMError(404, "dispatch_not_found", "dispatch not found", nil)
}
