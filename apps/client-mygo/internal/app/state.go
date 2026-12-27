package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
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
	cacheDir             string
	workspaceCtx         context.Context
	fileTransfers        map[string]fileTransferScope
	stopWorkspace        context.CancelFunc
	workspaceRev         uint64
	policyRev            uint64
	channelReadOnly      bool
	listLoading          bool
	listRefreshPending   bool
	refreshOnConnect     bool
	timelineRequest      uint64
	threadRequest        uint64
	inboxRev             uint64
	contextView          messageContext
	liveStart            int64
	dm                   dmRecovery
	threadPage           replyPage
	chatScroll           *ui.ScrollState
	board                boardState
	queuedReads          map[string]readRequest
	approvalBusy         map[string]bool
	decisions            map[string]string
	reacting             map[string]bool
	selfSessions         map[string]*sdk.Client
	inboxBusy            bool
	inboxCursor          string
	inboxErr             string
	inboxFilter          inboxFilter
	inboxCounts          map[string]int
	inboxPaged           bool
	inboxChanged         bool
	narrow               bool
	mobilePreview        bool
	threadTarget         string
	draftReply           *protocol.MessageDto
	creatingConversation bool
	review               *ui.Signal[*reviewDialog]
	newGroup             *ui.Signal[*groupDraft]
	conversationOptions  *ui.Signal[string]
	conversationRequest  uint64
	preferenceBusy       map[string]preferenceRequest
	listEdits            map[string]conversationChange
	deletedConversations map[string]bool
	officialURL          string
	officialClient       *sdk.Client
	activeClient         *sdk.Client
	wire                 *sdk.WireClient
	statePath            string
	postToUI             func(fn func())
	openURL              func(rawURL string)
	pickFiles            func(title string, imagesOnly bool) ([]string, error)
	windowControls       *WindowControls
	localStore           *core.LocalStore
	mediaCache           *core.MediaCache
	bitmaps              map[string]*ui.Bitmap
	bgCtx                context.Context
	bgCancel             context.CancelFunc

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
	ComposerInput  *ui.Signal[string]
	QuickTaskInput *ui.Signal[string]
	SearchInput    *ui.Signal[string]
	MsgSearchInput *ui.Signal[string]

	ThreadReplyInput   *ui.Signal[string]
	ChannelNameInput   *ui.Signal[string]
	ChannelAvatarInput *ui.Signal[string]
	JoinSelfHostURL    *ui.Signal[string]
	JoinSelfHostInvite *ui.Signal[string]

	// Shell & appearance state
	ShellState     tinadecui.ShellState
	ThemeMode      tinadecui.Mode
	MobileMode     bool
	MobileTab      string // "messages" | "board" | "contacts" | "me"
	MobileInChat   bool
	StageMode      string // "chat" | "board"
	BoardColMobile string // "running" | "review" | "queue" | "done"
	SearchOpen     bool

	// Official Auth & Channel state
	Authenticated    bool
	AuthPending      bool
	AuthPendingURL   string
	JoinBusy         bool
	SendBusy         bool
	WSConnected      bool
	StatusMessage    string
	ErrorMessage     string
	SelfUser         *protocol.UserDto
	BaseRole         string
	roleFromWire     bool
	ActiveChannel    *protocol.ChannelDto
	OfficialChannels []sdk.OfficialChannelSummary
	JoinedChannels   []sdk.SavedChannelEntry
	ActiveEntryID    string

	// Live active workspace data
	Spaces           []sdk.SpaceSummary
	Conversations    []protocol.ConversationDto
	ActiveConvID     string
	Messages         []protocol.MessageDto
	searchScope      string
	msgSearch        *messageSearch
	ReplyToMessage   *protocol.MessageDto
	EditingMessage   *protocol.MessageDto
	ActiveThreadRoot *protocol.MessageDto
	ThreadReplies    []protocol.MessageDto
	InboxItems       []sdk.InboxItem
	InboxUnreadCount int
	TypingByConv     map[string]map[string]time.Time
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
	if officialClient.BaseURL() == "" {
		officialClient = sdk.NewClient(sdk.DefaultOfficialHubURL)
	}
	officialURL = officialClient.BaseURL()
	savedHub, _ := sdk.NormalizeServerURL(persisted.OfficialURL)
	savedServer, _ := sdk.NormalizeServerURL(persisted.ServerURL)
	if savedHub != officialURL {
		persisted = sdk.PersistentState{}
	}
	officialClient.SetDeviceID(persisted.DeviceID)
	if persisted.OfficialAccessToken != "" {
		officialClient.SetAuth(persisted.OfficialAccessToken, persisted.OfficialRefreshToken, "")
	} else if savedServer == officialURL && persisted.AccessToken != "" {
		officialClient.SetAuth(persisted.AccessToken, persisted.RefreshToken, "")
	}
	if officialClient.AccessToken() == "" {
		persisted = sdk.PersistentState{}
	}
	activeClient := officialClient.ForChannel("")
	if savedServer == officialURL {
		activeClient = officialClient.ForChannel(persisted.ChannelID)
	} else if persisted.ActiveEntryID != "" {
		for _, entry := range persisted.Channels {
			if entry.ID == persisted.ActiveEntryID && entry.HostMode == "selfhost" && entry.ServerURL == savedServer && entry.ChannelID == persisted.ChannelID && entry.AccessToken != "" && savedServer != "" {
				activeClient = selfHostClient(entry, officialClient.DeviceID())
				break
			}
		}
		if activeClient.BaseURL() == officialURL {
			persisted.ActiveEntryID, persisted.LastConvID = "", ""
		}
	}
	cacheDir := opts.CacheDir
	if cacheDir == "" && opts.StatePath == "memory" {
		cacheDir = filepath.Join(os.TempDir(), fmt.Sprintf("denv-mem-%d", time.Now().UnixNano()))
	}

	m := &AppModel{
		officialURL:         officialURL,
		officialClient:      officialClient,
		activeClient:        activeClient,
		statePath:           opts.StatePath,
		postToUI:            post,
		openURL:             opts.OpenURL,
		pickFiles:           opts.PickFiles,
		windowControls:      opts.Window,
		cacheDir:            cacheDir,
		localStore:          core.NewLocalStore(cacheDir),
		chatScroll:          ui.NewScrollState(),
		queuedReads:         make(map[string]readRequest),
		approvalBusy:        make(map[string]bool),
		decisions:           make(map[string]string),
		reacting:            make(map[string]bool),
		selfSessions:        make(map[string]*sdk.Client),
		bitmaps:             make(map[string]*ui.Bitmap),
		bgCtx:               ctx,
		bgCancel:            cancel,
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
		ComposerInput:       ui.NewSignal(""),
		QuickTaskInput:      ui.NewSignal(""),
		SearchInput:         ui.NewSignal(""),
		MsgSearchInput:      ui.NewSignal(""),
		review:              ui.NewSignal[*reviewDialog](nil),
		newGroup:            ui.NewSignal[*groupDraft](nil),
		conversationOptions: ui.NewSignal(""),
		preferenceBusy:      make(map[string]preferenceRequest),

		ThreadReplyInput:   ui.NewSignal(""),
		ChannelNameInput:   ui.NewSignal(""),
		ChannelAvatarInput: ui.NewSignal(""),
		JoinSelfHostURL:    ui.NewSignal(""),
		JoinSelfHostInvite: ui.NewSignal(""),
		TypingByConv:       make(map[string]map[string]time.Time),
		ShellState:         tinadecui.NewShellState("messages"),
		ThemeMode:          theme,
		MobileMode:         isMobile,
		mobilePreview:      isMobile,
		MobileTab:          "messages",
		StageMode:          "chat",
		BoardColMobile:     "queue",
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

	m.workspaceCtx, m.stopWorkspace = context.WithCancel(ctx)
	m.bindRefresh(officialClient, "")
	if activeClient.BaseURL() != officialURL {
		m.selfSessions[m.ActiveEntryID] = activeClient
		m.bindRefresh(activeClient, m.ActiveEntryID)
	}
	m.syncShellSignalsLocked()
	m.rebuildWireLocked()
	return m
}

func (m *AppModel) rebuildWireLocked() {
	if m.wire != nil {
		m.wire.Stop()
	}
	client := m.activeClient
	m.wire = sdk.NewWireClient(client, func(ev sdk.WireEvent) {
		m.onClient(client, func() { m.handleWireEvent(ev) })
	}, func(connected bool) {
		m.onClient(client, func() { m.handleWireStatus(connected) })
	})
	m.wire.SetSubscriptionsProvider(func() []protocol.ConversationSyncCursor {
		var subs []protocol.ConversationSyncCursor
		m.onClient(client, func() {
			subs = make([]protocol.ConversationSyncCursor, 0, len(m.Conversations))
			for _, conv := range m.Conversations {
				if !sdk.IsGlobalDMID(conv.ID) {
					subs = append(subs, protocol.ConversationSyncCursor{ConversationID: conv.ID, AfterSeq: conv.LastSeq})
				}
			}
		})
		return subs
	})
}

func (m *AppModel) handleWireStatus(connected bool) {
	if !connected {
		m.refreshOnConnect = true
		m.roleFromWire = false
	}
	if m.WSConnected == connected {
		return
	}
	m.WSConnected = connected
	if connected && m.refreshOnConnect {
		m.refreshOnConnect = false
		m.requestConversationRefresh()
	}
	m.bumpLocked()
}

func (m *AppModel) handleWireEvent(ev sdk.WireEvent) {
	switch ev.Op {
	case protocol.WireOpCtrlHelloOk:
		var hello protocol.CtrlHelloOkPayload
		if json.Unmarshal(ev.Data, &hello) != nil || hello.ChannelID == nil || *hello.ChannelID == "" || *hello.ChannelID != m.activeClient.ChannelID() || !hello.EffectiveRole.Valid() || m.SelfUser == nil || hello.User.ID != m.SelfUser.ID {
			return
		}
		m.BaseRole, m.roleFromWire = string(hello.EffectiveRole), true
		if p := hello.QuotaState; p.ChannelID == *hello.ChannelID && p.State == protocol.LicenseStateReadonlyExpired {
			m.setChannelReadOnly(true)
		}
		m.reconcileGroupRole()
		m.bumpLocked()
	case protocol.WireOpIMEvent, "message.updated":
		var event protocol.ImEventPayload
		if json.Unmarshal(ev.Data, &event) != nil || (event.ChannelID != nil && *event.ChannelID != m.activeClient.ChannelID()) {
			return
		}
		if event.Reaction != nil {
			m.applyReaction(event.ConversationID, *event.Reaction)
			return
		}
		msg := event.Message
		if msg == nil {
			msg = &protocol.MessageDto{}
			if json.Unmarshal(ev.Data, msg) != nil || msg.ID == "" {
				return
			}
		}
		if sdk.IsGlobalDMID(msg.ConversationID) &&
			((event.ChannelID != nil && *event.ChannelID != "") || msg.ChannelID != "" || (event.ConversationID != "" && event.ConversationID != msg.ConversationID)) {
			return
		}
		if msg.ChannelID != "" && msg.ChannelID != m.activeClient.ChannelID() {
			return
		}
		if m.deletedConversations[msg.ConversationID] {
			return
		}
		if m.conversation(msg.ConversationID) == nil {
			m.localStore.ConfirmHiddenSend(msg)
			m.requestConversationRefresh()
			return
		}
		if msg.ReplyToID == nil && sdk.IsGlobalDMID(msg.ConversationID) {
			var reply string
			if json.Unmarshal(msg.PayloadJSON["reply_to_id"], &reply) == nil && reply != "" {
				msg.ReplyToID = &reply
			}
		}
		m.upsertMessageLocked(*msg)
		m.bumpLocked()
		if m.SelfUser != nil && msg.SenderID != m.SelfUser.ID && !sdk.IsGlobalDMID(msg.ConversationID) &&
			(msg.ReplyToID != nil || msg.ThreadRootID != nil || msg.PayloadJSON["mentions"] != nil || strings.Contains(msg.BodyText, "@")) {
			m.invalidateInbox()
		}
		if m.SelfUser != nil && msg.SenderID != m.SelfUser.ID && !sdk.IsGlobalDMID(msg.ConversationID) && m.readable(msg.ConversationID) {
			m.queueRead(msg.ConversationID, msg.Seq)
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
	case "conversation.members_changed", "conversation.membership_removed":
		var change struct {
			ChannelID      string `json:"channel_id"`
			ConversationID string `json:"conversation_id"`
			UserID         string `json:"user_id"`
		}
		if json.Unmarshal(ev.Data, &change) != nil || change.ChannelID != m.activeClient.ChannelID() || change.ConversationID == "" || m.deletedConversations[change.ConversationID] {
			return
		}
		id := change.ConversationID
		if ev.Op == "conversation.membership_removed" {
			if change.UserID != "" && (m.SelfUser == nil || change.UserID != m.SelfUser.ID) {
				return
			}
			// A refresh can be busy on the leave confirmation screen. Only a
			// successful leave request proves this device chose to discard drafts.
			m.removeConversation(id, false, false)
			m.requestConversationRefresh()
			return
		}
		// An in-flight snapshot may predate our re-invitation even if this group is still listed.
		if m.listLoading || m.conversation(id) == nil {
			m.requestConversationRefresh()
		}
		if g := m.newGroup.Peek(); g != nil && g.id == id {
			m.loadGroupMembers(g)
		}
	case "conversation.preference":
		var pref struct {
			ChannelID      string `json:"channel_id"`
			ConversationID string `json:"conversation_id"`
			UserID         string `json:"user_id"`
			Pinned         *bool  `json:"pinned"`
			Preference     string `json:"preference"`
		}
		if json.Unmarshal(ev.Data, &pref) != nil || m.SelfUser == nil || pref.UserID != m.SelfUser.ID || pref.ChannelID != m.activeClient.ChannelID() {
			return
		}
		if pref.Pinned != nil {
			m.applyPreference(pref.ConversationID, conversationPin, *pref.Pinned, "")
		} else if pref.Preference == "muted" || pref.Preference == "mentions" || pref.Preference == "all" {
			m.applyPreference(pref.ConversationID, conversationNotifications, false, pref.Preference)
		}
	case "conversation.deleted":
		var event struct {
			ChannelID      string `json:"channel_id"`
			ConversationID string `json:"conversation_id"`
		}
		if json.Unmarshal(ev.Data, &event) != nil || event.ChannelID == "" || event.ChannelID != m.activeClient.ChannelID() {
			return
		}
		m.removeConversation(event.ConversationID, true, true)
	case "conversation.updated", "conversation.created":
		var payload struct {
			sdk.ConversationDetail
			Conversation *sdk.ConversationDetail `json:"conversation"`
		}
		if json.Unmarshal(ev.Data, &payload) != nil {
			return
		}
		detail := &payload.ConversationDetail
		if payload.Conversation != nil {
			detail = payload.Conversation
		}
		conv := detail.ConversationDto
		if conv.ID == "" || sdk.IsGlobalDMID(conv.ID) || m.deletedConversations[conv.ID] || (conv.ChannelID != "" && conv.ChannelID != m.activeClient.ChannelID()) {
			return
		}
		if current := m.conversation(conv.ID); current != nil && conv.UpdatedAt != 0 && conv.UpdatedAt < current.UpdatedAt {
			return
		}
		if detail.Archived {
			m.removeConversation(conv.ID, false, false)
			return
		}
		if m.listEdits[conv.ID]&conversationHidden != 0 || (ev.Op == "conversation.updated" && m.conversation(conv.ID) == nil) {
			// Only a fresh authorized list can restore a hidden conversation and our preferences.
			m.requestConversationRefresh()
			return
		}
		if g := m.newGroup.Peek(); g != nil && g.id == conv.ID {
			g.setProfile(conv.Title, detail.Topic)
		}
		if current := m.conversation(conv.ID); current != nil {
			current.Title, current.AvatarURL, current.Visibility = conv.Title, conv.AvatarURL, conv.Visibility
			current.UpdatedAt = max(current.UpdatedAt, conv.UpdatedAt)
			if conv.LastSeq >= current.LastSeq {
				current.LastSeq, current.LastMessageAt, current.LastPreviewText = conv.LastSeq, conv.LastMessageAt, conv.LastPreviewText
			}
		} else {
			// Legacy broadcasts carried the actor's cursor and preferences.
			conv.ReadSeq, conv.MentionUnread, conv.Pinned, conv.Muted, conv.NotificationPref = 0, 0, false, false, nil
			m.Conversations = append(m.Conversations, conv)
			m.noteConversationChange(conv.ID, conversationCreated)
		}
		m.noteConversationChange(conv.ID, conversationMetadata)
		m.sortConversations()
		m.localStore.SaveConversations(m.Conversations)
		m.bumpLocked()
	case protocol.WireOpSignalTyping, protocol.WireOpTypingUpdate:
		var tp struct {
			ConversationID string `json:"conversation_id"`
			UserID         string `json:"user_id"`
			Typing         *bool  `json:"typing,omitempty"`
		}
		if json.Unmarshal(ev.Data, &tp) == nil && m.conversation(tp.ConversationID) != nil && tp.UserID != "" {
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
					until := time.Now().Add(5 * time.Second)
					m.TypingByConv[tp.ConversationID][tp.UserID] = until
					m.expireTyping(tp.ConversationID, tp.UserID, until)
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
	case protocol.WireOpIMReadACK, protocol.WireOpReadACKSync:
		var ack struct {
			protocol.ImReadAckPayload
			LastReadSeq int64 `json:"last_read_seq"`
		}
		if json.Unmarshal(ev.Data, &ack) != nil || m.SelfUser == nil || (ack.UserID != nil && *ack.UserID != m.SelfUser.ID) {
			return
		}
		if ev.Op == protocol.WireOpReadACKSync {
			m.advanceRead(ack.ConversationID, ack.LastReadSeq)
		} else if ack.UserID != nil {
			m.advanceRead(ack.ConversationID, ack.ReadSeq)
		}
	case protocol.WireOpExecApprovalRequested:
		var req protocol.ExecApprovalRequestedPayload
		if json.Unmarshal(ev.Data, &req) == nil && req.ChannelID == m.activeClient.ChannelID() {
			m.invalidateInbox()
		}
	case protocol.WireOpExecWorkUpdated:
		m.RefreshBoardAsync()
		m.invalidateInbox()
	default:
		if strings.Contains(ev.Op, "message") {
			m.RefreshActiveMessagesAsync()
		} else if strings.Contains(ev.Op, "work") {
			m.RefreshBoardAsync()
		}
	}
}

func (m *AppModel) applyChannelUpdateLocked(ch protocol.ChannelDto) {
	if ch.ID != m.activeClient.ChannelID() {
		return
	}
	m.ActiveChannel = &ch
	avatar := ""
	if ch.AvatarURL != nil {
		avatar = strings.TrimSpace(*ch.AvatarURL)
	}
	for i := range m.JoinedChannels {
		if m.JoinedChannels[i].ID == m.ActiveEntryID {
			if ch.Name != "" {
				m.JoinedChannels[i].Name = ch.Name
			}
			m.JoinedChannels[i].AvatarURL = avatar
		}
	}
	if m.activeClient.BaseURL() != m.officialURL {
		return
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

// SetWindowControls attaches native window control callbacks once mygo.NewWindow returns.
func (m *AppModel) SetWindowControls(wc *WindowControls) {
	m.windowControls = wc
	m.Bump()
}

// Close releases background WebSocket and pending OAuth listeners.
func (m *AppModel) Close() {
	m.saveDraft()
	m.saveThreadDraft()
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
		return fmt.Sprintf("m:%s:%v:%s:%s:%t:%s", m.MobileTab, m.MobileInChat, m.StageMode, m.ActiveConvID, m.ActiveThreadRoot != nil, m.ActiveEntryID)
	}
	return fmt.Sprintf("d:%s:%s:%s:%s", m.ShellState.ActiveSection, m.StageMode, m.ActiveConvID, m.ActiveEntryID)
}

func (m *AppModel) syncShellSignalsLocked() {
	if d := m.review.Peek(); d != nil && (m.ShellState.ActiveSection != "inbox" || !m.mayReview(d.item)) {
		m.closeReview()
	}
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
	officialAccess, officialRefresh := m.officialClient.AuthTokens()
	access, refresh := officialAccess, officialRefresh
	if m.activeClient.BaseURL() != m.officialURL {
		access, refresh = m.activeClient.AuthTokens()
	}
	st := sdk.PersistentState{
		DeviceID:             m.officialClient.DeviceID(),
		OfficialURL:          m.officialURL,
		OfficialAccessToken:  officialAccess,
		OfficialRefreshToken: officialRefresh,
		ServerURL:            m.activeClient.BaseURL(),
		AccessToken:          access,
		RefreshToken:         refresh,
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
	if err := sdk.SaveState(m.statePath, st); err != nil {
		m.ErrorMessage = "无法保存登录状态: " + err.Error()
	}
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
	m.StatusMessage = ""
	m.bumpLocked()

	m.openExternalURL(c, sess.StartURL)

	go func() {
		defer cancel()
		m.waitForGitHubLogin(ctx, sess)
	}()
}

func (m *AppModel) waitForGitHubLogin(ctx context.Context, sess *sdk.LoopbackAuthSession) {
	code, err := sess.WaitForCode(ctx)
	if err == nil {
		err = m.CompleteOfficialGitHubCodeSync(ctx, code)
	}
	if ctx.Err() == context.Canceled {
		return
	}
	m.post(func() {
		if sess != m.authSess {
			return
		}
		m.authSess, m.authCancel = nil, nil
		if err != nil && m.AuthPending {
			m.AuthPending, m.AuthPendingURL, m.StatusMessage = false, "", ""
			m.ErrorMessage = "GitHub 授权未完成，请重新登录"
			if ctx.Err() == context.DeadlineExceeded {
				m.ErrorMessage = "GitHub 登录超时，请重新登录"
			}
			m.bumpLocked()
		}
		if err == nil && m.Authenticated && m.windowControls != nil && m.windowControls.Focus != nil {
			m.windowControls.Focus()
		}
	})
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
	ID   string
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
		WebMimeType string `json:"mimeType"`
		URL         string `json:"url"`
		DownloadURL string `json:"download_url"`
	}
	if json.Unmarshal(raw, &list) != nil {
		var ids []string
		if json.Unmarshal(raw, &ids) != nil {
			return nil
		}
		out := make([]AttachmentSummary, 0, len(ids))
		for _, id := range ids {
			if id != "" {
				out = append(out, AttachmentSummary{ID: id, Name: "附件", URL: "/api/v1/media/attachments/" + url.PathEscape(id)})
			}
		}
		return out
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
		if id := strings.TrimSpace(a.ID); id != "" {
			u = "/api/v1/media/attachments/" + url.PathEscape(id)
		} else if u == "" {
			u = strings.TrimSpace(a.DownloadURL)
		}
		if a.MimeType == "" {
			a.MimeType = a.WebMimeType
		}
		out = append(out, AttachmentSummary{ID: a.ID, Name: name, Mime: a.MimeType, URL: u})
	}
	return out
}

// OutboxStatusFor returns the optimistic outbox record if msgID is a local pending/failed item.
func (m *AppModel) OutboxStatusFor(msgID string) (core.OutboxItem, bool) {
	if m.localStore == nil || !strings.HasPrefix(msgID, "local_") {
		return core.OutboxItem{}, false
	}
	return m.localStore.FindOutbox(m.ActiveConvID, msgID)
}

// DiscardOutboxMessage removes a failed optimistic message from the timeline.
func (m *AppModel) DiscardOutboxMessage(localID string) {
	if m.localStore == nil {
		return
	}
	m.Messages = m.localStore.DiscardOutbox(m.ActiveConvID, localID)
	if m.threadTarget == localID {
		m.threadTarget = ""
	}
	m.bumpLocked()
}

// BeginReply selects a message to quote in the next outgoing reply.
func (m *AppModel) BeginReply(msg protocol.MessageDto) {
	if m.conversationReadOnly(msg.ConversationID) || msg.ConversationID != m.ActiveConvID || IsMessageRecalled(msg) || strings.HasPrefix(msg.ID, "local_") {
		return
	}
	m.restoreDraft()
	m.ReplyToMessage = &msg
	m.bumpLocked()
}

// CancelReply clears any pending quoted reply.
func (m *AppModel) CancelReply() {
	m.ReplyToMessage = nil
	m.bumpLocked()
}

// BeginEdit loads an own message into the composer for inline editing.
func (m *AppModel) BeginEdit(msg protocol.MessageDto) {
	if !m.canEdit(msg) {
		return
	}
	if m.EditingMessage == nil {
		m.saveDraft()
		m.draftReply, m.ReplyToMessage = m.ReplyToMessage, nil
	} else if m.EditingMessage.ID == msg.ID {
		return
	}
	m.SendBusy = false
	m.EditingMessage = &msg
	m.ComposerInput.Set(msg.BodyText)
	m.bumpLocked()
}

func (m *AppModel) canEdit(msg protocol.MessageDto) bool {
	return !m.channelReadOnly && m.SelfUser != nil && msg.SenderID == m.SelfUser.ID && msg.ConversationID == m.ActiveConvID &&
		!sdk.IsGlobalDMID(msg.ConversationID) && !strings.HasPrefix(msg.ID, "local_") && !IsMessageRecalled(msg)
}

func (m *AppModel) restoreDraft() {
	if m.EditingMessage == nil {
		return
	}
	m.SendBusy, m.EditingMessage = false, nil
	m.ReplyToMessage, m.draftReply = m.draftReply, nil
	m.ComposerInput.Set(m.localStore.Draft(m.ActiveConvID))
}

// CancelEdit restores the unsent draft from before the edit.
func (m *AppModel) CancelEdit() {
	m.restoreDraft()
	m.bumpLocked()
}

// ToggleTheme switches between Monochrome Zinc Light and Dark modes.
func (m *AppModel) ToggleTheme() {
	m.ThemeMode = m.ThemeMode.Toggle()
	m.saveStateLocked()
	m.bumpLocked()
}

// ToggleMobilePreview switches between Desktop 3-Column Shell and Mobile Bottom-Tab Shell.
func (m *AppModel) ToggleMobilePreview() {
	follow := m.ActiveConvID != "" && m.readable(m.ActiveConvID)
	m.mobilePreview = !m.mobilePreview
	m.syncLayout()
	if follow {
		m.scrollToEnd()
	}
}

// A narrow desktop window uses the phone layout without changing the user's
// explicit preview preference or losing the selected workspace section.
func (m *AppModel) syncLayout() {
	mobile := m.narrow || m.mobilePreview
	if mobile == m.MobileMode {
		return
	}
	m.MobileMode = mobile
	m.MobileInChat = mobile && m.ShellState.ActiveSection == "messages" && (m.ActiveConvID != "" || m.SearchOpen)
	if m.ActiveThreadRoot != nil {
		if mobile && m.SearchOpen {
			m.closeThread()
		} else {
			if !mobile {
				m.ShellState.OpenInspector()
				m.contextView.anchor = m.contextView.target
			}
			if m.threadTarget == "" {
				m.threadTarget = m.contextView.target
			}
		}
	}
	if mobile {
		m.MobileTab = m.ShellState.ActiveSection
		if m.MobileTab == "channels" {
			m.MobileTab = "me"
		}
	}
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
		m.RefreshBoardAsync()
	case "inbox":
		m.ShellState.SelectSection("inbox")
		m.RefreshInboxAsync()
	case "contacts":
		m.ShellState.SelectSection("contacts")
	case "me":
		m.ShellState.SelectSection("channels")
	}
	m.bumpLocked()
}

func (m *AppModel) clearSessions() {
	m.officialClient.SetAuth("", "", "")
	for _, session := range m.selfSessions {
		session.SetAuth("", "", "")
	}
	clear(m.selfSessions)
}

// SignOut clears Official & Self-Host credentials, stops WebSocket, and returns to Official Landing.
func (m *AppModel) SignOut() {
	m.CancelGitHubLogin()
	m.resetWorkspace()
	deviceID := m.officialClient.DeviceID()
	m.clearSessions()
	m.officialClient = sdk.NewClient(m.officialURL)
	m.officialClient.SetDeviceID(deviceID)
	m.activeClient = m.officialClient.ForChannel("")
	m.Authenticated = false
	m.SelfUser = nil
	m.OfficialChannels = nil
	m.JoinedChannels = nil
	m.ActiveEntryID = ""
	m.JoinSelfHostURL.Set("")
	m.JoinSelfHostInvite.Set("")
	m.saveStateLocked()
	m.bumpLocked()
}

// ActiveConversation returns the currently selected conversation, if any.
func (m *AppModel) ActiveConversation() *protocol.ConversationDto {
	return m.conversation(m.ActiveConvID)
}

func (m *AppModel) conversation(id string) *protocol.ConversationDto {
	for i := range m.Conversations {
		if m.Conversations[i].ID == id {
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
	for i := range m.contextView.items {
		if m.contextView.items[i].ID == id {
			return &m.contextView.items[i]
		}
	}
	for i := range m.ThreadReplies {
		if m.ThreadReplies[i].ID == id {
			return &m.ThreadReplies[i]
		}
	}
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
	return msg.RecalledAt != nil || payloadBool(msg.PayloadJSON, "recalled") || payloadBool(msg.PayloadJSON, "deleted")
}

// IsMessageEdited reports whether msg has an edited_at marker.
func IsMessageEdited(msg protocol.MessageDto) bool {
	if msg.EditedAt != nil {
		return true
	}
	if msg.PayloadJSON == nil {
		return false
	}
	raw, ok := msg.PayloadJSON["edited_at"]
	return ok && len(raw) > 0 && string(raw) != "null"
}
