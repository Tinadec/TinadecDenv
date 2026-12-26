package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const maxOutboxAttachmentSize = 64 << 20

// OutboxAttachment holds only metadata. A nonempty ID replaces the staged file on retry.
type OutboxAttachment struct {
	ID       string `json:"id,omitempty"`
	Name     string `json:"name"`
	MimeType string `json:"mime_type,omitempty"`
	Size     int64  `json:"size"`
}

func (a OutboxAttachment) needsUpload() bool {
	return a.Name != "" && a.ID == "" && a.Size > 0 && a.Size <= maxOutboxAttachmentSize
}

// Neither the display name nor a local ID loaded from JSON is a filesystem path.
func stagedFilename(localID string) string {
	sum := sha256.Sum256([]byte(localID))
	return hex.EncodeToString(sum[:])
}

func (s *LocalStore) attachmentRoot(scopeKey string, create bool) (*os.Root, error) {
	dir := filepath.Join(s.dir, scopeFilename(scopeKey)+".files")
	if create {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("invalid attachment directory")
	}
	return os.OpenRoot(dir)
}

type attachmentReader struct {
	ctx context.Context
	src io.Reader
}

func (r attachmentReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(p)
}

// QueueAttachment copies the caller-owned source outside the store lock. Only a
// complete file can become visible to the outbox, and no draft is consumed.
func (s *LocalStore) QueueAttachment(ctx context.Context, scopeKey string, item OutboxItem, src io.Reader) (OutboxItem, error) {
	if err := ctx.Err(); err != nil {
		return OutboxItem{}, err
	}
	a := item.Attachment
	if src == nil || !a.needsUpload() || strings.TrimSpace(a.Name) == "" || strings.ContainsAny(a.Name, `/\`) ||
		filepath.VolumeName(a.Name) != "" || strings.TrimSpace(item.ConvID) == "" || item.SenderID == "" || scopeKey == "" {
		return OutboxItem{}, errors.New("invalid outgoing attachment")
	}
	s.mu.RLock()
	active := s.scopeKey == scopeKey && s.userID == item.SenderID
	s.mu.RUnlock()
	if !active {
		return OutboxItem{}, errors.New("inactive attachment scope")
	}
	root, err := s.attachmentRoot(scopeKey, true)
	if err != nil {
		return OutboxItem{}, err
	}
	defer root.Close()
	item = newOutboxItem(item)
	item.Body = a.Name
	// Only the committed snapshot publishes this unique file to readers.
	name := stagedFilename(item.LocalID)
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return OutboxItem{}, err
	}
	defer func() {
		if name != "" {
			_ = root.Remove(name)
		}
	}()
	n, err := io.Copy(f, io.LimitReader(attachmentReader{ctx, src}, a.Size+1))
	if err == nil && n != a.Size {
		err = errors.New("attachment size changed")
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return OutboxItem{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return OutboxItem{}, err
	}
	if s.scopeKey != scopeKey || s.userID != item.SenderID {
		return OutboxItem{}, errors.New("inactive attachment scope")
	}
	queued, err := s.queueLocked(item)
	if err == nil {
		name = ""
	}
	return queued, err
}

func (s *LocalStore) uploadingLocked(item OutboxItem) (*OutboxItem, error) {
	i := s.pendingIndex(item.ConvID, item.LocalID)
	if i < 0 || s.snap.Outbox[i] != item || item.Status != OutboxSending || !item.Attachment.needsUpload() ||
		item.SenderID == "" || item.SenderID != s.userID || item.ClientMsgID == "" {
		return nil, errors.New("attachment is not awaiting upload")
	}
	return &s.snap.Outbox[i], nil
}

// OpenQueuedAttachment opens only the current, unconfirmed send. The caller closes it.
func (s *LocalStore) OpenQueuedAttachment(item OutboxItem) (*os.File, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, err := s.uploadingLocked(item); err != nil {
		return nil, err
	}
	root, err := s.attachmentRoot(s.scopeKey, false)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	name := stagedFilename(item.LocalID)
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() != item.Attachment.Size {
		return nil, errors.New("invalid staged attachment")
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || opened.Size() != item.Attachment.Size {
		f.Close()
		return nil, errors.New("staged attachment changed")
	}
	return f, nil
}

// ConfirmAttachmentUpload makes the server ID durable before retiring the local bytes.
func (s *LocalStore) ConfirmAttachmentUpload(ctx context.Context, item OutboxItem, id string) (OutboxItem, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return OutboxItem{}, errors.New("missing attachment ID")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return OutboxItem{}, err
	}
	current, err := s.uploadingLocked(item)
	if err != nil {
		return OutboxItem{}, err
	}
	current.Attachment.ID = id
	s.retireAttachmentLocked(item)
	if err := s.persistOutboxLocked(); err != nil {
		current.Attachment.ID = ""
		s.retired = s.retired[:len(s.retired)-1]
		return OutboxItem{}, err
	}
	return *current, nil
}

// PauseAttachmentSends leaves the staged bytes or saved upload ID available
// for an explicit retry if the conversation becomes accessible again.
func (s *LocalStore) PauseAttachmentSends(convID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if convID != "" && s.pauseAttachmentSendsLocked(convID) {
		s.persistLocked()
	}
}

// An empty ID pauses all uploads in the active scope.
func (s *LocalStore) pauseAttachmentSendsLocked(convID string) bool {
	changed := false
	for i := range s.snap.Outbox {
		item := &s.snap.Outbox[i]
		if (convID == "" || item.ConvID == convID) && item.Attachment.Name != "" && item.Status == OutboxSending {
			item.Status, item.Error = OutboxFailed, "文件发送中断，请重试"
			changed = true
		}
	}
	return changed
}

func (s *LocalStore) retireAttachmentLocked(item OutboxItem) {
	if item.Attachment.Name != "" && item.Attachment.ID == "" && item.LocalID != "" {
		s.retired = append(s.retired, item.LocalID)
	}
}

func (s *LocalStore) cleanAttachmentsLocked() {
	root, err := s.attachmentRoot(s.scopeKey, false)
	if err != nil {
		return
	}
	defer root.Close()
	remaining := s.retired[:0]
	for _, id := range s.retired {
		if err := root.Remove(stagedFilename(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
			remaining = append(remaining, id)
		}
	}
	clear(s.retired[len(remaining):])
	s.retired = remaining
}
