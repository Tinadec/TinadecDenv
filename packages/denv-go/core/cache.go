package core

import (
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"tinadec.dev/denv/go-sdk/internal/atomicfile"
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
	LocalID      string           `json:"local_id"`
	ClientMsgID  string           `json:"client_msg_id"`
	ConvID       string           `json:"conv_id"`
	SenderID     string           `json:"sender_id"`
	Body         string           `json:"body"`
	Attachment   OutboxAttachment `json:"attachment,omitzero"`
	ReplyToID    string           `json:"reply_to_id,omitempty"`
	ThreadRootID string           `json:"thread_root_id,omitempty"`
	Status       OutboxStatus     `json:"status"`
	Error        string           `json:"error,omitempty"`
	CreatedAt    int64            `json:"created_at"`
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
	Version         int                              `json:"version"`
	UpdatedAt       int64                            `json:"updated_at"`
	ReadonlyExpired bool                             `json:"readonly_expired,omitempty"`
	Conversations   []protocol.ConversationDto       `json:"conversations,omitempty"`
	MessagesByConv  map[string][]protocol.MessageDto `json:"messages_by_conv,omitempty"`
	Outbox          []OutboxItem                     `json:"outbox,omitempty"`
	Drafts          map[string]string                `json:"drafts,omitempty"`
	Members         []sdk.DirectoryMember            `json:"members,omitempty"`
	Agents          []protocol.AgentProfileDto       `json:"agents,omitempty"`
	WorkItems       []protocol.WorkItemDto           `json:"work_items,omitempty"`
	WorkThreads     []protocol.WorkThreadDto         `json:"work_threads,omitempty"`
}

// LocalStore provides QQNT/Feishu-style local-first storage for instant 0ms cold open,
// offline reading, and persistent optimistic outbox reconciliation.
type LocalStore struct {
	mu        sync.RWMutex
	dir       string
	scopeKey  string
	channelID string
	userID    string
	snap      ScopeSnapshot
	dirty     bool
	retired   []string // Staged file IDs to remove only after this scope's snapshot commits.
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
	s.retired = nil
	s.scopeKey = strings.TrimSpace(scopeKey)
	_, identity, _ := strings.Cut(s.scopeKey, "|")
	s.channelID, s.userID, _ = strings.Cut(identity, "|")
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
			s.snap = loaded
			// A restart cannot resume in-flight HTTP requests. Keep their IDs for an idempotent retry.
			for i := range s.snap.Outbox {
				item := &s.snap.Outbox[i]
				if item.Status == OutboxSending {
					item.Status = OutboxFailed
					item.Error = "上次未完成发送，请点击重试"
					s.dirty = true
				}
			}
			if s.dirty {
				s.persistLocked()
			}
		}
	}
	return s.cloneSnapshotLocked()
}

// SetReadonlyExpired records the last confirmed write restriction in this scope.
// Interrupt staged uploads in the same snapshot, retaining their bytes or receipts.
func (s *LocalStore) SetReadonlyExpired(expired bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.snap.ReadonlyExpired == expired {
		return nil
	}
	s.snap.ReadonlyExpired = expired
	if expired {
		s.pauseAttachmentSendsLocked("")
	}
	return s.persistLocked()
}

// SaveDraft persists only text. Edit targets, quote references and local paths
// must not follow the composer into another conversation.
func (s *LocalStore) SaveDraft(convID, text string) {
	if convID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if text == s.snap.Drafts[convID] {
		return
	}
	if text == "" {
		delete(s.snap.Drafts, convID)
	} else {
		if s.snap.Drafts == nil {
			s.snap.Drafts = make(map[string]string)
		}
		s.snap.Drafts[convID] = text
	}
	s.persistLocked()
}

func (s *LocalStore) Draft(convID string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snap.Drafts[convID]
}

// ThreadDraftKey scopes a reply even after its root leaves the cached message window.
func ThreadDraftKey(convID, rootID string) string {
	return "thread/" + convID + "/" + rootID
}

// LoadThreadDraft can associate a legacy draft once the server has confirmed its root.
func (s *LocalStore) LoadThreadDraft(convID, rootID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	key, legacy := ThreadDraftKey(convID, rootID), "thread:"+rootID
	if text, ok := s.snap.Drafts[legacy]; ok {
		if _, exists := s.snap.Drafts[key]; !exists {
			s.snap.Drafts[key] = text
		}
		delete(s.snap.Drafts, legacy)
		s.persistLocked()
	}
	return s.snap.Drafts[key]
}

// SaveConversations updates cached conversations and persists.
func (s *LocalStore) SaveConversations(convs []protocol.ConversationDto) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snap.Conversations = slices.Clone(convs)
	s.persistLocked()
}

// UnlistedConversationIDs finds hidden groups that still own history, sends or drafts.
// Legacy thread:<root> drafts have no known conversation until opened.
func (s *LocalStore) UnlistedConversationIDs() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	seen := make(map[string]struct{}, len(s.snap.MessagesByConv))
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id != "" && !sdk.IsGlobalDMID(id) {
			seen[id] = struct{}{}
		}
	}
	for id := range s.snap.MessagesByConv {
		add(id)
	}
	for i := range s.snap.Outbox {
		add(s.snap.Outbox[i].ConvID)
	}
	for key := range s.snap.Drafts {
		if path, ok := strings.CutPrefix(key, "thread/"); ok {
			if id, root, ok := strings.Cut(path, "/"); ok && root != "" && !strings.Contains(root, "/") {
				add(id)
			}
		} else if !strings.HasPrefix(key, "thread:") {
			add(key)
		}
	}
	for i := range s.snap.Conversations {
		delete(seen, s.snap.Conversations[i].ID)
	}
	if len(seen) == 0 {
		return nil
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	return ids
}

// ForgetConversation removes only this conversation's local state. The active
// thread may have been opened from search outside the cached message window.
func (s *LocalStore) ForgetConversation(id, activeRoot string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snap.Conversations = slices.DeleteFunc(s.snap.Conversations, func(c protocol.ConversationDto) bool { return c.ID == id })
	delete(s.snap.Drafts, id)
	if activeRoot != "" {
		delete(s.snap.Drafts, "thread:"+activeRoot)
	}
	if len(s.snap.Drafts) > 0 {
		prefix := ThreadDraftKey(id, "")
		for key := range s.snap.Drafts {
			if strings.HasPrefix(key, prefix) {
				delete(s.snap.Drafts, key)
			}
		}
		// Older drafts have no owner until opened. Only remove known roots.
		for _, msg := range s.snap.MessagesByConv[id] {
			delete(s.snap.Drafts, "thread:"+msg.ID)
			if msg.ThreadRootID != nil {
				delete(s.snap.Drafts, "thread:"+*msg.ThreadRootID)
			}
		}
	}
	delete(s.snap.MessagesByConv, id)
	s.snap.Outbox = slices.DeleteFunc(s.snap.Outbox, func(item OutboxItem) bool {
		if item.ConvID != id {
			return false
		}
		if item.ThreadRootID != "" {
			delete(s.snap.Drafts, "thread:"+item.ThreadRootID)
		}
		s.retireAttachmentLocked(item)
		return true
	})
	return s.persistLocked()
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
	s.persistLocked()
}

func (s *LocalStore) persistLocked() error {
	s.snap.UpdatedAt = time.Now().UnixMilli()
	s.dirty = true
	return s.flushLocked()
}

// Keys are local to a single conversation in a single channel. Older user
// messages lack sender_kind; an explicit non-user kind must stay distinct.
type deliveryKey struct {
	sender, client, root string
	kind                 protocol.MessageSenderKind
}

func messageKey(msg *protocol.MessageDto) deliveryKey {
	key := deliveryKey{sender: msg.SenderID, client: msg.ClientMsgID, kind: msg.SenderKind}
	if key.kind == "" {
		key.kind = protocol.MessageSenderKindUser
	}
	if msg.ThreadRootID != nil {
		key.root = *msg.ThreadRootID
	}
	return key
}

func (o *OutboxItem) deliveryKey() deliveryKey {
	return deliveryKey{o.SenderID, o.ClientMsgID, o.ThreadRootID, protocol.MessageSenderKindUser}
}

// SameDelivery compares client identities across server and optimistic rows.
func SameDelivery(a, b *protocol.MessageDto) bool {
	return a.ClientMsgID != "" && a.ClientMsgID == b.ClientMsgID && a.SenderID != "" && a.ConversationID == b.ConversationID &&
		(a.ChannelID == "" || b.ChannelID == "" || a.ChannelID == b.ChannelID) && messageKey(a) == messageKey(b)
}

func (s *LocalStore) validServerMessage(msg *protocol.MessageDto) bool {
	return msg.ID != "" && !strings.HasPrefix(msg.ID, "local_") && (msg.ChannelID == "" || msg.ChannelID == s.channelID)
}

// StaleRevision protects a newer edit or recall against a delayed response
// describing the same message, in both the cache and open history windows.
func StaleRevision(current, incoming *protocol.MessageDto) bool {
	return incoming.RecalledAt == nil && (current.RecalledAt != nil ||
		(current.EditedAt != nil && (incoming.EditedAt == nil || *current.EditedAt > *incoming.EditedAt)))
}

func (s *LocalStore) MergeMessages(convID string, incoming []protocol.MessageDto, replaceWindow bool) []protocol.MessageDto {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.confirmReceiptsLocked(convID, incoming)
	return s.mergeLocked(convID, incoming, replaceWindow)
}

func (s *LocalStore) mergeLocked(convID string, incoming []protocol.MessageDto, replaceWindow bool) []protocol.MessageDto {
	if convID == "" {
		return nil
	}
	if len(incoming) == 0 {
		return s.timelineWithOutboxLocked(convID)
	}
	valid := func(m *protocol.MessageDto) bool {
		return s.validServerMessage(m) && (m.ConversationID == convID || (m.ConversationID == "" && m.ClientMsgID == ""))
	}
	// A REST page owns only its sequence interval, not earlier history or later pushes.
	var first, last int64
	if replaceWindow {
		for i := range incoming {
			m := &incoming[i]
			if m.Seq > 0 && valid(m) {
				if first == 0 || m.Seq < first {
					first = m.Seq
				}
				last = max(last, m.Seq)
			}
		}
	}
	old := s.snap.MessagesByConv[convID]
	list := old[:0]
	byID := make(map[string]int, len(old)+len(incoming))
	byClient := make(map[deliveryKey]int, len(old)+len(incoming))
	put := func(msg protocol.MessageDto) {
		key := messageKey(&msg)
		idx, ok := byID[msg.ID]
		if !ok && key.client != "" {
			idx, ok = byClient[key]
		}
		if ok {
			prev := &list[idx]
			if prev.Seq > msg.Seq || StaleRevision(prev, &msg) {
				return
			}
			if msg.SenderID == "" {
				msg.SenderID = prev.SenderID
			}
			if msg.ClientMsgID == "" {
				msg.ClientMsgID = prev.ClientMsgID
			}
			delete(byID, prev.ID)
			delete(byClient, messageKey(prev))
			*prev = msg
		} else {
			idx = len(list)
			list = append(list, msg)
		}
		byID[msg.ID] = idx
		if msg.ClientMsgID != "" {
			byClient[messageKey(&msg)] = idx
		}
	}
	for i := range old {
		m := &old[i]
		if first == 0 || m.Seq < first || m.Seq > last || m.EditedAt != nil || m.RecalledAt != nil {
			put(*m)
		}
	}
	for i := range incoming {
		if valid(&incoming[i]) {
			msg := incoming[i]
			msg.ConversationID = convID
			put(msg)
		}
	}
	slices.SortFunc(list, func(a, b protocol.MessageDto) int {
		if a.Seq != b.Seq {
			return cmp.Compare(a.Seq, b.Seq)
		}
		if a.CreatedAt != b.CreatedAt {
			return cmp.Compare(a.CreatedAt, b.CreatedAt)
		}
		return cmp.Compare(a.ID, b.ID)
	})
	if n := len(list) - maxCachedMessagesPerConv; n > 0 {
		list = slices.Delete(list, 0, n)
	}
	s.snap.MessagesByConv[convID] = list
	s.persistLocked()
	return s.timelineWithOutboxLocked(convID)
}

// ReadThroughOwn advances a cursor only over consecutive, confirmed sends.
// HTTP and wire receipts may arrive in either order, even for a background chat.
func (s *LocalStore) ReadThroughOwn(convID, userID string, seq int64) int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	messages := s.snap.MessagesByConv[convID]
	if userID == "" || len(messages) == 0 || messages[len(messages)-1].Seq <= seq {
		return seq
	}
	start, _ := slices.BinarySearchFunc(messages, seq+1, func(msg protocol.MessageDto, target int64) int {
		return cmp.Compare(msg.Seq, target)
	})
	for i := start; i < len(messages); i++ {
		msg := &messages[i]
		if msg.Seq != seq+1 || msg.SenderID != userID || (msg.SenderKind != "" && msg.SenderKind != protocol.MessageSenderKindUser) {
			break
		}
		seq = msg.Seq
	}
	return seq
}

func (s *LocalStore) GetMessages(convID string) []protocol.MessageDto {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.timelineWithOutboxLocked(convID)
}

// QueueDraft moves a new text send from its composer to the outbox in one
// snapshot. A retry must use the saved identity and never consume a newer draft.
func (s *LocalStore) QueueDraft(draftKey string, item OutboxItem) (OutboxItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.scopeKey == "" {
		return OutboxItem{}, errors.New("no active workspace cache")
	}
	if item.Attachment != (OutboxAttachment{}) {
		return OutboxItem{}, errors.New("attachments require staging")
	}
	draft, hadDraft := s.snap.Drafts[draftKey]
	delete(s.snap.Drafts, draftKey)
	queued, err := s.queueLocked(newOutboxItem(item))
	if err != nil && hadDraft {
		s.snap.Drafts[draftKey] = draft
	}
	return queued, err
}

func newOutboxItem(item OutboxItem) OutboxItem {
	item.ClientMsgID = "mygo_" + rand.Text()
	item.LocalID = "local_" + item.ClientMsgID
	item.CreatedAt = time.Now().UnixMilli()
	item.Status, item.Error = OutboxSending, ""
	return item
}

func (s *LocalStore) queueLocked(item OutboxItem) (OutboxItem, error) {
	s.snap.Outbox = append(s.snap.Outbox, item)
	if err := s.persistOutboxLocked(); err != nil {
		s.snap.Outbox = slices.Delete(s.snap.Outbox, len(s.snap.Outbox)-1, len(s.snap.Outbox))
		return OutboxItem{}, err
	}
	return item, nil
}

func (s *LocalStore) persistOutboxLocked() error {
	updated, dirty := s.snap.UpdatedAt, s.dirty
	if err := s.persistLocked(); err != nil {
		s.snap.UpdatedAt, s.dirty = updated, dirty
		return err
	}
	return nil
}

// FailedOutboxPreviews gives conversation lists the latest failed text without
// changing server previews, unread counts, or conversation order.
func (s *LocalStore) FailedOutboxPreviews() map[string]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var failed map[string]string
	for i := range s.snap.Outbox {
		item := &s.snap.Outbox[i]
		if item.Status == OutboxFailed {
			if failed == nil {
				failed = make(map[string]string)
			}
			failed[item.ConvID] = item.Body
		}
	}
	return failed
}

// EnqueueOutbox retries the original delivery in place, never resurrecting an acknowledged send.
func (s *LocalStore) EnqueueOutbox(item OutboxItem) []protocol.MessageDto {
	s.mu.Lock()
	defer s.mu.Unlock()
	if item.ClientMsgID != "" {
		messages := s.snap.MessagesByConv[item.ConvID]
		for i := range messages {
			m := &messages[i]
			if m.ClientMsgID == item.ClientMsgID && m.ConversationID == item.ConvID && s.validServerMessage(m) && messageKey(m) == item.deliveryKey() {
				return s.timelineWithOutboxLocked(item.ConvID)
			}
		}
	}
	idx := slices.IndexFunc(s.snap.Outbox, func(o OutboxItem) bool {
		return o.ConvID == item.ConvID && o.SenderID == item.SenderID && o.ThreadRootID == item.ThreadRootID &&
			((item.LocalID != "" && o.LocalID == item.LocalID) || (item.ClientMsgID != "" && o.ClientMsgID == item.ClientMsgID))
	})
	if item.Attachment.Name != "" || (idx >= 0 && s.snap.Outbox[idx].Attachment.Name != "") {
		// A retry can change state, never recreate a retired send or replace its upload proof.
		if idx < 0 || s.snap.Outbox[idx].Status != OutboxFailed || item.SenderID != s.userID ||
			s.snap.Outbox[idx].LocalID != item.LocalID || s.snap.Outbox[idx].ClientMsgID != item.ClientMsgID ||
			s.snap.Outbox[idx].Attachment != item.Attachment {
			return s.timelineWithOutboxLocked(item.ConvID)
		}
		s.snap.Outbox[idx].Status, s.snap.Outbox[idx].Error = OutboxSending, ""
	} else if idx >= 0 {
		s.snap.Outbox[idx] = item
	} else {
		s.snap.Outbox = append(s.snap.Outbox, item)
	}
	s.persistLocked()
	return s.timelineWithOutboxLocked(item.ConvID)
}

func (s *LocalStore) pendingIndex(convID, localID string) int {
	return slices.IndexFunc(s.snap.Outbox, func(o OutboxItem) bool {
		return o.ConvID == convID && o.LocalID == localID && localID != ""
	})
}

// MarkOutboxFailed reports false if a push has already acknowledged this attempt.
func (s *LocalStore) MarkOutboxFailed(convID, localID, reason string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.pendingIndex(convID, localID)
	if i < 0 {
		return false
	}
	item := &s.snap.Outbox[i]
	item.Status, item.Error = OutboxFailed, reason
	s.persistLocked()
	return true
}

// ConfirmPageReceipts retires sends without adding history to the live window.
// Only a changed outbox needs a write, even for a page with multiple receipts.
func (s *LocalStore) ConfirmPageReceipts(convID string, page []protocol.MessageDto) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.confirmReceiptsLocked(convID, page) {
		return false
	}
	s.persistLocked()
	return true
}

func (s *LocalStore) confirmReceiptsLocked(convID string, page []protocol.MessageDto) bool {
	if convID == "" || len(page) == 0 || len(s.snap.Outbox) == 0 {
		return false
	}
	n := len(s.snap.Outbox)
	s.snap.Outbox = slices.DeleteFunc(s.snap.Outbox, func(o OutboxItem) bool {
		if o.ConvID != convID || o.ClientMsgID == "" || o.SenderID == "" || (s.userID != "" && o.SenderID != s.userID) {
			return false
		}
		for i := range page {
			m := &page[i]
			if m.ClientMsgID == o.ClientMsgID && m.ConversationID == convID && s.validServerMessage(m) && messageKey(m) == o.deliveryKey() {
				s.retireAttachmentLocked(o)
				return true
			}
		}
		return false
	})
	return len(s.snap.Outbox) != n
}

// ConfirmHiddenSend retires a matching send without restoring a hidden timeline.
func (s *LocalStore) ConfirmHiddenSend(msg *protocol.MessageDto) {
	s.ConfirmPageReceipts(msg.ConversationID, []protocol.MessageDto{*msg})
}

// AckOutbox accepts a direct HTTP receipt. Only a unique matching send can
// supply missing routing or author fields; a push never gets this inference.
func (s *LocalStore) AckOutbox(localID string, msg protocol.MessageDto) []protocol.MessageDto {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.validServerMessage(&msg) || (msg.SenderKind != "" && msg.SenderKind != protocol.MessageSenderKindUser) ||
		(msg.SenderID != "" && s.userID != "" && msg.SenderID != s.userID) || (localID == "" && msg.ClientMsgID == "") {
		return nil
	}
	match := -1
	var conflict bool
	for i := range s.snap.Outbox {
		o := &s.snap.Outbox[i]
		if (localID != "" && o.LocalID == localID) || (msg.ConversationID == o.ConvID && msg.ClientMsgID != "" && msg.ClientMsgID == o.ClientMsgID) {
			conflict = true
		}
		if o.ConvID == "" || o.ClientMsgID == "" || (localID != "" && o.LocalID != localID) || (msg.ConversationID != "" && o.ConvID != msg.ConversationID) ||
			(msg.ClientMsgID != "" && o.ClientMsgID != msg.ClientMsgID) || (msg.SenderID != "" && o.SenderID != msg.SenderID) ||
			(msg.ThreadRootID != nil && *msg.ThreadRootID != o.ThreadRootID) || (s.userID != "" && o.SenderID != "" && o.SenderID != s.userID) {
			continue
		}
		if match >= 0 {
			return nil
		}
		match = i
	}
	if match >= 0 {
		o := s.snap.Outbox[match]
		msg.ConversationID, msg.SenderID, msg.ClientMsgID = o.ConvID, o.SenderID, o.ClientMsgID
		if msg.ThreadRootID == nil && o.ThreadRootID != "" {
			root := o.ThreadRootID
			msg.ThreadRootID = &root
		}
		s.retireAttachmentLocked(o)
		s.snap.Outbox = slices.Delete(s.snap.Outbox, match, match+1)
	} else if conflict {
		return nil
	}
	return s.mergeLocked(msg.ConversationID, []protocol.MessageDto{msg}, false)
}

// DiscardOutbox can only remove a failed send from the requested conversation.
func (s *LocalStore) DiscardOutbox(convID, localID string) []protocol.MessageDto {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := s.pendingIndex(convID, localID); i >= 0 && s.snap.Outbox[i].Status == OutboxFailed {
		s.retireAttachmentLocked(s.snap.Outbox[i])
		s.snap.Outbox = slices.Delete(s.snap.Outbox, i, i+1)
		s.persistLocked()
	}
	return s.timelineWithOutboxLocked(convID)
}

func (s *LocalStore) FindOutbox(convID, localID string) (OutboxItem, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if i := s.pendingIndex(convID, localID); i >= 0 {
		return s.snap.Outbox[i], true
	}
	return OutboxItem{}, false
}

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
	base := s.snap.MessagesByConv[convID]
	out := slices.Clone(base)
	// Pending sends have no server sequence. Keep insertion order even if the
	// device clock runs behind the server or moves backwards between sends.
	for _, item := range s.snap.Outbox {
		if item.ConvID == convID {
			out = append(out, item.ToOptimisticMessage())
		}
	}
	return out
}

func (s *LocalStore) cloneSnapshotLocked() ScopeSnapshot {
	cp := ScopeSnapshot{
		Version:         s.snap.Version,
		UpdatedAt:       s.snap.UpdatedAt,
		ReadonlyExpired: s.snap.ReadonlyExpired,
		Conversations:   append([]protocol.ConversationDto(nil), s.snap.Conversations...),
		MessagesByConv:  make(map[string][]protocol.MessageDto, len(s.snap.MessagesByConv)),
		Outbox:          append([]OutboxItem(nil), s.snap.Outbox...),
		Members:         append([]sdk.DirectoryMember(nil), s.snap.Members...),
		Agents:          append([]protocol.AgentProfileDto(nil), s.snap.Agents...),
		WorkItems:       append([]protocol.WorkItemDto(nil), s.snap.WorkItems...),
		WorkThreads:     append([]protocol.WorkThreadDto(nil), s.snap.WorkThreads...),
	}
	if len(s.snap.Drafts) > 0 {
		cp.Drafts = make(map[string]string, len(s.snap.Drafts))
		for id, draft := range s.snap.Drafts {
			cp.Drafts[id] = draft
		}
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
	raw, err := json.Marshal(s.snap)
	if err != nil {
		return err
	}
	err = atomicfile.Write(filepath.Join(s.dir, scopeFilename(s.scopeKey)), raw)
	s.dirty = err != nil
	if err == nil && len(s.retired) != 0 {
		s.cleanAttachmentsLocked()
	}
	return err
}
