package rtc

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"

	"tinadec.dev/denv/server/internal/protocol"
)

// TranscriptSource identifies how a transcript segment was captured.
type TranscriptSource string

const (
	TranscriptSourceBrowserSTT  TranscriptSource = "browser_stt"
	TranscriptSourceSTTProvider TranscriptSource = "stt_provider"
	TranscriptSourceManual      TranscriptSource = "manual"
)

func (s TranscriptSource) Valid() bool {
	switch s {
	case TranscriptSourceBrowserSTT, TranscriptSourceSTTProvider, TranscriptSourceManual:
		return true
	default:
		return false
	}
}

// MeetingStatus represents the lifecycle state of a meeting session.
type MeetingStatus string

const (
	MeetingStatusActive MeetingStatus = "active"
	MeetingStatusEnded  MeetingStatus = "ended"
)

// MeetingParticipant describes a member participating in a meeting.
type MeetingParticipant struct {
	UserID      string `json:"user_id"`
	DisplayName string `json:"display_name"`
	JoinedAt    int64  `json:"joined_at"`
}

// MeetingDto is the persisted & API representation of an RTC meeting session.
type MeetingDto struct {
	ID             string               `json:"id"`
	ChannelID      string               `json:"channel_id"`
	ConversationID string               `json:"conversation_id"`
	RoomID         string               `json:"room_id"`
	Title          string               `json:"title"`
	Status         MeetingStatus        `json:"status"`
	StartedBy      string               `json:"started_by"`
	Participants   []MeetingParticipant `json:"participants"`
	StartedAt      int64                `json:"started_at"`
	EndedAt        *int64               `json:"ended_at,omitempty"`
	UpdatedAt      int64                `json:"updated_at"`
}

// TranscriptSegmentDto represents one time-coded utterance or manual note inside a meeting.
type TranscriptSegmentDto struct {
	ID             string           `json:"id"`
	MeetingID      string           `json:"meeting_id"`
	ChannelID      string           `json:"channel_id"`
	ConversationID string           `json:"conversation_id"`
	Seq            int64            `json:"seq"`
	Source         TranscriptSource `json:"source"`
	SpeakerID      string           `json:"speaker_id"`
	SpeakerName    string           `json:"speaker_name"`
	Text           string           `json:"text"`
	Language       string           `json:"language,omitempty"`
	StartMs        int64            `json:"start_ms"`
	EndMs          int64            `json:"end_ms"`
	CreatedBy      string           `json:"created_by"`
	CreatedAt      int64            `json:"created_at"`
}

// NoteActionItem represents an actionable follow-up extracted from a meeting.
type NoteActionItem struct {
	Title          string `json:"title"`
	AssigneeName   string `json:"assignee_name,omitempty"`
	AssigneeUserID string `json:"assignee_user_id,omitempty"`
	DueHint        string `json:"due_hint,omitempty"`
	WorkItemID     string `json:"work_item_id,omitempty"`
}

// NoteParticipantStat summarizes a participant's contribution in the meeting.
type NoteParticipantStat struct {
	UserID       string `json:"user_id,omitempty"`
	DisplayName  string `json:"display_name"`
	SegmentCount int    `json:"segment_count"`
	WordCount    int    `json:"word_count"`
}

// NoteTimelineRef links a highlight in the notes back to a transcript segment timestamp.
type NoteTimelineRef struct {
	SegmentID   string `json:"segment_id,omitempty"`
	StartMs     int64  `json:"start_ms"`
	SpeakerName string `json:"speaker_name,omitempty"`
	Label       string `json:"label"`
	Excerpt     string `json:"excerpt"`
}

// MeetingNoteDto is the structured AI Meeting Notes artifact persisted in rtc_meeting_notes.
type MeetingNoteDto struct {
	ID                 string                `json:"id"`
	MeetingID          string                `json:"meeting_id"`
	ChannelID          string                `json:"channel_id"`
	ConversationID     string                `json:"conversation_id"`
	Version            int                   `json:"version"`
	GeneratorTier      string                `json:"generator_tier"` // llm | office_bridge | offline_extractor
	GeneratorModel     string                `json:"generator_model"`
	Title              string                `json:"title"`
	Summary            string                `json:"summary"`
	Decisions          []string              `json:"decisions"`
	ActionItems        []NoteActionItem      `json:"action_items"`
	Participants       []NoteParticipantStat `json:"participants"`
	TimelineRefs       []NoteTimelineRef     `json:"timeline_refs"`
	Markdown           string                `json:"markdown"`
	PublishedMessageID *string               `json:"published_message_id,omitempty"`
	PublishedAt        *int64                `json:"published_at,omitempty"`
	CreatedWorkItemIDs []string              `json:"created_work_item_ids"`
	CreatedBy          string                `json:"created_by"`
	CreatedAt          int64                 `json:"created_at"`
	UpdatedAt          int64                 `json:"updated_at"`
}

// NotesStore manages SQLite & PostgreSQL persistence for rtc_meetings,
// rtc_transcript_segments, and rtc_meeting_notes.
type NotesStore struct {
	db         *sql.DB
	ownedDB    bool
	isPostgres bool
	writeMu    sync.Mutex // serializes SQLite write sequences cleanly
}

// NewNotesStoreFromDB initializes a NotesStore on an existing SQLite *sql.DB and runs idempotent migrations.
func NewNotesStoreFromDB(ctx context.Context, db *sql.DB) (*NotesStore, error) {
	if db == nil {
		return nil, errors.New("rtc: nil *sql.DB")
	}
	s := &NotesStore{db: db, ownedDB: false, isPostgres: false}
	if err := s.Migrate(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

// NewNotesStoreFromPGPool initializes a NotesStore on a shared PostgreSQL pgxpool.Pool and runs idempotent migrations.
func NewNotesStoreFromPGPool(ctx context.Context, pool *pgxpool.Pool) (*NotesStore, error) {
	if pool == nil {
		return nil, errors.New("rtc: nil *pgxpool.Pool")
	}
	db := stdlib.OpenDBFromPool(pool)
	s := &NotesStore{db: db, ownedDB: true, isPostgres: true}
	if err := s.Migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// NewNotesStoreFromAppStore inspects an app store for DB() (*sql.DB) or Pool() (*pgxpool.Pool).
func NewNotesStoreFromAppStore(ctx context.Context, appStore any) (*NotesStore, error) {
	if sq, ok := appStore.(interface{ DB() *sql.DB }); ok && sq.DB() != nil {
		return NewNotesStoreFromDB(ctx, sq.DB())
	}
	if pg, ok := appStore.(interface{ Pool() *pgxpool.Pool }); ok && pg.Pool() != nil {
		return NewNotesStoreFromPGPool(ctx, pg.Pool())
	}
	return nil, fmt.Errorf("rtc: store %T exposes neither SQLite DB() nor PostgreSQL Pool()", appStore)
}

func (s *NotesStore) Close() error {
	if s == nil || !s.ownedDB || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *NotesStore) q(query string) string {
	if !s.isPostgres {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 16)
	idx := 1
	for i := 0; i < len(query); i++ {
		if query[i] == '?' {
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(idx))
			idx++
		} else {
			b.WriteByte(query[i])
		}
	}
	return b.String()
}

// Migrate runs idempotent SQLite + PostgreSQL DDL for rtc_meetings, rtc_transcript_segments, and rtc_meeting_notes.
func (s *NotesStore) Migrate(ctx context.Context) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS rtc_meetings (
			id TEXT PRIMARY KEY,
			channel_id TEXT NOT NULL,
			conversation_id TEXT NOT NULL,
			room_id TEXT NOT NULL,
			title TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'active',
			started_by TEXT NOT NULL,
			participants_json TEXT NOT NULL DEFAULT '[]',
			started_at BIGINT NOT NULL,
			ended_at BIGINT,
			updated_at BIGINT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_rtc_meetings_channel_room_status
			ON rtc_meetings (channel_id, room_id, status)`,
		`CREATE INDEX IF NOT EXISTS idx_rtc_meetings_channel_conv_started
			ON rtc_meetings (channel_id, conversation_id, started_at DESC)`,

		`CREATE TABLE IF NOT EXISTS rtc_transcript_segments (
			id TEXT PRIMARY KEY,
			meeting_id TEXT NOT NULL,
			channel_id TEXT NOT NULL,
			conversation_id TEXT NOT NULL,
			seq BIGINT NOT NULL,
			source TEXT NOT NULL,
			speaker_id TEXT NOT NULL DEFAULT '',
			speaker_name TEXT NOT NULL DEFAULT '',
			text TEXT NOT NULL,
			language TEXT NOT NULL DEFAULT '',
			start_ms BIGINT NOT NULL DEFAULT 0,
			end_ms BIGINT NOT NULL DEFAULT 0,
			created_by TEXT NOT NULL,
			created_at BIGINT NOT NULL,
			UNIQUE (meeting_id, seq)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_rtc_transcript_segments_meeting_seq
			ON rtc_transcript_segments (meeting_id, seq ASC)`,
		`CREATE INDEX IF NOT EXISTS idx_rtc_transcript_segments_meeting_time
			ON rtc_transcript_segments (meeting_id, start_ms ASC)`,

		`CREATE TABLE IF NOT EXISTS rtc_meeting_notes (
			id TEXT PRIMARY KEY,
			meeting_id TEXT NOT NULL,
			channel_id TEXT NOT NULL,
			conversation_id TEXT NOT NULL,
			version INTEGER NOT NULL DEFAULT 1,
			generator_tier TEXT NOT NULL,
			generator_model TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL,
			summary TEXT NOT NULL,
			decisions_json TEXT NOT NULL DEFAULT '[]',
			action_items_json TEXT NOT NULL DEFAULT '[]',
			participants_json TEXT NOT NULL DEFAULT '[]',
			timeline_refs_json TEXT NOT NULL DEFAULT '[]',
			markdown TEXT NOT NULL DEFAULT '',
			published_message_id TEXT,
			published_at BIGINT,
			created_work_item_ids_json TEXT NOT NULL DEFAULT '[]',
			created_by TEXT NOT NULL,
			created_at BIGINT NOT NULL,
			updated_at BIGINT NOT NULL,
			UNIQUE (meeting_id, version)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_rtc_meeting_notes_meeting_ver
			ON rtc_meeting_notes (meeting_id, version DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_rtc_meeting_notes_channel_conv
			ON rtc_meeting_notes (channel_id, conversation_id, created_at DESC)`,

		`CREATE TABLE IF NOT EXISTS rtc_call_rooms (
			room_id TEXT PRIMARY KEY,
			channel_id TEXT NOT NULL,
			conversation_id TEXT NOT NULL,
			mode TEXT NOT NULL DEFAULT 'audio',
			meeting_id TEXT NOT NULL DEFAULT '',
			initiator_user_id TEXT NOT NULL,
			initiator_name TEXT NOT NULL DEFAULT '',
			participants_json TEXT NOT NULL DEFAULT '[]',
			status TEXT NOT NULL DEFAULT 'active',
			call_message_id TEXT NOT NULL DEFAULT '',
			started_at BIGINT NOT NULL,
			ended_at BIGINT,
			duration_sec BIGINT,
			note_id TEXT NOT NULL DEFAULT '',
			updated_at BIGINT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_rtc_call_rooms_channel_conv_status
			ON rtc_call_rooms (channel_id, conversation_id, status, started_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_rtc_call_rooms_meeting
			ON rtc_call_rooms (channel_id, meeting_id)`,
	}

	for _, ddl := range stmts {
		if _, err := s.db.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("rtc: migrate failed: %w", err)
		}
	}
	return nil
}

// CreateOrGetActiveMeeting returns an existing active meeting for (channelID, roomID) or creates a new one.
func (s *NotesStore) CreateOrGetActiveMeeting(ctx context.Context, m MeetingDto) (MeetingDto, bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	existing, err := s.getActiveMeetingByRoomLocked(ctx, m.ChannelID, m.RoomID)
	if err == nil {
		// Merge any new participants into the existing active meeting.
		merged, changed := mergeParticipants(existing.Participants, m.Participants)
		if changed {
			existing.Participants = merged
			existing.UpdatedAt = m.UpdatedAt
			if pJSON, mErr := json.Marshal(existing.Participants); mErr == nil {
				_, _ = s.db.ExecContext(ctx, s.q(`UPDATE rtc_meetings SET participants_json = ?, updated_at = ? WHERE id = ?`),
					string(pJSON), existing.UpdatedAt, existing.ID)
			}
		}
		return existing, false, nil
	}
	if !errors.Is(err, ErrMeetingNotFound) {
		return MeetingDto{}, false, err
	}

	if m.ID == "" {
		m.ID = protocol.NewID("mtg_")
	}
	if m.Status == "" {
		m.Status = MeetingStatusActive
	}
	if m.Participants == nil {
		m.Participants = []MeetingParticipant{}
	}
	pBytes, err := json.Marshal(m.Participants)
	if err != nil {
		return MeetingDto{}, false, err
	}
	_, err = s.db.ExecContext(ctx, s.q(`
		INSERT INTO rtc_meetings (
			id, channel_id, conversation_id, room_id, title, status,
			started_by, participants_json, started_at, ended_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`), m.ID, m.ChannelID, m.ConversationID, m.RoomID, m.Title, string(m.Status),
		m.StartedBy, string(pBytes), m.StartedAt, m.EndedAt, m.UpdatedAt)
	if err != nil {
		return MeetingDto{}, false, err
	}
	return m, true, nil
}

func (s *NotesStore) getActiveMeetingByRoomLocked(ctx context.Context, channelID, roomID string) (MeetingDto, error) {
	row := s.db.QueryRowContext(ctx, s.q(`
		SELECT id, channel_id, conversation_id, room_id, title, status,
		       started_by, participants_json, started_at, ended_at, updated_at
		FROM rtc_meetings
		WHERE channel_id = ? AND room_id = ? AND status = 'active'
		ORDER BY started_at DESC
		LIMIT 1
	`), channelID, roomID)
	return scanMeetingRow(row)
}

func (s *NotesStore) GetActiveMeetingByRoom(ctx context.Context, channelID, roomID string) (MeetingDto, error) {
	return s.getActiveMeetingByRoomLocked(ctx, channelID, roomID)
}

func (s *NotesStore) GetLatestMeetingByRoom(ctx context.Context, channelID, roomID string) (MeetingDto, error) {
	row := s.db.QueryRowContext(ctx, s.q(`
		SELECT id, channel_id, conversation_id, room_id, title, status,
		       started_by, participants_json, started_at, ended_at, updated_at
		FROM rtc_meetings
		WHERE channel_id = ? AND room_id = ?
		ORDER BY started_at DESC
		LIMIT 1
	`), channelID, roomID)
	return scanMeetingRow(row)
}

func (s *NotesStore) GetMeetingByID(ctx context.Context, channelID, meetingID string) (MeetingDto, error) {
	row := s.db.QueryRowContext(ctx, s.q(`
		SELECT id, channel_id, conversation_id, room_id, title, status,
		       started_by, participants_json, started_at, ended_at, updated_at
		FROM rtc_meetings
		WHERE id = ? AND channel_id = ?
	`), meetingID, channelID)
	return scanMeetingRow(row)
}

func (s *NotesStore) EndMeeting(ctx context.Context, channelID, meetingID string, endedAt int64) (MeetingDto, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	m, err := s.GetMeetingByID(ctx, channelID, meetingID)
	if err != nil {
		return MeetingDto{}, err
	}
	if m.Status == MeetingStatusEnded {
		return m, nil
	}
	m.Status = MeetingStatusEnded
	m.EndedAt = &endedAt
	m.UpdatedAt = endedAt
	_, err = s.db.ExecContext(ctx, s.q(`
		UPDATE rtc_meetings SET status = 'ended', ended_at = ?, updated_at = ?
		WHERE id = ? AND channel_id = ?
	`), endedAt, endedAt, meetingID, channelID)
	if err != nil {
		return MeetingDto{}, err
	}
	return m, nil
}

func (s *NotesStore) UpsertMeetingParticipant(ctx context.Context, channelID, meetingID string, p MeetingParticipant, nowMs int64) error {
	if strings.TrimSpace(p.UserID) == "" && strings.TrimSpace(p.DisplayName) == "" {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	m, err := s.GetMeetingByID(ctx, channelID, meetingID)
	if err != nil {
		return err
	}
	merged, changed := mergeParticipants(m.Participants, []MeetingParticipant{p})
	if !changed {
		return nil
	}
	raw, err := json.Marshal(merged)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, s.q(`
		UPDATE rtc_meetings SET participants_json = ?, updated_at = ?
		WHERE id = ? AND channel_id = ?
	`), string(raw), nowMs, meetingID, channelID)
	return err
}

func (s *NotesStore) ListMeetingsByConversation(ctx context.Context, channelID, conversationID string, limit int) ([]MeetingDto, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT id, channel_id, conversation_id, room_id, title, status,
		       started_by, participants_json, started_at, ended_at, updated_at
		FROM rtc_meetings
		WHERE channel_id = ? AND conversation_id = ?
		ORDER BY started_at DESC
		LIMIT ?
	`), channelID, conversationID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]MeetingDto, 0)
	for rows.Next() {
		m, err := scanMeetingRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// AppendTranscriptSegment inserts a new transcript segment with an atomically incremented per-meeting seq.
func (s *NotesStore) AppendTranscriptSegment(ctx context.Context, seg TranscriptSegmentDto) (TranscriptSegmentDto, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if seg.ID == "" {
		seg.ID = protocol.NewID("seg_")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TranscriptSegmentDto{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var nextSeq int64
	if err := tx.QueryRowContext(ctx, s.q(`
		SELECT COALESCE(MAX(seq), 0) + 1 FROM rtc_transcript_segments WHERE meeting_id = ?
	`), seg.MeetingID).Scan(&nextSeq); err != nil {
		return TranscriptSegmentDto{}, err
	}
	seg.Seq = nextSeq

	_, err = tx.ExecContext(ctx, s.q(`
		INSERT INTO rtc_transcript_segments (
			id, meeting_id, channel_id, conversation_id, seq, source,
			speaker_id, speaker_name, text, language, start_ms, end_ms, created_by, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`), seg.ID, seg.MeetingID, seg.ChannelID, seg.ConversationID, seg.Seq, string(seg.Source),
		seg.SpeakerID, seg.SpeakerName, seg.Text, seg.Language, seg.StartMs, seg.EndMs, seg.CreatedBy, seg.CreatedAt)
	if err != nil {
		return TranscriptSegmentDto{}, err
	}
	if err := tx.Commit(); err != nil {
		return TranscriptSegmentDto{}, err
	}
	return seg, nil
}

func (s *NotesStore) ListTranscriptSegments(ctx context.Context, meetingID string, afterSeq int64, limit int) ([]TranscriptSegmentDto, error) {
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT id, meeting_id, channel_id, conversation_id, seq, source,
		       speaker_id, speaker_name, text, language, start_ms, end_ms, created_by, created_at
		FROM rtc_transcript_segments
		WHERE meeting_id = ? AND seq > ?
		ORDER BY seq ASC
		LIMIT ?
	`), meetingID, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]TranscriptSegmentDto, 0)
	for rows.Next() {
		var seg TranscriptSegmentDto
		var src string
		if err := rows.Scan(
			&seg.ID, &seg.MeetingID, &seg.ChannelID, &seg.ConversationID, &seg.Seq, &src,
			&seg.SpeakerID, &seg.SpeakerName, &seg.Text, &seg.Language, &seg.StartMs, &seg.EndMs,
			&seg.CreatedBy, &seg.CreatedAt,
		); err != nil {
			return nil, err
		}
		seg.Source = TranscriptSource(src)
		out = append(out, seg)
	}
	return out, rows.Err()
}

func (s *NotesStore) CountTranscriptSegments(ctx context.Context, meetingID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, s.q(`SELECT COUNT(*) FROM rtc_transcript_segments WHERE meeting_id = ?`), meetingID).Scan(&n)
	return n, err
}

// InsertMeetingNote persists a new structured AI meeting note with monotonic per-meeting version.
func (s *NotesStore) InsertMeetingNote(ctx context.Context, note MeetingNoteDto) (MeetingNoteDto, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if note.ID == "" {
		note.ID = protocol.NewID("note_")
	}
	if note.Decisions == nil {
		note.Decisions = []string{}
	}
	if note.ActionItems == nil {
		note.ActionItems = []NoteActionItem{}
	}
	if note.Participants == nil {
		note.Participants = []NoteParticipantStat{}
	}
	if note.TimelineRefs == nil {
		note.TimelineRefs = []NoteTimelineRef{}
	}
	if note.CreatedWorkItemIDs == nil {
		note.CreatedWorkItemIDs = []string{}
	}

	decJSON, err := json.Marshal(note.Decisions)
	if err != nil {
		return MeetingNoteDto{}, err
	}
	actJSON, err := json.Marshal(note.ActionItems)
	if err != nil {
		return MeetingNoteDto{}, err
	}
	partJSON, err := json.Marshal(note.Participants)
	if err != nil {
		return MeetingNoteDto{}, err
	}
	tlJSON, err := json.Marshal(note.TimelineRefs)
	if err != nil {
		return MeetingNoteDto{}, err
	}
	wiJSON, err := json.Marshal(note.CreatedWorkItemIDs)
	if err != nil {
		return MeetingNoteDto{}, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return MeetingNoteDto{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var nextVer int
	if err := tx.QueryRowContext(ctx, s.q(`
		SELECT COALESCE(MAX(version), 0) + 1 FROM rtc_meeting_notes WHERE meeting_id = ?
	`), note.MeetingID).Scan(&nextVer); err != nil {
		return MeetingNoteDto{}, err
	}
	note.Version = nextVer

	_, err = tx.ExecContext(ctx, s.q(`
		INSERT INTO rtc_meeting_notes (
			id, meeting_id, channel_id, conversation_id, version,
			generator_tier, generator_model, title, summary,
			decisions_json, action_items_json, participants_json, timeline_refs_json,
			markdown, published_message_id, published_at, created_work_item_ids_json,
			created_by, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`), note.ID, note.MeetingID, note.ChannelID, note.ConversationID, note.Version,
		note.GeneratorTier, note.GeneratorModel, note.Title, note.Summary,
		string(decJSON), string(actJSON), string(partJSON), string(tlJSON),
		note.Markdown, note.PublishedMessageID, note.PublishedAt, string(wiJSON),
		note.CreatedBy, note.CreatedAt, note.UpdatedAt)
	if err != nil {
		return MeetingNoteDto{}, err
	}
	if err := tx.Commit(); err != nil {
		return MeetingNoteDto{}, err
	}
	return note, nil
}

func (s *NotesStore) GetMeetingNoteByID(ctx context.Context, channelID, noteID string) (MeetingNoteDto, error) {
	row := s.db.QueryRowContext(ctx, s.q(`
		SELECT id, meeting_id, channel_id, conversation_id, version,
		       generator_tier, generator_model, title, summary,
		       decisions_json, action_items_json, participants_json, timeline_refs_json,
		       markdown, published_message_id, published_at, created_work_item_ids_json,
		       created_by, created_at, updated_at
		FROM rtc_meeting_notes
		WHERE id = ? AND channel_id = ?
	`), noteID, channelID)
	return scanMeetingNoteRow(row)
}

func (s *NotesStore) GetLatestMeetingNote(ctx context.Context, channelID, meetingID string) (MeetingNoteDto, error) {
	row := s.db.QueryRowContext(ctx, s.q(`
		SELECT id, meeting_id, channel_id, conversation_id, version,
		       generator_tier, generator_model, title, summary,
		       decisions_json, action_items_json, participants_json, timeline_refs_json,
		       markdown, published_message_id, published_at, created_work_item_ids_json,
		       created_by, created_at, updated_at
		FROM rtc_meeting_notes
		WHERE meeting_id = ? AND channel_id = ?
		ORDER BY version DESC
		LIMIT 1
	`), meetingID, channelID)
	return scanMeetingNoteRow(row)
}

func (s *NotesStore) ListMeetingNotes(ctx context.Context, channelID, meetingID string) ([]MeetingNoteDto, error) {
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT id, meeting_id, channel_id, conversation_id, version,
		       generator_tier, generator_model, title, summary,
		       decisions_json, action_items_json, participants_json, timeline_refs_json,
		       markdown, published_message_id, published_at, created_work_item_ids_json,
		       created_by, created_at, updated_at
		FROM rtc_meeting_notes
		WHERE meeting_id = ? AND channel_id = ?
		ORDER BY version DESC
	`), meetingID, channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]MeetingNoteDto, 0)
	for rows.Next() {
		n, err := scanMeetingNoteRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *NotesStore) UpdateMeetingNotePublication(
	ctx context.Context,
	channelID, noteID string,
	actionItems []NoteActionItem,
	publishedMsgID string,
	publishedAt int64,
	createdWorkItemIDs []string,
	markdown string,
) (MeetingNoteDto, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if actionItems == nil {
		actionItems = []NoteActionItem{}
	}
	if createdWorkItemIDs == nil {
		createdWorkItemIDs = []string{}
	}
	actJSON, err := json.Marshal(actionItems)
	if err != nil {
		return MeetingNoteDto{}, err
	}
	wiJSON, err := json.Marshal(createdWorkItemIDs)
	if err != nil {
		return MeetingNoteDto{}, err
	}
	_, err = s.db.ExecContext(ctx, s.q(`
		UPDATE rtc_meeting_notes
		SET action_items_json = ?,
		    published_message_id = ?,
		    published_at = ?,
		    created_work_item_ids_json = ?,
		    markdown = ?,
		    updated_at = ?
		WHERE id = ? AND channel_id = ?
	`), string(actJSON), publishedMsgID, publishedAt, string(wiJSON), markdown, publishedAt, noteID, channelID)
	if err != nil {
		return MeetingNoteDto{}, err
	}
	return s.GetMeetingNoteByID(ctx, channelID, noteID)
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanMeetingRow(r rowScanner) (MeetingDto, error) {
	var m MeetingDto
	var status, partRaw string
	var ended sql.NullInt64
	if err := r.Scan(
		&m.ID, &m.ChannelID, &m.ConversationID, &m.RoomID, &m.Title, &status,
		&m.StartedBy, &partRaw, &m.StartedAt, &ended, &m.UpdatedAt,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return MeetingDto{}, ErrMeetingNotFound
		}
		return MeetingDto{}, err
	}
	m.Status = MeetingStatus(status)
	if ended.Valid {
		v := ended.Int64
		m.EndedAt = &v
	}
	if strings.TrimSpace(partRaw) != "" {
		_ = json.Unmarshal([]byte(partRaw), &m.Participants)
	}
	if m.Participants == nil {
		m.Participants = []MeetingParticipant{}
	}
	return m, nil
}

func scanMeetingNoteRow(r rowScanner) (MeetingNoteDto, error) {
	var n MeetingNoteDto
	var decRaw, actRaw, partRaw, tlRaw, wiRaw string
	var pubMsg sql.NullString
	var pubAt sql.NullInt64
	if err := r.Scan(
		&n.ID, &n.MeetingID, &n.ChannelID, &n.ConversationID, &n.Version,
		&n.GeneratorTier, &n.GeneratorModel, &n.Title, &n.Summary,
		&decRaw, &actRaw, &partRaw, &tlRaw,
		&n.Markdown, &pubMsg, &pubAt, &wiRaw,
		&n.CreatedBy, &n.CreatedAt, &n.UpdatedAt,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return MeetingNoteDto{}, ErrNoteNotFound
		}
		return MeetingNoteDto{}, err
	}
	if pubMsg.Valid && pubMsg.String != "" {
		v := pubMsg.String
		n.PublishedMessageID = &v
	}
	if pubAt.Valid {
		v := pubAt.Int64
		n.PublishedAt = &v
	}
	_ = json.Unmarshal([]byte(decRaw), &n.Decisions)
	_ = json.Unmarshal([]byte(actRaw), &n.ActionItems)
	_ = json.Unmarshal([]byte(partRaw), &n.Participants)
	_ = json.Unmarshal([]byte(tlRaw), &n.TimelineRefs)
	_ = json.Unmarshal([]byte(wiRaw), &n.CreatedWorkItemIDs)
	if n.Decisions == nil {
		n.Decisions = []string{}
	}
	if n.ActionItems == nil {
		n.ActionItems = []NoteActionItem{}
	}
	if n.Participants == nil {
		n.Participants = []NoteParticipantStat{}
	}
	if n.TimelineRefs == nil {
		n.TimelineRefs = []NoteTimelineRef{}
	}
	if n.CreatedWorkItemIDs == nil {
		n.CreatedWorkItemIDs = []string{}
	}
	return n, nil
}

func mergeParticipants(existing, incoming []MeetingParticipant) ([]MeetingParticipant, bool) {
	out := make([]MeetingParticipant, 0, len(existing)+len(incoming))
	idxByKey := make(map[string]int, len(existing))
	for _, p := range existing {
		k := participantKey(p)
		if k == "" {
			continue
		}
		idxByKey[k] = len(out)
		out = append(out, p)
	}
	changed := false
	for _, p := range incoming {
		k := participantKey(p)
		if k == "" {
			continue
		}
		if idx, ok := idxByKey[k]; ok {
			if out[idx].DisplayName == "" && p.DisplayName != "" {
				out[idx].DisplayName = p.DisplayName
				changed = true
			}
			continue
		}
		idxByKey[k] = len(out)
		out = append(out, p)
		changed = true
	}
	return out, changed
}

func participantKey(p MeetingParticipant) string {
	if uid := strings.TrimSpace(p.UserID); uid != "" {
		return "u:" + uid
	}
	if dn := strings.TrimSpace(p.DisplayName); dn != "" {
		return "n:" + strings.ToLower(dn)
	}
	return ""
}
