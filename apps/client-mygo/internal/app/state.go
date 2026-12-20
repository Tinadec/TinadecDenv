package app

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"time"

	tinadecui "github.com/Tinadec/TinadecUI/mygo"
	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

// Options configures a new AppModel instance.
type Options struct {
	ServerURL  string
	StatePath  string
	MobileMode bool
	PostToUI   func(fn func())
}

// AppModel owns all reactive UI signals and coordinates real HTTP/WebSocket
// calls against TinadecDenv via packages/denv-go/sdk.
type AppModel struct {
	mu        sync.RWMutex
	client    *sdk.Client
	wire      *sdk.WireClient
	statePath string
	postToUI  func(fn func())
	bgCtx     context.Context
	bgCancel  context.CancelFunc

	// Revision signal bumped on every model mutation so ui.DynamicOn redraws cleanly.
	Rev *ui.Signal[int]

	// Input field signals (bound directly to ui.TextInput).
	ServerInput    *ui.Signal[string]
	IdentInput     *ui.Signal[string]
	PasswordInput  *ui.Signal[string]
	ComposerInput  *ui.Signal[string]
	QuickTaskInput *ui.Signal[string]
	SearchInput    *ui.Signal[string]

	// Shell & appearance state
	ShellState     tinadecui.ShellState
	ThemeMode      tinadecui.Mode
	MobileMode     bool
	MobileTab      string // "messages" | "board" | "contacts" | "me"
	MobileInChat   bool
	StageMode      string // "chat" | "board"
	BoardColMobile string // "running" | "review" | "queue" | "done"

	// Connection & Auth state
	Authenticated bool
	Busy          bool
	WSConnected   bool
	StatusMessage string
	ErrorMessage  string
	Probe         *sdk.ProbeResult
	SelfUser      *protocol.UserDto
	BaseRole      string

	// Live workspace data
	Spaces        []sdk.SpaceSummary
	Conversations []protocol.ConversationDto
	ActiveConvID  string
	Messages      []protocol.MessageDto
	WorkThreads   []protocol.WorkThreadDto
	WorkItems     []protocol.WorkItemDto
	Members       []sdk.DirectoryMember
	Agents        []protocol.AgentProfileDto
}

// NewAppModel constructs an AppModel initialized from persisted state and flags.
func NewAppModel(opts Options) *AppModel {
	persisted := sdk.LoadState(opts.StatePath)
	serverURL := strings.TrimSpace(opts.ServerURL)
	if serverURL == "" {
		serverURL = persisted.ServerURL
	}
	if serverURL == "" {
		serverURL = sdk.DefaultOfficialHubURL
	}

	theme := tinadecui.ModeLight
	if persisted.ThemeMode == "dark" {
		theme = tinadecui.ModeDark
	}

	isMobile := opts.MobileMode || runtime.GOOS == "ios" || runtime.GOOS == "android"
	post := opts.PostToUI
	if post == nil {
		post = func(fn func()) { fn() }
	}

	ctx, cancel := context.WithCancel(context.Background())
	client := sdk.NewClient(serverURL)
	if persisted.AccessToken != "" {
		client.SetAuth(persisted.AccessToken, persisted.RefreshToken, persisted.ChannelID)
	}

	m := &AppModel{
		client:         client,
		statePath:      opts.StatePath,
		postToUI:       post,
		bgCtx:          ctx,
		bgCancel:       cancel,
		Rev:            ui.NewSignal(0),
		ServerInput:    ui.NewSignal(serverURL),
		IdentInput:     ui.NewSignal(persisted.Handle),
		PasswordInput:  ui.NewSignal(""),
		ComposerInput:  ui.NewSignal(""),
		QuickTaskInput: ui.NewSignal(""),
		SearchInput:    ui.NewSignal(""),
		ShellState:     tinadecui.NewShellState("messages"),
		ThemeMode:      theme,
		MobileMode:     isMobile,
		MobileTab:      "messages",
		StageMode:      "chat",
		BoardColMobile: "running",
		ActiveConvID:   persisted.LastConvID,
	}

	if persisted.UserID != "" {
		m.SelfUser = &protocol.UserDto{
			ID:          persisted.UserID,
			Handle:      persisted.Handle,
			DisplayName: persisted.DisplayName,
		}
	}

	m.wire = sdk.NewWireClient(
		client,
		func(ev sdk.WireEvent) {
			// Refresh active conversation or board on incoming server wire events.
			if strings.Contains(ev.Op, "message") || strings.Contains(ev.Channel, "chat") {
				m.RefreshActiveMessagesAsync()
			}
			if strings.Contains(ev.Op, "work") || strings.Contains(ev.Channel, "work") {
				m.RefreshBoardAsync()
			}
		},
		func(connected bool) {
			m.post(func() {
				m.WSConnected = connected
				m.bumpLocked()
			})
		},
	)

	return m
}

// Close releases background WebSocket connections.
func (m *AppModel) Close() {
	if m.wire != nil {
		m.wire.Stop()
	}
	if m.bgCancel != nil {
		m.bgCancel()
	}
}

func (m *AppModel) post(fn func()) {
	m.postToUI(fn)
}

func (m *AppModel) bumpLocked() {
	m.Rev.Set(m.Rev.Peek() + 1)
}

// Bump triggers a UI refresh on the UI thread.
func (m *AppModel) Bump() {
	m.post(func() {
		m.bumpLocked()
	})
}

func (m *AppModel) saveStateLocked() {
	if m.statePath == "memory" {
		return
	}
	theme := "light"
	if m.ThemeMode.IsDark() {
		theme = "dark"
	}
	st := sdk.PersistentState{
		ServerURL:    m.client.BaseURL(),
		AccessToken:  m.client.AccessToken(),
		RefreshToken: m.client.RefreshToken(),
		ChannelID:    m.client.ChannelID(),
		ThemeMode:    theme,
		LastConvID:   m.ActiveConvID,
	}
	if m.SelfUser != nil {
		st.UserID = m.SelfUser.ID
		st.DisplayName = m.SelfUser.DisplayName
		st.Handle = m.SelfUser.Handle
	}
	_ = sdk.SaveState(m.statePath, st)
}

// Bootstrap tries to resume an existing saved session in the background.
func (m *AppModel) Bootstrap() {
	if m.client.AccessToken() == "" {
		m.ProbeServerAsync(m.ServerInput.Peek())
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 10*time.Second)
		defer cancel()
		me, err := m.client.GetMe(ctx)
		if err != nil {
			// Try silent refresh once
			if _, rErr := m.client.RefreshAuth(ctx); rErr == nil {
				me, err = m.client.GetMe(ctx)
			}
		}
		if err != nil || me == nil {
			m.post(func() {
				m.Authenticated = false
				m.StatusMessage = "会话已过期，请重新登录"
				m.bumpLocked()
			})
			return
		}
		m.post(func() {
			u := me.User
			m.SelfUser = &u
			m.BaseRole = me.BaseRole
			m.Authenticated = true
			m.ErrorMessage = ""
			m.saveStateLocked()
			m.bumpLocked()
		})
		m.wire.Start(m.bgCtx)
		m.RefreshWorkspaceSync(m.bgCtx)
	}()
}

// SelectPreset fills the server URL input and probes it immediately.
func (m *AppModel) SelectPreset(url string) {
	m.ServerInput.Set(url)
	m.ErrorMessage = ""
	m.bumpLocked()
	m.ProbeServerAsync(url)
}

// ProbeServerSync probes targetURL synchronously (useful for tests & actions).
func (m *AppModel) ProbeServerSync(ctx context.Context, targetURL string) sdk.ProbeResult {
	res := m.client.ProbeServer(ctx, targetURL)
	m.post(func() {
		copyRes := res
		m.Probe = &copyRes
		if res.OK {
			_ = m.client.SetBaseURL(res.NormalizedURL)
			m.ErrorMessage = ""
			name := res.Status.WorkspaceName
			if name == "" {
				name = res.Status.ChannelName
			}
			if name == "" {
				name = "TinadecDenv"
			}
			m.StatusMessage = fmt.Sprintf("已连通 %s (%dms)", name, max(1, res.Latency.Milliseconds()))
		} else {
			m.ErrorMessage = res.Error
		}
		m.bumpLocked()
	})
	return res
}

// ProbeServerAsync probes targetURL in the background.
func (m *AppModel) ProbeServerAsync(targetURL string) {
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 10*time.Second)
		defer cancel()
		m.ProbeServerSync(ctx, targetURL)
	}()
}

// SignInSync authenticates synchronously and loads the workspace.
func (m *AppModel) SignInSync(ctx context.Context) error {
	rawURL := strings.TrimSpace(m.ServerInput.Peek())
	if err := m.client.SetBaseURL(rawURL); err != nil {
		m.post(func() {
			m.ErrorMessage = err.Error()
			m.bumpLocked()
		})
		return err
	}
	ident := strings.TrimSpace(m.IdentInput.Peek())
	pass := m.PasswordInput.Peek()
	if ident == "" || pass == "" {
		err := fmt.Errorf("请输入账号与密码")
		m.post(func() {
			m.ErrorMessage = err.Error()
			m.bumpLocked()
		})
		return err
	}

	m.post(func() {
		m.Busy = true
		m.ErrorMessage = ""
		m.bumpLocked()
	})

	auth, err := m.client.Login(ctx, ident, pass)
	if err != nil {
		m.post(func() {
			m.Busy = false
			m.ErrorMessage = err.Error()
			m.bumpLocked()
		})
		return err
	}

	me, _ := m.client.GetMe(ctx)
	m.post(func() {
		m.Busy = false
		m.Authenticated = true
		m.ErrorMessage = ""
		m.PasswordInput.Set("")
		if me != nil {
			u := me.User
			m.SelfUser = &u
			m.BaseRole = me.BaseRole
		} else {
			u := auth.User
			m.SelfUser = &u
		}
		m.saveStateLocked()
		m.bumpLocked()
	})

	m.RefreshWorkspaceSync(ctx)
	return nil
}

// SignInAsync triggers SignInSync on a background goroutine and starts WS.
func (m *AppModel) SignInAsync() {
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 15*time.Second)
		defer cancel()
		if err := m.SignInSync(ctx); err == nil {
			m.wire.Start(m.bgCtx)
		}
	}()
}

// RefreshWorkspaceSync fetches spaces, conversations, contacts, agents, and board items.
func (m *AppModel) RefreshWorkspaceSync(ctx context.Context) {
	spaces, _ := m.client.ListSpaces(ctx)
	convs, convErr := m.client.ListConversations(ctx)
	members, _ := m.client.ListDirectoryMembers(ctx, "")
	agents, _ := m.client.ListAgents(ctx)
	workViews, _ := m.client.QueryWorkViews(ctx)

	var activeConvID string
	m.post(func() {
		if spaces != nil {
			m.Spaces = spaces
		}
		if convErr == nil {
			m.Conversations = convs
		}
		if members != nil {
			m.Members = members
		}
		if agents != nil {
			m.Agents = agents
		}
		if workViews != nil {
			m.WorkItems = workViews.Items
		}
		if m.ActiveConvID == "" && len(m.Conversations) > 0 {
			m.ActiveConvID = m.Conversations[0].ID
		}
		activeConvID = m.ActiveConvID
		m.saveStateLocked()
		m.bumpLocked()
	})

	if activeConvID != "" {
		m.RefreshMessagesSync(ctx, activeConvID)
	}
}

// RefreshWorkspaceAsync refreshes all workspace data in the background.
func (m *AppModel) RefreshWorkspaceAsync() {
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 15*time.Second)
		defer cancel()
		m.RefreshWorkspaceSync(ctx)
	}()
}

// RefreshMessagesSync loads messages and work threads for convID.
func (m *AppModel) RefreshMessagesSync(ctx context.Context, convID string) {
	if convID == "" {
		return
	}
	msgs, err := m.client.ListMessages(ctx, convID, 60)
	threads, _ := m.client.ListWorkThreads(ctx, convID)
	m.post(func() {
		if m.ActiveConvID != convID {
			return
		}
		if err == nil {
			m.Messages = msgs
		}
		if threads != nil {
			m.WorkThreads = threads
		}
		m.bumpLocked()
	})
}

// RefreshActiveMessagesAsync reloads the active conversation's messages.
func (m *AppModel) RefreshActiveMessagesAsync() {
	convID := m.ActiveConvID
	if convID == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 10*time.Second)
		defer cancel()
		m.RefreshMessagesSync(ctx, convID)
	}()
}

// RefreshBoardAsync reloads work items for the channel Agent board.
func (m *AppModel) RefreshBoardAsync() {
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 10*time.Second)
		defer cancel()
		wv, err := m.client.QueryWorkViews(ctx)
		if err != nil || wv == nil {
			return
		}
		m.post(func() {
			m.WorkItems = wv.Items
			m.bumpLocked()
		})
	}()
}

// SelectConversation switches the active conversation and opens chat view.
func (m *AppModel) SelectConversation(convID string) {
	m.ActiveConvID = convID
	m.StageMode = "chat"
	m.ShellState.SelectSection("messages")
	if m.MobileMode {
		m.MobileTab = "messages"
		m.MobileInChat = true
	}
	m.saveStateLocked()
	m.bumpLocked()
	m.RefreshActiveMessagesAsync()
}

// SendMessageSync posts ComposerInput to the active conversation.
func (m *AppModel) SendMessageSync(ctx context.Context) error {
	convID := m.ActiveConvID
	text := strings.TrimSpace(m.ComposerInput.Peek())
	if convID == "" || text == "" {
		return nil
	}
	msg, err := m.client.SendMessage(ctx, convID, text)
	if err != nil {
		m.post(func() {
			m.ErrorMessage = err.Error()
			m.bumpLocked()
		})
		return err
	}
	m.post(func() {
		m.ComposerInput.Set("")
		m.ErrorMessage = ""
		if msg != nil {
			m.Messages = append(m.Messages, *msg)
		}
		m.bumpLocked()
	})
	return nil
}

// SendMessageAsync sends the composer text in the background.
func (m *AppModel) SendMessageAsync() {
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 10*time.Second)
		defer cancel()
		_ = m.SendMessageSync(ctx)
	}()
}

// CreateQuickTaskSync creates a new task on the channel Agent board.
func (m *AppModel) CreateQuickTaskSync(ctx context.Context) error {
	title := strings.TrimSpace(m.QuickTaskInput.Peek())
	if title == "" {
		return nil
	}
	wi, err := m.client.CreateWorkItem(ctx, title, m.ActiveConvID)
	if err != nil {
		m.post(func() {
			m.ErrorMessage = err.Error()
			m.bumpLocked()
		})
		return err
	}
	m.post(func() {
		m.QuickTaskInput.Set("")
		m.ErrorMessage = ""
		if wi != nil {
			m.WorkItems = append([]protocol.WorkItemDto{*wi}, m.WorkItems...)
		}
		m.bumpLocked()
	})
	return nil
}

// CreateQuickTaskAsync creates a task in the background.
func (m *AppModel) CreateQuickTaskAsync() {
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 10*time.Second)
		defer cancel()
		_ = m.CreateQuickTaskSync(ctx)
	}()
}

// AdvanceWorkItemSync updates a work item's column status.
func (m *AppModel) AdvanceWorkItemSync(ctx context.Context, itemID string, next protocol.WorkItemStatus) error {
	updated, err := m.client.PatchWorkItemStatus(ctx, itemID, next)
	if err != nil {
		m.post(func() {
			m.ErrorMessage = err.Error()
			m.bumpLocked()
		})
		return err
	}
	m.post(func() {
		for i := range m.WorkItems {
			if m.WorkItems[i].ID == itemID {
				if updated != nil {
					m.WorkItems[i] = *updated
				} else {
					m.WorkItems[i].Status = next
				}
				break
			}
		}
		m.bumpLocked()
	})
	return nil
}

// AdvanceWorkItemAsync patches a work item status in the background.
func (m *AppModel) AdvanceWorkItemAsync(itemID string, next protocol.WorkItemStatus) {
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 10*time.Second)
		defer cancel()
		_ = m.AdvanceWorkItemSync(ctx, itemID, next)
	}()
}

// StartDirectDMSync creates/opens a DM with targetUserID.
func (m *AppModel) StartDirectDMSync(ctx context.Context, targetUserID string) error {
	conv, err := m.client.CreateDirectDM(ctx, targetUserID)
	if err != nil {
		m.post(func() {
			m.ErrorMessage = err.Error()
			m.bumpLocked()
		})
		return err
	}
	m.post(func() {
		if conv != nil && conv.ID != "" {
			exists := false
			for _, c := range m.Conversations {
				if c.ID == conv.ID {
					exists = true
					break
				}
			}
			if !exists {
				m.Conversations = append([]protocol.ConversationDto{*conv}, m.Conversations...)
			}
			m.SelectConversation(conv.ID)
		}
	})
	return nil
}

// StartDirectDMAsync opens a DM on a background goroutine.
func (m *AppModel) StartDirectDMAsync(targetUserID string) {
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 10*time.Second)
		defer cancel()
		_ = m.StartDirectDMSync(ctx, targetUserID)
	}()
}

// ToggleTheme switches between Monochrome Zinc Light and Dark modes.
func (m *AppModel) ToggleTheme() {
	m.ThemeMode = m.ThemeMode.Toggle()
	m.saveStateLocked()
	m.bumpLocked()
}

// ToggleMobilePreview switches between Desktop 3-Column Shell and Mobile Bottom-Tab Shell.
func (m *AppModel) ToggleMobilePreview() {
	m.MobileMode = !m.MobileMode
	m.MobileInChat = false
	m.bumpLocked()
}

// SelectMobileTab switches the active mobile bottom tab.
func (m *AppModel) SelectMobileTab(tab string) {
	m.MobileTab = tab
	m.MobileInChat = false
	switch tab {
	case "messages":
		m.ShellState.SelectSection("messages")
	case "board":
		m.ShellState.SelectSection("board")
	case "contacts":
		m.ShellState.SelectSection("contacts")
	case "me":
		m.ShellState.SelectSection("settings")
	}
	m.bumpLocked()
}

// SignOut clears credentials, stops WebSocket, and returns to AuthGate.
func (m *AppModel) SignOut() {
	m.wire.Stop()
	m.client.SetAuth("", "", "")
	m.Authenticated = false
	m.WSConnected = false
	m.SelfUser = nil
	m.Conversations = nil
	m.Messages = nil
	m.WorkItems = nil
	m.Members = nil
	m.Agents = nil
	m.ActiveConvID = ""
	m.MobileInChat = false
	m.saveStateLocked()
	m.bumpLocked()
}

// ActiveConversation returns the currently selected conversation, if any.
func (m *AppModel) ActiveConversation() *protocol.ConversationDto {
	for i := range m.Conversations {
		if m.Conversations[i].ID == m.ActiveConvID {
			return &m.Conversations[i]
		}
	}
	return nil
}

// FilteredConversations returns conversations matching SearchInput.
func (m *AppModel) FilteredConversations() []protocol.ConversationDto {
	q := strings.ToLower(strings.TrimSpace(m.SearchInput.Peek()))
	if q == "" {
		return m.Conversations
	}
	out := make([]protocol.ConversationDto, 0, len(m.Conversations))
	for _, c := range m.Conversations {
		preview := ""
		if c.LastPreviewText != nil {
			preview = *c.LastPreviewText
		}
		if strings.Contains(strings.ToLower(c.Title), q) ||
			strings.Contains(strings.ToLower(preview), q) {
			out = append(out, c)
		}
	}
	return out
}

// ConversationUnreadCount computes unread count from LastSeq and ReadSeq.
func ConversationUnreadCount(c protocol.ConversationDto) int {
	if c.LastSeq > c.ReadSeq {
		return int(c.LastSeq - c.ReadSeq)
	}
	return 0
}
