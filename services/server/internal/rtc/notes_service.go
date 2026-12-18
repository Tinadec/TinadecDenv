package rtc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"tinadec.dev/denv/server/internal/license"
	"tinadec.dev/denv/server/internal/perm"
	"tinadec.dev/denv/server/internal/protocol"
	"tinadec.dev/denv/server/internal/store"
)

// ConversationSignalBroadcaster matches gateway.Hub.BroadcastConversationSignal without an import cycle.
type ConversationSignalBroadcaster interface {
	BroadcastConversationSignal(channelID, conversationID, op string, payload any)
}

// IMMessagePublisher publishes an AI Meeting Notes card message into a Denv conversation.
type IMMessagePublisher interface {
	PublishMeetingNoteMessage(ctx context.Context, channelID, convID, actorID, bodyText string, payloadJSON map[string]json.RawMessage) (protocol.MessageDto, error)
}

// WorkItemCreator matches work.Service.CreateWorkItem without an import cycle.
type WorkItemCreator interface {
	CreateWorkItem(ctx context.Context, channelID, actorID string, req protocol.CreateWorkItemRequest) (protocol.WorkItemDto, error)
}

// OfficeNotesRequest passes meeting transcript context to an online TinadecOffice companion.
type OfficeNotesRequest struct {
	ChannelID      string
	ConversationID string
	MeetingID      string
	MeetingTitle   string
	ActorUserID    string
	ActorName      string
	CompanionID    string
	Language       string
	CustomPrompt   string
	TranscriptText string
	Segments       []TranscriptSegmentDto
}

// GeneratedNotesPayload is the normalized structured JSON output produced by LLM, Office Bridge, or Offline Extractor.
type GeneratedNotesPayload struct {
	Title        string            `json:"title"`
	Summary      string            `json:"summary"`
	Decisions    []string          `json:"decisions"`
	ActionItems  []NoteActionItem  `json:"action_items"`
	TimelineRefs []NoteTimelineRef `json:"timeline_refs,omitempty"`
}

// OfficeBridgeDelegator bridges Priority 2 AI Meeting Notes generation to an online synced TinadecOffice companion.
type OfficeBridgeDelegator interface {
	HasOnlineCompanion(ctx context.Context, channelID, preferredCompanionID string) bool
	GenerateMeetingNotes(ctx context.Context, req OfficeNotesRequest) (GeneratedNotesPayload, string, error)
}

// NotesConfig configures NotesService.
type NotesConfig struct {
	Store                 store.Store
	NotesStore            *NotesStore // auto-opened from Store if nil
	RuntimeConfig         *RuntimeConfigManager
	LicenseGate           license.LicenseGate
	Evaluator             *perm.Evaluator
	IMPublisher           IMMessagePublisher
	CallCardPub           CallCardMessagePublisher
	IMBroadcaster         IMEventBroadcaster
	WorkCreator           WorkItemCreator
	SignalBroadcaster     ConversationSignalBroadcaster
	OfficeBridge          OfficeBridgeDelegator
	Clock                 func() int64
	AllowLoopbackForTests bool
	HTTPClient            *http.Client
}

// NotesService implements the AI Meeting Notes pipeline, discoverable call rooms,
// room token minting, and /api/v1/admin/rtc management.
type NotesService struct {
	appStore              store.Store
	notesStore            *NotesStore
	runtimeCfg            *RuntimeConfigManager
	gate                  license.LicenseGate
	eval                  *perm.Evaluator
	imPub                 IMMessagePublisher
	callCardPub           CallCardMessagePublisher
	imBroadcaster         IMEventBroadcaster
	workCreator           WorkItemCreator
	broadcaster           ConversationSignalBroadcaster
	officeBridge          OfficeBridgeDelegator
	clock                 func() int64
	allowLoopbackForTests bool
	httpClient            *http.Client
	callMu                sync.Mutex
}

// NewNotesService creates a fully wired NotesService with idempotent SQLite/PostgreSQL migrations.
func NewNotesService(ctx context.Context, cfg NotesConfig) (*NotesService, error) {
	if cfg.Store == nil {
		return nil, errors.New("rtc: Store is required for NotesService")
	}
	if cfg.Clock == nil {
		cfg.Clock = func() int64 { return time.Now().UnixMilli() }
	}
	if cfg.Evaluator == nil {
		cfg.Evaluator = perm.NewEvaluator(cfg.Store, cfg.Store, cfg.Store)
	}
	ns := cfg.NotesStore
	if ns == nil {
		var err error
		ns, err = NewNotesStoreFromAppStore(ctx, cfg.Store)
		if err != nil {
			return nil, err
		}
	}
	rtCfg := cfg.RuntimeConfig
	if rtCfg == nil {
		rtCfg = NewRuntimeConfigManager(RuntimeConfigManagerOptions{
			Store:                 cfg.Store,
			Clock:                 cfg.Clock,
			AllowLoopbackForTests: cfg.AllowLoopbackForTests,
			HTTPClient:            cfg.HTTPClient,
		})
	}
	svc := &NotesService{
		appStore:              cfg.Store,
		notesStore:            ns,
		runtimeCfg:            rtCfg,
		gate:                  cfg.LicenseGate,
		eval:                  cfg.Evaluator,
		imPub:                 cfg.IMPublisher,
		callCardPub:           cfg.CallCardPub,
		imBroadcaster:         cfg.IMBroadcaster,
		workCreator:           cfg.WorkCreator,
		broadcaster:           cfg.SignalBroadcaster,
		officeBridge:          cfg.OfficeBridge,
		clock:                 cfg.Clock,
		allowLoopbackForTests: cfg.AllowLoopbackForTests,
		httpClient:            cfg.HTTPClient,
	}
	registerNotesServiceForStore(cfg.Store, svc)
	return svc, nil
}

func (s *NotesService) Close() error {
	if s == nil {
		return nil
	}
	unregisterNotesServiceForStore(s.appStore, s)
	if s.notesStore == nil {
		return nil
	}
	return s.notesStore.Close()
}

func (s *NotesService) RuntimeConfig() *RuntimeConfigManager {
	return s.runtimeCfg
}

// --- Request & Response DTOs ---

type CreateMeetingParticipantInput struct {
	UserID      string `json:"user_id"`
	DisplayName string `json:"display_name,omitempty"`
}

type CreateMeetingRequest struct {
	ConversationID string                          `json:"conversation_id"`
	Title          string                          `json:"title,omitempty"`
	Participants   []CreateMeetingParticipantInput `json:"participants,omitempty"`
}

type MeetingDetailResponse struct {
	Meeting    MeetingDto             `json:"meeting"`
	Segments   []TranscriptSegmentDto `json:"segments"`
	LatestNote *MeetingNoteDto        `json:"latest_note,omitempty"`
}

type AddTranscriptRequest struct {
	Source      TranscriptSource `json:"source,omitempty"`
	SpeakerID   string           `json:"speaker_id,omitempty"`
	SpeakerName string           `json:"speaker_name,omitempty"`
	Text        string           `json:"text"`
	Language    string           `json:"language,omitempty"`
	StartMs     int64            `json:"start_ms,omitempty"`
	EndMs       int64            `json:"end_ms,omitempty"`
}

type TranscriptAddedEventPayload struct {
	MeetingID      string               `json:"meeting_id"`
	RoomID         string               `json:"room_id"`
	ConversationID string               `json:"conversation_id"`
	Segment        TranscriptSegmentDto `json:"segment"`
}

type AudioTranscribeResponse struct {
	Segments      []TranscriptSegmentDto `json:"segments"`
	Text          string                 `json:"text"`
	ProviderModel string                 `json:"provider_model"`
}

type GenerateNotesRequest struct {
	Title        string `json:"title,omitempty"`
	CustomPrompt string `json:"custom_prompt,omitempty"`
	Language     string `json:"language,omitempty"`
	PreferTier   string `json:"prefer_tier,omitempty"` // auto | llm | office_bridge | offline_extractor
	CompanionID  string `json:"companion_id,omitempty"`
}

type GenerateNotesResponse struct {
	Note           MeetingNoteDto `json:"note"`
	FallbackReason string         `json:"fallback_reason,omitempty"`
}

type PublishNotesRequest struct {
	NoteID            string `json:"note_id,omitempty"`
	CreateWorkItems   bool   `json:"create_work_items,omitempty"`
	ActionItemIndices []int  `json:"action_item_indices,omitempty"`
}

type PublishNotesResponse struct {
	Note      MeetingNoteDto         `json:"note"`
	Message   protocol.MessageDto    `json:"message"`
	WorkItems []protocol.WorkItemDto `json:"work_items"`
}

type ConversationMeetingSummary struct {
	Meeting      MeetingDto       `json:"meeting"`
	SegmentCount int              `json:"segment_count"`
	LatestNote   *MeetingNoteDto  `json:"latest_note,omitempty"`
	Notes        []MeetingNoteDto `json:"notes,omitempty"`
}

type ConversationMeetingsResponse struct {
	ConversationID string                       `json:"conversation_id"`
	Items          []ConversationMeetingSummary `json:"items"`
}

// --- ACL & Identity Helpers ---

func (s *NotesService) requireConversationRead(ctx context.Context, channelID, userID, convID string) (protocol.ConversationDto, error) {
	cid := strings.TrimSpace(channelID)
	uid := strings.TrimSpace(userID)
	cvid := strings.TrimSpace(convID)
	if cid == "" || cvid == "" {
		return protocol.ConversationDto{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "channel_id and conversation_id are required", nil)
	}
	if uid == "" {
		return protocol.ConversationDto{}, ErrUnauthorized
	}
	conv, err := s.appStore.GetConversation(ctx, cid, cvid, uid)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ConversationDto{}, ErrConversationNotFound
		}
		return protocol.ConversationDto{}, err
	}
	canRead, err := s.eval.CanReadConversation(ctx, cid, uid, conv)
	if err != nil {
		return protocol.ConversationDto{}, err
	}
	if !canRead {
		return protocol.ConversationDto{}, ErrForbidden
	}
	return conv, nil
}

func (s *NotesService) requireConversationWrite(ctx context.Context, channelID, userID, convID string) (protocol.ConversationDto, error) {
	conv, err := s.requireConversationRead(ctx, channelID, userID, convID)
	if err != nil {
		return protocol.ConversationDto{}, err
	}
	canWrite, err := s.eval.CanWriteConversation(ctx, strings.TrimSpace(channelID), strings.TrimSpace(userID), conv)
	if err != nil {
		return protocol.ConversationDto{}, err
	}
	if !canWrite {
		return protocol.ConversationDto{}, ErrForbidden
	}
	return conv, nil
}

func (s *NotesService) requireWorkWrite(ctx context.Context, channelID, userID string) error {
	canWrite, err := s.eval.CanWriteWork(ctx, strings.TrimSpace(channelID), strings.TrimSpace(userID))
	if err != nil {
		return err
	}
	if !canWrite {
		return ErrForbidden
	}
	return nil
}

func (s *NotesService) resolveDisplayName(ctx context.Context, channelID, userID string) string {
	if m, err := s.appStore.GetChannelMember(ctx, channelID, userID); err == nil {
		if dn := strings.TrimSpace(m.DisplayName); dn != "" {
			return dn
		}
		if h := strings.TrimSpace(m.Handle); h != "" {
			return h
		}
	}
	if u, err := s.appStore.GetUserByID(ctx, userID); err == nil {
		if dn := strings.TrimSpace(u.DisplayName); dn != "" {
			return dn
		}
		if h := strings.TrimSpace(u.Handle); h != "" {
			return h
		}
	}
	return userID
}

// --- Admin RTC + Public Config + Room Token ---

func (s *NotesService) GetAdminConfig(ctx context.Context) (AdminRTCConfigResponse, error) {
	cfg, err := s.runtimeCfg.Get(ctx)
	if err != nil {
		return AdminRTCConfigResponse{}, err
	}
	return cfg.Redact(), nil
}

func (s *NotesService) UpdateAdminConfig(ctx context.Context, req AdminRTCUpdateRequest) (AdminRTCConfigResponse, error) {
	cfg, err := s.runtimeCfg.Update(ctx, req)
	if err != nil {
		return AdminRTCConfigResponse{}, err
	}
	return cfg.Redact(), nil
}

func (s *NotesService) TestAdminConfig(ctx context.Context, req AdminRTCTestRequest) (AdminRTCTestResponse, error) {
	return s.runtimeCfg.TestConfig(ctx, req)
}

func (s *NotesService) GetPublicConfig(ctx context.Context, channelID string) (PublicRTCConfigResponse, error) {
	cfg, err := s.runtimeCfg.Get(ctx)
	if err != nil {
		return PublicRTCConfigResponse{}, err
	}
	officeOnline := false
	if s.officeBridge != nil && cfg.AINotes.OfficeBridgeEnabled {
		officeOnline = s.officeBridge.HasOnlineCompanion(ctx, channelID, cfg.AINotes.OfficeCompanionID)
	}
	return cfg.PublicView(officeOnline), nil
}

// IssueRoomToken validates caller's conversation access and mints a fresh provider token + dynamic ICE config.
func (s *NotesService) IssueRoomToken(ctx context.Context, channelID, userID, roomID, conversationID string) (RoomTokenResponse, error) {
	cid := strings.TrimSpace(channelID)
	uid := strings.TrimSpace(userID)
	rid := strings.TrimSpace(roomID)
	cvid := strings.TrimSpace(conversationID)
	if cid == "" || rid == "" {
		return RoomTokenResponse{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "channel_id and room_id are required", nil)
	}
	if uid == "" {
		return RoomTokenResponse{}, ErrUnauthorized
	}

	if rec, err := s.notesStore.GetCallRoomByID(ctx, cid, rid); err == nil {
		if cvid != "" && cvid != rec.State.ConversationID {
			return RoomTokenResponse{}, ErrForbidden
		}
		cvid = rec.State.ConversationID
	} else if mtg, err := s.notesStore.GetLatestMeetingByRoom(ctx, cid, rid); err == nil {
		if cvid != "" && cvid != mtg.ConversationID {
			return RoomTokenResponse{}, ErrForbidden
		}
		cvid = mtg.ConversationID
	}
	if cvid == "" {
		return RoomTokenResponse{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "conversation_id is required when no meeting exists for room", nil)
	}
	if _, err := s.requireConversationRead(ctx, cid, uid, cvid); err != nil {
		return RoomTokenResponse{}, err
	}

	// Synchronize caller into active call room participants if this room is tracked as active.
	if rec, err := s.notesStore.GetCallRoomByID(ctx, cid, rid); err == nil && rec.State.Status == "active" {
		s.SyncPeerJoined(ctx, cid, rid, cvid, uid)
	}

	rtCfg, err := s.runtimeCfg.Get(ctx)
	if err != nil {
		return RoomTokenResponse{}, err
	}
	prov := ResolveProvider(rtCfg, s.clock)
	tokRes, err := prov.IssueRoomToken(ctx, RoomTokenRequest{
		ChannelID:      cid,
		ConversationID: cvid,
		RoomID:         rid,
		UserID:         uid,
		DisplayName:    s.resolveDisplayName(ctx, cid, uid),
	})
	if err != nil {
		return RoomTokenResponse{}, err
	}

	iceServers := s.buildDynamicICEServers(ctx, rtCfg, cid, uid)
	return RoomTokenResponse{
		RoomID:         rid,
		ConversationID: cvid,
		Provider:       tokRes.Provider,
		Endpoint:       tokRes.Endpoint,
		Token:          tokRes.Token,
		ExpiresAt:      tokRes.ExpiresAt,
		ICEServers:     iceServers,
		DERPServers:    nonNilDERPs(rtCfg.DERPServers),
	}, nil
}

func (s *NotesService) buildDynamicICEServers(ctx context.Context, rtCfg RuntimeConfig, channelID, userID string) []protocol.IceServerDto {
	servers := make([]protocol.IceServerDto, 0, 2)
	if len(rtCfg.STUNServers) > 0 {
		servers = append(servers, protocol.IceServerDto{
			Urls: append([]string(nil), rtCfg.STUNServers...),
		})
	}
	if len(rtCfg.TURNURLs) > 0 && strings.TrimSpace(rtCfg.TURNSharedSecret) != "" {
		relayAllowed := false
		if s.gate != nil {
			if pol, err := s.gate.EffectivePolicy(ctx); err == nil && pol.RelayEnabled {
				relayAllowed = true
			}
		} else if reg, err := s.appStore.GetRegisteredChannel(ctx, channelID); err == nil && reg.RelayEnabled {
			relayAllowed = true
		}
		if relayAllowed {
			turnSrv, _ := generateTurnServerForConfig(s.clock(), rtCfg.TURNURLs, rtCfg.TURNSharedSecret, rtCfg.TURNCredentialTTLSec, userID)
			servers = append(servers, turnSrv)
		}
	}
	return servers
}

// --- Meetings Lifecycle ---

func (s *NotesService) CreateOrGetActiveMeeting(ctx context.Context, channelID, userID, roomID string, req CreateMeetingRequest) (MeetingDetailResponse, bool, error) {
	cid := strings.TrimSpace(channelID)
	uid := strings.TrimSpace(userID)
	rid := strings.TrimSpace(roomID)
	if cid == "" || rid == "" {
		return MeetingDetailResponse{}, false, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "room_id is required", nil)
	}
	conv, err := s.requireConversationRead(ctx, cid, uid, req.ConversationID)
	if err != nil {
		return MeetingDetailResponse{}, false, err
	}

	nowMs := s.clock()
	participants := []MeetingParticipant{
		{
			UserID:      uid,
			DisplayName: s.resolveDisplayName(ctx, cid, uid),
			JoinedAt:    nowMs,
		},
	}
	for _, p := range req.Participants {
		pUID := strings.TrimSpace(p.UserID)
		pName := strings.TrimSpace(p.DisplayName)
		if pUID == "" && pName == "" {
			continue
		}
		if pName == "" && pUID != "" {
			pName = s.resolveDisplayName(ctx, cid, pUID)
		}
		participants = append(participants, MeetingParticipant{
			UserID:      pUID,
			DisplayName: pName,
			JoinedAt:    nowMs,
		})
	}

	title := strings.TrimSpace(req.Title)
	if title == "" {
		convTitle := strings.TrimSpace(conv.Title)
		if convTitle == "" {
			convTitle = "Meeting"
		}
		title = fmt.Sprintf("%s — %s", convTitle, time.UnixMilli(nowMs).UTC().Format("2006-01-02 15:04"))
	}

	mtg, created, err := s.notesStore.CreateOrGetActiveMeeting(ctx, MeetingDto{
		ChannelID:      cid,
		ConversationID: conv.ID,
		RoomID:         rid,
		Title:          title,
		Status:         MeetingStatusActive,
		StartedBy:      uid,
		Participants:   participants,
		StartedAt:      nowMs,
		UpdatedAt:      nowMs,
	})
	if err != nil {
		return MeetingDetailResponse{}, false, err
	}

	detail, err := s.buildMeetingDetail(ctx, cid, mtg)
	if err != nil {
		return MeetingDetailResponse{}, false, err
	}
	return detail, created, nil
}

func (s *NotesService) GetActiveMeetingByRoom(ctx context.Context, channelID, userID, roomID string) (MeetingDetailResponse, error) {
	cid := strings.TrimSpace(channelID)
	uid := strings.TrimSpace(userID)
	rid := strings.TrimSpace(roomID)
	if cid == "" || rid == "" {
		return MeetingDetailResponse{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "room_id is required", nil)
	}
	if uid == "" {
		return MeetingDetailResponse{}, ErrUnauthorized
	}
	mtg, err := s.notesStore.GetActiveMeetingByRoom(ctx, cid, rid)
	if err != nil {
		return MeetingDetailResponse{}, err
	}
	if _, err := s.requireConversationRead(ctx, cid, uid, mtg.ConversationID); err != nil {
		return MeetingDetailResponse{}, err
	}
	return s.buildMeetingDetail(ctx, cid, mtg)
}

func (s *NotesService) EndMeeting(ctx context.Context, channelID, userID, meetingID string) (MeetingDto, error) {
	cid := strings.TrimSpace(channelID)
	uid := strings.TrimSpace(userID)
	mid := strings.TrimSpace(meetingID)
	mtg, err := s.notesStore.GetMeetingByID(ctx, cid, mid)
	if err != nil {
		return MeetingDto{}, err
	}
	if _, err := s.requireConversationRead(ctx, cid, uid, mtg.ConversationID); err != nil {
		return MeetingDto{}, err
	}
	return s.notesStore.EndMeeting(ctx, cid, mid, s.clock())
}

func (s *NotesService) ListConversationMeetings(ctx context.Context, channelID, userID, convID string) (ConversationMeetingsResponse, error) {
	cid := strings.TrimSpace(channelID)
	uid := strings.TrimSpace(userID)
	cvid := strings.TrimSpace(convID)
	if _, err := s.requireConversationRead(ctx, cid, uid, cvid); err != nil {
		return ConversationMeetingsResponse{}, err
	}
	meetings, err := s.notesStore.ListMeetingsByConversation(ctx, cid, cvid, 50)
	if err != nil {
		return ConversationMeetingsResponse{}, err
	}
	items := make([]ConversationMeetingSummary, 0, len(meetings))
	for _, m := range meetings {
		segCount, _ := s.notesStore.CountTranscriptSegments(ctx, m.ID)
		notes, _ := s.notesStore.ListMeetingNotes(ctx, cid, m.ID)
		var latest *MeetingNoteDto
		if len(notes) > 0 {
			nCopy := notes[0]
			latest = &nCopy
		}
		items = append(items, ConversationMeetingSummary{
			Meeting:      m,
			SegmentCount: segCount,
			LatestNote:   latest,
			Notes:        notes,
		})
	}
	return ConversationMeetingsResponse{
		ConversationID: cvid,
		Items:          items,
	}, nil
}

func (s *NotesService) buildMeetingDetail(ctx context.Context, channelID string, mtg MeetingDto) (MeetingDetailResponse, error) {
	segs, err := s.notesStore.ListTranscriptSegments(ctx, mtg.ID, 0, 1000)
	if err != nil {
		return MeetingDetailResponse{}, err
	}
	var latest *MeetingNoteDto
	if note, err := s.notesStore.GetLatestMeetingNote(ctx, channelID, mtg.ID); err == nil {
		latest = &note
	}
	return MeetingDetailResponse{
		Meeting:    mtg,
		Segments:   segs,
		LatestNote: latest,
	}, nil
}

// --- Transcript Ingestion & Broadcast ---

func (s *NotesService) AddTranscriptSegment(ctx context.Context, channelID, userID, meetingID string, req AddTranscriptRequest) (TranscriptSegmentDto, error) {
	cid := strings.TrimSpace(channelID)
	uid := strings.TrimSpace(userID)
	mid := strings.TrimSpace(meetingID)
	if cid == "" || mid == "" {
		return TranscriptSegmentDto{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "meeting_id is required", nil)
	}
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return TranscriptSegmentDto{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "text is required", nil)
	}
	if len(text) > 16000 {
		return TranscriptSegmentDto{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "text exceeds maximum length (16000 bytes)", nil)
	}

	mtg, err := s.notesStore.GetMeetingByID(ctx, cid, mid)
	if err != nil {
		return TranscriptSegmentDto{}, err
	}
	if _, err := s.requireConversationRead(ctx, cid, uid, mtg.ConversationID); err != nil {
		return TranscriptSegmentDto{}, err
	}

	src := req.Source
	if src == "" {
		src = TranscriptSourceManual
	}
	if !src.Valid() {
		return TranscriptSegmentDto{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "source must be browser_stt, stt_provider, or manual", nil)
	}

	speakerID := strings.TrimSpace(req.SpeakerID)
	speakerName := strings.TrimSpace(req.SpeakerName)
	if speakerID == "" && speakerName == "" {
		speakerID = uid
		speakerName = s.resolveDisplayName(ctx, cid, uid)
	} else if speakerName == "" && speakerID != "" {
		speakerName = s.resolveDisplayName(ctx, cid, speakerID)
	}

	nowMs := s.clock()
	startMs := req.StartMs
	endMs := req.EndMs
	if startMs < 0 {
		return TranscriptSegmentDto{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "start_ms must be non-negative", nil)
	}
	if endMs < 0 {
		return TranscriptSegmentDto{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "end_ms must be non-negative", nil)
	}
	if endMs > 0 && endMs < startMs {
		return TranscriptSegmentDto{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "end_ms must be greater than or equal to start_ms", nil)
	}
	if startMs == 0 && mtg.StartedAt > 0 && nowMs >= mtg.StartedAt {
		startMs = nowMs - mtg.StartedAt
		if endMs < startMs {
			endMs = startMs
		}
	}
	if endMs == 0 {
		endMs = startMs
	}

	seg, err := s.notesStore.AppendTranscriptSegment(ctx, TranscriptSegmentDto{
		MeetingID:      mtg.ID,
		ChannelID:      cid,
		ConversationID: mtg.ConversationID,
		Source:         src,
		SpeakerID:      speakerID,
		SpeakerName:    speakerName,
		Text:           text,
		Language:       strings.TrimSpace(req.Language),
		StartMs:        startMs,
		EndMs:          endMs,
		CreatedBy:      uid,
		CreatedAt:      nowMs,
	})
	if err != nil {
		return TranscriptSegmentDto{}, err
	}

	_ = s.notesStore.UpsertMeetingParticipant(ctx, cid, mtg.ID, MeetingParticipant{
		UserID:      speakerID,
		DisplayName: speakerName,
		JoinedAt:    nowMs,
	}, nowMs)

	s.broadcastTranscriptAdded(mtg, seg)
	return seg, nil
}

func (s *NotesService) ListTranscriptSegments(ctx context.Context, channelID, userID, meetingID string, afterSeq int64, limit int) ([]TranscriptSegmentDto, error) {
	cid := strings.TrimSpace(channelID)
	uid := strings.TrimSpace(userID)
	mid := strings.TrimSpace(meetingID)
	mtg, err := s.notesStore.GetMeetingByID(ctx, cid, mid)
	if err != nil {
		return nil, err
	}
	if _, err := s.requireConversationRead(ctx, cid, uid, mtg.ConversationID); err != nil {
		return nil, err
	}
	return s.notesStore.ListTranscriptSegments(ctx, mtg.ID, afterSeq, limit)
}

func (s *NotesService) broadcastTranscriptAdded(mtg MeetingDto, seg TranscriptSegmentDto) {
	if s.broadcaster == nil {
		return
	}
	s.broadcaster.BroadcastConversationSignal(mtg.ChannelID, mtg.ConversationID, "rtc.transcript_added", TranscriptAddedEventPayload{
		MeetingID:      mtg.ID,
		RoomID:         mtg.RoomID,
		ConversationID: mtg.ConversationID,
		Segment:        seg,
	})
}

// --- Audio Transcription (OpenAI / Whisper-Compatible STT) ---

func (s *NotesService) TranscribeAudio(
	ctx context.Context,
	channelID, userID, meetingID string,
	audioBytes []byte,
	filename string,
	speakerID, speakerName, language string,
	baseStartMs, baseEndMs int64,
) (AudioTranscribeResponse, error) {
	cid := strings.TrimSpace(channelID)
	uid := strings.TrimSpace(userID)
	mid := strings.TrimSpace(meetingID)

	mtg, err := s.notesStore.GetMeetingByID(ctx, cid, mid)
	if err != nil {
		return AudioTranscribeResponse{}, err
	}
	if _, err := s.requireConversationRead(ctx, cid, uid, mtg.ConversationID); err != nil {
		return AudioTranscribeResponse{}, err
	}

	rtCfg, err := s.runtimeCfg.Get(ctx)
	if err != nil {
		return AudioTranscribeResponse{}, err
	}
	sttBase := strings.TrimSpace(rtCfg.AINotes.STTBaseURL)
	if sttBase == "" {
		return AudioTranscribeResponse{}, ErrSTTNotConfigured
	}
	if err := ValidateExternalURL(ctx, sttBase, []string{"http", "https"}, s.allowLoopbackForTests); err != nil {
		return AudioTranscribeResponse{}, err
	}

	maxMB := rtCfg.AINotes.STTMaxAudioMB
	if maxMB <= 0 || maxMB > 25 {
		maxMB = defaultSTTMaxAudioMB
	}
	maxBytes := int64(maxMB) * 1024 * 1024
	if len(audioBytes) == 0 {
		return AudioTranscribeResponse{}, newError(ErrValidation.HTTPStatus, ErrValidation.Code, "audio file is empty", nil)
	}
	if int64(len(audioBytes)) > maxBytes {
		return AudioTranscribeResponse{}, newError(http.StatusRequestEntityTooLarge, "audio_too_large", fmt.Sprintf("audio clip exceeds %d MiB limit", maxMB), nil)
	}

	if strings.TrimSpace(filename) == "" {
		filename = "clip.webm"
	}
	model := firstNonEmpty(rtCfg.AINotes.STTModel, defaultSTTModel)
	endpoint := strings.TrimRight(sttBase, "/")
	if !strings.HasSuffix(endpoint, "/audio/transcriptions") {
		endpoint += "/audio/transcriptions"
	}

	var bodyBuf bytes.Buffer
	mw := multipart.NewWriter(&bodyBuf)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		return AudioTranscribeResponse{}, err
	}
	if _, err := fw.Write(audioBytes); err != nil {
		return AudioTranscribeResponse{}, err
	}
	_ = mw.WriteField("model", model)
	_ = mw.WriteField("response_format", "verbose_json")
	if strings.TrimSpace(language) != "" {
		_ = mw.WriteField("language", strings.TrimSpace(language))
	}
	if err := mw.Close(); err != nil {
		return AudioTranscribeResponse{}, err
	}

	timeout := time.Duration(positiveOrDefault(rtCfg.AINotes.STTTimeoutSeconds, defaultSTTTimeoutSec)) * time.Second
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, &bodyBuf)
	if err != nil {
		return AudioTranscribeResponse{}, err
	}
	httpReq.Header.Set("Content-Type", mw.FormDataContentType())
	if strings.TrimSpace(rtCfg.AINotes.STTAPIKey) != "" {
		httpReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(rtCfg.AINotes.STTAPIKey))
	}

	client := s.newHTTPClient(timeout)
	resp, err := client.Do(httpReq)
	if err != nil {
		return AudioTranscribeResponse{}, newError(http.StatusBadGateway, "stt_provider_error", "STT request failed", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return AudioTranscribeResponse{}, newError(http.StatusBadGateway, "stt_provider_error", "failed reading STT response", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return AudioTranscribeResponse{}, newError(http.StatusBadGateway, "stt_provider_error", fmt.Sprintf("STT provider returned HTTP %d", resp.StatusCode), nil)
	}

	var whisperResp struct {
		Text     string `json:"text"`
		Language string `json:"language"`
		Segments []struct {
			Start float64 `json:"start"`
			End   float64 `json:"end"`
			Text  string  `json:"text"`
		} `json:"segments"`
	}
	if err := json.Unmarshal(respBytes, &whisperResp); err != nil {
		return AudioTranscribeResponse{}, newError(http.StatusBadGateway, "stt_provider_error", "invalid STT JSON response", err)
	}

	detectedLang := firstNonEmpty(language, whisperResp.Language)
	persisted := make([]TranscriptSegmentDto, 0)
	if len(whisperResp.Segments) > 0 {
		for _, ws := range whisperResp.Segments {
			txt := strings.TrimSpace(ws.Text)
			if txt == "" {
				continue
			}
			sMs := baseStartMs + int64(ws.Start*1000)
			eMs := baseStartMs + int64(ws.End*1000)
			if eMs < sMs {
				eMs = sMs
			}
			seg, err := s.AddTranscriptSegment(ctx, cid, uid, mid, AddTranscriptRequest{
				Source:      TranscriptSourceSTTProvider,
				SpeakerID:   speakerID,
				SpeakerName: speakerName,
				Text:        txt,
				Language:    detectedLang,
				StartMs:     sMs,
				EndMs:       eMs,
			})
			if err != nil {
				return AudioTranscribeResponse{}, err
			}
			persisted = append(persisted, seg)
		}
	} else if txt := strings.TrimSpace(whisperResp.Text); txt != "" {
		seg, err := s.AddTranscriptSegment(ctx, cid, uid, mid, AddTranscriptRequest{
			Source:      TranscriptSourceSTTProvider,
			SpeakerID:   speakerID,
			SpeakerName: speakerName,
			Text:        txt,
			Language:    detectedLang,
			StartMs:     baseStartMs,
			EndMs:       baseEndMs,
		})
		if err != nil {
			return AudioTranscribeResponse{}, err
		}
		persisted = append(persisted, seg)
	}

	fullText := strings.TrimSpace(whisperResp.Text)
	if fullText == "" && len(persisted) > 0 {
		parts := make([]string, 0, len(persisted))
		for _, p := range persisted {
			parts = append(parts, p.Text)
		}
		fullText = strings.Join(parts, " ")
	}
	return AudioTranscribeResponse{
		Segments:      persisted,
		Text:          fullText,
		ProviderModel: model,
	}, nil
}

// --- 3-Tier AI Meeting Notes Generator ---

func (s *NotesService) GenerateMeetingNotes(ctx context.Context, channelID, userID, meetingID string, req GenerateNotesRequest) (GenerateNotesResponse, error) {
	cid := strings.TrimSpace(channelID)
	uid := strings.TrimSpace(userID)
	mid := strings.TrimSpace(meetingID)

	mtg, err := s.notesStore.GetMeetingByID(ctx, cid, mid)
	if err != nil {
		return GenerateNotesResponse{}, err
	}
	if _, err := s.requireConversationRead(ctx, cid, uid, mtg.ConversationID); err != nil {
		return GenerateNotesResponse{}, err
	}

	segments, err := s.notesStore.ListTranscriptSegments(ctx, mtg.ID, 0, 1000)
	if err != nil {
		return GenerateNotesResponse{}, err
	}

	rtCfg, err := s.runtimeCfg.Get(ctx)
	if err != nil {
		return GenerateNotesResponse{}, err
	}
	if !rtCfg.AINotes.Enabled {
		return GenerateNotesResponse{}, newError(http.StatusForbidden, "ai_notes_disabled", "AI Meeting Notes are disabled by administrator", nil)
	}

	members, _ := s.appStore.ListChannelMembers(ctx, cid)
	partStats := computeParticipantStats(mtg, segments)
	transcriptText := formatTranscriptForPrompt(segments)
	meetingTitle := firstNonEmpty(req.Title, mtg.Title, "Meeting Notes")

	prefer := strings.ToLower(strings.TrimSpace(req.PreferTier))
	if prefer == "" {
		prefer = "auto"
	}

	var generated GeneratedNotesPayload
	var tier, modelLabel, fallbackReason string

	// Priority 1: External OpenAI-compatible LLM
	if (prefer == "auto" || prefer == "llm") && strings.TrimSpace(rtCfg.AINotes.LLMBaseURL) != "" {
		llmPayload, llmModel, llmErr := s.generateNotesViaLLM(ctx, rtCfg.AINotes, meetingTitle, transcriptText, req.Language, req.CustomPrompt)
		if llmErr == nil {
			generated = llmPayload
			tier = "llm"
			modelLabel = llmModel
		} else {
			if prefer == "llm" {
				return GenerateNotesResponse{}, llmErr
			}
			fallbackReason = "llm fallback: " + llmErr.Error()
		}
	}

	// Priority 2: Office Companion Bridge
	if tier == "" && (prefer == "auto" || prefer == "office_bridge") && rtCfg.AINotes.OfficeBridgeEnabled && s.officeBridge != nil {
		compID := firstNonEmpty(req.CompanionID, rtCfg.AINotes.OfficeCompanionID)
		if s.officeBridge.HasOnlineCompanion(ctx, cid, compID) {
			obPayload, obModel, obErr := s.officeBridge.GenerateMeetingNotes(ctx, OfficeNotesRequest{
				ChannelID:      cid,
				ConversationID: mtg.ConversationID,
				MeetingID:      mtg.ID,
				MeetingTitle:   meetingTitle,
				ActorUserID:    uid,
				ActorName:      s.resolveDisplayName(ctx, cid, uid),
				CompanionID:    compID,
				Language:       req.Language,
				CustomPrompt:   req.CustomPrompt,
				TranscriptText: transcriptText,
				Segments:       segments,
			})
			if obErr == nil && strings.TrimSpace(obPayload.Summary) != "" {
				generated = obPayload
				tier = "office_bridge"
				modelLabel = firstNonEmpty(obModel, "office-companion")
			} else if obErr != nil {
				if prefer == "office_bridge" {
					return GenerateNotesResponse{}, obErr
				}
				if fallbackReason == "" {
					fallbackReason = "office_bridge fallback: " + obErr.Error()
				}
			}
		} else if prefer == "office_bridge" {
			return GenerateNotesResponse{}, newError(http.StatusServiceUnavailable, "office_bridge_unavailable", "no online synced Office companion available", nil)
		}
	}

	// Priority 3: Zero-Key Offline Deterministic Structured Extractor (NEVER errors or blank-screens!)
	if tier == "" {
		generated = ExtractMeetingNotesOffline(meetingTitle, mtg, segments, members)
		tier = "offline_extractor"
		modelLabel = "builtin-extractor-v1"
	}

	// Normalize, enrich assignees against real channel members, ensure timeline_refs & Markdown.
	if strings.TrimSpace(generated.Title) == "" {
		generated.Title = meetingTitle
	}
	if strings.TrimSpace(generated.Summary) == "" {
		generated.Summary = fmt.Sprintf("Meeting \"%s\" recorded %d transcript segment(s) with %d participant(s).", generated.Title, len(segments), len(partStats))
	}
	if generated.Decisions == nil {
		generated.Decisions = []string{}
	}
	generated.ActionItems = s.enrichActionItemAssignees(ctx, generated.ActionItems, members)
	if len(generated.TimelineRefs) == 0 {
		generated.TimelineRefs = buildTimelineRefs(segments, generated.Decisions, generated.ActionItems)
	}

	nowMs := s.clock()
	note := MeetingNoteDto{
		MeetingID:          mtg.ID,
		ChannelID:          cid,
		ConversationID:     mtg.ConversationID,
		GeneratorTier:      tier,
		GeneratorModel:     modelLabel,
		Title:              strings.TrimSpace(generated.Title),
		Summary:            strings.TrimSpace(generated.Summary),
		Decisions:          generated.Decisions,
		ActionItems:        generated.ActionItems,
		Participants:       partStats,
		TimelineRefs:       generated.TimelineRefs,
		CreatedWorkItemIDs: []string{},
		CreatedBy:          uid,
		CreatedAt:          nowMs,
		UpdatedAt:          nowMs,
	}
	note.Markdown = renderMeetingNoteMarkdown(note, nil)

	persisted, err := s.notesStore.InsertMeetingNote(ctx, note)
	if err != nil {
		return GenerateNotesResponse{}, err
	}
	s.AttachNoteToCallRoom(ctx, cid, mtg.ID, persisted.ID)
	return GenerateNotesResponse{
		Note:           persisted,
		FallbackReason: fallbackReason,
	}, nil
}

func (s *NotesService) generateNotesViaLLM(
	ctx context.Context,
	cfg AINotesConfig,
	meetingTitle, transcriptText, language, customPrompt string,
) (GeneratedNotesPayload, string, error) {
	baseURL := strings.TrimSpace(cfg.LLMBaseURL)
	if err := ValidateExternalURL(ctx, baseURL, []string{"http", "https"}, s.allowLoopbackForTests); err != nil {
		return GeneratedNotesPayload{}, "", err
	}
	endpoint := strings.TrimRight(baseURL, "/")
	if !strings.HasSuffix(endpoint, "/chat/completions") {
		endpoint += "/chat/completions"
	}
	model := firstNonEmpty(cfg.LLMModel, defaultLLMModel)

	sysPrompt := `You are an expert AI meeting secretary. Return ONLY valid JSON matching this exact schema:
{
  "title": "concise meeting title",
  "summary": "2-4 sentence executive summary",
  "decisions": ["concrete decision 1"],
  "action_items": [{"title": "actionable task", "assignee_name": "name or empty", "due_hint": "date/timeframe or empty"}],
  "timeline_refs": [{"segment_id": "seg_...", "start_ms": 0, "speaker_name": "name", "label": "Topic/Decision", "excerpt": "short quote"}]
}`
	if strings.TrimSpace(language) != "" {
		sysPrompt += "\nWrite all output fields in language: " + strings.TrimSpace(language) + "."
	}
	if strings.TrimSpace(customPrompt) != "" {
		sysPrompt += "\nAdditional user guidance: " + strings.TrimSpace(customPrompt)
	}

	userContent := fmt.Sprintf("Meeting Title: %s\n\nTranscript:\n%s", meetingTitle, transcriptText)
	if strings.TrimSpace(transcriptText) == "" {
		userContent = fmt.Sprintf("Meeting Title: %s\n\n(No spoken transcript segments were recorded; produce a concise structured note stub.)", meetingTitle)
	}

	reqBody := map[string]any{
		"model":       model,
		"temperature": 0.2,
		"response_format": map[string]string{
			"type": "json_object",
		},
		"messages": []map[string]string{
			{"role": "system", "content": sysPrompt},
			{"role": "user", "content": userContent},
		},
	}
	payloadBytes, err := json.Marshal(reqBody)
	if err != nil {
		return GeneratedNotesPayload{}, "", err
	}

	timeout := time.Duration(positiveOrDefault(cfg.LLMTimeoutSeconds, defaultLLMTimeoutSec)) * time.Second
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(payloadBytes))
	if err != nil {
		return GeneratedNotesPayload{}, "", err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(cfg.LLMAPIKey) != "" {
		httpReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(cfg.LLMAPIKey))
	}

	client := s.newHTTPClient(timeout)
	resp, err := client.Do(httpReq)
	if err != nil {
		return GeneratedNotesPayload{}, "", newError(http.StatusBadGateway, "llm_provider_error", "LLM request failed", err)
	}
	defer resp.Body.Close()

	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return GeneratedNotesPayload{}, "", newError(http.StatusBadGateway, "llm_provider_error", "failed reading LLM response", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return GeneratedNotesPayload{}, "", newError(http.StatusBadGateway, "llm_provider_error", fmt.Sprintf("LLM provider returned HTTP %d", resp.StatusCode), nil)
	}

	var completion struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rawResp, &completion); err != nil {
		return GeneratedNotesPayload{}, "", newError(http.StatusBadGateway, "llm_provider_error", "invalid LLM completion envelope", err)
	}
	if len(completion.Choices) == 0 || strings.TrimSpace(completion.Choices[0].Message.Content) == "" {
		return GeneratedNotesPayload{}, "", newError(http.StatusBadGateway, "llm_provider_error", "LLM returned empty completion", nil)
	}

	parsed, err := ParseGeneratedNotesJSON(completion.Choices[0].Message.Content)
	if err != nil {
		return GeneratedNotesPayload{}, "", newError(http.StatusBadGateway, "llm_provider_error", "failed parsing LLM meeting notes JSON", err)
	}
	usedModel := firstNonEmpty(completion.Model, model)
	return parsed, usedModel, nil
}

// ParseGeneratedNotesJSON strips optional markdown code fences and parses structured meeting notes JSON.
func ParseGeneratedNotesJSON(raw string) (GeneratedNotesPayload, error) {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		if idx := strings.IndexByte(s, '\n'); idx >= 0 {
			s = s[idx+1:]
		}
		if end := strings.LastIndex(s, "```"); end >= 0 {
			s = s[:end]
		}
		s = strings.TrimSpace(s)
	}
	if start := strings.IndexByte(s, '{'); start >= 0 {
		if end := strings.LastIndexByte(s, '}'); end > start {
			s = s[start : end+1]
		}
	}
	var out GeneratedNotesPayload
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return GeneratedNotesPayload{}, err
	}
	return out, nil
}

// --- Priority 3: Zero-Key Offline Structured Extractor ---

var (
	decisionKeywords = []string{
		"decided", "decision", "agreed", "confirmed", "approved", "finalized", "concluded", "we will use", "let's go with", "ship with",
		"决定", "决议", "同意", "确认", "确定", "拍板", "达成一致", "采用", "结论", "定下来", "就用",
	}
	actionKeywords = []string{
		"todo", "to-do", "action item", "follow up", "follow-up", "will handle", "will take", "will finish", "will implement", "will send", "will update", "need to", "needs to", "please ", "assigned to", "owner:",
		"待办", "行动项", "跟进", "负责", "需要", "安排", "尽快", "明天前", "本周", "下周", "周五前", "整理一下", "提交", "修复", "实现",
	}
	dueHintPattern = regexp.MustCompile(`(?i)(\b\d{4}-\d{2}-\d{2}\b|\b(?:by\s+)?(?:today|tomorrow|monday|tuesday|wednesday|thursday|friday|saturday|sunday|next\s+week|this\s+week|eod|eow)\b|今天|明天|后天|本周[一二三四五六日天]?|下周[一二三四五六日天]?|周[一二三四五六日天]前?)`)
)

// ExtractMeetingNotesOffline deterministically builds structured meeting notes with zero external API keys.
func ExtractMeetingNotesOffline(title string, mtg MeetingDto, segments []TranscriptSegmentDto, members []store.ChannelMemberRecord) GeneratedNotesPayload {
	if strings.TrimSpace(title) == "" {
		title = firstNonEmpty(mtg.Title, "Meeting Notes")
	}

	decisions := make([]string, 0)
	seenDec := make(map[string]struct{})
	actionItems := make([]NoteActionItem, 0)
	seenAct := make(map[string]struct{})
	timelineRefs := make([]NoteTimelineRef, 0)

	for _, seg := range segments {
		txt := strings.TrimSpace(seg.Text)
		if txt == "" {
			continue
		}
		lower := strings.ToLower(txt)

		isDec := containsAnyKeyword(lower, decisionKeywords)
		isAct := containsAnyKeyword(lower, actionKeywords)

		if isDec {
			clean := truncateRunes(txt, 220)
			if _, ok := seenDec[clean]; !ok {
				seenDec[clean] = struct{}{}
				decisions = append(decisions, clean)
				if len(timelineRefs) < 12 {
					timelineRefs = append(timelineRefs, NoteTimelineRef{
						SegmentID:   seg.ID,
						StartMs:     seg.StartMs,
						SpeakerName: seg.SpeakerName,
						Label:       "Decision",
						Excerpt:     truncateRunes(txt, 140),
					})
				}
			}
		}

		if isAct {
			cleanTitle := cleanActionItemTitle(txt)
			if _, ok := seenAct[cleanTitle]; !ok && cleanTitle != "" {
				seenAct[cleanTitle] = struct{}{}
				assigneeName, assigneeUID := inferAssignee(txt, seg, members)
				dueHint := strings.TrimSpace(dueHintPattern.FindString(txt))
				actionItems = append(actionItems, NoteActionItem{
					Title:          cleanTitle,
					AssigneeName:   assigneeName,
					AssigneeUserID: assigneeUID,
					DueHint:        dueHint,
				})
				if len(timelineRefs) < 12 && !isDec {
					timelineRefs = append(timelineRefs, NoteTimelineRef{
						SegmentID:   seg.ID,
						StartMs:     seg.StartMs,
						SpeakerName: seg.SpeakerName,
						Label:       "Action Item",
						Excerpt:     truncateRunes(txt, 140),
					})
				}
			}
		}
	}

	// Build executive summary from transcript highlights (always non-empty).
	var summary string
	if len(segments) == 0 {
		summary = fmt.Sprintf("Meeting \"%s\" had %d participant(s) with no transcript segments captured yet.", title, len(mtg.Participants))
	} else {
		partStats := computeParticipantStats(mtg, segments)
		speakerNames := make([]string, 0, len(partStats))
		for _, p := range partStats {
			if p.DisplayName != "" {
				speakerNames = append(speakerNames, p.DisplayName)
			}
		}
		var sb strings.Builder
		sb.WriteString(fmt.Sprintf("Captured %d transcript segment(s)", len(segments)))
		if len(speakerNames) > 0 {
			sb.WriteString(" from ")
			sb.WriteString(strings.Join(speakerNames, ", "))
		}
		sb.WriteString(".")
		if len(decisions) > 0 {
			sb.WriteString(fmt.Sprintf(" %d key decision(s) noted.", len(decisions)))
		}
		if len(actionItems) > 0 {
			sb.WriteString(fmt.Sprintf(" %d action item(s) identified.", len(actionItems)))
		}
		// Add opening & closing topic cues when concise
		firstExcerpt := truncateRunes(strings.TrimSpace(segments[0].Text), 120)
		if firstExcerpt != "" {
			sb.WriteString(" Key discussion: ")
			sb.WriteString(firstExcerpt)
			if !strings.HasSuffix(firstExcerpt, ".") && !strings.HasSuffix(firstExcerpt, "。") {
				sb.WriteString(".")
			}
		}
		summary = sb.String()
	}

	if len(timelineRefs) == 0 && len(segments) > 0 {
		timelineRefs = buildTimelineRefs(segments, decisions, actionItems)
	}

	return GeneratedNotesPayload{
		Title:        title,
		Summary:      summary,
		Decisions:    decisions,
		ActionItems:  actionItems,
		TimelineRefs: timelineRefs,
	}
}

func containsAnyKeyword(lower string, keywords []string) bool {
	for _, kw := range keywords {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func cleanActionItemTitle(raw string) string {
	s := strings.TrimSpace(raw)
	prefixes := []string{"TODO:", "todo:", "Todo:", "Action item:", "action item:", "待办：", "待办:", "行动项：", "行动项:"}
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			s = strings.TrimSpace(strings.TrimPrefix(s, p))
		}
	}
	return truncateRunes(s, 180)
}

func inferAssignee(text string, seg TranscriptSegmentDto, members []store.ChannelMemberRecord) (string, string) {
	lower := strings.ToLower(text)
	// First check if another channel member is explicitly mentioned by @handle or display_name.
	for _, m := range members {
		handle := strings.TrimSpace(m.Handle)
		dn := strings.TrimSpace(m.DisplayName)
		if handle != "" && (strings.Contains(lower, "@"+strings.ToLower(handle)) || containsWord(lower, strings.ToLower(handle))) {
			return firstNonEmpty(dn, handle), m.UserID
		}
		if dn != "" && utf8.RuneCountInString(dn) >= 2 && strings.Contains(lower, strings.ToLower(dn)) {
			return dn, m.UserID
		}
	}
	// Fallback to the speaker of the segment.
	return seg.SpeakerName, seg.SpeakerID
}

func containsWord(text, word string) bool {
	idx := strings.Index(text, word)
	if idx < 0 {
		return false
	}
	if idx > 0 {
		prev := text[idx-1]
		if (prev >= 'a' && prev <= 'z') || (prev >= '0' && prev <= '9') {
			return false
		}
	}
	end := idx + len(word)
	if end < len(text) {
		next := text[end]
		if (next >= 'a' && next <= 'z') || (next >= '0' && next <= '9') {
			return false
		}
	}
	return true
}

func (s *NotesService) enrichActionItemAssignees(ctx context.Context, items []NoteActionItem, members []store.ChannelMemberRecord) []NoteActionItem {
	if items == nil {
		return []NoteActionItem{}
	}
	out := make([]NoteActionItem, 0, len(items))
	for _, it := range items {
		it.Title = strings.TrimSpace(it.Title)
		if it.Title == "" {
			continue
		}
		it.AssigneeName = strings.TrimSpace(it.AssigneeName)
		it.AssigneeUserID = strings.TrimSpace(it.AssigneeUserID)
		it.DueHint = strings.TrimSpace(it.DueHint)
		if it.AssigneeUserID == "" && it.AssigneeName != "" {
			want := strings.ToLower(strings.TrimPrefix(it.AssigneeName, "@"))
			for _, m := range members {
				if strings.EqualFold(strings.TrimSpace(m.Handle), want) || strings.EqualFold(strings.TrimSpace(m.DisplayName), want) {
					it.AssigneeUserID = m.UserID
					if it.AssigneeName == "" {
						it.AssigneeName = firstNonEmpty(m.DisplayName, m.Handle)
					}
					break
				}
				if s.appStore != nil {
					if u, err := s.appStore.GetUserByID(ctx, m.UserID); err == nil {
						if strings.EqualFold(strings.TrimSpace(u.Handle), want) || strings.EqualFold(strings.TrimSpace(u.DisplayName), want) {
							it.AssigneeUserID = m.UserID
							break
						}
					}
				}
			}
		}
		out = append(out, it)
	}
	return out
}

func computeParticipantStats(mtg MeetingDto, segments []TranscriptSegmentDto) []NoteParticipantStat {
	byKey := make(map[string]*NoteParticipantStat)
	order := make([]string, 0)

	ensure := func(uid, name string) *NoteParticipantStat {
		k := "u:" + strings.TrimSpace(uid)
		if strings.TrimSpace(uid) == "" {
			k = "n:" + strings.ToLower(strings.TrimSpace(name))
		}
		if k == "n:" {
			k = "n:unknown"
		}
		if st, ok := byKey[k]; ok {
			if st.DisplayName == "" && name != "" {
				st.DisplayName = name
			}
			return st
		}
		st := &NoteParticipantStat{
			UserID:      strings.TrimSpace(uid),
			DisplayName: firstNonEmpty(name, uid, "Participant"),
		}
		byKey[k] = st
		order = append(order, k)
		return st
	}

	for _, p := range mtg.Participants {
		ensure(p.UserID, p.DisplayName)
	}
	for _, seg := range segments {
		st := ensure(seg.SpeakerID, seg.SpeakerName)
		st.SegmentCount++
		st.WordCount += countWords(seg.Text)
	}

	out := make([]NoteParticipantStat, 0, len(order))
	for _, k := range order {
		out = append(out, *byKey[k])
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].SegmentCount != out[j].SegmentCount {
			return out[i].SegmentCount > out[j].SegmentCount
		}
		return out[i].DisplayName < out[j].DisplayName
	})
	return out
}

func countWords(s string) int {
	fields := strings.Fields(s)
	// For CJK strings without spaces, approximate word count using rune count / 2 when fields are small.
	if len(fields) <= 2 && utf8.RuneCountInString(s) > 12 {
		return utf8.RuneCountInString(strings.ReplaceAll(s, " ", ""))
	}
	return len(fields)
}

func buildTimelineRefs(segments []TranscriptSegmentDto, _ []string, _ []NoteActionItem) []NoteTimelineRef {
	if len(segments) == 0 {
		return []NoteTimelineRef{}
	}
	step := 1
	if len(segments) > 6 {
		step = len(segments) / 6
	}
	out := make([]NoteTimelineRef, 0, 6)
	for i := 0; i < len(segments) && len(out) < 6; i += step {
		seg := segments[i]
		out = append(out, NoteTimelineRef{
			SegmentID:   seg.ID,
			StartMs:     seg.StartMs,
			SpeakerName: seg.SpeakerName,
			Label:       fmt.Sprintf("Segment #%d", seg.Seq),
			Excerpt:     truncateRunes(strings.TrimSpace(seg.Text), 140),
		})
	}
	return out
}

func formatTranscriptForPrompt(segments []TranscriptSegmentDto) string {
	if len(segments) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, seg := range segments {
		sb.WriteString(fmt.Sprintf("[%s | %s] %s: %s\n", seg.ID, formatMsClock(seg.StartMs), firstNonEmpty(seg.SpeakerName, seg.SpeakerID, "Speaker"), seg.Text))
	}
	return sb.String()
}

func formatMsClock(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	sec := ms / 1000
	m := sec / 60
	s := sec % 60
	return fmt.Sprintf("%02d:%02d", m, s)
}

func truncateRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max-1]) + "…"
}

func renderMeetingNoteMarkdown(note MeetingNoteDto, createdItems []protocol.WorkItemDto) string {
	var sb strings.Builder
	sb.WriteString("## ")
	sb.WriteString(note.Title)
	sb.WriteString("\n\n")
	sb.WriteString("**Summary:** ")
	sb.WriteString(note.Summary)
	sb.WriteString("\n")

	if len(note.Participants) > 0 {
		names := make([]string, 0, len(note.Participants))
		for _, p := range note.Participants {
			names = append(names, p.DisplayName)
		}
		sb.WriteString("\n**Participants:** ")
		sb.WriteString(strings.Join(names, ", "))
		sb.WriteString("\n")
	}

	if len(note.Decisions) > 0 {
		sb.WriteString("\n### Decisions\n")
		for _, d := range note.Decisions {
			sb.WriteString("- ")
			sb.WriteString(d)
			sb.WriteString("\n")
		}
	}

	if len(note.ActionItems) > 0 {
		sb.WriteString("\n### Action Items\n")
		workByID := make(map[string]protocol.WorkItemDto, len(createdItems))
		for _, wi := range createdItems {
			workByID[wi.ID] = wi
		}
		for _, a := range note.ActionItems {
			sb.WriteString("- [ ] ")
			sb.WriteString(a.Title)
			if a.AssigneeName != "" {
				sb.WriteString(" (@")
				sb.WriteString(a.AssigneeName)
				sb.WriteString(")")
			}
			if a.DueHint != "" {
				sb.WriteString(" — due: ")
				sb.WriteString(a.DueHint)
			}
			if a.WorkItemID != "" {
				if wi, ok := workByID[a.WorkItemID]; ok {
					sb.WriteString(fmt.Sprintf(" `[%s]`", wi.ID))
				} else {
					sb.WriteString(fmt.Sprintf(" `[%s]`", a.WorkItemID))
				}
			}
			sb.WriteString("\n")
		}
	}
	return strings.TrimSpace(sb.String())
}

// --- Publish AI Meeting Notes + Real Denv WorkItem Creation ---

func (s *NotesService) PublishMeetingNotes(ctx context.Context, channelID, userID, meetingID string, req PublishNotesRequest) (PublishNotesResponse, error) {
	cid := strings.TrimSpace(channelID)
	uid := strings.TrimSpace(userID)
	mid := strings.TrimSpace(meetingID)

	mtg, err := s.notesStore.GetMeetingByID(ctx, cid, mid)
	if err != nil {
		return PublishNotesResponse{}, err
	}
	if _, err := s.requireConversationWrite(ctx, cid, uid, mtg.ConversationID); err != nil {
		return PublishNotesResponse{}, err
	}
	if s.gate != nil {
		if err := s.gate.AllowWrite(ctx); err != nil {
			return PublishNotesResponse{}, err
		}
	}

	var note MeetingNoteDto
	if strings.TrimSpace(req.NoteID) != "" {
		note, err = s.notesStore.GetMeetingNoteByID(ctx, cid, strings.TrimSpace(req.NoteID))
		if err != nil {
			return PublishNotesResponse{}, err
		}
		if note.MeetingID != mtg.ID {
			return PublishNotesResponse{}, ErrNoteNotFound
		}
	} else {
		note, err = s.notesStore.GetLatestMeetingNote(ctx, cid, mtg.ID)
		if err != nil {
			return PublishNotesResponse{}, err
		}
	}

	shouldCreateWork := req.CreateWorkItems || len(req.ActionItemIndices) > 0
	createdWorkItems := make([]protocol.WorkItemDto, 0)
	updatedActions := append([]NoteActionItem(nil), note.ActionItems...)
	workIDs := append([]string(nil), note.CreatedWorkItemIDs...)

	if shouldCreateWork && len(updatedActions) > 0 {
		if err := s.requireWorkWrite(ctx, cid, uid); err != nil {
			return PublishNotesResponse{}, err
		}
		if s.workCreator == nil {
			return PublishNotesResponse{}, newError(http.StatusServiceUnavailable, "work_service_unavailable", "WorkItem service is not wired", nil)
		}

		indices := req.ActionItemIndices
		if len(indices) == 0 {
			indices = make([]int, len(updatedActions))
			for i := range updatedActions {
				indices[i] = i
			}
		}

		seenIdx := make(map[int]struct{}, len(indices))
		for _, idx := range indices {
			if idx < 0 || idx >= len(updatedActions) {
				continue
			}
			if _, dup := seenIdx[idx]; dup {
				continue
			}
			seenIdx[idx] = struct{}{}
			if strings.TrimSpace(updatedActions[idx].WorkItemID) != "" {
				continue // idempotent: already created
			}
			item := updatedActions[idx]
			desc := fmt.Sprintf("Created from AI Meeting Notes **%s** (`%s`).", note.Title, note.ID)
			if item.DueHint != "" {
				desc += fmt.Sprintf("\n\n- Due hint: %s", item.DueHint)
			}
			if item.AssigneeName != "" {
				desc += fmt.Sprintf("\n- Mentioned owner: %s", item.AssigneeName)
			}
			convRef := mtg.ConversationID
			createReq := protocol.CreateWorkItemRequest{
				Title:                item.Title,
				DescriptionMD:        &desc,
				Labels:               []string{"meeting-note"},
				SourceConversationID: &convRef,
			}
			if item.AssigneeUserID != "" {
				kind := protocol.PrincipalKindUser
				aid := item.AssigneeUserID
				createReq.AssigneeKind = &kind
				createReq.AssigneeID = &aid
			}
			wi, wErr := s.workCreator.CreateWorkItem(ctx, cid, uid, createReq)
			if wErr != nil {
				return PublishNotesResponse{}, wErr
			}
			updatedActions[idx].WorkItemID = wi.ID
			workIDs = append(workIDs, wi.ID)
			createdWorkItems = append(createdWorkItems, wi)
		}
	}

	if s.imPub == nil {
		return PublishNotesResponse{}, newError(http.StatusServiceUnavailable, "im_service_unavailable", "IM service is not wired", nil)
	}

	note.ActionItems = updatedActions
	note.CreatedWorkItemIDs = cleanStringSlice(workIDs)
	markdown := renderMeetingNoteMarkdown(note, createdWorkItems)
	note.Markdown = markdown

	workCardSummaries := make([]map[string]any, 0, len(createdWorkItems))
	for _, wi := range createdWorkItems {
		entry := map[string]any{
			"id":       wi.ID,
			"title":    wi.Title,
			"status":   wi.Status,
			"priority": wi.Priority,
		}
		if wi.AssigneeID != nil {
			entry["assignee_id"] = *wi.AssigneeID
		}
		workCardSummaries = append(workCardSummaries, entry)
	}

	cardTypeRaw, _ := json.Marshal("ai_meeting_notes")
	noteRaw, _ := json.Marshal(note)
	workRaw, _ := json.Marshal(workCardSummaries)
	payloadJSON := map[string]json.RawMessage{
		"card_type":    cardTypeRaw,
		"meeting_note": noteRaw,
		"work_items":   workRaw,
	}

	msg, err := s.imPub.PublishMeetingNoteMessage(ctx, cid, mtg.ConversationID, uid, markdown, payloadJSON)
	if err != nil {
		return PublishNotesResponse{}, err
	}

	publishedAt := s.clock()
	updatedNote, err := s.notesStore.UpdateMeetingNotePublication(ctx, cid, note.ID, note.ActionItems, msg.ID, publishedAt, note.CreatedWorkItemIDs, markdown)
	if err != nil {
		return PublishNotesResponse{}, err
	}
	s.AttachNoteToCallRoom(ctx, cid, mtg.ID, updatedNote.ID)

	return PublishNotesResponse{
		Note:      updatedNote,
		Message:   msg,
		WorkItems: createdWorkItems,
	}, nil
}

func (s *NotesService) newHTTPClient(timeout time.Duration) *http.Client {
	if s.httpClient != nil {
		clone := *s.httpClient
		if timeout > 0 {
			clone.Timeout = timeout
		}
		return &clone
	}
	return NewSSRFProtectedHTTPClient(timeout, s.allowLoopbackForTests)
}
