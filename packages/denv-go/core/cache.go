package core

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

const maxCachedMessagesPerConv = 400

// OutboxStatus tracks an optimistic outgoing message before server ack.
type OutboxStatus string

const (
	OutboxSending OutboxStatus = "sending"
	OutboxFailed  OutboxStatus = "failed"
)

// OutboxItem represents a local optimistic message awaiting server ack or retry.
type OutboxItem struct {
	LocalID      string       `json:"local_id"`
	ClientMsgID  string       `json:"client_msg_id"`
	ConvID       string       `json:"conv_id"`
	SenderID     string       `json:"sender_id"`
	Body         string       `json:"body"`
	ReplyToID    string       `json:"reply_to_id,omitempty"`
	ThreadRootID string       `json:"thread_root_id,omitempty"`
	Status       OutboxStatus `json:"status"`
	Error        string       `json:"error,omitempty"`
	CreatedAt    int64        `json:"created_at"`
}

// ToOptimisticMessage converts an OutboxItem into a renderable MessageDto so
// the UI renders the message immediately at 0ms like QQ / Feishu / Slack.
func (o OutboxItem) ToOptimisticMessage() protocol.MessageDto {
	var replyPtr *string
	if strings.TrimSpace(o.ReplyToID) != "" {
		r := o.ReplyToID
		replyPtr = &r
	}
	var rootPtr *string
	if strings.TrimSpace(o.ThreadRootID) != "" {
		r := o.ThreadRootID
		rootPtr = &r
	}
	return protocol.MessageDto{
		ID:             o.LocalID,
		ConversationID: o.ConvID,
		Seq:            0,
		ClientMsgID:    o.ClientMsgID,
		SenderKind:     protocol.MessageSenderKindUser,
		SenderID:       o.SenderID,
		Kind:           protocol.MessageKindText,
		BodyText:       o.Body,
		ReplyToID:      replyPtr,
		ThreadRootID:   rootPtr,
		CreatedAt:      o.CreatedAt,
	}
}

// ScopeSnapshot is the persisted local-first cache for one (serverURL, channelID, userID) scope.
type ScopeSnapshot struct {
	Version        int                               `json:"version"`
	UpdatedAt      int64                             `json:"updated_at"`
	Conversations  []protocol.ConversationDto        `json:"conversations,omitempty"`
	MessagesByConv map[string][]protocol.MessageDto  `json:"messages_by_conv,omitempty"`
	Outbox         []OutboxItem                      `json:"outbox,omitempty"`
	Members        []sdk.DirectoryMember             `json:"members,omitempty"`
	Agents         []protocol.AgentProfileDto        `json:"agents,omitempty"`
	WorkItems      []protocol.WorkItemDto            `json:"work_items,omitempty"`
	WorkThreads    []protocol.WorkThreadDto          `json:"work_threads,omitempty"`
}

// LocalStore provides QQNT/Feishu-style local-first storage for instant 0ms cold open,
// offline reading, and persistent optimistic outbox reconciliation.
type LocalStore struct {
	mu       sync.RWMutex
	dir      string
	scopeKey string
	snap     ScopeSnapshot
	dirty    bool
}

// DefaultCacheDir returns the OS-standard cache directory for TinadecDenv Go clients.
func DefaultCacheDir() string {
	if base, err := os.UserCacheDir(); err == nil && base != "" {
		return filepath.Join(base, "tinadec-denv")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".cache", "tinadec-denv")
	}
	return filepath.Join(os.TempDir(), "tinadec-denv-cache")
}

// NewLocalStore creates a LocalStore rooted under cacheDir (defaults to DefaultCacheDir()).
func NewLocalStore(cacheDir string) *LocalStore {
	if strings.TrimSpace(cacheDir) == "" {
		cacheDir = DefaultCacheDir()
	}
	return &LocalStore{
		dir: filepath.Join(cacheDir, "scopes"),
		snap: ScopeSnapshot{
			Version:        1,
			MessagesByConv: make(map[string][]protocol.MessageDto),
		},
	}
}

func scopeFilename(scopeKey string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(scopeKey)))
	return hex.EncodeToString(sum[:16]) + ".json"
}

// SwitchScope loads the local cache for scopeKey (server|channel|user) synchronously.
func (s *LocalStore) SwitchScope(scopeKey string) ScopeSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dirty && s.scopeKey != "" {
		_ = s.flushLocked()
	}
	s.scopeKey = strings.TrimSpace(scopeKey)
	s.snap = ScopeSnapshot{
		Version:        1,
		MessagesByConv: make(map[string][]protocol.MessageDto),
	}
	s.dirty = false
	if s.scopeKey == "" {
		return s.cloneSnapshotLocked()
	}
	path := filepath.Join(s.dir, scopeFilename(s.scopeKey))
	raw, err := os.ReadFile(path)
	if err == nil && len(raw) > 0 {
		var loaded ScopeSnapshot
		if json.Unmarshal(raw, &loaded) == nil {
			if loaded.MessagesByConv == nil {
				loaded.MessagesByConv = make(map[string][]protocol.MessageDto)
			}
			// Any item that was mid-flight when the process exited becomes retryable failed.
			for i := range loaded.Outbox {
				if loaded.Outbox[i].Status == OutboxSending {
					loaded.Outbox[i].Status = OutboxFailed
					if loaded.Outbox[i].Error == "" {
						loaded.Outbox[i].Error = "上次未完成发送，请点击重试"
					}
				}
			}
			s.snap = loaded
		}
	}
	return s.cloneSnapshotLocked()
}

// SaveConversations updates cached conversations and persists.
func (s *LocalStore) SaveConversations(convs []protocol.ConversationDto) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snap.Conversations = append([]protocol.ConversationDto(nil), convs...)
	s.snap.UpdatedAt = time.Now().UnixMilli()
	s.dirty = true
	_ = s.flushLocked()
}

// SaveWorkspaceMeta updates cached members, agents, work items, and work threads.
func (s *LocalStore) SaveWorkspaceMeta(
	members []sdk.DirectoryMember,
	agents []protocol.AgentProfileDto,
	items []protocol.WorkItemDto,
	threads []protocol.WorkThreadDto,
) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if members != nil {
		s.snap.Members = append([]sdk.DirectoryMember(nil), members...)
	}
	if agents != nil {
		s.snap.Agents = append([]protocol.AgentProfileDto(nil), agents...)
	}
	if items != nil {
		s.snap.WorkItems = append([]protocol.WorkItemDto(nil), items...)
	}
	if threads != nil {
		s.snap.WorkThreads = append([]protocol.WorkThreadDto(nil), threads...)
	}
	s.snap.UpdatedAt = time.Now().UnixMilli()
	s.dirty = true
	_ = s.flushLocked()
}

// MergeMessages merges incoming server messages into the conversation cache,
// reconciling any matching optimistic outbox items by ClientMsgID.
func (s *LocalStore) MergeMessages(convID string, incoming []protocol.MessageDto, replaceWindow bool) []protocol.MessageDto {
	s.mu.Lock()
	defer s.mu.Unlock()
	if convID == "" {
		return nil
	}
	if s.snap.MessagesByConv == nil {
		s.snap.MessagesByConv = make(map[string][]protocol.MessageDto)
	}

	byID := make(map[string]protocol.MessageDto)
	ackedClientIDs := make(map[string]struct{})
	if !replaceWindow {
		for _, m := range s.snap.MessagesByConv[convID] {
			byID[m.ID] = m
		}
	}
	for _, m := range incoming {
		if m.ID == "" {
			continue
		}
		byID[m.ID] = m
		if m.ClientMsgID != "" {
			ackedClientIDs[m.ClientMsgID] = struct{}{}
		}
	}

	// Remove acked outbox entries
	if len(ackedClientIDs) > 0 && len(s.snap.Outbox) > 0 {
		kept := s.snap.Outbox[:0]
		for _, item := range s.snap.Outbox {
			if item.ConvID == convID {
				if _, ok := ackedClientIDs[item.ClientMsgID]; ok {
					continue
				}
			}
			kept = append(kept, item)
		}
		s.snap.Outbox = kept
	}

	merged := make([]protocol.MessageDto, 0, len(byID))
	for _, m := range byID {
		merged = append(merged, m)
	}
	sortMessagesChronologically(merged)
	if len(merged) > maxCachedMessagesPerConv {
		merged = merged[len(merged)-maxCachedMessagesPerConv:]
	}
	s.snap.MessagesByConv[convID] = merged
	s.snap.UpdatedAt = time.Now().UnixMilli()
	s.dirty = true
	_ = s.flushLocked()

	return s.timelineWithOutboxLocked(convID)
}

// GetMessages returns cached server messages + pending/failed optimistic outbox messages for convID.
func (s *LocalStore) GetMessages(convID string) []protocol.MessageDto {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.timelineWithOutboxLocked(convID)
}

// EnqueueOutbox records an optimistic outgoing message immediately before network I/O.
func (s *LocalStore) EnqueueOutbox(item OutboxItem) []protocol.MessageDto {
	s.mu.Lock()
	defer s.mu.Unlock()
	replaced := false
	for i := range s.snap.Outbox {
		if s.snap.Outbox[i].LocalID == item.LocalID || (item.ClientMsgID != "" && s.snap.Outbox[i].ClientMsgID == item.ClientMsgID) {
			s.snap.Outbox[i] = item
			replaced = true
			break
		}
	}
	if !replaced {
		s.snap.Outbox = append(s.snap.Outbox, item)
	}
	s.snap.UpdatedAt = time.Now().UnixMilli()
	s.dirty = true
	_ = s.flushLocked()
	return s.timelineWithOutboxLocked(item.ConvID)
}

// MarkOutboxFailed marks an optimistic message as failed with an error reason.
func (s *LocalStore) MarkOutboxFailed(localID, errMsg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.snap.Outbox {
		if s.snap.Outbox[i].LocalID == localID {
			s.snap.Outbox[i].Status = OutboxFailed
			s.snap.Outbox[i].Error = errMsg
			break
		}
	}
	s.dirty = true
	_ = s.flushLocked()
}

// AckOutbox replaces a local optimistic entry with the server-confirmed message.
func (s *LocalStore) AckOutbox(localID string, confirmed protocol.MessageDto) []protocol.MessageDto {
	s.mu.Lock()
	defer s.mu.Unlock()
	convID := confirmed.ConversationID
	kept := s.snap.Outbox[:0]
	for _, item := range s.snap.Outbox {
		if item.LocalID == localID || (confirmed.ClientMsgID != "" && item.ClientMsgID == confirmed.ClientMsgID) {
			if convID == "" {
				convID = item.ConvID
			}
			continue
		}
		kept = append(kept, item)
	}
	s.snap.Outbox = kept
	if convID != "" && confirmed.ID != "" {
		list := s.snap.MessagesByConv[convID]
		replaced := false
		for i := range list {
			if list[i].ID == confirmed.ID {
				list[i] = confirmed
				replaced = true
				break
			}
		}
		if !replaced {
			list = append(list, confirmed)
		}
		sortMessagesChronologically(list)
		if len(list) > maxCachedMessagesPerConv {
			list = list[len(list)-maxCachedMessagesPerConv:]
		}
		s.snap.MessagesByConv[convID] = list
	}
	s.dirty = true
	_ = s.flushLocked()
	return s.timelineWithOutboxLocked(convID)
}

// DiscardOutbox removes a failed optimistic message from the local outbox.
func (s *LocalStore) DiscardOutbox(localID string) (string, []protocol.MessageDto) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var convID string
	kept := s.snap.Outbox[:0]
	for _, item := range s.snap.Outbox {
		if item.LocalID == localID {
			convID = item.ConvID
			continue
		}
		kept = append(kept, item)
	}
	s.snap.Outbox = kept
	s.dirty = true
	_ = s.flushLocked()
	return convID, s.timelineWithOutboxLocked(convID)
}

// FindOutbox looks up an outbox entry by LocalID.
func (s *LocalStore) FindOutbox(localID string) (OutboxItem, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, item := range s.snap.Outbox {
		if item.LocalID == localID {
			return item, true
		}
	}
	return OutboxItem{}, false
}

// OutboxMapForConv returns a map[localID]OutboxItem for quick inline status rendering.
func (s *LocalStore) OutboxMapForConv(convID string) map[string]OutboxItem {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]OutboxItem)
	for _, item := range s.snap.Outbox {
		if item.ConvID == convID {
			out[item.LocalID] = item
		}
	}
	return out
}

func (s *LocalStore) timelineWithOutboxLocked(convID string) []protocol.MessageDto {
	if convID == "" {
		return nil
	}
	base := s.snap.MessagesByConv[convID]
	out := make([]protocol.MessageDto, 0, len(base)+4)
	out = append(out, base...)
	for _, item := range s.snap.Outbox {
		if item.ConvID == convID {
			out = append(out, item.ToOptimisticMessage())
		}
	}
	sortMessagesChronologically(out)
	return out
}

func sortMessagesChronologically(msgs []protocol.MessageDto) {
	sort.SliceStable(msgs, func(i, j int) bool {
		a, b := msgs[i], msgs[j]
		if a.Seq > 0 && b.Seq > 0 && a.Seq != b.Seq {
			return a.Seq < b.Seq
		}
		if a.CreatedAt != b.CreatedAt {
			return a.CreatedAt < b.CreatedAt
		}
		return a.ID < b.ID
	})
}

func (s *LocalStore) cloneSnapshotLocked() ScopeSnapshot {
	cp := ScopeSnapshot{
		Version:        s.snap.Version,
		UpdatedAt:      s.snap.UpdatedAt,
		Conversations:  append([]protocol.ConversationDto(nil), s.snap.Conversations...),
		MessagesByConv: make(map[string][]protocol.MessageDto, len(s.snap.MessagesByConv)),
		Outbox:         append([]OutboxItem(nil), s.snap.Outbox...),
		Members:        append([]sdk.DirectoryMember(nil), s.snap.Members...),
		Agents:         append([]protocol.AgentProfileDto(nil), s.snap.Agents...),
		WorkItems:      append([]protocol.WorkItemDto(nil), s.snap.WorkItems...),
		WorkThreads:    append([]protocol.WorkThreadDto(nil), s.snap.WorkThreads...),
	}
	for k, v := range s.snap.MessagesByConv {
		cp.MessagesByConv[k] = append([]protocol.MessageDto(nil), v...)
	}
	return cp
}

func (s *LocalStore) flushLocked() error {
	if s.scopeKey == "" {
		return nil
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(s.snap)
	if err != nil {
		return err
	}
	target := filepath.Join(s.dir, scopeFilename(s.scopeKey))
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	s.dirty = false
	return nil
}
