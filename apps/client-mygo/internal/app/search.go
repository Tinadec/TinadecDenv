package app

import (
	"context"
	"slices"
	"strings"

	"tinadec.dev/denv/go-sdk/core"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

// The model keeps just one page of bodies. Cursors are opaque: the previous
// page is the one we actually visited, not an offset inferred from the count.
type messageSearch struct {
	query    string
	pages    []string
	next     string
	results  []protocol.MessageDto
	snippets map[string]string
	loading  bool
	retry    []string
	updates  map[string]protocol.MessageDto
}

func (m *AppModel) closeSearch() {
	m.SearchOpen = false
	m.msgSearch = nil
	m.searchScope = ""
}

func (m *AppModel) toggleSearch() {
	if m.SearchOpen && m.ShellState.ActiveSection == "messages" && m.StageMode == "chat" && (!m.MobileMode || m.MobileInChat && m.ActiveThreadRoot == nil) {
		m.closeSearch()
	} else {
		m.ShellState.SelectSection("messages")
		m.StageMode, m.MobileTab, m.MobileInChat = "chat", "messages", m.MobileMode
		if m.MobileMode {
			m.closeThread()
		}
		m.SearchOpen = true
	}
	m.bumpLocked()
}

func (m *AppModel) selectSearchScope(index int) {
	scope := ""
	if index == 1 {
		if m.ActiveConvID == "" || sdk.IsGlobalDMID(m.ActiveConvID) {
			return
		}
		scope = m.ActiveConvID
	}
	if scope == m.searchScope {
		return
	}
	m.searchScope = scope
	m.SearchMessagesAsync()
}

func (m *AppModel) SearchMessagesSync(ctx context.Context) error { return m.search(ctx, false) }
func (m *AppModel) SearchMessagesAsync()                         { _ = m.search(nil, true) }

func (m *AppModel) search(ctx context.Context, async bool) error {
	q := strings.TrimSpace(m.MsgSearchInput.Peek())
	if q == "" {
		m.msgSearch = nil
		m.Rev.Set(m.Rev.Peek() + 1)
		return nil
	}
	m.msgSearch = &messageSearch{query: q}
	return m.loadSearchPage(ctx, async, []string{""})
}

func (m *AppModel) nextSearchPage() {
	if s := m.msgSearch; s != nil && s.next != "" && !s.loading {
		_ = m.loadSearchPage(nil, true, append(s.pages, s.next))
	}
}
func (m *AppModel) previousSearchPage() {
	if s := m.msgSearch; s != nil && len(s.pages) > 1 && !s.loading {
		_ = m.loadSearchPage(nil, true, s.pages[:len(s.pages)-1])
	}
}

func (m *AppModel) loadSearchPage(ctx context.Context, async bool, pages []string) error {
	s, scope := m.msgSearch, m.searchScope
	cursor := pages[len(pages)-1]
	s.loading, s.retry = true, nil
	m.Rev.Set(m.Rev.Peek() + 1)
	return m.request(ctx, async, "", func(ctx context.Context, client *sdk.Client) error {
		page, err := client.SearchMessagePage(ctx, s.query, scope, cursor, 30)
		m.onClient(client, func() {
			// A new request owns a new object even for an identical query after close.
			if s != m.msgSearch || s.query != strings.TrimSpace(m.MsgSearchInput.Peek()) {
				return
			}
			s.loading = false
			if err != nil {
				s.retry = pages
			} else {
				s.pages, s.next = pages, ""
				if page.NextCursor != nil && *page.NextCursor != cursor {
					s.next = *page.NextCursor
				}
				page.Messages = slices.DeleteFunc(page.Messages, func(msg protocol.MessageDto) bool {
					return m.conversation(msg.ConversationID) == nil
				})
				s.setResults(page)
			}
			s.updates = nil
			m.Rev.Set(m.Rev.Peek() + 1)
		})
		return err
	})
}

func (s *messageSearch) setResults(page *protocol.SearchResponse) {
	s.results = slices.DeleteFunc(page.Messages, func(hit protocol.MessageDto) bool {
		if update, ok := s.updates[hit.ID]; ok && (IsMessageRecalled(update) || core.StaleRevision(&update, &hit)) {
			return true
		}
		return IsMessageRecalled(hit)
	})
	s.snippets = nil
	if len(page.Highlights) > 0 {
		s.snippets = make(map[string]string, len(s.results))
		for _, h := range page.Highlights {
			if _, changed := s.updates[h.MessageID]; !changed {
				s.snippets[h.MessageID] = h.Snippet
			}
		}
	}
}

// An index snapshot can race a live edit or recall. Retire the stale hit
// instead of presenting an old snippet until the user searches again.
func (s *messageSearch) applyUpdate(msg protocol.MessageDto) {
	if s.loading {
		if s.updates == nil {
			s.updates = make(map[string]protocol.MessageDto)
		}
		if prev, ok := s.updates[msg.ID]; !ok || !core.StaleRevision(&prev, &msg) {
			s.updates[msg.ID] = msg
		}
	}
	for i := range s.results {
		hit := &s.results[i]
		if hit.ID == msg.ID && (IsMessageRecalled(msg) || core.StaleRevision(&msg, hit)) {
			s.results = slices.Delete(s.results, i, i+1)
			delete(s.snippets, msg.ID)
			return
		}
	}
}
