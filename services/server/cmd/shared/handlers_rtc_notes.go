package shared

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"tinadec.dev/denv/server/internal/gateway"
	"tinadec.dev/denv/server/internal/im"
	"tinadec.dev/denv/server/internal/officebridge"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/rtc"
)

var serverRtcNotes sync.Map // map[*Server]*rtc.NotesService

// RtcNotes returns the AI Meeting Notes + Runtime RTC Config service attached to this Server.
func (s *Server) RtcNotes() *rtc.NotesService {
	if s == nil {
		return nil
	}
	if v, ok := serverRtcNotes.Load(s); ok {
		if svc, ok2 := v.(*rtc.NotesService); ok2 {
			return svc
		}
	}
	return nil
}

type imNotesPublisher struct {
	imSvc *im.Service
}

func (p imNotesPublisher) PublishMeetingNoteMessage(
	ctx context.Context,
	channelID, convID, actorID, bodyText string,
	payloadJSON map[string]json.RawMessage,
) (protocol.MessageDto, error) {
	if p.imSvc == nil {
		return protocol.MessageDto{}, NewHTTPError(http.StatusServiceUnavailable, "im_service_unavailable", "IM service is not initialized", nil, nil)
	}
	msg, _, err := p.imSvc.SendMessage(ctx, channelID, convID, actorID, protocol.MessageSenderKindUser, im.SendMessageInput{
		Kind:        protocol.MessageKindRTCEvent,
		BodyText:    bodyText,
		PayloadJSON: payloadJSON,
	})
	return msg, err
}

func (p imNotesPublisher) PublishCallCardMessage(
	ctx context.Context,
	channelID, convID, actorID, clientMsgID, bodyText string,
	payloadJSON map[string]json.RawMessage,
) (protocol.MessageDto, error) {
	if p.imSvc == nil {
		return protocol.MessageDto{}, NewHTTPError(http.StatusServiceUnavailable, "im_service_unavailable", "IM service is not initialized", nil, nil)
	}
	msg, _, err := p.imSvc.SendMessage(ctx, channelID, convID, actorID, protocol.MessageSenderKindUser, im.SendMessageInput{
		ClientMsgID: clientMsgID,
		Kind:        protocol.MessageKindCallRecord,
		BodyText:    bodyText,
		PayloadJSON: payloadJSON,
	})
	return msg, err
}

type hubConversationSignalAdapter struct {
	hub *gateway.Hub
}

func (a hubConversationSignalAdapter) BroadcastConversationSignal(channelID, conversationID, op string, payload any) {
	if a.hub == nil {
		return
	}
	if b, ok := any(a.hub).(rtc.ConversationSignalBroadcaster); ok {
		b.BroadcastConversationSignal(channelID, conversationID, op, payload)
	}
}

type officeBridgeNotesDelegator struct {
	srv *Server
}

func (d officeBridgeNotesDelegator) pickOnlineCompanion(ctx context.Context, channelID, preferred string) (officebridge.SyncedCompanionDto, bool) {
	if d.srv == nil {
		return officebridge.SyncedCompanionDto{}, false
	}
	ob := d.srv.OfficeBridge()
	if ob == nil {
		return officebridge.SyncedCompanionDto{}, false
	}
	items, err := ob.ListCompanionsForChannel(ctx, channelID, "", "", false, false)
	if err != nil || len(items) == 0 {
		return officebridge.SyncedCompanionDto{}, false
	}
	pref := strings.TrimSpace(preferred)
	if pref != "" {
		for _, c := range items {
			if c.Online && c.SyncEnabled && !c.Paused && (strings.EqualFold(c.CompanionID, pref) || strings.EqualFold(c.Name, pref)) {
				return c, true
			}
		}
	}
	for _, c := range items {
		if c.Online && c.SyncEnabled && !c.Paused {
			return c, true
		}
	}
	return officebridge.SyncedCompanionDto{}, false
}

func (d officeBridgeNotesDelegator) HasOnlineCompanion(ctx context.Context, channelID, preferredCompanionID string) bool {
	_, ok := d.pickOnlineCompanion(ctx, channelID, preferredCompanionID)
	return ok
}

func (d officeBridgeNotesDelegator) GenerateMeetingNotes(ctx context.Context, req rtc.OfficeNotesRequest) (rtc.GeneratedNotesPayload, string, error) {
	ob := d.srv.OfficeBridge()
	if ob == nil {
		return rtc.GeneratedNotesPayload{}, "", errors.New("office bridge service is not initialized")
	}
	comp, ok := d.pickOnlineCompanion(ctx, req.ChannelID, req.CompanionID)
	if !ok {
		return rtc.GeneratedNotesPayload{}, "", errors.New("no online synced Office companion available")
	}

	// Capture latest message seq before dispatch so we can detect an immediate synchronous reply.
	var beforeSeq int64
	if page, err := d.srv.store.ListMessages(ctx, req.ChannelID, req.ConversationID, nil, nil, 1); err == nil && len(page.Items) > 0 {
		beforeSeq = page.Items[len(page.Items)-1].Seq
	}

	prompt := fmt.Sprintf(
		"[AI Meeting Notes Request]\nMeeting: %s (%s)\nPlease summarize the following meeting transcript into structured JSON {\"title\",\"summary\",\"decisions\":[],\"action_items\":[{\"title\",\"assignee_name\",\"due_hint\"}]}.\n\nTranscript:\n%s",
		req.MeetingTitle,
		req.MeetingID,
		req.TranscriptText,
	)
	if strings.TrimSpace(req.CustomPrompt) != "" {
		prompt += "\n\nAdditional instructions: " + strings.TrimSpace(req.CustomPrompt)
	}

	dispRes, err := ob.RouteMessageToCompanion(ctx, officebridge.DispatchInput{
		ChannelID:        req.ChannelID,
		SpaceID:          comp.SpaceID,
		NodeID:           comp.NodeID,
		ConversationID:   req.ConversationID,
		ConversationKind: "channel",
		CompanionID:      comp.CompanionID,
		SenderUserID:     req.ActorUserID,
		SenderName:       req.ActorName,
		Text:             prompt,
	})
	if err != nil {
		return rtc.GeneratedNotesPayload{}, "", err
	}

	modelLabel := fmt.Sprintf("office:%s", comp.Name)
	// Briefly poll for a fast companion completion reply; if the companion replies with structured JSON, use it directly.
	deadline := time.Now().Add(2500 * time.Millisecond)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return rtc.GeneratedNotesPayload{}, "", ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
		page, err := d.srv.store.ListMessages(ctx, req.ChannelID, req.ConversationID, &beforeSeq, nil, 10)
		if err != nil {
			continue
		}
		for _, m := range page.Items {
			if matchesOfficeBridgeDispatchReply(m, dispRes.DispatchID, comp.NodeID, comp.CompanionID) {
				if parsed, pErr := rtc.ParseGeneratedNotesJSON(m.BodyText); pErr == nil && strings.TrimSpace(parsed.Summary) != "" {
					return parsed, modelLabel, nil
				}
				if strings.TrimSpace(m.BodyText) != "" {
					members, _ := d.srv.store.ListChannelMembers(ctx, req.ChannelID)
					base := rtc.ExtractMeetingNotesOffline(req.MeetingTitle, rtc.MeetingDto{Title: req.MeetingTitle}, req.Segments, members)
					base.Summary = strings.TrimSpace(m.BodyText)
					return base, modelLabel, nil
				}
			}
		}
	}

	// Companion received the dispatch asynchronously; return immediate structured notes annotated with the live dispatch ID.
	members, _ := d.srv.store.ListChannelMembers(ctx, req.ChannelID)
	base := rtc.ExtractMeetingNotesOffline(req.MeetingTitle, rtc.MeetingDto{Title: req.MeetingTitle}, req.Segments, members)
	base.Summary = fmt.Sprintf("%s (Dispatched to Office companion %s; dispatch_id=%s.)", base.Summary, comp.Name, dispRes.DispatchID)
	return base, modelLabel, nil
}

// matchesOfficeBridgeDispatchReply strictly correlates a persisted agent message to the exact
// Office Bridge dispatch_id, node_id, and companion_id so unrelated agent messages in the same
// conversation can never be mistaken for the requested meeting notes reply.
func matchesOfficeBridgeDispatchReply(m protocol.MessageDto, dispatchID, nodeID, companionID string) bool {
	if strings.TrimSpace(dispatchID) == "" || strings.TrimSpace(companionID) == "" {
		return false
	}
	if m.SenderKind != protocol.MessageSenderKindAgent || m.SenderID != companionID {
		return false
	}
	rawMeta, ok := m.PayloadJSON["office_companion"]
	if !ok || len(rawMeta) == 0 {
		return false
	}
	var meta struct {
		Source      string `json:"source"`
		NodeID      string `json:"node_id"`
		CompanionID string `json:"companion_id"`
		DispatchID  string `json:"dispatch_id"`
	}
	if err := json.Unmarshal(rawMeta, &meta); err != nil {
		return false
	}
	if meta.Source != "office_bridge" || meta.DispatchID != dispatchID || meta.CompanionID != companionID {
		return false
	}
	if nodeID != "" && meta.NodeID != "" && meta.NodeID != nodeID {
		return false
	}
	return true
}

// initRtcNotes initializes the SQLite/PostgreSQL-backed RTC Notes & Runtime Config service and attaches it to s.
func initRtcNotes(ctx context.Context, s *Server) (*rtc.NotesService, error) {
	if s == nil {
		return nil, errors.New("rtc_notes: nil server")
	}
	if existing := s.RtcNotes(); existing != nil {
		return existing, nil
	}

	imPub := imNotesPublisher{imSvc: s.imSvc}
	svc, err := rtc.NewNotesService(ctx, rtc.NotesConfig{
		Store:             s.store,
		LicenseGate:       s.gate,
		Evaluator:         s.permSvc.Evaluator(),
		IMPublisher:       imPub,
		CallCardPub:       imPub,
		IMBroadcaster:     s.hub,
		WorkCreator:       s.workSvc,
		SignalBroadcaster: hubConversationSignalAdapter{hub: s.hub},
		OfficeBridge:      officeBridgeNotesDelegator{srv: s},
		Clock:             s.clock,
	})
	if err != nil {
		return nil, err
	}

	serverRtcNotes.Store(s, svc)
	s.onClose = append(s.onClose, func() error {
		serverRtcNotes.Delete(s)
		return svc.Close()
	})
	return svc, nil
}

func registerRtcNotesRoutes(mux *http.ServeMux, s *Server) {
	if mux == nil || s == nil {
		return
	}

	getSvc := func(w http.ResponseWriter, r *http.Request) *rtc.NotesService {
		svc := s.RtcNotes()
		if svc == nil {
			WriteProblem(w, http.StatusServiceUnavailable, "rtc_notes_unavailable", "RTC meeting notes service is not initialized", GetRequestID(r.Context()), nil)
			return nil
		}
		return svc
	}

	// Public non-secret RTC & AI Meeting Notes client config
	mux.HandleFunc("GET /api/v1/rtc/config", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := getSvc(w, r)
		if svc == nil {
			return
		}
		resp, err := svc.GetPublicConfig(r.Context(), cctx.ChannelID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	// Discoverable active call room for a conversation (strict conversation membership ACL)
	mux.HandleFunc("GET /api/v1/rtc/conversations/{conversationId}/active-room", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := getSvc(w, r)
		if svc == nil {
			return
		}
		resp, err := svc.GetActiveCallRoom(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("conversationId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	// Join an active call room (updates participants + call_card message + broadcasts rtc.room_state & message.updated)
	mux.HandleFunc("POST /api/v1/rtc/rooms/{roomId}/join", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := getSvc(w, r)
		if svc == nil {
			return
		}
		var req rtc.JoinCallRoomRequest
		if r.Body != nil && r.ContentLength != 0 {
			if err := decodeJSONBody(r, &req, 1<<20); err != nil && !errors.Is(err, io.EOF) {
				WriteProblemDetails(w, r, err)
				return
			}
		}
		resp, err := svc.JoinCallRoom(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("roomId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	// Leave a call room (ends call & stamps duration_sec/note_id when last participant leaves)
	mux.HandleFunc("POST /api/v1/rtc/rooms/{roomId}/leave", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := getSvc(w, r)
		if svc == nil {
			return
		}
		resp, err := svc.LeaveCallRoom(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("roomId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	// Pluggable provider room access token (builtin_pion / livekit HS256 JWT / external_sfu JWT)
	mux.HandleFunc("POST /api/v1/rtc/rooms/{roomId}/token", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := getSvc(w, r)
		if svc == nil {
			return
		}
		var req struct {
			ConversationID string `json:"conversation_id,omitempty"`
		}
		if r.Body != nil && r.ContentLength != 0 {
			if err := decodeJSONBody(r, &req, 1<<20); err != nil && !errors.Is(err, io.EOF) {
				WriteProblemDetails(w, r, err)
				return
			}
		}
		resp, err := svc.IssueRoomToken(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("roomId"), req.ConversationID)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	// Create or get active meeting for a room
	mux.HandleFunc("POST /api/v1/rtc/rooms/{roomId}/meetings", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := getSvc(w, r)
		if svc == nil {
			return
		}
		var req rtc.CreateMeetingRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		resp, created, err := svc.CreateOrGetActiveMeeting(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("roomId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		status := http.StatusOK
		if created {
			status = http.StatusCreated
		}
		WriteJSON(w, status, resp)
	}))

	// Get active meeting for a room
	mux.HandleFunc("GET /api/v1/rtc/rooms/{roomId}/meetings/active", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := getSvc(w, r)
		if svc == nil {
			return
		}
		resp, err := svc.GetActiveMeetingByRoom(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("roomId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	// End a meeting session
	mux.HandleFunc("POST /api/v1/rtc/meetings/{meetingId}/end", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := getSvc(w, r)
		if svc == nil {
			return
		}
		mtg, err := svc.EndMeeting(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("meetingId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"meeting": mtg})
	}))

	// Append transcript segment + broadcast rtc.transcript_added WS event
	mux.HandleFunc("POST /api/v1/rtc/meetings/{meetingId}/transcripts", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := getSvc(w, r)
		if svc == nil {
			return
		}
		var req rtc.AddTranscriptRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		seg, err := svc.AddTranscriptSegment(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("meetingId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, map[string]any{"segment": seg})
	}))

	// List transcript segments for a meeting
	mux.HandleFunc("GET /api/v1/rtc/meetings/{meetingId}/transcripts", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := getSvc(w, r)
		if svc == nil {
			return
		}
		var afterSeq int64
		if raw := strings.TrimSpace(r.URL.Query().Get("after_seq")); raw != "" {
			v, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || v < 0 {
				WriteProblem(w, http.StatusBadRequest, "validation_error", "invalid after_seq", GetRequestID(r.Context()), nil)
				return
			}
			afterSeq = v
		}
		limit := 200
		if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v <= 0 || v > 500 {
				WriteProblem(w, http.StatusBadRequest, "validation_error", "limit must be an integer between 1 and 500", GetRequestID(r.Context()), nil)
				return
			}
			limit = v
		}
		meetingID := r.PathValue("meetingId")
		segs, err := svc.ListTranscriptSegments(r.Context(), cctx.ChannelID, cctx.Principal.UserID, meetingID, afterSeq, limit)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"meeting_id": meetingID,
			"segments":   segs,
		})
	}))

	// Multipart audio transcription via configured OpenAI/Whisper-compatible STT endpoint
	mux.HandleFunc("POST /api/v1/rtc/meetings/{meetingId}/audio-transcribe", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := getSvc(w, r)
		if svc == nil {
			return
		}
		// Hard cap request body at 26 MiB before multipart parsing.
		r.Body = http.MaxBytesReader(w, r.Body, (25<<20)+(1<<20))
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "invalid or oversized multipart audio upload", GetRequestID(r.Context()), nil)
			return
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}

		file, hdr, err := r.FormFile("audio")
		if err != nil {
			file, hdr, err = r.FormFile("file")
		}
		if err != nil {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "multipart field 'audio' or 'file' is required", GetRequestID(r.Context()), nil)
			return
		}
		defer file.Close()

		audioBytes, err := io.ReadAll(io.LimitReader(file, (25<<20)+1))
		if err != nil {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "failed reading audio upload", GetRequestID(r.Context()), nil)
			return
		}
		if len(audioBytes) > 25<<20 {
			WriteProblem(w, http.StatusRequestEntityTooLarge, "audio_too_large", "audio clip exceeds 25 MiB limit", GetRequestID(r.Context()), nil)
			return
		}

		filename := "clip.webm"
		if hdr != nil && strings.TrimSpace(hdr.Filename) != "" {
			filename = hdr.Filename
		}
		speakerID := strings.TrimSpace(r.FormValue("speaker_id"))
		speakerName := strings.TrimSpace(r.FormValue("speaker_name"))
		language := strings.TrimSpace(r.FormValue("language"))
		var startMs, endMs int64
		hasEndMs := false
		if rawStart := strings.TrimSpace(r.FormValue("start_ms")); rawStart != "" {
			v, pErr := strconv.ParseInt(rawStart, 10, 64)
			if pErr != nil || v < 0 {
				WriteProblem(w, http.StatusBadRequest, "validation_error", "start_ms must be a non-negative integer", GetRequestID(r.Context()), nil)
				return
			}
			startMs = v
		}
		if rawEnd := strings.TrimSpace(r.FormValue("end_ms")); rawEnd != "" {
			v, pErr := strconv.ParseInt(rawEnd, 10, 64)
			if pErr != nil || v < 0 {
				WriteProblem(w, http.StatusBadRequest, "validation_error", "end_ms must be a non-negative integer", GetRequestID(r.Context()), nil)
				return
			}
			endMs = v
			hasEndMs = true
		}
		if hasEndMs && endMs < startMs {
			WriteProblem(w, http.StatusBadRequest, "validation_error", "end_ms must be greater than or equal to start_ms", GetRequestID(r.Context()), nil)
			return
		}

		resp, err := svc.TranscribeAudio(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("meetingId"), audioBytes, filename, speakerID, speakerName, language, startMs, endMs)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, resp)
	}))

	// Generate structured AI Meeting Notes (3-tier: LLM -> Office Bridge -> Zero-Key Offline Extractor)
	mux.HandleFunc("POST /api/v1/rtc/meetings/{meetingId}/notes/generate", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := getSvc(w, r)
		if svc == nil {
			return
		}
		var req rtc.GenerateNotesRequest
		if r.Body != nil && r.ContentLength != 0 {
			if err := decodeJSONBody(r, &req, 1<<20); err != nil && !errors.Is(err, io.EOF) {
				WriteProblemDetails(w, r, err)
				return
			}
		}
		resp, err := svc.GenerateMeetingNotes(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("meetingId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusCreated, resp)
	}))

	// Publish AI Meeting Notes card to conversation + optionally create real Denv WorkItems
	mux.HandleFunc("POST /api/v1/rtc/meetings/{meetingId}/notes/publish", s.authMW.requireWriteGate(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := getSvc(w, r)
		if svc == nil {
			return
		}
		var req rtc.PublishNotesRequest
		if r.Body != nil && r.ContentLength != 0 {
			if err := decodeJSONBody(r, &req, 1<<20); err != nil && !errors.Is(err, io.EOF) {
				WriteProblemDetails(w, r, err)
				return
			}
		}
		resp, err := svc.PublishMeetingNotes(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("meetingId"), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	// List historical meetings & AI notes for a conversation
	mux.HandleFunc("GET /api/v1/rtc/conversations/{conversationId}/meetings", s.authMW.authenticateChannel(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := getSvc(w, r)
		if svc == nil {
			return
		}
		resp, err := svc.ListConversationMeetings(r.Context(), cctx.ChannelID, cctx.Principal.UserID, r.PathValue("conversationId"))
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	// Admin RTC + Relay + AI Meeting Notes runtime configuration (owner/admin only)
	mux.HandleFunc("GET /api/v1/admin/rtc", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, _ ChannelContext) {
		svc := getSvc(w, r)
		if svc == nil {
			return
		}
		resp, err := svc.GetAdminConfig(r.Context())
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("PUT /api/v1/admin/rtc", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, cctx ChannelContext) {
		svc := getSvc(w, r)
		if svc == nil {
			return
		}
		if s.gate != nil {
			if err := s.gate.AllowWrite(r.Context()); err != nil {
				WriteProblemDetails(w, r, err)
				return
			}
		}
		var req rtc.AdminRTCUpdateRequest
		if err := decodeJSONBody(r, &req, 1<<20); err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		resp, err := svc.UpdateAdminConfig(r.Context(), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		s.appendSelfhostAudit(r.Context(), SelfhostAuditEntry{
			ChannelID:    cctx.ChannelID,
			ActorUserID:  cctx.Principal.UserID,
			ActorHandle:  cctx.Principal.Handle,
			ActorIP:      s.ClientIPString(r),
			Action:       "admin.rtc.updated",
			ResourceType: "rtc",
			ResourceID:   cctx.ChannelID,
			Status:       "ok",
			RequestID:    GetRequestID(r.Context()),
			Metadata: map[string]any{
				"sfu_provider": string(resp.Provider),
			},
		})
		WriteJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("POST /api/v1/admin/rtc/test", s.authMW.requireAdmin(func(w http.ResponseWriter, r *http.Request, _ ChannelContext) {
		svc := getSvc(w, r)
		if svc == nil {
			return
		}
		var req rtc.AdminRTCTestRequest
		if r.Body != nil && r.ContentLength != 0 {
			if err := decodeJSONBody(r, &req, 1<<20); err != nil && !errors.Is(err, io.EOF) {
				WriteProblemDetails(w, r, err)
				return
			}
		}
		resp, err := svc.TestAdminConfig(r.Context(), req)
		if err != nil {
			WriteProblemDetails(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, resp)
	}))
}
