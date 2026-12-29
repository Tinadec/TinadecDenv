package officebridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"tinadec.dev/denv/server/internal/protocol"
)

const (
	DefaultSSEReplayBufferSize = 256
	DefaultSSESubscriberBuffer = 64
	DefaultSSESlowDropLimit    = 32
	cancelledDispatchTTLMs     = int64(10 * 60 * 1000)
	maxCancelledDispatches     = 2048
)

// SessionValidator verifies that a user's session is still active (unexpired, unrevoked,
// and matching session_version). Wired by shared/auth_middleware (Pillar 7.1 + 5.1).
type SessionValidator func(ctx context.Context, userID, sessionID string, sessionVersion int) error

// SpaceMemberChecker verifies live channel/space membership & RBAC for a user before subscribing.
type SpaceMemberChecker func(ctx context.Context, channelID, spaceID, userID string) error

type cancelledDispatchRecord struct {
	dispatchID     string
	spaceID        string
	conversationID string
	nodeID         string
	companionID    string
	senderUserID   string
	cancelledBy    string
	cancelledAt    int64
}

// --- Hooks for Session Revocation & Live Membership Checks ---

func (s *Service) SetSessionValidator(fn SessionValidator) {
	s.hookMu.Lock()
	s.sessionValidator = fn
	s.hookMu.Unlock()
}

func (s *Service) getSessionValidator() SessionValidator {
	s.hookMu.RLock()
	fn := s.sessionValidator
	s.hookMu.RUnlock()
	return fn
}

func (s *Service) SetSpaceMemberChecker(fn SpaceMemberChecker) {
	s.hookMu.Lock()
	s.spaceMemberChecker = fn
	s.hookMu.Unlock()
}

func (s *Service) getSpaceMemberChecker() SpaceMemberChecker {
	s.hookMu.RLock()
	fn := s.spaceMemberChecker
	s.hookMu.RUnlock()
	return fn
}

// ValidateActiveSession invokes the configured SessionValidator (if any).
func (s *Service) ValidateActiveSession(ctx context.Context, userID, sessionID string, sessionVersion int) error {
	if fn := s.getSessionValidator(); fn != nil {
		if err := fn(ctx, userID, sessionID, sessionVersion); err != nil {
			return ErrSessionRevoked
		}
	}
	return nil
}

// ValidateSpaceMember invokes the configured SpaceMemberChecker (if any) in addition to space/channel checks.
func (s *Service) ValidateSpaceMember(ctx context.Context, channelID, spaceID, userID string) error {
	if spaceID != "" {
		if err := s.cfg.Store.ValidateSpaceBelongsToChannel(ctx, channelID, spaceID); err != nil {
			return err
		}
	}
	if fn := s.getSpaceMemberChecker(); fn != nil {
		if err := fn(ctx, channelID, spaceID, userID); err != nil {
			return ErrSpaceAccessDenied
		}
	}
	return nil
}

// --- Session-Bound Single-Use SSE Tickets (Pillar 5.1 + 7.1) ---

func (s *Service) IssueSSETicketWithSession(channelID, userID, spaceID, sessionID string, sessionVersion int, scope string) SSETicketDto {
	nowMs := s.cfg.Clock()
	expiresAt := nowMs + s.cfg.SSETicketTTL.Milliseconds()
	ticket := "sst_" + randomHex(24)
	jti := "jti_" + randomHex(16)
	scope = strings.TrimSpace(scope)
	if scope == "" {
		scope = "office_bridge:events"
	}

	s.ticketMu.Lock()
	for k, rec := range s.sseTickets {
		if rec.ExpiresAt <= nowMs {
			delete(s.sseTickets, k)
		}
	}
	s.sseTickets[ticket] = sseTicketRecord{
		Ticket:         ticket,
		JTI:            jti,
		ChannelID:      strings.TrimSpace(channelID),
		UserID:         strings.TrimSpace(userID),
		SpaceID:        strings.TrimSpace(spaceID),
		SessionID:      strings.TrimSpace(sessionID),
		SessionVersion: sessionVersion,
		Scope:          scope,
		ExpiresAt:      expiresAt,
	}
	s.ticketMu.Unlock()

	q := url.Values{}
	q.Set("ticket", ticket)
	if spaceID != "" {
		q.Set("space_id", spaceID)
	}
	return SSETicketDto{
		Ticket:    ticket,
		JTI:       jti,
		UserID:    strings.TrimSpace(userID),
		SpaceID:   strings.TrimSpace(spaceID),
		SessionID: strings.TrimSpace(sessionID),
		Scope:     scope,
		ExpiresAt: expiresAt,
		EventsURL: "/api/v1/office-bridge/events?" + q.Encode(),
	}
}

func (s *Service) ConsumeSSETicketRecord(ticket string) (SSETicketInfo, error) {
	ticket = strings.TrimSpace(ticket)
	if ticket == "" {
		return SSETicketInfo{}, ErrInvalidSSETicket
	}
	nowMs := s.cfg.Clock()
	s.ticketMu.Lock()
	rec, ok := s.sseTickets[ticket]
	if ok {
		delete(s.sseTickets, ticket) // Single-use!
	}
	s.ticketMu.Unlock()

	if !ok || rec.ExpiresAt <= nowMs {
		return SSETicketInfo{}, ErrInvalidSSETicket
	}
	return SSETicketInfo{
		JTI:            rec.JTI,
		ChannelID:      rec.ChannelID,
		UserID:         rec.UserID,
		SpaceID:        rec.SpaceID,
		SessionID:      rec.SessionID,
		SessionVersion: rec.SessionVersion,
		Scope:          rec.Scope,
		ExpiresAt:      rec.ExpiresAt,
	}, nil
}

// --- Tenant-Isolated SSE Subscription, Bounded Last-Event-ID Replay & Slow-Client Backpressure ---

type SSESubscribeOptions struct {
	SpaceIDs    []string
	UserID      string
	SessionID   string
	LastEventID string
}

// SubscribeEventsForSpacesWithOptions subscribes to verified spaces with optional bounded
// Last-Event-ID replay and session/user binding for instant eviction on session revocation.
func (s *Service) SubscribeEventsForSpacesWithOptions(opts SSESubscribeOptions) (<-chan SSEEvent, func()) {
	allowed := make(map[string]struct{}, len(opts.SpaceIDs))
	for _, sid := range opts.SpaceIDs {
		if trimmed := strings.TrimSpace(sid); trimmed != "" {
			allowed[trimmed] = struct{}{}
		}
	}
	bufSize := s.cfg.SSESubscriberBuffer
	if bufSize <= 0 {
		bufSize = DefaultSSESubscriberBuffer
	}

	replaySpace, afterSeq := parseSSELastEventID(opts.LastEventID)

	s.subMu.Lock()
	s.nextSubID++
	id := s.nextSubID
	replay := s.replaySSELocked(allowed, replaySpace, afterSeq)
	sub := &sseSubscriber{
		id:            id,
		userID:        strings.TrimSpace(opts.UserID),
		sessionID:     strings.TrimSpace(opts.SessionID),
		allowedSpaces: allowed,
		// Backfill must not use up the live reserve before the HTTP writer
		// even gets its channel. Both limits remain independent of space count.
		ch: make(chan SSEEvent, bufSize+len(replay)),
	}
	for _, ev := range replay {
		sub.ch <- ev
	}
	s.subscribers[id] = sub
	s.subMu.Unlock()

	cancel := func() {
		s.subMu.Lock()
		if existing, ok := s.subscribers[id]; ok {
			delete(s.subscribers, id)
			existing.closeLocked()
		}
		s.subMu.Unlock()
	}
	return sub.ch, cancel
}

// replaySSELocked returns at most one history window. The normal, space-bound
// cursor reads directly from the ordered history while subMu protects it.
func (s *Service) replaySSELocked(allowed map[string]struct{}, space string, after int64) []SSEEvent {
	if after <= 0 {
		return nil
	}
	limit := s.cfg.SSEReplayBufferSize
	if limit <= 0 {
		limit = DefaultSSEReplayBufferSize
	}
	history := func(id string) []SSEEvent {
		events := s.spaceReplay[id]
		start := sort.Search(len(events), func(i int) bool { return events[i].Sequence > after })
		if len(events)-start > limit {
			start = len(events) - limit
		}
		return events[start:]
	}
	if space != "" {
		if _, ok := allowed[space]; !ok {
			return nil
		}
		return history(space)
	}
	// Legacy numeric cursors can span spaces. Bound temporary storage as
	// well as the final channel, and never include an unverified space.
	spaces := make([]string, 0, len(allowed))
	for id := range allowed {
		spaces = append(spaces, id)
	}
	sort.Strings(spaces)
	var replay []SSEEvent
	for _, id := range spaces {
		rows := history(id)
		room := limit - len(replay)
		if len(rows) > room {
			rows = rows[len(rows)-room:]
		}
		replay = append(replay, rows...)
		if len(replay) == limit {
			break
		}
	}
	return replay
}

func (sub *sseSubscriber) closeLocked() {
	if !sub.closed {
		sub.closed = true
		close(sub.ch)
	}
}

// Closing a buffered channel alone still delivers its entire backlog.
// Explicit eviction must discard queued history and live events as well.
// A normal slow-reader disconnect can still drain its ordered prefix.
func (sub *sseSubscriber) evictLocked() {
	sub.closeLocked()
	for range sub.ch {
	}
}

// EvictSSESession immediately closes all live SSE streams bound to sessionID and invalidates
// any unconsumed SSE tickets for that session.
func (s *Service) EvictSSESession(sessionID string) int {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return 0
	}
	s.ticketMu.Lock()
	for k, rec := range s.sseTickets {
		if rec.SessionID == sessionID {
			delete(s.sseTickets, k)
		}
	}
	s.ticketMu.Unlock()

	evicted := 0
	s.subMu.Lock()
	for id, sub := range s.subscribers {
		if sub.sessionID == sessionID {
			delete(s.subscribers, id)
			sub.evictLocked()
			evicted++
		}
	}
	s.subMu.Unlock()
	return evicted
}

// EvictSSEUser immediately closes all live SSE streams bound to userID and invalidates
// any unconsumed SSE tickets for that user.
func (s *Service) EvictSSEUser(userID string) int {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return 0
	}
	s.ticketMu.Lock()
	for k, rec := range s.sseTickets {
		if rec.UserID == userID {
			delete(s.sseTickets, k)
		}
	}
	s.ticketMu.Unlock()

	evicted := 0
	s.subMu.Lock()
	for id, sub := range s.subscribers {
		if sub.userID == userID {
			delete(s.subscribers, id)
			sub.evictLocked()
			evicted++
		}
	}
	s.subMu.Unlock()
	return evicted
}

func isRebuildableSSEEvent(eventName string) bool {
	return eventName == "office.chat_delta" || eventName == "office.chat_thinking"
}

func formatSSEEventID(spaceID string, seq int64) string {
	return fmt.Sprintf("evt_%s_%d", spaceID, seq)
}

func parseSSELastEventID(raw string) (spaceID string, seq int64) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", 0
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
		return "", n
	}
	if !strings.HasPrefix(raw, "evt_") {
		return "", 0
	}
	rest := strings.TrimPrefix(raw, "evt_")
	lastUnderscore := strings.LastIndexByte(rest, '_')
	if lastUnderscore <= 0 || lastUnderscore >= len(rest)-1 {
		return "", 0
	}
	n, err := strconv.ParseInt(rest[lastUnderscore+1:], 10, 64)
	if err != nil || n <= 0 {
		return "", 0
	}
	return rest[:lastUnderscore], n
}

func (s *Service) publishSSETagged(spaceID, conversationID, dispatchID, eventName string, data any) {
	spaceID = strings.TrimSpace(spaceID)
	if spaceID == "" {
		return
	}
	nowMs := s.cfg.Clock()
	replayCap := s.cfg.SSEReplayBufferSize
	if replayCap <= 0 {
		replayCap = DefaultSSEReplayBufferSize
	}
	slowLimit := s.cfg.SSESlowDropLimit
	if slowLimit <= 0 {
		slowLimit = DefaultSSESlowDropLimit
	}
	rebuildable := isRebuildableSSEEvent(eventName)

	s.subMu.Lock()
	seq := s.spaceSeq[spaceID] + 1
	s.spaceSeq[spaceID] = seq
	ev := SSEEvent{
		EventID:        formatSSEEventID(spaceID, seq),
		Sequence:       seq,
		Event:          eventName,
		SpaceID:        spaceID,
		ConversationID: strings.TrimSpace(conversationID),
		DispatchID:     strings.TrimSpace(dispatchID),
		Data:           data,
		TS:             nowMs,
	}

	buf := append(s.spaceReplay[spaceID], ev)
	if len(buf) > replayCap {
		// A front slice alone retains evicted payloads in the backing array.
		clear(buf[:len(buf)-replayCap])
		buf = buf[len(buf)-replayCap:]
	}
	s.spaceReplay[spaceID] = buf

	for id, sub := range s.subscribers {
		if len(sub.allowedSpaces) == 0 || sub.closed {
			continue
		}
		if _, ok := sub.allowedSpaces[spaceID]; !ok {
			continue
		}
		// Instantiate lazily after appending to replay. The replay buffer
		// keeps the typed data, never a second full copy of large payloads.
		if ev.frame == nil {
			ev.frame = new(liveSSEFrame)
		}
		select {
		case sub.ch <- ev:
			sub.droppedDeltas = 0
		default:
			if rebuildable {
				// Drop rebuildable delta/thinking frame for slow client; disconnect if persistently stalled.
				sub.droppedDeltas++
				if sub.droppedDeltas >= slowLimit {
					delete(s.subscribers, id)
					sub.closeLocked()
				}
			} else {
				// Never silently drop critical state transitions; disconnect slow client to force Last-Event-ID resync.
				delete(s.subscribers, id)
				sub.closeLocked()
			}
		}
	}
	s.subMu.Unlock()
}

type sseTags struct {
	SpaceID  string `json:"space_id"`
	EventID  string `json:"event_id"`
	Sequence int64  `json:"sequence"`
	TS       int64  `json:"ts"`
}

// MarshalSSEEventData encodes ev.Data as a JSON object guaranteed to carry authoritative
// space_id, event_id, sequence, ts, and (when present) conversation_id and dispatch_id.
func MarshalSSEEventData(ev SSEEvent) ([]byte, error) {
	// Ordinary tokens already have typed payloads. Tag a value copy and encode
	// it directly instead of converting every token to a map and back.
	tags := sseTags{ev.SpaceID, ev.EventID, ev.Sequence, ev.TS}
	var obj map[string]any
	switch p := ev.Data.(type) {
	case ChatDeltaPayload:
		if ev.ConversationID != "" {
			p.ConversationID = ev.ConversationID
		}
		if ev.DispatchID != "" {
			p.DispatchID = ev.DispatchID
		}
		return json.Marshal(struct {
			ChatDeltaPayload
			sseTags
		}{p, tags})
	case protocol.SessionDeltaPayload:
		if ev.DispatchID != "" {
			p.DispatchID = ev.DispatchID
		}
		return json.Marshal(struct {
			protocol.SessionDeltaPayload
			sseTags
			ConversationID string `json:"conversation_id,omitempty"`
		}{p, tags, ev.ConversationID})
	case map[string]any:
		if p == nil {
			obj = map[string]any{"payload": nil}
		} else {
			obj = make(map[string]any, len(p)+6)
			for k, v := range p {
				obj[k] = v
			}
		}
	default:
		raw, err := json.Marshal(ev.Data)
		if err != nil {
			return nil, err
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber() // Preserve integer offsets beyond the float64 exact range.
		if err := decoder.Decode(&obj); err != nil || obj == nil {
			obj = map[string]any{"payload": json.RawMessage(raw)}
		}
	}
	obj["space_id"] = ev.SpaceID
	obj["event_id"] = ev.EventID
	obj["sequence"] = ev.Sequence
	obj["ts"] = ev.TS
	if ev.ConversationID != "" {
		obj["conversation_id"] = ev.ConversationID
	}
	if ev.DispatchID != "" {
		obj["dispatch_id"] = ev.DispatchID
	}
	return json.Marshal(obj)
}

type liveSSEFrame struct {
	once sync.Once
	data []byte
	err  error
}

// WriteSSEEvent writes one complete frame. Encoding happens off the publication
// lock and is shared by live readers; transport errors stay local to each writer.
func WriteSSEEvent(w io.Writer, ev SSEEvent) error {
	frame := ev.frame
	if frame == nil {
		frame = new(liveSSEFrame)
	}
	frame.once.Do(func() {
		payload, err := MarshalSSEEventData(ev)
		if err != nil {
			frame.err = err
			return
		}
		out := make([]byte, 0, len(payload)+len(ev.EventID)+len(ev.Event)+24)
		if ev.EventID != "" {
			out = append(out, "id: "...)
			out = append(out, ev.EventID...)
			out = append(out, '\n')
		}
		out = append(out, "event: "...)
		out = append(out, ev.Event...)
		out = append(out, "\ndata: "...)
		out = append(out, payload...)
		frame.data = append(out, '\n', '\n')
	})
	if frame.err != nil {
		return frame.err
	}
	n, err := w.Write(frame.data)
	if err == nil && n != len(frame.data) {
		return io.ErrShortWrite
	}
	return err
}

// --- Plain-Text Sanitization, Strict Field Caps & Safe Workspace Path Validation ---

// SanitizePlainTextBounded strips NUL bytes and unsafe control characters (preserving \n and \t),
// enforces maxLines and maxBytes (UTF-8 safe), and appends a plain-text truncation marker if trimmed.
func SanitizePlainTextBounded(input string, maxBytes, maxLines int) (string, bool) {
	if input == "" {
		return "", false
	}
	cleaned := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r == '\r' {
			return -1
		}
		if r == 0 || (unicode.IsControl(r) && !unicode.IsSpace(r)) {
			return -1
		}
		return r
	}, input)

	truncated := false
	if maxLines > 0 {
		lines := strings.Split(cleaned, "\n")
		if len(lines) > maxLines {
			cleaned = strings.Join(lines[:maxLines], "\n")
			truncated = true
		}
	}
	if maxBytes > 0 && len(cleaned) > maxBytes {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(cleaned[cut]) {
			cut--
		}
		cleaned = cleaned[:cut]
		truncated = true
	}
	if truncated {
		const suffix = "\n... [truncated]"
		if maxBytes > len(suffix) && len(cleaned)+len(suffix) > maxBytes {
			cut := maxBytes - len(suffix)
			for cut > 0 && !utf8.RuneStart(cleaned[cut]) {
				cut--
			}
			cleaned = cleaned[:cut]
		}
		cleaned += suffix
	}
	return cleaned, truncated
}

// NormalizeSafeWorkspacePath validates and normalizes a workspace-relative file path,
// strictly rejecting empty paths, NUL bytes, absolute paths, Windows drive letters, UNC paths,
// and any ".." path traversal segments.
func NormalizeSafeWorkspacePath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" || strings.ContainsRune(p, 0) {
		return "", ErrInvalidFilePath
	}
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) || strings.HasPrefix(p, "~") {
		return "", ErrInvalidFilePath
	}
	// Reject Windows drive prefixes (e.g. C:\foo or C:/foo) or scheme-like prefixes.
	if len(p) >= 2 && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) && p[1] == ':' {
		return "", ErrInvalidFilePath
	}
	slash := strings.ReplaceAll(p, `\`, "/")
	for _, seg := range strings.Split(slash, "/") {
		if seg == ".." {
			return "", ErrInvalidFilePath
		}
	}
	cleaned := path.Clean(slash)
	if cleaned == "." || cleaned == "" || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "../") || cleaned == ".." {
		return "", ErrInvalidFilePath
	}
	if len(cleaned) > 512 {
		return "", ErrInvalidFilePath
	}
	return cleaned, nil
}

func isValidSHA256Hex(raw string) bool {
	s := strings.TrimSpace(raw)
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func computeSHA256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func normalizeToolStatus(status, phase string) string {
	s := strings.ToLower(strings.TrimSpace(status))
	switch s {
	case "running", "in_progress", "started":
		return "running"
	case "ok", "completed", "success", "done":
		return "completed"
	case "error", "failed":
		return "failed"
	case "cancelled", "canceled":
		return "cancelled"
	}
	switch strings.ToLower(strings.TrimSpace(phase)) {
	case "completed":
		return "completed"
	case "failed":
		return "failed"
	case "cancelled", "canceled":
		return "cancelled"
	default:
		return "running"
	}
}

func normalizeToolPhase(phase, status string) string {
	p := strings.ToLower(strings.TrimSpace(phase))
	switch p {
	case "start", "progress", "completed", "failed", "cancelled":
		return p
	}
	switch status {
	case "completed":
		return "completed"
	case "failed":
		return "failed"
	case "cancelled":
		return "cancelled"
	default:
		return "progress"
	}
}

func sanitizeToolTraceEntry(in ToolTraceEntry, nowMs int64) ToolTraceEntry {
	name, _ := SanitizePlainTextBounded(strings.TrimSpace(in.ToolName), MaxToolNameLen, 1)
	if name == "" {
		name = "tool"
	}
	callID := strings.TrimSpace(in.ToolCallID)
	if callID == "" {
		callID = "tc_" + randomHex(8)
	}
	if len(callID) > 128 {
		callID = callID[:128]
	}
	args, _ := SanitizePlainTextBounded(in.ArgsPreview, MaxToolArgsPreviewLen, MaxToolArgsPreviewLines)
	out, _ := SanitizePlainTextBounded(in.OutputPreview, MaxToolOutputPreviewLen, MaxToolOutputPreviewLines)
	errMsg, _ := SanitizePlainTextBounded(in.ErrorMessage, MaxToolArgsPreviewLen, 8)
	normStatus := normalizeToolStatus(in.Status, in.Phase)
	normPhase := normalizeToolPhase(in.Phase, normStatus)
	ts := in.TimestampMs
	if ts <= 0 {
		ts = nowMs
	}
	dur := in.DurationMs
	if dur < 0 {
		dur = 0
	}
	return ToolTraceEntry{
		ToolCallID:    callID,
		ToolName:      name,
		Phase:         normPhase,
		Status:        normStatus,
		ArgsPreview:   args,
		OutputPreview: out,
		DurationMs:    dur,
		ErrorMessage:  errMsg,
		Seq:           in.Seq,
		TimestampMs:   ts,
	}
}

func upsertToolTraceEntry(list []ToolTraceEntry, entry ToolTraceEntry) ([]ToolTraceEntry, bool) {
	for i := range list {
		if list[i].ToolCallID == entry.ToolCallID {
			if entry.ArgsPreview == "" {
				entry.ArgsPreview = list[i].ArgsPreview
			}
			if entry.OutputPreview == "" {
				entry.OutputPreview = list[i].OutputPreview
			}
			list[i] = entry
			return list, true
		}
	}
	if len(list) >= MaxToolEventsPerDispatch {
		return list, false
	}
	return append(list, entry), true
}

func upsertDiffApprovalDto(list []DiffApprovalDto, item DiffApprovalDto) []DiffApprovalDto {
	for i := range list {
		if list[i].ApprovalID == item.ApprovalID && item.ApprovalID != "" {
			list[i] = item
			return list
		}
	}
	if len(list) >= MaxDiffApprovalsPerTurn {
		return list
	}
	return append(list, item)
}

// --- Tool Call Trace Handling (`chat.tool_event`) ---

func (s *Service) handleChatToolEvent(ctx context.Context, nc *nodeConn, p ChatToolEventPayload) {
	nowMs := s.cfg.Clock()
	entry := sanitizeToolTraceEntry(ToolTraceEntry{
		ToolCallID:    p.ToolCallID,
		ToolName:      p.ToolName,
		Phase:         p.Phase,
		Status:        p.Status,
		ArgsPreview:   p.ArgsPreview,
		OutputPreview: p.OutputPreview,
		DurationMs:    p.DurationMs,
		ErrorMessage:  p.ErrorMessage,
		Seq:           p.Seq,
		TimestampMs:   p.TimestampMs,
	}, nowMs)

	var convID, compID, topicID, spaceID string
	s.dispMu.Lock()
	d, ok := s.validateBoundDispatchLocked(nc, p.DispatchID, p.ConversationID, p.CompanionID)
	started := ok && !d.started
	accepted := false
	if ok {
		d.toolTrace, accepted = upsertToolTraceEntry(d.toolTrace, entry)
		if accepted {
			d.started = true
		}
		spaceID = d.spaceID
		convID = d.conversationID
		compID = d.companionID
		topicID = d.topicID
	}
	s.dispMu.Unlock()
	if !ok || !accepted {
		return
	}
	if started {
		s.recordStatus(d, protocol.AgentDispatchStatusRunning, "")
	}

	// Rebind all routing fields authoritatively from nc + server activeDispatch.
	out := ChatToolEventPayload{
		DispatchID:     p.DispatchID,
		SpaceID:        spaceID,
		ConversationID: convID,
		TopicID:        topicID,
		CompanionID:    compID,
		NodeID:         nc.nodeID,
		ToolCallID:     entry.ToolCallID,
		ToolName:       entry.ToolName,
		Phase:          entry.Phase,
		Status:         entry.Status,
		ArgsPreview:    entry.ArgsPreview,
		OutputPreview:  entry.OutputPreview,
		DurationMs:     entry.DurationMs,
		ErrorMessage:   entry.ErrorMessage,
		Seq:            entry.Seq,
		TimestampMs:    entry.TimestampMs,
	}
	s.publishSSETagged(spaceID, convID, p.DispatchID, "office.chat_tool_event", out)
}

// --- One-Click Dispatch Cancellation (`chat.cancel`) ---

func (s *Service) pruneCancelledDispatchesLocked(nowMs int64) {
	for id, rec := range s.cancelledDispatches {
		if nowMs-rec.cancelledAt > cancelledDispatchTTLMs {
			delete(s.cancelledDispatches, id)
		}
	}
	for len(s.cancelledDispatches) > maxCancelledDispatches {
		var oldestID string
		var oldestAt int64
		for id, rec := range s.cancelledDispatches {
			if oldestID == "" || rec.cancelledAt < oldestAt {
				oldestID = id
				oldestAt = rec.cancelledAt
			}
		}
		if oldestID == "" {
			break
		}
		delete(s.cancelledDispatches, oldestID)
	}
}

// CancelDispatch authorizes initiator or space/channel admin, marks the dispatch cancelled,
// notifies the Office node with `chat.cancel`, broadcasts `office.chat_cancelled`, and guarantees
// any subsequent stale deltas/tool_events/complete frames for dispatchID are dropped.
func (s *Service) CancelDispatch(ctx context.Context, channelID, spaceID, dispatchID, actorUserID string, isAdmin bool, reason string) (CancelDispatchResult, error) {
	spaceID = strings.TrimSpace(spaceID)
	dispatchID = strings.TrimSpace(dispatchID)
	actorUserID = strings.TrimSpace(actorUserID)
	if spaceID == "" || dispatchID == "" {
		return CancelDispatchResult{}, ErrValidation
	}
	if channelID != "" {
		if err := s.cfg.Store.ValidateSpaceBelongsToChannel(ctx, channelID, spaceID); err != nil {
			return CancelDispatchResult{}, err
		}
	}

	nowMs := s.cfg.Clock()
	var (
		targetNodeID string
		convID       string
		topicID      string
		compID       string
	)

	s.dispMu.Lock()
	s.pruneCancelledDispatchesLocked(nowMs)
	if prev, already := s.cancelledDispatches[dispatchID]; already {
		if prev.spaceID != spaceID {
			s.dispMu.Unlock()
			return CancelDispatchResult{}, ErrDispatchNotFound
		}
		if !isAdmin && prev.senderUserID != "" && prev.senderUserID != actorUserID {
			s.dispMu.Unlock()
			return CancelDispatchResult{}, ErrForbidden
		}
		s.dispMu.Unlock()
		return CancelDispatchResult{
			OK:               true,
			DispatchID:       dispatchID,
			SpaceID:          spaceID,
			ConversationID:   prev.conversationID,
			Status:           "cancelled",
			AlreadyCancelled: true,
			NotifiedNode:     false,
		}, nil
	}

	d, ok := s.dispatches[dispatchID]
	if !ok || d == nil || d.spaceID != spaceID {
		s.dispMu.Unlock()
		return CancelDispatchResult{}, ErrDispatchNotFound
	}
	if !isAdmin && d.senderUserID != "" && d.senderUserID != actorUserID {
		s.dispMu.Unlock()
		return CancelDispatchResult{}, ErrForbidden
	}

	d.cancelled = true
	d.cancelledAt = nowMs
	d.cancelledBy = actorUserID
	targetNodeID = d.nodeID
	convID = d.conversationID
	topicID = d.topicID
	compID = d.companionID
	delete(s.dispatches, dispatchID)
	s.cancelledDispatches[dispatchID] = cancelledDispatchRecord{
		dispatchID:     dispatchID,
		spaceID:        spaceID,
		conversationID: convID,
		nodeID:         targetNodeID,
		companionID:    compID,
		senderUserID:   d.senderUserID,
		cancelledBy:    actorUserID,
		cancelledAt:    nowMs,
	}
	s.dispMu.Unlock()

	s.recordStatus(d, protocol.AgentDispatchStatusCancelled, "")
	cleanReason, _ := SanitizePlainTextBounded(strings.TrimSpace(reason), 256, 2)
	if cleanReason == "" {
		cleanReason = "cancelled_by_user"
	}

	notified := false
	if nc, online := s.getNodeConn(targetNodeID); online {
		if err := s.sendFrame(nc, FrameTypeChatCancel, dispatchID, ChatCancelPayload{
			DispatchID:     dispatchID,
			SpaceID:        spaceID,
			ConversationID: convID,
			TopicID:        topicID,
			CompanionID:    compID,
			CancelledBy:    actorUserID,
			Reason:         cleanReason,
		}); err == nil {
			notified = true
		}
	}

	s.publishSSETagged(spaceID, convID, dispatchID, "office.chat_cancelled", map[string]any{
		"dispatch_id":     dispatchID,
		"node_id":         targetNodeID,
		"conversation_id": convID,
		"topic_id":        topicID,
		"companion_id":    compID,
		"cancelled_by":    actorUserID,
		"reason":          cleanReason,
		"cancelled_at":    nowMs,
	})

	return CancelDispatchResult{
		OK:               true,
		DispatchID:       dispatchID,
		SpaceID:          spaceID,
		ConversationID:   convID,
		Status:           "cancelled",
		AlreadyCancelled: false,
		NotifiedNode:     notified,
	}, nil
}

// --- Anti-TOCTOU Inline Diff Approval (`chat.diff_approval` / `diff.decision` / `diff.decision_result`) ---

func (s *Service) handleChatDiffApproval(ctx context.Context, nc *nodeConn, p ChatDiffApprovalPayload) {
	nowMs := s.cfg.Clock()

	// Strict workspace-relative path normalization (blocks ../, absolute, drive letters, UNC, NUL).
	safePath, pathErr := NormalizeSafeWorkspacePath(p.FilePath)
	if pathErr != nil {
		return
	}

	baseHash := strings.ToLower(strings.TrimSpace(p.BaseSHA256))
	if !isValidSHA256Hex(baseHash) {
		return
	}
	cleanDiff, truncated := SanitizePlainTextBounded(p.UnifiedDiff, MaxUnifiedDiffLen, MaxUnifiedDiffLines)
	diffHash := strings.ToLower(strings.TrimSpace(p.DiffSHA256))
	if diffHash == "" {
		diffHash = computeSHA256Hex(p.UnifiedDiff)
	}
	if !isValidSHA256Hex(diffHash) {
		return
	}
	// If diff was not truncated, verify diff_sha256 matches the actual diff payload (prevents spoofed hash).
	if !truncated && p.UnifiedDiff != "" {
		actualNormalized := computeSHA256Hex(cleanDiff)
		actualRaw := computeSHA256Hex(p.UnifiedDiff)
		if subtle.ConstantTimeCompare([]byte(diffHash), []byte(actualRaw)) != 1 &&
			subtle.ConstantTimeCompare([]byte(diffHash), []byte(actualNormalized)) != 1 {
			return
		}
	}

	approvalID := strings.TrimSpace(p.ApprovalID)
	if approvalID == "" {
		approvalID = "dap_" + randomHex(12)
	}
	if len(approvalID) > 128 {
		return
	}
	nonce := strings.TrimSpace(p.Nonce)
	if nonce == "" {
		nonce = "dn_" + randomHex(16)
	}
	if len(nonce) > 128 {
		nonce = nonce[:128]
	}

	risk := strings.ToLower(strings.TrimSpace(p.RiskLevel))
	switch risk {
	case "low", "medium", "high", "critical":
	default:
		risk = "medium"
	}
	summary, _ := SanitizePlainTextBounded(strings.TrimSpace(p.Summary), MaxDiffSummaryLen, 4)
	workspaceID, _ := SanitizePlainTextBounded(strings.TrimSpace(p.WorkspaceID), 128, 1)

	expiresAt := p.ExpiresAt
	if expiresAt <= 0 {
		expiresAt = nowMs + DefaultDiffApprovalTTLMs
	} else if expiresAt > nowMs+MaxDiffApprovalTTLMs {
		expiresAt = nowMs + MaxDiffApprovalTTLMs
	}

	// Authoritative server rebinding from active non-cancelled dispatch & authenticated nc.
	s.dispMu.Lock()
	d, ok := s.validateBoundDispatchLocked(nc, p.DispatchID, p.ConversationID, p.CompanionID)
	if !ok {
		s.dispMu.Unlock()
		return
	}
	spaceID := d.spaceID
	channelID := d.channelID
	convID := d.conversationID
	topicID := d.topicID
	compID := d.companionID
	s.dispMu.Unlock()

	rec := DiffApprovalRecord{
		ApprovalID:     approvalID,
		SpaceID:        spaceID,
		ChannelID:      channelID,
		ConversationID: convID,
		TopicID:        topicID,
		DispatchID:     p.DispatchID,
		NodeID:         nc.nodeID,
		CompanionID:    compID,
		WorkspaceID:    workspaceID,
		FilePath:       safePath,
		UnifiedDiff:    cleanDiff,
		RiskLevel:      risk,
		Summary:        summary,
		BaseSHA256:     baseHash,
		DiffSHA256:     diffHash,
		ExpiresAt:      expiresAt,
		Nonce:          nonce,
		Decision:       "pending",
		CreatedAt:      nowMs,
		UpdatedAt:      nowMs,
	}
	inserted, err := s.cfg.Store.InsertDiffApproval(ctx, rec)
	if err != nil {
		return
	}
	dto := rec.ToDto()
	if !inserted {
		if existing, gErr := s.cfg.Store.GetDiffApproval(ctx, spaceID, approvalID); gErr == nil {
			dto = existing.ToDto()
		}
	}

	s.dispMu.Lock()
	if cur, stillActive := s.dispatches[p.DispatchID]; stillActive && cur != nil && !cur.cancelled {
		cur.diffApprovals = upsertDiffApprovalDto(cur.diffApprovals, dto)
		cur.started = true
	}
	s.dispMu.Unlock()

	if dto.Decision == "pending" {
		s.recordStatus(d, protocol.AgentDispatchStatusAwaitingApproval, "")
		if hook := s.getApprovalEventHook(); hook != nil {
			hook(ctx, ApprovalNotification{
				Kind:           "diff_approval",
				ID:             dto.ApprovalID,
				SpaceID:        spaceID,
				ChannelID:      channelID,
				ConversationID: convID,
				TopicID:        topicID,
				DispatchID:     p.DispatchID,
				NodeID:         nc.nodeID,
				CompanionID:    compID,
				Title:          "Diff approval: " + dto.FilePath,
				Summary:        dto.Summary,
				RiskLevel:      dto.RiskLevel,
				DeepLink:       s.BuildDeepLink(spaceID, convID, dto.ApprovalID),
				ExpiresAt:      dto.ExpiresAt,
			})
		}
	}
	s.publishSSETagged(spaceID, convID, p.DispatchID, "office.chat_diff_approval", dto)
}

func (s *Service) ListDiffApprovals(ctx context.Context, channelID, spaceID, status, conversationID string, limit int) ([]DiffApprovalDto, error) {
	spaceID = strings.TrimSpace(spaceID)
	if spaceID == "" {
		return nil, ErrValidation
	}
	if channelID != "" {
		if err := s.cfg.Store.ValidateSpaceBelongsToChannel(ctx, channelID, spaceID); err != nil {
			return nil, err
		}
	}
	recs, err := s.cfg.Store.ListDiffApprovals(ctx, spaceID, status, conversationID, limit)
	if err != nil {
		return nil, err
	}
	nowMs := s.cfg.Clock()
	out := make([]DiffApprovalDto, 0, len(recs))
	for _, r := range recs {
		dto := r.ToDto()
		if dto.Decision == "pending" && dto.ExpiresAt > 0 && dto.ExpiresAt <= nowMs {
			dto.Decision = "expired"
		}
		out = append(out, dto)
	}
	return out, nil
}

func (s *Service) GetDiffApproval(ctx context.Context, channelID, spaceID, approvalID string) (DiffApprovalDto, error) {
	spaceID = strings.TrimSpace(spaceID)
	approvalID = strings.TrimSpace(approvalID)
	if spaceID == "" || approvalID == "" {
		return DiffApprovalDto{}, ErrValidation
	}
	if channelID != "" {
		if err := s.cfg.Store.ValidateSpaceBelongsToChannel(ctx, channelID, spaceID); err != nil {
			return DiffApprovalDto{}, err
		}
	}
	rec, err := s.cfg.Store.GetDiffApproval(ctx, spaceID, approvalID)
	if err != nil {
		return DiffApprovalDto{}, err
	}
	dto := rec.ToDto()
	if dto.Decision == "pending" && dto.ExpiresAt > 0 && dto.ExpiresAt <= s.cfg.Clock() {
		dto.Decision = "expired"
	}
	return dto, nil
}

// DecideDiffApproval executes the anti-TOCTOU atomic conditional UPDATE in SQLite/PostgreSQL
// (`WHERE approval_id = ? AND space_id = ? AND decision = 'pending' AND expires_at > ?`) and
// dispatches `diff.decision` to the owning Office node ONLY when `rowsAffected == 1`.
func (s *Service) DecideDiffApproval(ctx context.Context, req DiffDecisionRequest) (DiffDecisionResult, error) {
	spaceID := strings.TrimSpace(req.SpaceID)
	approvalID := strings.TrimSpace(req.ApprovalID)
	actorUserID := strings.TrimSpace(req.ActorUserID)
	if spaceID == "" || approvalID == "" {
		return DiffDecisionResult{}, ErrValidation
	}
	if req.ChannelID != "" {
		if err := s.cfg.Store.ValidateSpaceBelongsToChannel(ctx, req.ChannelID, spaceID); err != nil {
			return DiffDecisionResult{}, err
		}
	}

	var decision string
	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "approve", "approved":
		decision = "approved"
	case "reject", "rejected":
		decision = "rejected"
	default:
		return DiffDecisionResult{}, NewBridgeError(http.StatusBadRequest, "validation_error", "action must be approve or reject")
	}

	// Pre-flight load for space isolation, conversation ownership, and optional client hash/nonce pinning.
	existing, err := s.cfg.Store.GetDiffApproval(ctx, spaceID, approvalID)
	if err != nil {
		return DiffDecisionResult{}, err
	}
	if req.ChannelID != "" && existing.ConversationID != "" {
		if err := s.validateConversationInSpace(ctx, req.ChannelID, spaceID, existing.ConversationID); err != nil {
			return DiffDecisionResult{}, err
		}
	}

	if expBase := strings.ToLower(strings.TrimSpace(req.ExpectedBaseSHA256)); expBase != "" {
		if subtle.ConstantTimeCompare([]byte(expBase), []byte(strings.ToLower(existing.BaseSHA256))) != 1 {
			return DiffDecisionResult{}, ErrDiffHashMismatch
		}
	}
	if expDiff := strings.ToLower(strings.TrimSpace(req.ExpectedDiffSHA256)); expDiff != "" {
		if subtle.ConstantTimeCompare([]byte(expDiff), []byte(strings.ToLower(existing.DiffSHA256))) != 1 {
			return DiffDecisionResult{}, ErrDiffHashMismatch
		}
	}
	if expNonce := strings.TrimSpace(req.Nonce); expNonce != "" {
		if subtle.ConstantTimeCompare([]byte(expNonce), []byte(existing.Nonce)) != 1 {
			return DiffDecisionResult{}, ErrDiffNonceMismatch
		}
	}

	cleanReason, _ := SanitizePlainTextBounded(strings.TrimSpace(req.Reason), 512, 4)
	idempKey := strings.TrimSpace(req.IdempotencyKey)
	if len(idempKey) > 128 {
		idempKey = idempKey[:128]
	}
	nowMs := s.cfg.Clock()

	updated, applied, expired, err := s.cfg.Store.DecideDiffApprovalAtomic(
		ctx,
		spaceID,
		approvalID,
		decision,
		actorUserID,
		cleanReason,
		idempKey,
		nowMs,
	)
	if err != nil {
		return DiffDecisionResult{}, err
	}
	if expired {
		return DiffDecisionResult{}, ErrDiffApprovalExpired
	}
	if !applied {
		// Concurrent duplicate or replay: return idempotent recorded decision without sending a second node frame!
		return DiffDecisionResult{
			OK:             true,
			Applied:        false,
			AlreadyDecided: true,
			NotifiedNode:   false,
			Approval:       updated.ToDto(),
		}, nil
	}

	// Exactly ONE caller reached here (rowsAffected == 1): dispatch `diff.decision` with full integrity binding.
	notified := false
	if nc, online := s.getNodeConn(updated.NodeID); online {
		if sendErr := s.sendFrame(nc, FrameTypeDiffDecision, updated.ApprovalID, DiffDecisionPayload{
			ApprovalID:     updated.ApprovalID,
			SpaceID:        updated.SpaceID,
			ConversationID: updated.ConversationID,
			DispatchID:     updated.DispatchID,
			WorkspaceID:    updated.WorkspaceID,
			FilePath:       updated.FilePath,
			BaseSHA256:     updated.BaseSHA256,
			DiffSHA256:     updated.DiffSHA256,
			Nonce:          updated.Nonce,
			ExpiresAt:      updated.ExpiresAt,
			Decision:       updated.Decision,
			DecidedBy:      updated.DecidedBy,
			DecidedAt:      updated.DecidedAt,
			Reason:         updated.DecisionReason,
		}); sendErr == nil {
			notified = true
			_ = s.cfg.Store.MarkDiffApprovalDelivered(ctx, updated.SpaceID, updated.ApprovalID, nowMs)
			updated.DeliveredToNodeAt = nowMs
		}
	}

	dto := updated.ToDto()
	s.dispMu.Lock()
	active := s.dispatches[updated.DispatchID]
	s.dispMu.Unlock()
	if active != nil {
		s.recordStatus(active, protocol.AgentDispatchStatusRunning, "")
	}
	s.publishSSETagged(updated.SpaceID, updated.ConversationID, updated.DispatchID, "office.diff_decision", dto)
	return DiffDecisionResult{
		OK:             true,
		Applied:        true,
		AlreadyDecided: false,
		NotifiedNode:   notified,
		Approval:       dto,
	}, nil
}

func (s *Service) handleDiffDecisionResult(ctx context.Context, nc *nodeConn, p DiffDecisionResultPayload) {
	approvalID := strings.TrimSpace(p.ApprovalID)
	if approvalID == "" {
		return
	}
	applyStatus := strings.ToLower(strings.TrimSpace(p.ApplyStatus))
	switch applyStatus {
	case "applied", "hash_mismatch", "expired", "rejected", "error":
	default:
		if p.OK {
			applyStatus = "applied"
		} else {
			applyStatus = "error"
		}
	}
	errText := strings.TrimSpace(p.ErrorMessage)
	if p.ErrorCode != "" && errText != "" {
		errText = p.ErrorCode + ": " + errText
	} else if p.ErrorCode != "" {
		errText = p.ErrorCode
	}
	errText, _ = SanitizePlainTextBounded(errText, 512, 4)

	updated, err := s.cfg.Store.UpdateDiffApprovalApplyResult(ctx, nc.nodeID, nc.spaceID, approvalID, applyStatus, errText, s.cfg.Clock())
	if err != nil {
		return
	}
	s.publishSSETagged(updated.SpaceID, updated.ConversationID, updated.DispatchID, "office.diff_decision_result", updated.ToDto())
}
