package rtc

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// CallMode describes the user-facing call modality shown on call cards and active-room banners.
type CallMode string

const (
	CallModeAudio  CallMode = "audio"
	CallModeVideo  CallMode = "video"
	CallModeScreen CallMode = "screen"
)

func (m CallMode) Valid() bool {
	switch m {
	case CallModeAudio, CallModeVideo, CallModeScreen:
		return true
	default:
		return false
	}
}

func normalizeCallMode(raw string, mediaKind protocol.RtcMediaKind) CallMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "audio":
		return CallModeAudio
	case "video":
		return CallModeVideo
	case "screen":
		return CallModeScreen
	}
	if mediaKind == protocol.RtcMediaKindAudioScreen {
		return CallModeVideo
	}
	return CallModeAudio
}

func mediaKindForCallMode(mode CallMode) protocol.RtcMediaKind {
	switch mode {
	case CallModeVideo, CallModeScreen:
		return protocol.RtcMediaKindAudioScreen
	default:
		return protocol.RtcMediaKindAudio
	}
}

// CallParticipantDto represents a participant currently in (or recorded on) a group/DM call.
type CallParticipantDto struct {
	UserID      string `json:"user_id"`
	DisplayName string `json:"display_name"`
	AvatarURL   string `json:"avatar_url,omitempty"`
	JoinedAt    int64  `json:"joined_at"`
}

// CallRoomStateDto is returned by GET /api/v1/rtc/conversations/{conversationId}/active-room
// and broadcast over WebSocket as the `rtc.room_state` event payload.
type CallRoomStateDto struct {
	RoomID          string               `json:"room_id"`
	ConversationID  string               `json:"conversation_id"`
	Mode            CallMode             `json:"mode"`
	MeetingID       string               `json:"meeting_id"`
	InitiatorUserID string               `json:"initiator_user_id"`
	InitiatorName   string               `json:"initiator_name"`
	Participants    []CallParticipantDto `json:"participants"`
	StartedAt       int64                `json:"started_at"`
	Status          string               `json:"status"` // "active" | "ended"
	CallMessageID   string               `json:"call_message_id"`
	DurationSec     *int64               `json:"duration_sec,omitempty"`
	NoteID          string               `json:"note_id,omitempty"`
}

// CallCardPayload is stored under `payload_json.call_card` on the conversation's Call Card message.
// Field names match DenvCallCardPayload in packages/chat-kit.
type CallCardPayload struct {
	RoomID        string               `json:"room_id"`
	MeetingID     string               `json:"meeting_id,omitempty"`
	Mode          CallMode             `json:"mode"`
	Status        string               `json:"status"` // "active" | "ended"
	InitiatorID   string               `json:"initiator_id"`
	InitiatorName string               `json:"initiator_name"`
	Participants  []CallParticipantDto `json:"participants"`
	StartedAt     int64                `json:"started_at"`
	DurationSec   *int64               `json:"duration_sec,omitempty"`
	NoteID        string               `json:"note_id,omitempty"`
}

func (r CallRoomStateDto) ToCallCardPayload() CallCardPayload {
	parts := r.Participants
	if parts == nil {
		parts = []CallParticipantDto{}
	}
	return CallCardPayload{
		RoomID:        r.RoomID,
		MeetingID:     r.MeetingID,
		Mode:          r.Mode,
		Status:        r.Status,
		InitiatorID:   r.InitiatorUserID,
		InitiatorName: r.InitiatorName,
		Participants:  parts,
		StartedAt:     r.StartedAt,
		DurationSec:   r.DurationSec,
		NoteID:        r.NoteID,
	}
}

// ActiveRoomResponse is returned by GET /api/v1/rtc/conversations/{conversationId}/active-room.
type ActiveRoomResponse struct {
	Active bool              `json:"active"`
	Room   *CallRoomStateDto `json:"room,omitempty"`
}

// JoinCallRoomRequest is the optional JSON body for POST /api/v1/rtc/rooms/{roomId}/join.
type JoinCallRoomRequest struct {
	ConversationID string `json:"conversation_id,omitempty"`
	Mode           string `json:"mode,omitempty"` // "audio" | "video" | "screen"
}

// JoinCallRoomResponse is returned by POST /api/v1/rtc/rooms/{roomId}/join.
type JoinCallRoomResponse struct {
	Room           CallRoomStateDto        `json:"room"`
	RoomID         string                  `json:"room_id"`
	ConversationID string                  `json:"conversation_id"`
	Provider       ProviderKind            `json:"provider"`
	Endpoint       string                  `json:"endpoint,omitempty"`
	Token          string                  `json:"token,omitempty"`
	ExpiresAt      int64                   `json:"expires_at,omitempty"`
	ICEServers     []protocol.IceServerDto `json:"ice_servers"`
	DERPServers    []DERPServerConfig      `json:"derp_servers,omitempty"`
}

// LeaveCallRoomResponse is returned by POST /api/v1/rtc/rooms/{roomId}/leave.
type LeaveCallRoomResponse struct {
	Room  CallRoomStateDto `json:"room"`
	Ended bool             `json:"ended"`
}

// IMEventBroadcaster matches gateway.Hub.BroadcastIMEvent without an import cycle.
type IMEventBroadcaster interface {
	BroadcastIMEvent(channelID, conversationID string, ev protocol.ImEventPayload)
}

// CallCardMessagePublisher persists and broadcasts a call_record message containing payload_json.call_card.
type CallCardMessagePublisher interface {
	PublishCallCardMessage(ctx context.Context, channelID, convID, actorID, clientMsgID, bodyText string, payloadJSON map[string]json.RawMessage) (protocol.MessageDto, error)
}

// --- Process-local registries linking rtc.Service and rtc.NotesService sharing the same store.Store ---

var (
	notesServiceByStore sync.Map // map[store.Store]*NotesService
	rtcServiceByStore   sync.Map // map[store.Store]*Service
)

func registerNotesServiceForStore(st store.Store, svc *NotesService) {
	if st == nil || svc == nil {
		return
	}
	notesServiceByStore.Store(st, svc)
}

func unregisterNotesServiceForStore(st store.Store, svc *NotesService) {
	if st == nil || svc == nil {
		return
	}
	notesServiceByStore.CompareAndDelete(st, svc)
}

func lookupNotesServiceForStore(st store.Store) *NotesService {
	if st == nil {
		return nil
	}
	if v, ok := notesServiceByStore.Load(st); ok {
		if svc, ok2 := v.(*NotesService); ok2 {
			return svc
		}
	}
	return nil
}

func registerRTCServiceForStore(st store.Store, svc *Service) {
	if st == nil || svc == nil {
		return
	}
	rtcServiceByStore.Store(st, svc)
}

func unregisterRTCServiceForStore(st store.Store, svc *Service) {
	if st == nil || svc == nil {
		return
	}
	rtcServiceByStore.CompareAndDelete(st, svc)
}

func lookupRTCServiceForStore(st store.Store) *Service {
	if st == nil {
		return nil
	}
	if v, ok := rtcServiceByStore.Load(st); ok {
		if svc, ok2 := v.(*Service); ok2 {
			return svc
		}
	}
	return nil
}

// --- NotesStore CRUD for rtc_call_rooms ---

type callRoomRecord struct {
	ChannelID string
	EndedAt   *int64
	UpdatedAt int64
	State     CallRoomStateDto
}

func (s *NotesStore) UpsertCallRoom(ctx context.Context, rec callRoomRecord) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	parts := rec.State.Participants
	if parts == nil {
		parts = []CallParticipantDto{}
	}
	partsJSON, err := json.Marshal(parts)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, s.q(`
		INSERT INTO rtc_call_rooms (
			room_id, channel_id, conversation_id, mode, meeting_id,
			initiator_user_id, initiator_name, participants_json, status,
			call_message_id, started_at, ended_at, duration_sec, note_id, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (room_id) DO UPDATE SET
			mode              = excluded.mode,
			meeting_id        = CASE WHEN excluded.meeting_id <> '' THEN excluded.meeting_id ELSE rtc_call_rooms.meeting_id END,
			participants_json = excluded.participants_json,
			status            = excluded.status,
			call_message_id   = CASE WHEN excluded.call_message_id <> '' THEN excluded.call_message_id ELSE rtc_call_rooms.call_message_id END,
			ended_at          = excluded.ended_at,
			duration_sec      = excluded.duration_sec,
			note_id           = CASE WHEN excluded.note_id <> '' THEN excluded.note_id ELSE rtc_call_rooms.note_id END,
			updated_at        = excluded.updated_at
	`),
		rec.State.RoomID, rec.ChannelID, rec.State.ConversationID, string(rec.State.Mode), rec.State.MeetingID,
		rec.State.InitiatorUserID, rec.State.InitiatorName, string(partsJSON), rec.State.Status,
		rec.State.CallMessageID, rec.State.StartedAt, rec.EndedAt, rec.State.DurationSec, rec.State.NoteID, rec.UpdatedAt,
	)
	return err
}

func (s *NotesStore) GetCallRoomByID(ctx context.Context, channelID, roomID string) (callRoomRecord, error) {
	row := s.db.QueryRowContext(ctx, s.q(`
		SELECT room_id, channel_id, conversation_id, mode, meeting_id,
		       initiator_user_id, initiator_name, participants_json, status,
		       call_message_id, started_at, ended_at, duration_sec, note_id, updated_at
		FROM rtc_call_rooms
		WHERE room_id = ? AND channel_id = ?
	`), roomID, channelID)
	return scanCallRoomRow(row)
}

func (s *NotesStore) GetActiveCallRoomByConversation(ctx context.Context, channelID, conversationID string) (callRoomRecord, error) {
	row := s.db.QueryRowContext(ctx, s.q(`
		SELECT room_id, channel_id, conversation_id, mode, meeting_id,
		       initiator_user_id, initiator_name, participants_json, status,
		       call_message_id, started_at, ended_at, duration_sec, note_id, updated_at
		FROM rtc_call_rooms
		WHERE channel_id = ? AND conversation_id = ? AND status = 'active'
		ORDER BY started_at DESC
		LIMIT 1
	`), channelID, conversationID)
	return scanCallRoomRow(row)
}

func (s *NotesStore) GetCallRoomByMeetingID(ctx context.Context, channelID, meetingID string) (callRoomRecord, error) {
	row := s.db.QueryRowContext(ctx, s.q(`
		SELECT room_id, channel_id, conversation_id, mode, meeting_id,
		       initiator_user_id, initiator_name, participants_json, status,
		       call_message_id, started_at, ended_at, duration_sec, note_id, updated_at
		FROM rtc_call_rooms
		WHERE channel_id = ? AND meeting_id = ?
		ORDER BY started_at DESC
		LIMIT 1
	`), channelID, meetingID)
	return scanCallRoomRow(row)
}

func (s *NotesStore) ListActiveCallRoomsByChannel(ctx context.Context, channelID string) ([]callRoomRecord, error) {
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT room_id, channel_id, conversation_id, mode, meeting_id,
		       initiator_user_id, initiator_name, participants_json, status,
		       call_message_id, started_at, ended_at, duration_sec, note_id, updated_at
		FROM rtc_call_rooms
		WHERE channel_id = ? AND status = 'active'
		ORDER BY started_at DESC
	`), channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]callRoomRecord, 0)
	for rows.Next() {
		rec, err := scanCallRoomRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func scanCallRoomRow(r rowScanner) (callRoomRecord, error) {
	var rec callRoomRecord
	var modeStr, partRaw string
	var endedAt, durSec sql.NullInt64
	if err := r.Scan(
		&rec.State.RoomID, &rec.ChannelID, &rec.State.ConversationID, &modeStr, &rec.State.MeetingID,
		&rec.State.InitiatorUserID, &rec.State.InitiatorName, &partRaw, &rec.State.Status,
		&rec.State.CallMessageID, &rec.State.StartedAt, &endedAt, &durSec, &rec.State.NoteID, &rec.UpdatedAt,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return callRoomRecord{}, ErrRoomNotFound
		}
		return callRoomRecord{}, err
	}
	rec.State.Mode = normalizeCallMode(modeStr, protocol.RtcMediaKindAudio)
	if endedAt.Valid {
		v := endedAt.Int64
		rec.EndedAt = &v
	}
	if durSec.Valid {
		v := durSec.Int64
		rec.State.DurationSec = &v
	}
	if strings.TrimSpace(partRaw) != "" {
		_ = json.Unmarshal([]byte(partRaw), &rec.State.Participants)
	}
	if rec.State.Participants == nil {
		rec.State.Participants = []CallParticipantDto{}
	}
	return rec, nil
}

// --- NotesService Discoverable Call Room Lifecycle ---

func (s *NotesService) resolveCallParticipant(ctx context.Context, channelID, userID string, joinedAt int64) CallParticipantDto {
	uid := strings.TrimSpace(userID)
	p := CallParticipantDto{
		UserID:      uid,
		DisplayName: uid,
		JoinedAt:    joinedAt,
	}
	if m, err := s.appStore.GetChannelMember(ctx, channelID, uid); err == nil {
		if dn := strings.TrimSpace(m.DisplayName); dn != "" {
			p.DisplayName = dn
		} else if h := strings.TrimSpace(m.Handle); h != "" {
			p.DisplayName = h
		}
		p.AvatarURL = strings.TrimSpace(m.AvatarURL)
	}
	if p.DisplayName == uid || p.AvatarURL == "" {
		if u, err := s.appStore.GetUserByID(ctx, uid); err == nil {
			if p.DisplayName == uid {
				if dn := strings.TrimSpace(u.DisplayName); dn != "" {
					p.DisplayName = dn
				} else if h := strings.TrimSpace(u.Handle); h != "" {
					p.DisplayName = h
				}
			}
			if p.AvatarURL == "" {
				p.AvatarURL = strings.TrimSpace(u.AvatarURL)
			}
		}
	}
	return p
}

func upsertCallParticipant(existing []CallParticipantDto, p CallParticipantDto) ([]CallParticipantDto, bool) {
	out := make([]CallParticipantDto, 0, len(existing)+1)
	found := false
	changed := false
	for _, cur := range existing {
		if cur.UserID == p.UserID {
			found = true
			updated := cur
			if p.DisplayName != "" && updated.DisplayName != p.DisplayName {
				updated.DisplayName = p.DisplayName
				changed = true
			}
			if p.AvatarURL != "" && updated.AvatarURL != p.AvatarURL {
				updated.AvatarURL = p.AvatarURL
				changed = true
			}
			out = append(out, updated)
			continue
		}
		out = append(out, cur)
	}
	if !found {
		out = append(out, p)
		changed = true
	}
	return out, changed
}

func removeCallParticipant(existing []CallParticipantDto, userID string) ([]CallParticipantDto, bool) {
	out := make([]CallParticipantDto, 0, len(existing))
	removed := false
	for _, cur := range existing {
		if cur.UserID == userID {
			removed = true
			continue
		}
		out = append(out, cur)
	}
	return out, removed
}

func callCardSummaryText(state CallRoomStateDto) string {
	label := "语音通话"
	switch state.Mode {
	case CallModeVideo:
		label = "视频通话"
	case CallModeScreen:
		label = "共享屏幕通话"
	}
	initiator := strings.TrimSpace(state.InitiatorName)
	if initiator == "" {
		initiator = state.InitiatorUserID
	}
	if state.Status == "ended" {
		dur := int64(0)
		if state.DurationSec != nil && *state.DurationSec > 0 {
			dur = *state.DurationSec
		}
		return fmt.Sprintf("%s已结束 · 时长 %02d:%02d", label, dur/60, dur%60)
	}
	return fmt.Sprintf("%s 发起了%s", initiator, label)
}

func (s *NotesService) broadcastRoomState(channelID string, state CallRoomStateDto) {
	if s.broadcaster == nil {
		return
	}
	s.broadcaster.BroadcastConversationSignal(channelID, state.ConversationID, "rtc.room_state", state)
}

func (s *NotesService) publishInitialCallCard(ctx context.Context, channelID, actorID string, state CallRoomStateDto) (string, error) {
	cardRaw, err := json.Marshal(state.ToCallCardPayload())
	if err != nil {
		return "", err
	}
	payload := map[string]json.RawMessage{
		"call_card": cardRaw,
	}
	bodyText := callCardSummaryText(state)
	clientMsgID := "call_card_" + state.RoomID

	if s.callCardPub != nil {
		msg, err := s.callCardPub.PublishCallCardMessage(ctx, channelID, state.ConversationID, actorID, clientMsgID, bodyText, payload)
		if err != nil {
			return "", err
		}
		return msg.ID, nil
	}

	// Fallback when NotesService is used directly in unit tests without im.Service wrapper.
	msg, dedup, err := s.appStore.InsertMessageIdempotent(ctx, store.MessageRecord{
		ID:             protocol.NewID(protocol.IdPrefixMessage),
		ChannelID:      channelID,
		ConversationID: state.ConversationID,
		SenderKind:     protocol.MessageSenderKindUser,
		SenderID:       actorID,
		ClientMsgID:    clientMsgID,
		Kind:           protocol.MessageKindCallRecord,
		BodyText:       bodyText,
		PayloadJSON:    payload,
		CreatedAt:      state.StartedAt,
	}, nil)
	if err != nil {
		return "", err
	}
	if !dedup && s.imBroadcaster != nil {
		cid := channelID
		msgCopy := msg
		s.imBroadcaster.BroadcastIMEvent(channelID, state.ConversationID, protocol.ImEventPayload{
			EventKind:      protocol.ImEventKindMessageCreated,
			ChannelID:      &cid,
			ConversationID: state.ConversationID,
			Seq:            msg.Seq,
			Message:        &msgCopy,
		})
	}
	return msg.ID, nil
}

func (s *NotesService) updateCallCardMessage(ctx context.Context, channelID string, state CallRoomStateDto) {
	if strings.TrimSpace(state.CallMessageID) == "" {
		return
	}
	existing, err := s.appStore.GetMessageByID(ctx, channelID, state.CallMessageID)
	if err != nil {
		return
	}
	payload := make(map[string]json.RawMessage, len(existing.PayloadJSON)+1)
	for k, v := range existing.PayloadJSON {
		payload[k] = v
	}
	cardRaw, err := json.Marshal(state.ToCallCardPayload())
	if err != nil {
		return
	}
	payload["call_card"] = cardRaw

	updated, err := s.appStore.UpdateMessagePayload(ctx, channelID, state.CallMessageID, payload)
	if err != nil {
		return
	}
	if s.imBroadcaster != nil {
		cid := channelID
		msgCopy := updated
		s.imBroadcaster.BroadcastIMEvent(channelID, state.ConversationID, protocol.ImEventPayload{
			EventKind:      protocol.ImEventKindMessageUpdated,
			ChannelID:      &cid,
			ConversationID: state.ConversationID,
			Seq:            updated.Seq,
			Message:        &msgCopy,
		})
	}
}

// GetActiveCallRoom returns the currently active call for conversationId after strict ACL validation.
func (s *NotesService) GetActiveCallRoom(ctx context.Context, channelID, userID, conversationID string) (ActiveRoomResponse, error) {
	cid := strings.TrimSpace(channelID)
	uid := strings.TrimSpace(userID)
	cvid := strings.TrimSpace(conversationID)
	if _, err := s.requireConversationRead(ctx, cid, uid, cvid); err != nil {
		return ActiveRoomResponse{}, err
	}
	rec, err := s.notesStore.GetActiveCallRoomByConversation(ctx, cid, cvid)
	if err != nil {
		if errors.Is(err, ErrRoomNotFound) {
			return ActiveRoomResponse{Active: false}, nil
		}
		return ActiveRoomResponse{}, err
	}
	st := rec.State
	return ActiveRoomResponse{
		Active: true,
		Room:   &st,
	}, nil
}

// EnsureCallRoomStarted creates (or joins an existing active) discoverable call room,
// persists the Call Card message (`payload_json.call_card`), creates/links the active meeting,
// and broadcasts `rtc.room_state` (plus `message.updated` if joining an existing active call).
func (s *NotesService) EnsureCallRoomStarted(ctx context.Context, channelID, userID, roomID, conversationID string, mode CallMode) (CallRoomStateDto, error) {
	cid := strings.TrimSpace(channelID)
	uid := strings.TrimSpace(userID)
	rid := strings.TrimSpace(roomID)
	cvid := strings.TrimSpace(conversationID)
	if cid == "" || rid == "" || cvid == "" {
		return CallRoomStateDto{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "channel_id, room_id, and conversation_id are required", nil)
	}
	if !mode.Valid() {
		mode = CallModeAudio
	}
	if _, err := s.requireConversationRead(ctx, cid, uid, cvid); err != nil {
		return CallRoomStateDto{}, err
	}

	s.callMu.Lock()
	defer s.callMu.Unlock()

	nowMs := s.clock()
	caller := s.resolveCallParticipant(ctx, cid, uid, nowMs)

	existing, err := s.notesStore.GetCallRoomByID(ctx, cid, rid)
	if err == nil {
		if existing.State.ConversationID != cvid {
			return CallRoomStateDto{}, ErrForbidden
		}
		if existing.State.Status == "ended" {
			return CallRoomStateDto{}, newError(ErrConflict.HTTPStatus, "call_already_ended", "call has already ended", nil)
		}
		if existing.State.Status == "active" {
			parts, changed := upsertCallParticipant(existing.State.Participants, caller)
			existing.State.Participants = parts
			if mode == CallModeScreen || (mode == CallModeVideo && existing.State.Mode == CallModeAudio) {
				existing.State.Mode = mode
				changed = true
			}
			if existing.State.MeetingID != "" {
				_ = s.notesStore.UpsertMeetingParticipant(ctx, cid, existing.State.MeetingID, MeetingParticipant{
					UserID:      caller.UserID,
					DisplayName: caller.DisplayName,
					JoinedAt:    nowMs,
				}, nowMs)
			}
			if changed {
				existing.UpdatedAt = nowMs
				if uErr := s.notesStore.UpsertCallRoom(ctx, existing); uErr != nil {
					return CallRoomStateDto{}, uErr
				}
				s.updateCallCardMessage(ctx, cid, existing.State)
			}
			s.broadcastRoomState(cid, existing.State)
			return existing.State, nil
		}
	}
	if err != nil && !errors.Is(err, ErrRoomNotFound) {
		return CallRoomStateDto{}, err
	}

	// Ensure a linked active meeting exists so meeting notes automatically attach back to this call.
	meetingID := ""
	if detail, _, mErr := s.CreateOrGetActiveMeeting(ctx, cid, uid, rid, CreateMeetingRequest{
		ConversationID: cvid,
		Participants: []CreateMeetingParticipantInput{
			{UserID: caller.UserID, DisplayName: caller.DisplayName},
		},
	}); mErr == nil {
		meetingID = detail.Meeting.ID
	}

	state := CallRoomStateDto{
		RoomID:          rid,
		ConversationID:  cvid,
		Mode:            mode,
		MeetingID:       meetingID,
		InitiatorUserID: caller.UserID,
		InitiatorName:   caller.DisplayName,
		Participants:    []CallParticipantDto{caller},
		StartedAt:       nowMs,
		Status:          "active",
	}

	// Persist Call Card message in conversation (best-effort only if conversation is read-only;
	// succeeds for all writable conversations and broadcasts message.created automatically).
	if msgID, pErr := s.publishInitialCallCard(ctx, cid, uid, state); pErr == nil {
		state.CallMessageID = msgID
	}

	rec := callRoomRecord{
		ChannelID: cid,
		UpdatedAt: nowMs,
		State:     state,
	}
	if err := s.notesStore.UpsertCallRoom(ctx, rec); err != nil {
		return CallRoomStateDto{}, err
	}
	s.broadcastRoomState(cid, state)
	return state, nil
}

// JoinCallRoom adds caller to an active call room (strict conversation read ACL),
// updates the call_card message, broadcasts `rtc.room_state` + `message.updated`,
// and returns fresh provider credentials + ICE servers.
func (s *NotesService) JoinCallRoom(ctx context.Context, channelID, userID, roomID string, req JoinCallRoomRequest) (JoinCallRoomResponse, error) {
	cid := strings.TrimSpace(channelID)
	uid := strings.TrimSpace(userID)
	rid := strings.TrimSpace(roomID)
	if cid == "" || rid == "" {
		return JoinCallRoomResponse{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "channel_id and room_id are required", nil)
	}
	if uid == "" {
		return JoinCallRoomResponse{}, ErrUnauthorized
	}

	reqConvID := strings.TrimSpace(req.ConversationID)
	rec, err := s.notesStore.GetCallRoomByID(ctx, cid, rid)
	if err != nil {
		if !errors.Is(err, ErrRoomNotFound) {
			return JoinCallRoomResponse{}, err
		}
		// Room not yet tracked in rtc_call_rooms — resolve conversation_id from active meeting or request body.
		cvid := reqConvID
		if mtg, mErr := s.notesStore.GetLatestMeetingByRoom(ctx, cid, rid); mErr == nil {
			if cvid != "" && cvid != mtg.ConversationID {
				return JoinCallRoomResponse{}, ErrForbidden
			}
			cvid = mtg.ConversationID
		}
		if cvid == "" {
			return JoinCallRoomResponse{}, ErrRoomNotFound
		}
		mode := normalizeCallMode(req.Mode, protocol.RtcMediaKindAudio)
		state, sErr := s.EnsureCallRoomStarted(ctx, cid, uid, rid, cvid, mode)
		if sErr != nil {
			return JoinCallRoomResponse{}, sErr
		}
		return s.buildJoinCallRoomResponse(ctx, cid, uid, state)
	}

	if reqConvID != "" && reqConvID != rec.State.ConversationID {
		return JoinCallRoomResponse{}, ErrForbidden
	}
	if _, err := s.requireConversationRead(ctx, cid, uid, rec.State.ConversationID); err != nil {
		return JoinCallRoomResponse{}, err
	}
	if rec.State.Status == "ended" {
		return JoinCallRoomResponse{}, newError(ErrConflict.HTTPStatus, "call_already_ended", "call has already ended", nil)
	}

	s.callMu.Lock()
	// Re-fetch under lock to avoid lost updates under concurrent joins/leaves.
	rec, err = s.notesStore.GetCallRoomByID(ctx, cid, rid)
	if err != nil {
		s.callMu.Unlock()
		return JoinCallRoomResponse{}, err
	}
	if rec.State.Status == "ended" {
		s.callMu.Unlock()
		return JoinCallRoomResponse{}, newError(ErrConflict.HTTPStatus, "call_already_ended", "call has already ended", nil)
	}

	nowMs := s.clock()
	caller := s.resolveCallParticipant(ctx, cid, uid, nowMs)
	parts, changed := upsertCallParticipant(rec.State.Participants, caller)
	rec.State.Participants = parts
	if reqMode := strings.ToLower(strings.TrimSpace(req.Mode)); reqMode == "screen" && rec.State.Mode != CallModeScreen {
		rec.State.Mode = CallModeScreen
		changed = true
	} else if reqMode == "video" && rec.State.Mode == CallModeAudio {
		rec.State.Mode = CallModeVideo
		changed = true
	}
	if rec.State.MeetingID != "" {
		_ = s.notesStore.UpsertMeetingParticipant(ctx, cid, rec.State.MeetingID, MeetingParticipant{
			UserID:      caller.UserID,
			DisplayName: caller.DisplayName,
			JoinedAt:    nowMs,
		}, nowMs)
	}
	if changed {
		rec.UpdatedAt = nowMs
		if err := s.notesStore.UpsertCallRoom(ctx, rec); err != nil {
			s.callMu.Unlock()
			return JoinCallRoomResponse{}, err
		}
		s.updateCallCardMessage(ctx, cid, rec.State)
	}
	state := rec.State
	s.callMu.Unlock()

	s.broadcastRoomState(cid, state)
	return s.buildJoinCallRoomResponse(ctx, cid, uid, state)
}

func (s *NotesService) buildJoinCallRoomResponse(ctx context.Context, channelID, userID string, state CallRoomStateDto) (JoinCallRoomResponse, error) {
	rtCfg, err := s.runtimeCfg.Get(ctx)
	if err != nil {
		return JoinCallRoomResponse{}, err
	}
	prov := ResolveProvider(rtCfg, s.clock)
	tokRes, err := prov.IssueRoomToken(ctx, RoomTokenRequest{
		ChannelID:      channelID,
		ConversationID: state.ConversationID,
		RoomID:         state.RoomID,
		UserID:         userID,
		DisplayName:    s.resolveDisplayName(ctx, channelID, userID),
	})
	if err != nil {
		return JoinCallRoomResponse{}, err
	}
	iceServers := s.buildDynamicICEServers(ctx, rtCfg, channelID, userID)
	return JoinCallRoomResponse{
		Room:           state,
		RoomID:         state.RoomID,
		ConversationID: state.ConversationID,
		Provider:       tokRes.Provider,
		Endpoint:       tokRes.Endpoint,
		Token:          tokRes.Token,
		ExpiresAt:      tokRes.ExpiresAt,
		ICEServers:     iceServers,
		DERPServers:    nonNilDERPs(rtCfg.DERPServers),
	}, nil
}

// LeaveCallRoom removes caller from a call room, ends the call when the last participant leaves,
// updates the persisted call_card message (`status: "ended"`, `duration_sec`, `note_id`),
// and broadcasts BOTH `rtc.room_state` AND `message.updated`.
func (s *NotesService) LeaveCallRoom(ctx context.Context, channelID, userID, roomID string) (LeaveCallRoomResponse, error) {
	cid := strings.TrimSpace(channelID)
	uid := strings.TrimSpace(userID)
	rid := strings.TrimSpace(roomID)
	if cid == "" || rid == "" {
		return LeaveCallRoomResponse{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "channel_id and room_id are required", nil)
	}
	if uid == "" {
		return LeaveCallRoomResponse{}, ErrUnauthorized
	}

	rec, err := s.notesStore.GetCallRoomByID(ctx, cid, rid)
	if err != nil {
		return LeaveCallRoomResponse{}, err
	}
	if _, err := s.requireConversationRead(ctx, cid, uid, rec.State.ConversationID); err != nil {
		return LeaveCallRoomResponse{}, err
	}

	state, ended, err := s.leaveCallRoomInternal(ctx, cid, rid, uid)
	if err != nil {
		return LeaveCallRoomResponse{}, err
	}

	// Synchronize in-memory SFU state AFTER releasing callMu (zero deadlock risk!).
	if rtcSvc := lookupRTCServiceForStore(s.appStore); rtcSvc != nil {
		if ended {
			rtcSvc.EvictRoom(rid)
		} else {
			rtcSvc.RemoveUserPeersFromRoom(rid, uid)
		}
	}

	return LeaveCallRoomResponse{
		Room:  state,
		Ended: ended,
	}, nil
}

func (s *NotesService) leaveCallRoomInternal(ctx context.Context, channelID, roomID, userID string) (CallRoomStateDto, bool, error) {
	s.callMu.Lock()
	rec, err := s.notesStore.GetCallRoomByID(ctx, channelID, roomID)
	if err != nil {
		s.callMu.Unlock()
		return CallRoomStateDto{}, false, err
	}
	if rec.State.Status == "ended" {
		state := rec.State
		s.callMu.Unlock()
		return state, true, nil
	}

	nowMs := s.clock()
	parts, removed := removeCallParticipant(rec.State.Participants, userID)
	rec.State.Participants = parts
	ended := len(parts) == 0
	if ended {
		rec.State.Status = "ended"
		rec.EndedAt = &nowMs
		durSec := int64(0)
		if rec.State.StartedAt > 0 && nowMs > rec.State.StartedAt {
			durSec = (nowMs - rec.State.StartedAt) / 1000
		}
		rec.State.DurationSec = &durSec
		if rec.State.MeetingID != "" {
			if latest, nErr := s.notesStore.GetLatestMeetingNote(ctx, channelID, rec.State.MeetingID); nErr == nil && latest.ID != "" {
				rec.State.NoteID = latest.ID
			}
			_, _ = s.notesStore.EndMeeting(ctx, channelID, rec.State.MeetingID, nowMs)
		}
	}
	if removed || ended {
		rec.UpdatedAt = nowMs
		if err := s.notesStore.UpsertCallRoom(ctx, rec); err != nil {
			s.callMu.Unlock()
			return CallRoomStateDto{}, false, err
		}
		s.updateCallCardMessage(ctx, channelID, rec.State)
	}
	state := rec.State
	s.callMu.Unlock()

	if removed || ended {
		s.broadcastRoomState(channelID, state)
	}
	return state, ended, nil
}

// SyncPeerJoined synchronizes a WebSocket `sfu_join` (or token join) into the discoverable call room state.
func (s *NotesService) SyncPeerJoined(ctx context.Context, channelID, roomID, conversationID, userID string) {
	cid := strings.TrimSpace(channelID)
	rid := strings.TrimSpace(roomID)
	uid := strings.TrimSpace(userID)
	if cid == "" || rid == "" || uid == "" {
		return
	}

	s.callMu.Lock()
	rec, err := s.notesStore.GetCallRoomByID(ctx, cid, rid)
	if err != nil {
		s.callMu.Unlock()
		if errors.Is(err, ErrRoomNotFound) && strings.TrimSpace(conversationID) != "" {
			_, _ = s.EnsureCallRoomStarted(ctx, cid, uid, rid, conversationID, CallModeAudio)
		}
		return
	}
	if rec.State.Status != "active" {
		s.callMu.Unlock()
		return
	}
	nowMs := s.clock()
	caller := s.resolveCallParticipant(ctx, cid, uid, nowMs)
	parts, changed := upsertCallParticipant(rec.State.Participants, caller)
	if !changed {
		s.callMu.Unlock()
		return
	}
	rec.State.Participants = parts
	rec.UpdatedAt = nowMs
	if rec.State.MeetingID != "" {
		_ = s.notesStore.UpsertMeetingParticipant(ctx, cid, rec.State.MeetingID, MeetingParticipant{
			UserID:      caller.UserID,
			DisplayName: caller.DisplayName,
			JoinedAt:    nowMs,
		}, nowMs)
	}
	if uErr := s.notesStore.UpsertCallRoom(ctx, rec); uErr != nil {
		s.callMu.Unlock()
		return
	}
	s.updateCallCardMessage(ctx, cid, rec.State)
	state := rec.State
	s.callMu.Unlock()

	s.broadcastRoomState(cid, state)
}

// SyncPeerLeft synchronizes a WebSocket `sfu_leave`, `hangup`, or PeerConnection disconnect
// into the discoverable call room state (ending the call if the last participant left).
func (s *NotesService) SyncPeerLeft(ctx context.Context, channelID, roomID, userID string) {
	cid := strings.TrimSpace(channelID)
	rid := strings.TrimSpace(roomID)
	uid := strings.TrimSpace(userID)
	if cid == "" || rid == "" || uid == "" {
		return
	}
	_, ended, err := s.leaveCallRoomInternal(ctx, cid, rid, uid)
	if err == nil && ended {
		if rtcSvc := lookupRTCServiceForStore(s.appStore); rtcSvc != nil {
			rtcSvc.EvictRoom(rid)
		}
	}
}

// OnUserDisconnected removes a disconnected user from all active call rooms in channelID,
// ending any now-empty calls and broadcasting updated call_card & rtc.room_state events.
func (s *NotesService) OnUserDisconnected(ctx context.Context, channelID, userID string) {
	cid := strings.TrimSpace(channelID)
	uid := strings.TrimSpace(userID)
	if cid == "" || uid == "" {
		return
	}
	activeRooms, err := s.notesStore.ListActiveCallRoomsByChannel(ctx, cid)
	if err != nil {
		return
	}
	for _, rec := range activeRooms {
		for _, p := range rec.State.Participants {
			if p.UserID == uid {
				s.SyncPeerLeft(ctx, cid, rec.State.RoomID, uid)
				break
			}
		}
	}
}

// AttachNoteToCallRoom links a generated or published AI Meeting Note ID onto the call room
// and updates its persisted `call_card` message (`message.updated` + `rtc.room_state`).
func (s *NotesService) AttachNoteToCallRoom(ctx context.Context, channelID, meetingID, noteID string) {
	cid := strings.TrimSpace(channelID)
	mid := strings.TrimSpace(meetingID)
	nid := strings.TrimSpace(noteID)
	if cid == "" || mid == "" || nid == "" {
		return
	}

	s.callMu.Lock()
	rec, err := s.notesStore.GetCallRoomByMeetingID(ctx, cid, mid)
	if err != nil {
		s.callMu.Unlock()
		return
	}
	if rec.State.NoteID == nid {
		s.callMu.Unlock()
		return
	}
	rec.State.NoteID = nid
	rec.UpdatedAt = s.clock()
	if err := s.notesStore.UpsertCallRoom(ctx, rec); err != nil {
		s.callMu.Unlock()
		return
	}
	s.updateCallCardMessage(ctx, cid, rec.State)
	state := rec.State
	s.callMu.Unlock()

	s.broadcastRoomState(cid, state)
}
