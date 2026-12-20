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
	MobileMode  bool
	PostToUI    func(fn func())
	OpenURL     func(rawURL string)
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
	windowControls *WindowControls
	bgCtx          context.Context
	bgCancel       context.CancelFunc

	authCancel context.CancelFunc
	authSess   *sdk.LoopbackAuthSession

	// Revision signal bumped on every model mutation so ui.DynamicOn redraws cleanly.
	Rev *ui.Signal[int]

	// Input field signals (bound directly to ui.TextInput).
	ComposerInput       *ui.Signal[string]
	QuickTaskInput      *ui.Signal[string]
	SearchInput         *ui.Signal[string]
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

	// Official Auth & Channel state
	Authenticated      bool
	AuthPending        bool
	AuthPendingURL     string
	JoinBusy           bool
	WSConnected        bool
	StatusMessage      string
	ErrorMessage       string
	SelfUser           *protocol.UserDto
	BaseRole           string
	OfficialChannels   []sdk.OfficialChannelSummary
	JoinedChannels     []sdk.SavedChannelEntry
	ActiveEntryID      string

	// Live active workspace data
	Spaces        []sdk.SpaceSummary
	Conversations []protocol.ConversationDto
	ActiveConvID  string
	Messages      []protocol.MessageDto
	WorkThreads   []protocol.WorkThreadDto
	WorkItems     []protocol.WorkItemDto
	Members       []sdk.DirectoryMember
	Agents        []protocol.AgentProfileDto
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

	m := &AppModel{
		officialURL:        officialURL,
		officialClient:     officialClient,
		activeClient:       activeClient,
		statePath:          opts.StatePath,
		postToUI:           post,
		openURL:            opts.OpenURL,
		windowControls:     opts.Window,
		bgCtx:              ctx,
		bgCancel:           cancel,
		Rev:                ui.NewSignal(0),
		ComposerInput:      ui.NewSignal(""),
		QuickTaskInput:     ui.NewSignal(""),
		SearchInput:        ui.NewSignal(""),
		JoinSelfHostURL:    ui.NewSignal(""),
		JoinSelfHostInvite: ui.NewSignal(""),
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

// RefreshWorkspaceSync fetches official channels + active channel conversations,
// contacts, AI companions, and board items.
func (m *AppModel) RefreshWorkspaceSync(ctx context.Context) {
	offChannels, _ := m.officialClient.ListOfficialMyChannels(ctx)
	spaces, _ := m.activeClient.ListSpaces(ctx)
	convs, convErr := m.activeClient.ListConversations(ctx)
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
	msgs, err := m.activeClient.ListMessages(ctx, convID, 60)
	threads, _ := m.activeClient.ListWorkThreads(ctx, convID)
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
	msg, err := m.activeClient.SendMessage(ctx, convID, text)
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
	conv, err := m.activeClient.CreateDirectDM(ctx, targetUserID)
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
