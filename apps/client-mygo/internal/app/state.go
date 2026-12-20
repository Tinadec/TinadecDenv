package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	tinadecui "github.com/Tinadec/TinadecUI/mygo"
	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/core"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

// WindowControls binds native OS window actions (Minimize / Maximize / Close / Focus)
// into our custom frameless in-window titlebar.
type WindowControls struct {
	Minimize    func()
	ToggleMax   func()
	IsMaximized func() bool
	Close       func()
	Focus       func()
}

// Options configures a new AppModel instance.
type Options struct {
	OfficialURL string
	StatePath   string
	CacheDir    string
	MobileMode  bool
	PostToUI    func(fn func())
	OpenURL     func(rawURL string)
	PickFiles   func(title string, imagesOnly bool) ([]string, error)
	Window      *WindowControls
}

// AppModel owns all reactive UI signals and enforces the Tinadec Official-First
// architecture:
//   - Pre-login ALWAYS authenticates via Official GitHub OAuth (denv.lincube.top)
//   - Self-hosted instances are NEVER connected directly pre-login; they are
//     entered strictly post-login via Official Hub unified identity handoff.
type AppModel struct {
	mu             sync.RWMutex
	officialURL    string
	officialClient *sdk.Client
	activeClient   *sdk.Client
	wire           *sdk.WireClient
	statePath      string
	postToUI       func(fn func())
	openURL        func(rawURL string)
	pickFiles      func(title string, imagesOnly bool) ([]string, error)
	windowControls *WindowControls
	localStore     *core.LocalStore
	mediaCache     *core.MediaCache
	bitmapMu       sync.RWMutex
	bitmaps        map[string]*ui.Bitmap
	bgCtx          context.Context
	bgCancel       context.CancelFunc

	authCancel context.CancelFunc
	authSess   *sdk.LoopbackAuthSession

	// Fine-grained reactive signals (keep tinadecui.Shell persistently mounted for 120fps GPU springs!).
	Rev                 *ui.Signal[int]
	ShellKeySig         *ui.Signal[string]
	ActiveSectionSig    *ui.Signal[string]
	StageKeySig         *ui.Signal[string]
	SidebarCollapsedSig *ui.Signal[bool]
	InspectorOpenSig    *ui.Signal[bool]
	InspectorWidth      *ui.Signal[float32]
	SidebarRev          *ui.Signal[int]
	InspectorRev        *ui.Signal[int]
	TimelineRev         *ui.Signal[int]
	MediaRev            *ui.Signal[int]
	HoveredMsgID        *ui.Signal[string]
	QuickSwitcherOpen   *ui.Signal[bool]
	QuickSwitcherQuery  *ui.Signal[string]
	LightboxURL         *ui.Signal[string]
	LightboxTitle       *ui.Signal[string]
	ToastText           *ui.Signal[string]
	SidebarWidth        *ui.Signal[float32]
	DragOverChat        *ui.Signal[bool]

	// Input field signals (bound directly to ui.TextInput).
	ComposerInput       *ui.Signal[string]
	AttachPathInput     *ui.Signal[string]
	QuickTaskInput      *ui.Signal[string]
	SearchInput         *ui.Signal[string]
	MsgSearchInput      *ui.Signal[string]
	NewGroupTitleInput  *ui.Signal[string]
	GroupTitleInput     *ui.Signal[string]
	GroupTopicInput     *ui.Signal[string]
	GroupAvatarInput    *ui.Signal[string]
	ThreadReplyInput    *ui.Signal[string]
	ChannelNameInput    *ui.Signal[string]
	ChannelAvatarInput  *ui.Signal[string]
	JoinSelfHostURL     *ui.Signal[string]
	JoinSelfHostInvite  *ui.Signal[string]

	// Shell & appearance state
	ShellState     tinadecui.ShellState
	ThemeMode      tinadecui.Mode
	MobileMode     bool
	MobileTab      string // "messages" | "board" | "contacts" | "me"
	MobileInChat   bool
	StageMode      string // "chat" | "board"
	BoardColMobile string // "running" | "review" | "queue" | "done"
	SearchOpen     bool
	NewGroupOpen   bool
	AttachOpen     bool

	// Official Auth & Channel state
	Authenticated      bool
	AuthPending        bool
	AuthPendingURL     string
	JoinBusy           bool
	SendBusy           bool
	WSConnected        bool
	StatusMessage      string
	ErrorMessage       string
	SelfUser           *protocol.UserDto
	BaseRole           string
	ActiveChannel      *protocol.ChannelDto
	OfficialChannels   []sdk.OfficialChannelSummary
	JoinedChannels     []sdk.SavedChannelEntry
	ActiveEntryID      string

	// Live active workspace data
	Spaces           []sdk.SpaceSummary
	Conversations    []protocol.ConversationDto
	ActiveConvID     string
	Messages         []protocol.MessageDto
	SearchResults    []protocol.MessageDto
	ReplyToMessage   *protocol.MessageDto
	EditingMessage   *protocol.MessageDto
	ActiveThreadRoot *protocol.MessageDto
	ThreadReplies    []protocol.MessageDto
	InboxItems       []sdk.InboxItem
	InboxUnreadCount int
	TypingByConv     map[string]map[string]time.Time
	WorkThreads      []protocol.WorkThreadDto
	WorkItems        []protocol.WorkItemDto
	Members          []sdk.DirectoryMember
	Agents           []protocol.AgentProfileDto
}

// NewAppModel constructs an AppModel bound to Tinadec Official Hub.
func NewAppModel(opts Options) *AppModel {
	persisted := sdk.LoadState(opts.StatePath)
	officialURL := strings.TrimSpace(opts.OfficialURL)
	if officialURL == "" {
		officialURL = persisted.OfficialURL
	}
	if officialURL == "" {
		officialURL = sdk.DefaultOfficialHubURL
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
	officialClient := sdk.NewClient(officialURL)
	if persisted.OfficialAccessToken != "" {
		officialClient.SetAuth(persisted.OfficialAccessToken, persisted.OfficialRefreshToken, persisted.ChannelID)
	} else if persisted.AccessToken != "" {
		officialClient.SetAuth(persisted.AccessToken, persisted.RefreshToken, persisted.ChannelID)
	}

	activeClient := sdk.NewClient(officialURL)
	if persisted.ServerURL != "" {
		_ = activeClient.SetBaseURL(persisted.ServerURL)
	}
	if persisted.AccessToken != "" {
		activeClient.SetAuth(persisted.AccessToken, persisted.RefreshToken, persisted.ChannelID)
	} else if officialClient.AccessToken() != "" {
		activeClient.SetAuth(officialClient.AccessToken(), officialClient.RefreshToken(), persisted.ChannelID)
	}

	cacheDir := opts.CacheDir
	if cacheDir == "" && opts.StatePath == "memory" {
		cacheDir = filepath.Join(os.TempDir(), fmt.Sprintf("denv-mem-%d", time.Now().UnixNano()))
	}

	m := &AppModel{
		officialURL:        officialURL,
		officialClient:     officialClient,
		activeClient:       activeClient,
		statePath:          opts.StatePath,
		postToUI:           post,
		openURL:            opts.OpenURL,
		pickFiles:          opts.PickFiles,
		windowControls:     opts.Window,
		localStore:         core.NewLocalStore(cacheDir),
		mediaCache:         core.NewMediaCache(cacheDir),
		bitmaps:            make(map[string]*ui.Bitmap),
		bgCtx:              ctx,
		bgCancel:           cancel,
		Rev:                 ui.NewSignal(0),
		ShellKeySig:         ui.NewSignal(""),
		ActiveSectionSig:    ui.NewSignal("messages"),
		StageKeySig:         ui.NewSignal("messages:chat:"),
		SidebarCollapsedSig: ui.NewSignal(false),
		InspectorOpenSig:    ui.NewSignal(false),
		InspectorWidth:      ui.NewSignal[float32](312),
		SidebarRev:          ui.NewSignal(0),
		InspectorRev:        ui.NewSignal(0),
		TimelineRev:         ui.NewSignal(0),
		MediaRev:            ui.NewSignal(0),
		HoveredMsgID:        ui.NewSignal(""),
		QuickSwitcherOpen:   ui.NewSignal(false),
		QuickSwitcherQuery:  ui.NewSignal(""),
		LightboxURL:         ui.NewSignal(""),
		LightboxTitle:       ui.NewSignal(""),
		ToastText:           ui.NewSignal(""),
		SidebarWidth:        ui.NewSignal[float32](252),
		DragOverChat:        ui.NewSignal(false),
		ComposerInput:      ui.NewSignal(""),
		AttachPathInput:    ui.NewSignal(""),
		QuickTaskInput:     ui.NewSignal(""),
		SearchInput:        ui.NewSignal(""),
		MsgSearchInput:     ui.NewSignal(""),
		NewGroupTitleInput: ui.NewSignal(""),
		GroupTitleInput:    ui.NewSignal(""),
		GroupTopicInput:    ui.NewSignal(""),
		GroupAvatarInput:   ui.NewSignal(""),
		ThreadReplyInput:   ui.NewSignal(""),
		ChannelNameInput:   ui.NewSignal(""),
		ChannelAvatarInput: ui.NewSignal(""),
		JoinSelfHostURL:    ui.NewSignal(""),
		JoinSelfHostInvite: ui.NewSignal(""),
		TypingByConv:       make(map[string]map[string]time.Time),
		ShellState:         tinadecui.NewShellState("messages"),
		ThemeMode:          theme,
		MobileMode:         isMobile,
		MobileTab:          "messages",
		StageMode:          "chat",
		BoardColMobile:     "running",
		ActiveEntryID:      persisted.ActiveEntryID,
		ActiveConvID:       persisted.LastConvID,
		JoinedChannels:     persisted.Channels,
	}

	if persisted.UserID != "" {
		m.SelfUser = &protocol.UserDto{
			ID:          persisted.UserID,
			Handle:      persisted.Handle,
			DisplayName: persisted.DisplayName,
		}
	}

	m.syncShellSignalsLocked()
	m.rebuildWireLocked()
	return m
}

func (m *AppModel) rebuildWireLocked() {
	if m.wire != nil {
		m.wire.Stop()
	}
	m.wire = sdk.NewWireClient(
		m.activeClient,
		func(ev sdk.WireEvent) {
			m.handleWireEvent(ev)
		},
		func(connected bool) {
			m.post(func() {
				m.WSConnected = connected
				m.bumpLocked()
			})
		},
	)
	m.wire.SetSubscriptionsProvider(func() []protocol.ConversationSyncCursor {
		m.mu.RLock()
		defer m.mu.RUnlock()
		subs := make([]protocol.ConversationSyncCursor, 0, len(m.Conversations))
		for _, conv := range m.Conversations {
			if sdk.IsGlobalDMID(conv.ID) {
				continue
			}
			afterSeq := conv.LastSeq
			if conv.ID == m.ActiveConvID {
				for _, msg := range m.Messages {
					if msg.Seq > afterSeq {
						afterSeq = msg.Seq
					}
				}
			}
			subs = append(subs, protocol.ConversationSyncCursor{
				ConversationID: conv.ID,
				AfterSeq:       afterSeq,
			})
		}
		return subs
	})
}

func (m *AppModel) handleWireEvent(ev sdk.WireEvent) {
	switch ev.Op {
	case protocol.WireOpCtrlHelloOk:
		m.RefreshWorkspaceAsync()
	case protocol.WireOpIMEvent, "message.updated":
		var wrapped struct {
			Message *protocol.MessageDto `json:"message"`
		}
		var msg protocol.MessageDto
		if json.Unmarshal(ev.Data, &wrapped) == nil && wrapped.Message != nil && wrapped.Message.ID != "" {
			msg = *wrapped.Message
		} else if json.Unmarshal(ev.Data, &msg) != nil || msg.ID == "" {
			m.RefreshActiveMessagesAsync()
			return
		}
		m.post(func() {
			m.upsertMessageLocked(msg)
			m.bumpLocked()
		})
		if msg.ConversationID == m.ActiveConvID && msg.Seq > 0 {
			go func(cid string, seq int64) {
				ctx, cancel := context.WithTimeout(m.bgCtx, 5*time.Second)
				defer cancel()
				_ = m.activeClient.MarkReadAck(ctx, cid, seq)
			}(msg.ConversationID, msg.Seq)
		}
	case "channel.updated":
		var wrapped struct {
			Channel *protocol.ChannelDto `json:"channel"`
		}
		var ch protocol.ChannelDto
		if json.Unmarshal(ev.Data, &wrapped) == nil && wrapped.Channel != nil && wrapped.Channel.ID != "" {
			ch = *wrapped.Channel
		} else if json.Unmarshal(ev.Data, &ch) != nil || ch.ID == "" {
			return
		}
		m.post(func() {
			m.applyChannelUpdateLocked(ch)
			m.saveStateLocked()
			m.bumpLocked()
		})
	case "conversation.updated", "conversation.created":
		var wrapped struct {
			Conversation *protocol.ConversationDto `json:"conversation"`
		}
		var conv protocol.ConversationDto
		if json.Unmarshal(ev.Data, &wrapped) == nil && wrapped.Conversation != nil && wrapped.Conversation.ID != "" {
			conv = *wrapped.Conversation
		} else if json.Unmarshal(ev.Data, &conv) != nil || conv.ID == "" {
			return
		}
		m.post(func() {
			found := false
			for i := range m.Conversations {
				if m.Conversations[i].ID == conv.ID {
					m.Conversations[i].Title = conv.Title
					if conv.LastSeq > m.Conversations[i].LastSeq {
						m.Conversations[i].LastSeq = conv.LastSeq
					}
					if conv.LastPreviewText != nil {
						m.Conversations[i].LastPreviewText = conv.LastPreviewText
					}
					found = true
					break
				}
			}
			if !found {
				m.Conversations = append([]protocol.ConversationDto{conv}, m.Conversations...)
			}
			m.bumpLocked()
		})
	case protocol.WireOpSignalTyping, protocol.WireOpTypingUpdate:
		var tp struct {
			ConversationID string `json:"conversation_id"`
			UserID         string `json:"user_id"`
			Typing         *bool  `json:"typing,omitempty"`
		}
		if json.Unmarshal(ev.Data, &tp) == nil && tp.ConversationID != "" && tp.UserID != "" {
			if m.SelfUser != nil && tp.UserID == m.SelfUser.ID {
				return
			}
			isTyping := tp.Typing == nil || *tp.Typing
			m.post(func() {
				if m.TypingByConv == nil {
					m.TypingByConv = make(map[string]map[string]time.Time)
				}
				if m.TypingByConv[tp.ConversationID] == nil {
					m.TypingByConv[tp.ConversationID] = make(map[string]time.Time)
				}
				if isTyping {
					m.TypingByConv[tp.ConversationID][tp.UserID] = time.Now().Add(5 * time.Second)
				} else {
					delete(m.TypingByConv[tp.ConversationID], tp.UserID)
				}
				m.bumpLocked()
			})
		}
	case protocol.WireOpSignalPresence:
		var pr struct {
			UserID string `json:"user_id"`
			Status string `json:"status"`
			Online *bool  `json:"online,omitempty"`
		}
		if json.Unmarshal(ev.Data, &pr) == nil && pr.UserID != "" {
			online := pr.Status == "online"
			if pr.Online != nil {
				online = *pr.Online
			}
			m.post(func() {
				for i := range m.Members {
					if m.Members[i].UserID == pr.UserID {
						m.Members[i].Online = online
						break
					}
				}
				m.bumpLocked()
			})
		}
	case protocol.WireOpReadACKSync:
		var syncPayload struct {
			ConversationID string `json:"conversation_id"`
			LastReadSeq    int64  `json:"last_read_seq"`
		}
		if json.Unmarshal(ev.Data, &syncPayload) == nil && syncPayload.ConversationID != "" {
			m.post(func() {
				for i := range m.Conversations {
					if m.Conversations[i].ID == syncPayload.ConversationID && syncPayload.LastReadSeq > m.Conversations[i].ReadSeq {
						m.Conversations[i].ReadSeq = syncPayload.LastReadSeq
						break
					}
				}
				m.bumpLocked()
			})
		}
	case protocol.WireOpExecWorkUpdated:
		m.RefreshBoardAsync()
	default:
		if strings.Contains(ev.Op, "message") {
			m.RefreshActiveMessagesAsync()
		} else if strings.Contains(ev.Op, "work") {
			m.RefreshBoardAsync()
		}
	}
}

func (m *AppModel) applyChannelUpdateLocked(ch protocol.ChannelDto) {
	cCopy := ch
	m.ActiveChannel = &cCopy
	avatar := ""
	if ch.AvatarURL != nil {
		avatar = strings.TrimSpace(*ch.AvatarURL)
	}
	for i := range m.JoinedChannels {
		if m.JoinedChannels[i].ChannelID == ch.ID || m.JoinedChannels[i].ID == m.ActiveEntryID {
			if m.JoinedChannels[i].ChannelID != "" && m.JoinedChannels[i].ChannelID != ch.ID {
				continue
			}
			if ch.Name != "" {
				m.JoinedChannels[i].Name = ch.Name
			}
			m.JoinedChannels[i].AvatarURL = avatar
		}
	}
	for i := range m.OfficialChannels {
		if m.OfficialChannels[i].ID == ch.ID {
			if ch.Name != "" {
				m.OfficialChannels[i].Name = ch.Name
			}
			m.OfficialChannels[i].AvatarURL = avatar
		}
	}
}

func (m *AppModel) upsertMessageLocked(msg protocol.MessageDto) {
	if msg.ConversationID == m.ActiveConvID {
		replaced := false
		for i := range m.Messages {
			if m.Messages[i].ID == msg.ID ||
				(msg.ClientMsgID != "" && m.Messages[i].ClientMsgID == msg.ClientMsgID) {
				m.Messages[i] = msg
				replaced = true
				break
			}
		}
		if !replaced {
			m.Messages = append(m.Messages, msg)
			sort.SliceStable(m.Messages, func(i, j int) bool {
				if m.Messages[i].Seq != m.Messages[j].Seq {
					return m.Messages[i].Seq < m.Messages[j].Seq
				}
				return m.Messages[i].CreatedAt < m.Messages[j].CreatedAt
			})
		}
	}
	for i := range m.Conversations {
		if m.Conversations[i].ID == msg.ConversationID {
			if msg.Seq > m.Conversations[i].LastSeq {
				m.Conversations[i].LastSeq = msg.Seq
			}
			if msg.ConversationID == m.ActiveConvID && msg.Seq > m.Conversations[i].ReadSeq {
				m.Conversations[i].ReadSeq = msg.Seq
			}
			preview := strings.TrimSpace(msg.BodyText)
			if preview != "" {
				m.Conversations[i].LastPreviewText = &preview
			}
			break
		}
	}
}

// SetWindowControls attaches native window control callbacks once mygo.NewWindow returns.
func (m *AppModel) SetWindowControls(wc *WindowControls) {
	m.windowControls = wc
	m.Bump()
}

// Close releases background WebSocket and pending OAuth listeners.
func (m *AppModel) Close() {
	m.CancelGitHubLogin()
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

func (m *AppModel) computeShellKeyLocked() string {
	return fmt.Sprintf("%v|%v|%d", m.Authenticated, m.MobileMode, int(m.ThemeMode))
}

func (m *AppModel) computeStageKeyLocked() string {
	if m.MobileMode {
		return fmt.Sprintf("m:%s:%v:%s:%s", m.MobileTab, m.MobileInChat, m.StageMode, m.ActiveConvID)
	}
	return fmt.Sprintf("d:%s:%s:%s", m.ShellState.ActiveSection, m.StageMode, m.ActiveConvID)
}

func (m *AppModel) syncShellSignalsLocked() {
	if sk := m.computeShellKeyLocked(); m.ShellKeySig.Peek() != sk {
		m.ShellKeySig.Set(sk)
	}
	if sec := m.ShellState.ActiveSection; m.ActiveSectionSig.Peek() != sec {
		m.ActiveSectionSig.Set(sec)
	}
	if m.SidebarCollapsedSig.Peek() != m.ShellState.SidebarCollapsed {
		m.SidebarCollapsedSig.Set(m.ShellState.SidebarCollapsed)
	}
	if m.InspectorOpenSig.Peek() != m.ShellState.InspectorOpen {
		m.InspectorOpenSig.Set(m.ShellState.InspectorOpen)
	}
	if st := m.computeStageKeyLocked(); m.StageKeySig.Peek() != st {
		m.StageKeySig.Set(st)
	}
}

func (m *AppModel) bumpLocked() {
	m.syncShellSignalsLocked()
	m.Rev.Set(m.Rev.Peek() + 1)
	m.SidebarRev.Set(m.SidebarRev.Peek() + 1)
	m.InspectorRev.Set(m.InspectorRev.Peek() + 1)
	m.TimelineRev.Set(m.TimelineRev.Peek() + 1)
}

func (m *AppModel) bumpTimelineLocked() {
	m.TimelineRev.Set(m.TimelineRev.Peek() + 1)
}

// SetFilePicker injects the OS native file dialog (mygo.Dialog.Open) after window creation.
func (m *AppModel) SetFilePicker(fn func(title string, imagesOnly bool) ([]string, error)) {
	m.pickFiles = fn
}

func (m *AppModel) scopeKeyLocked() string {
	uid := ""
	if m.SelfUser != nil {
		uid = m.SelfUser.ID
	}
	return strings.Join([]string{m.activeClient.BaseURL(), m.activeClient.ChannelID(), uid}, "|")
}

// hydrateFromLocalCacheLocked loads cached conversations & messages at 0ms for instant cold start.
func (m *AppModel) hydrateFromLocalCacheLocked() {
	if m.localStore == nil || m.statePath == "memory" {
		return
	}
	snap := m.localStore.SwitchScope(m.scopeKeyLocked())
	if len(snap.Conversations) > 0 && len(m.Conversations) == 0 {
		m.Conversations = snap.Conversations
	}
	if len(snap.Members) > 0 && len(m.Members) == 0 {
		m.Members = snap.Members
	}
	if len(snap.Agents) > 0 && len(m.Agents) == 0 {
		m.Agents = snap.Agents
	}
	if len(snap.WorkItems) > 0 && len(m.WorkItems) == 0 {
		m.WorkItems = snap.WorkItems
	}
	if m.ActiveConvID != "" && len(m.Messages) == 0 {
		if cached := m.localStore.GetMessages(m.ActiveConvID); len(cached) > 0 {
			m.Messages = cached
		}
	}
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
		OfficialURL:          m.officialURL,
		OfficialAccessToken:  m.officialClient.AccessToken(),
		OfficialRefreshToken: m.officialClient.RefreshToken(),
		ServerURL:            m.activeClient.BaseURL(),
		AccessToken:          m.activeClient.AccessToken(),
		RefreshToken:         m.activeClient.RefreshToken(),
		ChannelID:            m.activeClient.ChannelID(),
		ThemeMode:            theme,
		ActiveEntryID:        m.ActiveEntryID,
		LastConvID:           m.ActiveConvID,
		Channels:             m.JoinedChannels,
	}
	if m.SelfUser != nil {
		st.UserID = m.SelfUser.ID
		st.DisplayName = m.SelfUser.DisplayName
		st.Handle = m.SelfUser.Handle
	}
	_ = sdk.SaveState(m.statePath, st)
}

// Bootstrap tries to resume an existing saved Official session in the background.
func (m *AppModel) Bootstrap() {
	if m.officialClient.AccessToken() == "" {
		return
	}
	// 0ms Local-First Cold Start: hydrate cached workspace immediately while network validates.
	if m.SelfUser != nil && m.statePath != "memory" {
		m.hydrateFromLocalCacheLocked()
		if len(m.Conversations) > 0 {
			m.Authenticated = true
			m.bumpLocked()
		}
	}
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 10*time.Second)
		defer cancel()
		me, err := m.officialClient.GetMe(ctx)
		if err != nil {
			if _, rErr := m.officialClient.RefreshAuth(ctx); rErr == nil {
				me, err = m.officialClient.GetMe(ctx)
			}
		}
		if err != nil || me == nil {
			m.post(func() {
				m.Authenticated = false
				m.StatusMessage = "官方会话已过期，请重新使用 GitHub 登录"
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
			if m.activeClient.AccessToken() == "" {
				m.activeClient.SetAuth(m.officialClient.AccessToken(), m.officialClient.RefreshToken(), me.ChannelID)
			}
			m.saveStateLocked()
			m.bumpLocked()
		})
		m.wire.Start(m.bgCtx)
		m.RefreshWorkspaceSync(m.bgCtx)
	}()
}

// StartOfficialGitHubLogin begins the Official GitHub OAuth flow via local loopback
// callback (`GET https://denv.lincube.top/api/v1/auth/github/start?intent=desktop_login&return_to=...`).
func (m *AppModel) StartOfficialGitHubLogin(c *ui.Context) {
	m.CancelGitHubLogin()

	sess, err := sdk.StartDesktopGitHubLogin(m.officialURL)
	if err != nil {
		m.ErrorMessage = err.Error()
		m.bumpLocked()
		return
	}

	ctx, cancel := context.WithTimeout(m.bgCtx, 5*time.Minute)
	m.authSess = sess
	m.authCancel = cancel
	m.AuthPending = true
	m.AuthPendingURL = sess.StartURL
	m.ErrorMessage = ""
	m.StatusMessage = "已在浏览器打开 GitHub 授权页，完成后将自动返回客户端…"
	m.bumpLocked()

	m.openExternalURL(c, sess.StartURL)

	go func() {
		defer cancel()
		code, waitErr := sess.WaitForCode(ctx)
		if waitErr != nil {
			if ctx.Err() == context.Canceled {
				return
			}
			m.post(func() {
				m.AuthPending = false
				m.AuthPendingURL = ""
				m.ErrorMessage = fmt.Sprintf("GitHub 登录未完成: %v", waitErr)
				m.bumpLocked()
			})
			return
		}
		if err := m.CompleteOfficialGitHubCodeSync(m.bgCtx, code); err == nil {
			m.wire.Start(m.bgCtx)
			if m.windowControls != nil && m.windowControls.Focus != nil {
				m.windowControls.Focus()
			}
		}
	}()
}

// CancelGitHubLogin aborts any pending browser OAuth handshake.
func (m *AppModel) CancelGitHubLogin() {
	if m.authCancel != nil {
		m.authCancel()
		m.authCancel = nil
	}
	if m.authSess != nil {
		m.authSess.Close()
		m.authSess = nil
	}
	if m.AuthPending {
		m.AuthPending = false
		m.AuthPendingURL = ""
		m.StatusMessage = ""
		m.bumpLocked()
	}
}

func (m *AppModel) openExternalURL(c *ui.Context, rawURL string) {
	if rawURL == "" {
		return
	}
	if m.openURL != nil {
		m.openURL(rawURL)
		return
	}
	if c != nil {
		c.OpenURL(rawURL)
	}
}

// CompleteOfficialGitHubCodeSync exchanges the one-time `ohc_...` code for Official JWT
// and hydrates the Official Cloud Hub + channels.
func (m *AppModel) CompleteOfficialGitHubCodeSync(ctx context.Context, code string) error {
	ex, err := m.officialClient.ExchangeDesktopLoginCode(ctx, code)
	if err != nil {
		m.post(func() {
			m.AuthPending = false
			m.ErrorMessage = err.Error()
			m.bumpLocked()
		})
		return err
	}
	me, _ := m.officialClient.GetMe(ctx)
	m.post(func() {
		m.AuthPending = false
		m.AuthPendingURL = ""
		m.Authenticated = true
		m.ErrorMessage = ""
		m.StatusMessage = "已通过 GitHub 官方身份登录"
		if me != nil {
			u := me.User
			m.SelfUser = &u
			m.BaseRole = me.BaseRole
		} else if ex.User != nil {
			u := *ex.User
			m.SelfUser = &u
		}
		_ = m.activeClient.SetBaseURL(m.officialURL)
		cid := ""
		if me != nil {
			cid = me.ChannelID
		}
		m.activeClient.SetAuth(m.officialClient.AccessToken(), m.officialClient.RefreshToken(), cid)
		m.rebuildWireLocked()
		m.saveStateLocked()
		m.bumpLocked()
	})

	m.RefreshWorkspaceSync(ctx)
	return nil
}

// JoinSelfHostViaOfficialSync joins a self-hosted instance strictly via the
// Tinadec Official Hub unified identity handoff (requires signed-in Official account).
func (m *AppModel) JoinSelfHostViaOfficialSync(ctx context.Context) error {
	rawURL := strings.TrimSpace(m.JoinSelfHostURL.Peek())
	invite := strings.TrimSpace(m.JoinSelfHostInvite.Peek())
	if rawURL == "" {
		err := fmt.Errorf("请输入自部署实例地址（例如 https://chat.your-domain.com）")
		m.post(func() {
			m.ErrorMessage = err.Error()
			m.bumpLocked()
		})
		return err
	}
	m.post(func() {
		m.JoinBusy = true
		m.ErrorMessage = ""
		m.StatusMessage = "正在通过 Tinadec 官方通道签发授权凭证…"
		m.bumpLocked()
	})

	joined, err := m.officialClient.JoinSelfHostViaOfficial(ctx, m.officialClient, rawURL, invite)
	if err != nil {
		m.post(func() {
			m.JoinBusy = false
			m.ErrorMessage = err.Error()
			m.StatusMessage = ""
			m.bumpLocked()
		})
		return err
	}

	if joined.Pending {
		m.post(func() {
			m.JoinBusy = false
			m.StatusMessage = fmt.Sprintf("已向「%s」提交入群申请，等待管理员批准", joined.ChannelName)
			m.bumpLocked()
		})
		return nil
	}

	entry := sdk.SavedChannelEntry{
		ID:           fmt.Sprintf("selfhost:%s:%s", joined.ServerURL, joined.ChannelID),
		Name:         joined.ChannelName,
		AvatarURL:    joined.AvatarURL,
		HostMode:     "selfhost",
		ServerURL:    joined.ServerURL,
		ChannelID:    joined.ChannelID,
		SpaceID:      joined.SpaceID,
		AccessToken:  joined.AccessToken,
		RefreshToken: joined.RefreshToken,
	}

	m.post(func() {
		m.JoinBusy = false
		m.JoinSelfHostURL.Set("")
		m.JoinSelfHostInvite.Set("")
		m.ErrorMessage = ""
		m.StatusMessage = fmt.Sprintf("已通过官方身份接入自部署频道「%s」", entry.Name)
		m.upsertChannelEntryLocked(entry)
		m.activateChannelEntryLocked(entry)
		m.ShellState.SelectSection("messages")
		m.MobileTab = "messages"
		m.saveStateLocked()
		m.bumpLocked()
	})

	m.RefreshWorkspaceSync(ctx)
	return nil
}

// JoinSelfHostViaOfficialAsync runs Official-to-SelfHost handoff in background.
func (m *AppModel) JoinSelfHostViaOfficialAsync() {
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 20*time.Second)
		defer cancel()
		if err := m.JoinSelfHostViaOfficialSync(ctx); err == nil {
			m.wire.Start(m.bgCtx)
		}
	}()
}

func (m *AppModel) upsertChannelEntryLocked(entry sdk.SavedChannelEntry) {
	for i := range m.JoinedChannels {
		if m.JoinedChannels[i].ID == entry.ID {
			m.JoinedChannels[i] = entry
			return
		}
	}
	m.JoinedChannels = append(m.JoinedChannels, entry)
}

func (m *AppModel) activateChannelEntryLocked(entry sdk.SavedChannelEntry) {
	m.ActiveEntryID = entry.ID
	_ = m.activeClient.SetBaseURL(entry.ServerURL)
	tok := entry.AccessToken
	ref := entry.RefreshToken
	if entry.HostMode == "official" && tok == "" {
		tok = m.officialClient.AccessToken()
		ref = m.officialClient.RefreshToken()
	}
	m.activeClient.SetAuth(tok, ref, entry.ChannelID)
	m.ActiveConvID = ""
	m.Messages = nil
	m.rebuildWireLocked()
}

// SwitchChannelEntry switches the active workspace to an Official Cloud or
// Official-authorized Self-Hosted channel.
func (m *AppModel) SwitchChannelEntry(entry sdk.SavedChannelEntry) {
	m.activateChannelEntryLocked(entry)
	m.ShellState.SelectSection("messages")
	m.MobileTab = "messages"
	m.MobileInChat = false
	m.saveStateLocked()
	m.bumpLocked()
	m.wire.Start(m.bgCtx)
	m.RefreshWorkspaceAsync()
}

// ActiveChannelName returns the display name of the currently active workspace/channel.
func (m *AppModel) ActiveChannelName() string {
	for _, ch := range m.JoinedChannels {
		if ch.ID == m.ActiveEntryID {
			return ch.Name
		}
	}
	return "Tinadec 官方云中心"
}

// ActiveChannelBadge returns a concise origin label ("官方云" or "官方授权自部署").
func (m *AppModel) ActiveChannelBadge() string {
	for _, ch := range m.JoinedChannels {
		if ch.ID == m.ActiveEntryID && ch.HostMode == "selfhost" {
			return "官方授权自部署"
		}
	}
	return "官方云"
}

// RefreshWorkspaceSync fetches official channels + active channel metadata (including icon),
// conversations, global DMs, contacts, AI companions, and board items.
func (m *AppModel) RefreshWorkspaceSync(ctx context.Context) {
	offChannels, _ := m.officialClient.ListOfficialMyChannels(ctx)
	chanResp, _ := m.activeClient.GetChannel(ctx)
	spaces, _ := m.activeClient.ListSpaces(ctx)
	convs, convErr := m.activeClient.ListConversations(ctx)
	selfID := ""
	if m.SelfUser != nil {
		selfID = m.SelfUser.ID
	}
	dms, _ := m.activeClient.ListGlobalDMs(ctx, selfID)
	inboxResp, _ := m.activeClient.ListInbox(ctx, "all", false, 30)
	members, _ := m.activeClient.ListDirectoryMembers(ctx, "")
	agents, _ := m.activeClient.ListAgents(ctx)
	workViews, _ := m.activeClient.QueryWorkViews(ctx)

	var activeConvID string
	m.post(func() {
		if offChannels != nil {
			m.OfficialChannels = offChannels
			for _, oc := range offChannels {
				srvURL := oc.ServerURL
				if srvURL == "" {
					srvURL = m.officialURL
				}
				m.upsertChannelEntryLocked(sdk.SavedChannelEntry{
					ID:        "official:" + oc.ID,
					Name:      oc.Name,
					AvatarURL: oc.AvatarURL,
					HostMode:  "official",
					ServerURL: srvURL,
					ChannelID: oc.ID,
					SpaceID:   oc.SpaceID,
				})
			}
			if m.ActiveEntryID == "" && len(m.JoinedChannels) > 0 {
				m.ActiveEntryID = m.JoinedChannels[0].ID
				if m.JoinedChannels[0].ChannelID != "" {
					m.activeClient.SetChannelID(m.JoinedChannels[0].ChannelID)
				}
			}
		}
		if chanResp != nil && chanResp.Channel.ID != "" {
			m.applyChannelUpdateLocked(chanResp.Channel)
			if strings.TrimSpace(m.ChannelNameInput.Peek()) == "" {
				m.ChannelNameInput.Set(chanResp.Channel.Name)
			}
			if strings.TrimSpace(m.ChannelAvatarInput.Peek()) == "" && chanResp.Channel.AvatarURL != nil {
				m.ChannelAvatarInput.Set(*chanResp.Channel.AvatarURL)
			}
		}
		if spaces != nil {
			m.Spaces = spaces
		}
		if convErr == nil || len(dms) > 0 {
			merged := make([]protocol.ConversationDto, 0, len(convs)+len(dms))
			seen := make(map[string]struct{}, len(convs)+len(dms))
			for _, c := range convs {
				seen[c.ID] = struct{}{}
				merged = append(merged, c)
			}
			for _, d := range dms {
				if _, ok := seen[d.ID]; ok {
					continue
				}
				seen[d.ID] = struct{}{}
				merged = append(merged, d)
			}
			m.Conversations = merged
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
		if inboxResp != nil {
			m.InboxItems = inboxResp.Items
			m.InboxUnreadCount = inboxResp.UnreadCount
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

// RefreshMessagesSync loads messages and work threads for convID and sends read-ack.
func (m *AppModel) RefreshMessagesSync(ctx context.Context, convID string) {
	if convID == "" {
		return
	}
	msgs, err := m.activeClient.ListMessages(ctx, convID, 60)
	var threads []protocol.WorkThreadDto
	if !sdk.IsGlobalDMID(convID) {
		threads, _ = m.activeClient.ListWorkThreads(ctx, convID)
	}
	var maxSeq int64
	for _, msg := range msgs {
		if msg.Seq > maxSeq {
			maxSeq = msg.Seq
		}
	}
	if err == nil && maxSeq > 0 {
		_ = m.activeClient.MarkReadAck(ctx, convID, maxSeq)
	}
	m.post(func() {
		if m.ActiveConvID != convID {
			return
		}
		if err == nil {
			if m.localStore != nil {
				m.Messages = m.localStore.MergeMessages(convID, msgs, true)
			} else {
				m.Messages = msgs
			}
			if maxSeq > 0 {
				for i := range m.Conversations {
					if m.Conversations[i].ID == convID {
						if maxSeq > m.Conversations[i].ReadSeq {
							m.Conversations[i].ReadSeq = maxSeq
						}
						if maxSeq > m.Conversations[i].LastSeq {
							m.Conversations[i].LastSeq = maxSeq
						}
						break
					}
				}
			}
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
		wv, err := m.activeClient.QueryWorkViews(ctx)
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
	m.ActiveThreadRoot = nil
	m.ThreadReplies = nil
	m.ShellState.SelectSection("messages")
	if m.localStore != nil {
		if cached := m.localStore.GetMessages(convID); len(cached) > 0 {
			m.Messages = cached
		} else {
			m.Messages = nil
		}
	}
	if conv := m.ActiveConversation(); conv != nil {
		m.GroupTitleInput.Set(conv.Title)
	}
	if m.MobileMode {
		m.MobileTab = "messages"
		m.MobileInChat = true
	}
	m.saveStateLocked()
	m.bumpLocked()
	m.RefreshActiveMessagesAsync()
}

// OpenThreadSync loads the thread for rootMsg and opens the Thread panel.
func (m *AppModel) OpenThreadSync(ctx context.Context, rootMsg protocol.MessageDto) error {
	resp, err := m.activeClient.GetThread(ctx, rootMsg.ConversationID, rootMsg.ID, 50)
	if err != nil {
		m.post(func() {
			m.ErrorMessage = "加载话题失败: " + err.Error()
			m.bumpLocked()
		})
		return err
	}
	m.post(func() {
		cp := rootMsg
		if resp != nil && resp.RootMessage.ID != "" {
			cp = resp.RootMessage
		}
		m.ActiveThreadRoot = &cp
		if resp != nil {
			m.ThreadReplies = resp.Replies
		} else {
			m.ThreadReplies = nil
		}
		if !m.MobileMode {
			m.ShellState.InspectorOpen = true
		}
		m.bumpLocked()
	})
	return nil
}

// OpenThreadAsync opens a message thread in background.
func (m *AppModel) OpenThreadAsync(rootMsg protocol.MessageDto) {
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 10*time.Second)
		defer cancel()
		_ = m.OpenThreadSync(ctx, rootMsg)
	}()
}

// CloseThread closes the active thread view.
func (m *AppModel) CloseThread() {
	m.ActiveThreadRoot = nil
	m.ThreadReplies = nil
	m.ThreadReplyInput.Set("")
	m.bumpLocked()
}

// SendThreadReplySync posts ThreadReplyInput as a reply inside the active thread.
func (m *AppModel) SendThreadReplySync(ctx context.Context) error {
	if m.ActiveThreadRoot == nil {
		return nil
	}
	text := strings.TrimSpace(m.ThreadReplyInput.Peek())
	if text == "" {
		return nil
	}
	root := *m.ActiveThreadRoot
	msg, err := m.activeClient.SendMessageWithOptions(ctx, root.ConversationID, sdk.SendMessageOptions{
		BodyText:     text,
		ThreadRootID: root.ID,
		ReplyToID:    root.ID,
	})
	if err != nil {
		m.post(func() {
			m.ErrorMessage = "发送话题回复失败: " + err.Error()
			m.bumpLocked()
		})
		return err
	}
	m.post(func() {
		m.ThreadReplyInput.Set("")
		m.ErrorMessage = ""
		if msg != nil {
			m.ThreadReplies = append(m.ThreadReplies, *msg)
		}
		m.bumpLocked()
	})
	return nil
}

// SendThreadReplyAsync sends a thread reply in background.
func (m *AppModel) SendThreadReplyAsync() {
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 10*time.Second)
		defer cancel()
		_ = m.SendThreadReplySync(ctx)
	}()
}

// SaveGroupSettingsSync updates the active group's title, announcement/topic, and optional avatar
// (supporting both URL and local image file upload via POST /api/v1/conversations/{id}/avatar).
func (m *AppModel) SaveGroupSettingsSync(ctx context.Context) error {
	conv := m.ActiveConversation()
	if conv == nil || sdk.IsGlobalDMID(conv.ID) {
		return nil
	}
	title := strings.TrimSpace(m.GroupTitleInput.Peek())
	topic := strings.TrimSpace(m.GroupTopicInput.Peek())
	avatarInput := strings.TrimSpace(m.GroupAvatarInput.Peek())

	var uploadedURL string
	if avatarInput != "" && !strings.HasPrefix(avatarInput, "http://") &&
		!strings.HasPrefix(avatarInput, "https://") &&
		!strings.HasPrefix(avatarInput, "/api/") &&
		!strings.HasPrefix(avatarInput, "data:") {
		raw, err := os.ReadFile(avatarInput)
		if err != nil {
			m.post(func() {
				m.ErrorMessage = "无法读取群头像文件: " + err.Error()
				m.bumpLocked()
			})
			return err
		}
		upRes, err := m.activeClient.UploadConversationAvatar(ctx, conv.ID, raw, "")
		if err != nil {
			m.post(func() {
				m.ErrorMessage = "上传群头像失败: " + err.Error()
				m.bumpLocked()
			})
			return err
		}
		uploadedURL = upRes.AvatarURL
		m.post(func() { m.GroupAvatarInput.Set(uploadedURL) })
	}

	patch := sdk.ConversationPatch{}
	hasPatch := false
	if title != "" {
		patch.Title = &title
		hasPatch = true
	}
	if topic != "" {
		patch.Topic = &topic
		hasPatch = true
	}
	if uploadedURL == "" && avatarInput != "" {
		patch.AvatarURL = &avatarInput
		hasPatch = true
	}
	if hasPatch {
		updated, err := m.activeClient.PatchConversation(ctx, conv.ID, patch)
		if err != nil {
			m.post(func() {
				m.ErrorMessage = "保存群设置失败: " + err.Error()
				m.bumpLocked()
			})
			return err
		}
		m.post(func() {
			if updated != nil && updated.ID != "" {
				for i := range m.Conversations {
					if m.Conversations[i].ID == updated.ID {
						m.Conversations[i].Title = updated.Title
						break
					}
				}
			}
		})
	}
	m.post(func() {
		m.ErrorMessage = ""
		m.StatusMessage = "群名称、公告与头像已全端实时同步"
		m.bumpLocked()
	})
	return nil
}

// SendAttachmentFileSync uploads a local file via POST /api/v1/attachments/upload and posts a chat message referencing it.
func (m *AppModel) SendAttachmentFileSync(ctx context.Context) error {
	convID := m.ActiveConvID
	filePath := strings.TrimSpace(m.AttachPathInput.Peek())
	if convID == "" || filePath == "" || sdk.IsGlobalDMID(convID) {
		return nil
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		m.post(func() {
			m.ErrorMessage = "无法读取附件文件: " + err.Error()
			m.bumpLocked()
		})
		return err
	}
	fileName := filepath.Base(filePath)
	att, err := m.activeClient.UploadAttachment(ctx, protocol.AttachmentScopeKindConversation, convID, fileName, "", raw)
	if err != nil {
		m.post(func() {
			m.ErrorMessage = "上传附件失败: " + err.Error()
			m.bumpLocked()
		})
		return err
	}
	body := strings.TrimSpace(m.ComposerInput.Peek())
	if body == "" {
		body = "[附件] " + att.FileName
	}
	msg, err := m.activeClient.SendMessageWithOptions(ctx, convID, sdk.SendMessageOptions{
		BodyText: body,
		PayloadJSON: map[string]any{
			"attachments": []map[string]any{
				{
					"id":        att.ID,
					"file_name": att.FileName,
					"mime_type": att.MimeType,
					"size":      att.SizeBytes,
				},
			},
		},
	})
	if err != nil {
		m.post(func() {
			m.ErrorMessage = "发送附件消息失败: " + err.Error()
			m.bumpLocked()
		})
		return err
	}
	m.post(func() {
		m.AttachPathInput.Set("")
		m.AttachOpen = false
		m.ComposerInput.Set("")
		m.ErrorMessage = ""
		if msg != nil {
			m.upsertMessageLocked(*msg)
		}
		m.bumpLocked()
	})
	return nil
}

// SendAttachmentFileAsync uploads and sends a local attachment in background.
func (m *AppModel) SendAttachmentFileAsync() {
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 30*time.Second)
		defer cancel()
		_ = m.SendAttachmentFileSync(ctx)
	}()
}

// DecideInboxApprovalSync approves or rejects a pending Agent approval item in Action Inbox.
func (m *AppModel) DecideInboxApprovalSync(ctx context.Context, item sdk.InboxItem, approve bool) error {
	aprID := strings.TrimSpace(item.ApprovalID)
	if aprID == "" {
		aprID = strings.TrimSpace(item.SourceID)
	}
	if aprID == "" {
		return nil
	}
	decision := protocol.ApprovalDecisionValueRejected
	if approve {
		decision = protocol.ApprovalDecisionValueApproved
	}
	if err := m.activeClient.DecideApproval(ctx, aprID, decision, ""); err != nil {
		m.post(func() {
			m.ErrorMessage = "审批提交失败: " + err.Error()
			m.bumpLocked()
		})
		return err
	}
	_ = m.activeClient.MarkInboxRead(ctx, []string{item.ItemID}, false)
	m.post(func() {
		for i := range m.InboxItems {
			if m.InboxItems[i].ItemID == item.ItemID {
				m.InboxItems[i].Read = true
				break
			}
		}
		if m.InboxUnreadCount > 0 {
			m.InboxUnreadCount--
		}
		m.ErrorMessage = ""
		m.StatusMessage = "审批决定已同步至 Agent 执行器"
		m.bumpLocked()
	})
	return nil
}

// DecideInboxApprovalAsync submits an approval decision in background.
func (m *AppModel) DecideInboxApprovalAsync(item sdk.InboxItem, approve bool) {
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 10*time.Second)
		defer cancel()
		_ = m.DecideInboxApprovalSync(ctx, item, approve)
	}()
}

// SaveGroupSettingsAsync saves group settings in background.
func (m *AppModel) SaveGroupSettingsAsync() {
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 10*time.Second)
		defer cancel()
		_ = m.SaveGroupSettingsSync(ctx)
	}()
}

// RefreshInboxSync reloads actionable mentions/replies/approvals from GET /api/v1/inbox.
func (m *AppModel) RefreshInboxSync(ctx context.Context) error {
	resp, err := m.activeClient.ListInbox(ctx, "all", false, 30)
	if err != nil {
		return err
	}
	m.post(func() {
		if resp != nil {
			m.InboxItems = resp.Items
			m.InboxUnreadCount = resp.UnreadCount
		}
		m.bumpLocked()
	})
	return nil
}

// RefreshInboxAsync reloads inbox in background.
func (m *AppModel) RefreshInboxAsync() {
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 10*time.Second)
		defer cancel()
		_ = m.RefreshInboxSync(ctx)
	}()
}

// MarkAllInboxReadSync marks all inbox notifications as read.
func (m *AppModel) MarkAllInboxReadSync(ctx context.Context) error {
	if err := m.activeClient.MarkInboxRead(ctx, nil, true); err != nil {
		return err
	}
	m.post(func() {
		for i := range m.InboxItems {
			m.InboxItems[i].Read = true
		}
		m.InboxUnreadCount = 0
		m.bumpLocked()
	})
	return nil
}

// MarkAllInboxReadAsync marks all inbox items read in background.
func (m *AppModel) MarkAllInboxReadAsync() {
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 10*time.Second)
		defer cancel()
		_ = m.MarkAllInboxReadSync(ctx)
	}()
}

// ActiveTypingLabel returns a formatted typing indicator for the active conversation.
func (m *AppModel) ActiveTypingLabel() string {
	if m.ActiveConvID == "" || m.TypingByConv == nil {
		return ""
	}
	users := m.TypingByConv[m.ActiveConvID]
	if len(users) == 0 {
		return ""
	}
	now := time.Now()
	names := make([]string, 0, len(users))
	for uid, exp := range users {
		if now.Before(exp) {
			names = append(names, m.AuthorDisplayName(uid))
		}
	}
	if len(names) == 0 {
		return ""
	}
	sort.Strings(names)
	return strings.Join(names, "、") + " 正在输入…"
}

// AttachmentSummary describes an attachment stored inside msg.PayloadJSON["attachments"].
type AttachmentSummary struct {
	Name string
	Mime string
	URL  string
}

// MessageAttachments extracts file/image attachment badges & media URLs from msg.PayloadJSON["attachments"].
func MessageAttachments(msg protocol.MessageDto) []AttachmentSummary {
	if msg.PayloadJSON == nil {
		return nil
	}
	raw, ok := msg.PayloadJSON["attachments"]
	if !ok || len(raw) == 0 {
		return nil
	}
	var list []struct {
		ID          string `json:"id"`
		FileName    string `json:"file_name"`
		Name        string `json:"name"`
		MimeType    string `json:"mime_type"`
		URL         string `json:"url"`
		DownloadURL string `json:"download_url"`
	}
	if json.Unmarshal(raw, &list) != nil {
		return nil
	}
	out := make([]AttachmentSummary, 0, len(list))
	for _, a := range list {
		name := strings.TrimSpace(a.FileName)
		if name == "" {
			name = strings.TrimSpace(a.Name)
		}
		if name == "" {
			name = "附件"
		}
		u := strings.TrimSpace(a.URL)
		if u == "" {
			u = strings.TrimSpace(a.DownloadURL)
		}
		if u == "" && strings.TrimSpace(a.ID) != "" {
			u = "/api/v1/attachments/" + strings.TrimSpace(a.ID) + "/content"
		}
		out = append(out, AttachmentSummary{Name: name, Mime: a.MimeType, URL: u})
	}
	return out
}

// SendMessageSync posts ComposerInput to the active conversation with 0ms optimistic
// local-first rendering (and Outbox failed/retry reconciliation) plus reply quote & inline edit.
func (m *AppModel) SendMessageSync(ctx context.Context) error {
	convID := m.ActiveConvID
	text := strings.TrimSpace(m.ComposerInput.Peek())
	if convID == "" || text == "" {
		return nil
	}

	editing := m.EditingMessage
	replyTo := m.ReplyToMessage

	var localID, clientMsgID string
	if editing == nil {
		now := time.Now().UnixMilli()
		localID = fmt.Sprintf("local_%d", now)
		clientMsgID = fmt.Sprintf("cmsg_%d", now)
		senderID := ""
		if m.SelfUser != nil {
			senderID = m.SelfUser.ID
		}
		replyID := ""
		if replyTo != nil {
			replyID = replyTo.ID
		}
		outboxItem := core.OutboxItem{
			LocalID:     localID,
			ClientMsgID: clientMsgID,
			ConvID:      convID,
			SenderID:    senderID,
			Body:        text,
			ReplyToID:   replyID,
			Status:      core.OutboxSending,
			CreatedAt:   now,
		}
		m.post(func() {
			m.ComposerInput.Set("")
			m.ReplyToMessage = nil
			m.ErrorMessage = ""
			if m.localStore != nil {
				m.Messages = m.localStore.EnqueueOutbox(outboxItem)
			}
			m.bumpTimelineLocked()
		})
	} else {
		m.post(func() {
			m.SendBusy = true
			m.ErrorMessage = ""
			m.bumpTimelineLocked()
		})
	}

	var (
		msg *protocol.MessageDto
		err error
	)
	if editing != nil {
		msg, err = m.activeClient.EditMessage(ctx, convID, editing.ID, text)
	} else {
		opts := sdk.SendMessageOptions{BodyText: text, ClientMsgID: clientMsgID}
		if replyTo != nil {
			opts.ReplyToID = replyTo.ID
		}
		msg, err = m.activeClient.SendMessageWithOptions(ctx, convID, opts)
	}
	if err != nil {
		m.post(func() {
			m.SendBusy = false
			if localID != "" && m.localStore != nil {
				m.localStore.MarkOutboxFailed(localID, err.Error())
				m.Messages = m.localStore.GetMessages(convID)
			}
			m.ErrorMessage = "发送失败: " + err.Error()
			m.bumpLocked()
		})
		return err
	}
	m.post(func() {
		m.SendBusy = false
		m.ComposerInput.Set("")
		m.ReplyToMessage = nil
		m.EditingMessage = nil
		m.ErrorMessage = ""
		if msg != nil {
			if localID != "" && m.localStore != nil {
				m.Messages = m.localStore.AckOutbox(localID, *msg)
			} else {
				m.upsertMessageLocked(*msg)
			}
		}
		m.bumpLocked()
	})
	return nil
}

// OutboxStatusFor returns the optimistic outbox record if msgID is a local pending/failed item.
func (m *AppModel) OutboxStatusFor(msgID string) (core.OutboxItem, bool) {
	if m.localStore == nil || !strings.HasPrefix(msgID, "local_") {
		return core.OutboxItem{}, false
	}
	return m.localStore.FindOutbox(msgID)
}

// RetryOutboxMessageAsync retries a failed optimistic message in the background.
func (m *AppModel) RetryOutboxMessageAsync(localID string) {
	item, ok := m.OutboxStatusFor(localID)
	if !ok {
		return
	}
	item.Status = core.OutboxSending
	item.Error = ""
	if m.localStore != nil {
		m.Messages = m.localStore.EnqueueOutbox(item)
		m.bumpTimelineLocked()
	}
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 10*time.Second)
		defer cancel()
		opts := sdk.SendMessageOptions{
			BodyText:    item.Body,
			ReplyToID:   item.ReplyToID,
			ClientMsgID: item.ClientMsgID,
		}
		msg, err := m.activeClient.SendMessageWithOptions(ctx, item.ConvID, opts)
		if err != nil {
			m.post(func() {
				if m.localStore != nil {
					m.localStore.MarkOutboxFailed(localID, err.Error())
					if m.ActiveConvID == item.ConvID {
						m.Messages = m.localStore.GetMessages(item.ConvID)
					}
				}
				m.bumpTimelineLocked()
			})
			return
		}
		m.post(func() {
			if msg != nil && m.localStore != nil {
				timeline := m.localStore.AckOutbox(localID, *msg)
				if m.ActiveConvID == item.ConvID {
					m.Messages = timeline
				}
			}
			m.bumpLocked()
		})
	}()
}

// DiscardOutboxMessage removes a failed optimistic message from the timeline.
func (m *AppModel) DiscardOutboxMessage(localID string) {
	if m.localStore == nil {
		return
	}
	convID, timeline := m.localStore.DiscardOutbox(localID)
	if m.ActiveConvID == convID {
		m.Messages = timeline
	}
	m.bumpTimelineLocked()
}

// BeginReply selects a message to quote in the next outgoing reply.
func (m *AppModel) BeginReply(msg protocol.MessageDto) {
	cp := msg
	m.EditingMessage = nil
	m.ReplyToMessage = &cp
	m.bumpLocked()
}

// CancelReply clears any pending quoted reply.
func (m *AppModel) CancelReply() {
	m.ReplyToMessage = nil
	m.bumpLocked()
}

// BeginEdit loads an own message into the composer for inline editing.
func (m *AppModel) BeginEdit(msg protocol.MessageDto) {
	cp := msg
	m.ReplyToMessage = nil
	m.EditingMessage = &cp
	m.ComposerInput.Set(msg.BodyText)
	m.bumpLocked()
}

// CancelEdit aborts inline editing and clears the composer.
func (m *AppModel) CancelEdit() {
	m.EditingMessage = nil
	m.ComposerInput.Set("")
	m.bumpLocked()
}

// RecallMessageSync recalls a message on the server and updates local state.
func (m *AppModel) RecallMessageSync(ctx context.Context, msg protocol.MessageDto) error {
	updated, err := m.activeClient.RecallMessage(ctx, msg.ConversationID, msg.ID)
	if err != nil {
		m.post(func() {
			m.ErrorMessage = "撤回失败: " + err.Error()
			m.bumpLocked()
		})
		return err
	}
	m.post(func() {
		if updated != nil {
			m.upsertMessageLocked(*updated)
		}
		m.ErrorMessage = ""
		m.bumpLocked()
	})
	return nil
}

// RecallMessageAsync recalls a message in the background.
func (m *AppModel) RecallMessageAsync(msg protocol.MessageDto) {
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 10*time.Second)
		defer cancel()
		_ = m.RecallMessageSync(ctx, msg)
	}()
}

// ToggleReactionSync toggles an emoji reaction on messageID.
func (m *AppModel) ToggleReactionSync(ctx context.Context, messageID, emoji string) error {
	updated, err := m.activeClient.ToggleReaction(ctx, messageID, emoji)
	if err != nil {
		m.post(func() {
			m.ErrorMessage = "表情回应失败: " + err.Error()
			m.bumpLocked()
		})
		return err
	}
	m.post(func() {
		if updated != nil {
			m.upsertMessageLocked(*updated)
		}
		m.ErrorMessage = ""
		m.bumpLocked()
	})
	return nil
}

// ToggleReactionAsync toggles an emoji reaction in the background.
func (m *AppModel) ToggleReactionAsync(messageID, emoji string) {
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 10*time.Second)
		defer cancel()
		_ = m.ToggleReactionSync(ctx, messageID, emoji)
	}()
}

// TogglePinMessageSync pins or unpins a message in its conversation.
func (m *AppModel) TogglePinMessageSync(ctx context.Context, msg protocol.MessageDto) error {
	var (
		updated *protocol.MessageDto
		err     error
	)
	if IsMessagePinned(msg) {
		updated, err = m.activeClient.UnpinMessage(ctx, msg.ID)
	} else {
		updated, err = m.activeClient.PinMessage(ctx, msg.ID)
	}
	if err != nil {
		m.post(func() {
			m.ErrorMessage = "置顶操作失败: " + err.Error()
			m.bumpLocked()
		})
		return err
	}
	m.post(func() {
		if updated != nil {
			m.upsertMessageLocked(*updated)
		}
		m.ErrorMessage = ""
		m.bumpLocked()
	})
	return nil
}

// TogglePinMessageAsync toggles pin state in the background.
func (m *AppModel) TogglePinMessageAsync(msg protocol.MessageDto) {
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 10*time.Second)
		defer cancel()
		_ = m.TogglePinMessageSync(ctx, msg)
	}()
}

// SearchMessagesSync executes full-text message search across the active channel.
func (m *AppModel) SearchMessagesSync(ctx context.Context) error {
	q := strings.TrimSpace(m.MsgSearchInput.Peek())
	if q == "" {
		m.post(func() {
			m.SearchResults = nil
			m.bumpLocked()
		})
		return nil
	}
	res, err := m.activeClient.SearchMessages(ctx, q, "", 30)
	if err != nil {
		m.post(func() {
			m.ErrorMessage = "搜索失败: " + err.Error()
			m.bumpLocked()
		})
		return err
	}
	m.post(func() {
		m.SearchResults = res.Messages
		m.ErrorMessage = ""
		m.bumpLocked()
	})
	return nil
}

// SearchMessagesAsync runs message search in the background.
func (m *AppModel) SearchMessagesAsync() {
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 10*time.Second)
		defer cancel()
		_ = m.SearchMessagesSync(ctx)
	}()
}

// CreateGroupSync creates a new channel group conversation and switches to it.
func (m *AppModel) CreateGroupSync(ctx context.Context) error {
	title := strings.TrimSpace(m.NewGroupTitleInput.Peek())
	if title == "" {
		return nil
	}
	conv, err := m.activeClient.CreateConversation(ctx, title, protocol.ConversationKindGroup, nil)
	if err != nil {
		m.post(func() {
			m.ErrorMessage = "创建群聊失败: " + err.Error()
			m.bumpLocked()
		})
		return err
	}
	m.post(func() {
		m.NewGroupTitleInput.Set("")
		m.NewGroupOpen = false
		m.ErrorMessage = ""
		if conv != nil && conv.ID != "" {
			m.Conversations = append([]protocol.ConversationDto{*conv}, m.Conversations...)
			m.SelectConversation(conv.ID)
		}
		m.bumpLocked()
	})
	return nil
}

// CreateGroupAsync creates a new group conversation in the background.
func (m *AppModel) CreateGroupAsync() {
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 10*time.Second)
		defer cancel()
		_ = m.CreateGroupSync(ctx)
	}()
}

// SaveChannelProfileSync updates the active channel's name and icon (supports both image URL
// and local PNG/JPG/WebP/GIF file paths uploaded to POST /api/v1/channel/avatar).
func (m *AppModel) SaveChannelProfileSync(ctx context.Context) error {
	name := strings.TrimSpace(m.ChannelNameInput.Peek())
	avatarInput := strings.TrimSpace(m.ChannelAvatarInput.Peek())

	var uploadedURL string
	if avatarInput != "" && !strings.HasPrefix(avatarInput, "http://") &&
		!strings.HasPrefix(avatarInput, "https://") &&
		!strings.HasPrefix(avatarInput, "/api/") &&
		!strings.HasPrefix(avatarInput, "data:") {
		raw, err := os.ReadFile(avatarInput)
		if err != nil {
			m.post(func() {
				m.ErrorMessage = "无法读取本地图标文件: " + err.Error()
				m.bumpLocked()
			})
			return err
		}
		ext := strings.ToLower(filepath.Ext(avatarInput))
		mime := ""
		switch ext {
		case ".png":
			mime = "image/png"
		case ".jpg", ".jpeg":
			mime = "image/jpeg"
		case ".webp":
			mime = "image/webp"
		case ".gif":
			mime = "image/gif"
		}
		upRes, err := m.activeClient.UploadChannelAvatar(ctx, raw, mime)
		if err != nil {
			m.post(func() {
				m.ErrorMessage = "上传频道图标失败: " + err.Error()
				m.bumpLocked()
			})
			return err
		}
		uploadedURL = upRes.AvatarURL
		if upRes.Channel != nil {
			m.post(func() {
				m.applyChannelUpdateLocked(*upRes.Channel)
				m.ChannelAvatarInput.Set(uploadedURL)
			})
		}
	}

	patch := protocol.ChannelPatchRequest{}
	hasPatch := false
	if name != "" {
		patch.Name = &name
		hasPatch = true
	}
	if uploadedURL == "" && avatarInput != "" {
		patch.AvatarURL = &avatarInput
		hasPatch = true
	}
	if hasPatch {
		res, err := m.activeClient.PatchChannel(ctx, patch)
		if err != nil {
			m.post(func() {
				m.ErrorMessage = "更新频道资料失败: " + err.Error()
				m.bumpLocked()
			})
			return err
		}
		if res != nil && res.Channel.ID != "" {
			m.post(func() {
				m.applyChannelUpdateLocked(res.Channel)
			})
		}
	}

	m.post(func() {
		m.ErrorMessage = ""
		m.StatusMessage = "频道名称与图标已同步至所有端"
		m.saveStateLocked()
		m.bumpLocked()
	})
	return nil
}

// SaveChannelProfileAsync saves channel profile and icon in background.
func (m *AppModel) SaveChannelProfileAsync() {
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 15*time.Second)
		defer cancel()
		_ = m.SaveChannelProfileSync(ctx)
	}()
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
	wi, err := m.activeClient.CreateWorkItem(ctx, title, m.ActiveConvID)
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
	updated, err := m.activeClient.PatchWorkItemStatus(ctx, itemID, next)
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
	selfID := ""
	if m.SelfUser != nil {
		selfID = m.SelfUser.ID
	}
	conv, err := m.activeClient.CreateDirectDM(ctx, targetUserID, selfID)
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
		m.ShellState.SelectSection("channels")
	}
	m.bumpLocked()
}

// SignOut clears Official & Self-Host credentials, stops WebSocket, and returns to Official Landing.
func (m *AppModel) SignOut() {
	m.CancelGitHubLogin()
	if m.wire != nil {
		m.wire.Stop()
	}
	m.officialClient.SetAuth("", "", "")
	m.activeClient.SetAuth("", "", "")
	_ = m.activeClient.SetBaseURL(m.officialURL)
	m.Authenticated = false
	m.WSConnected = false
	m.SelfUser = nil
	m.OfficialChannels = nil
	m.JoinedChannels = nil
	m.ActiveEntryID = ""
	m.Conversations = nil
	m.Messages = nil
	m.WorkItems = nil
	m.Members = nil
	m.Agents = nil
	m.ActiveConvID = ""
	m.MobileInChat = false
	m.StatusMessage = ""
	m.ErrorMessage = ""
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

// AuthorDisplayName resolves a sender ID to a friendly human or AI companion display name.
func (m *AppModel) AuthorDisplayName(senderID string) string {
	if m.SelfUser != nil && senderID == m.SelfUser.ID {
		if m.SelfUser.DisplayName != "" {
			return m.SelfUser.DisplayName
		}
		if m.SelfUser.Handle != "" {
			return m.SelfUser.Handle
		}
		return "我"
	}
	for _, mem := range m.Members {
		if mem.UserID == senderID {
			if mem.DisplayName != "" {
				return mem.DisplayName
			}
			if mem.Handle != "" {
				return mem.Handle
			}
		}
	}
	for _, ag := range m.Agents {
		if ag.ID == senderID {
			if ag.DisplayName != "" {
				return ag.DisplayName
			}
			if ag.Handle != "" {
				return ag.Handle
			}
		}
	}
	return senderID
}

// ActiveChannelAvatarURL returns the active channel's configured icon URL, if any.
func (m *AppModel) ActiveChannelAvatarURL() string {
	if m.ActiveChannel != nil && m.ActiveChannel.AvatarURL != nil && strings.TrimSpace(*m.ActiveChannel.AvatarURL) != "" {
		return strings.TrimSpace(*m.ActiveChannel.AvatarURL)
	}
	for _, ch := range m.JoinedChannels {
		if ch.ID == m.ActiveEntryID && strings.TrimSpace(ch.AvatarURL) != "" {
			return strings.TrimSpace(ch.AvatarURL)
		}
	}
	return ""
}

// IsChannelAdmin reports whether the signed-in user can modify channel settings/icons.
func (m *AppModel) IsChannelAdmin() bool {
	r := strings.ToLower(strings.TrimSpace(m.BaseRole))
	return r == "owner" || r == "admin"
}

// MessageByID looks up a message in the active conversation by ID.
func (m *AppModel) MessageByID(id string) *protocol.MessageDto {
	for i := range m.Messages {
		if m.Messages[i].ID == id {
			return &m.Messages[i]
		}
	}
	return nil
}

// PinnedMessages returns non-recalled pinned messages in the active conversation.
func (m *AppModel) PinnedMessages() []protocol.MessageDto {
	var out []protocol.MessageDto
	for _, msg := range m.Messages {
		if IsMessagePinned(msg) && !IsMessageRecalled(msg) {
			out = append(out, msg)
		}
	}
	return out
}

// ReactionSummary describes an emoji reaction count on a message.
type ReactionSummary struct {
	Emoji string
	Count int
}

// MessageReactions extracts sorted emoji reactions from msg.PayloadJSON["reactions"].
func MessageReactions(msg protocol.MessageDto) []ReactionSummary {
	if msg.PayloadJSON == nil {
		return nil
	}
	raw, ok := msg.PayloadJSON["reactions"]
	if !ok || len(raw) == 0 {
		return nil
	}
	var m map[string][]string
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	out := make([]ReactionSummary, 0, len(m))
	for emoji, list := range m {
		if len(list) > 0 {
			out = append(out, ReactionSummary{Emoji: emoji, Count: len(list)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Emoji < out[j].Emoji })
	return out
}

func payloadBool(payload map[string]json.RawMessage, key string) bool {
	if payload == nil {
		return false
	}
	raw, ok := payload[key]
	if !ok || len(raw) == 0 {
		return false
	}
	var b bool
	return json.Unmarshal(raw, &b) == nil && b
}

// IsMessagePinned reports whether msg.PayloadJSON["pinned"] is true.
func IsMessagePinned(msg protocol.MessageDto) bool {
	return payloadBool(msg.PayloadJSON, "pinned")
}

// IsMessageRecalled reports whether msg was recalled or soft-deleted.
func IsMessageRecalled(msg protocol.MessageDto) bool {
	return payloadBool(msg.PayloadJSON, "recalled") || payloadBool(msg.PayloadJSON, "deleted")
}

// IsMessageEdited reports whether msg has an edited_at marker.
func IsMessageEdited(msg protocol.MessageDto) bool {
	if msg.PayloadJSON == nil {
		return false
	}
	raw, ok := msg.PayloadJSON["edited_at"]
	return ok && len(raw) > 0 && string(raw) != "null"
}
