package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"
	"tinadec.dev/denv/go-sdk/core"
	"tinadec.dev/denv/go-sdk/protocol"
	"tinadec.dev/denv/go-sdk/sdk"
)

// Each activation gets a distinct client, even when revisiting the same channel.
// RunOnMain is synchronous. Only the UI thread may inspect or mutate the model.
func (m *AppModel) onClient(client *sdk.Client, fn func()) {
	m.post(func() {
		if client == m.activeClient && m.bgCtx.Err() == nil {
			fn()
		}
	})
}

func selfHostClient(entry sdk.SavedChannelEntry, device string) *sdk.Client {
	client := sdk.NewClient(entry.ServerURL)
	client.SetDeviceID(device)
	client.SetAuth(entry.AccessToken, entry.RefreshToken, entry.ChannelID)
	return client
}

func (m *AppModel) bindRefresh(client *sdk.Client, entryID string) {
	client.OnRefresh(func() {
		m.post(func() {
			if entryID == "" {
				if client != m.officialClient {
					return
				}
			} else {
				if m.selfSessions[entryID] != client {
					return
				}
				for i := range m.JoinedChannels {
					if m.JoinedChannels[i].ID == entryID {
						m.JoinedChannels[i].AccessToken, m.JoinedChannels[i].RefreshToken = client.AuthTokens()
						break
					}
				}
			}
			m.saveStateLocked()
		})
	})
}

const readonlyNotice = "频道许可已过期，当前只读"

func (m *AppModel) conversationReadOnly(id string) bool {
	return m.channelReadOnly && !sdk.IsGlobalDMID(id)
}

// A new expiry invalidates older in-flight channel reads, even when already
// locked. Only a subsequent channel read can lift the lock: the handshake
// may fall back to an active free policy when a lookup fails.
func (m *AppModel) setChannelReadOnly(expired bool) {
	if !expired && !m.channelReadOnly {
		return
	}
	m.policyRev++
	if m.channelReadOnly == expired {
		return
	}
	m.channelReadOnly = expired
	if expired {
		m.DragOverChat.Set(false)
		for _, transfer := range m.fileTransfers {
			transfer.cancel()
		}
		if _, staging := m.fileTransfers[m.ActiveConvID]; staging {
			m.Messages = m.localStore.GetMessages(m.ActiveConvID)
		}
		clear(m.fileTransfers)
	}
	if err := m.localStore.SetReadonlyExpired(expired); err != nil {
		m.ErrorMessage = "频道状态未能保存到本机：" + err.Error()
	}
}

func isReadonlyExpired(err error) bool {
	var problem *sdk.APIError
	return errors.As(err, &problem) && problem.StatusCode == http.StatusForbidden && problem.Code == string(protocol.LicenseStateReadonlyExpired)
}

func (m *AppModel) noteWriteFailure(rev uint64, err error) {
	if rev == m.policyRev && isReadonlyExpired(err) && m.activeClient.ChannelID() != "" {
		m.setChannelReadOnly(true)
	}
}

func (m *AppModel) hydrateWorkspace() {
	if m.SelfUser == nil || m.SelfUser.ID == "" {
		return
	}
	scope := m.scopeKeyLocked()
	m.mediaCache = core.NewScopedMediaCache(m.cacheDir, scope, m.activeClient.ChannelID())
	snap := m.localStore.SwitchScope(scope)
	m.channelReadOnly = snap.ReadonlyExpired
	m.Conversations, m.Members, m.Agents, m.WorkItems = snap.Conversations, snap.Members, snap.Agents, snap.WorkItems
	for i := range m.Conversations {
		c := &m.Conversations[i]
		// Old snapshots may predate the server's cursor bounds.
		c.ReadSeq = min(c.ReadSeq, c.LastSeq)
		m.includeConfirmedSends(c)
	}
	if m.ActiveConvID != "" {
		m.Messages = m.localStore.GetMessages(m.ActiveConvID)
		m.ComposerInput.Set(m.localStore.Draft(m.ActiveConvID))
		m.scrollToEnd()
	}
}

func (m *AppModel) resetWorkspace() {
	m.saveDraft()
	m.stopWorkspace()
	clear(m.fileTransfers)
	m.workspaceCtx, m.stopWorkspace = context.WithCancel(m.bgCtx)
	if m.wire != nil {
		m.wire.Stop()
	}
	m.workspaceRev++
	m.inboxRev++
	m.WSConnected, m.JoinBusy = false, false
	m.BaseRole, m.StatusMessage, m.ErrorMessage = "", "", ""
	m.roleFromWire = false
	m.channelReadOnly = false
	m.policyRev++
	m.ActiveChannel, m.Spaces, m.Conversations = nil, nil, nil
	m.Members, m.Agents, m.InboxItems = nil, nil, nil
	m.InboxUnreadCount = 0
	m.inboxBusy, m.creatingConversation = false, false
	m.inboxCursor, m.inboxErr = "", ""
	m.inboxFilter, m.inboxCounts = inboxFilter{}, nil
	m.inboxPaged, m.inboxChanged = false, false
	clear(m.decisions)
	clear(m.reacting)
	if g := m.newGroup.Peek(); g != nil {
		g.busy.Set(false)
	}
	m.newGroup.Set(nil)
	m.conversationOptions.Set("")
	clear(m.preferenceBusy)
	m.listEdits = nil
	m.listLoading, m.listRefreshPending, m.refreshOnConnect = false, false, false
	m.deletedConversations = nil
	clear(m.TypingByConv)
	clear(m.queuedReads)
	clear(m.approvalBusy)
	m.QuickSwitcherOpen.Set(false)
	m.CloseLightbox()
	m.ShellState.CloseInspector()
	m.ShellState.SelectSection("messages")
	m.MobileTab, m.MobileInChat, m.StageMode = "messages", false, "chat"
	m.resetBoardLocked()
	m.resetConversation()
	for _, input := range []*ui.Signal[string]{m.SearchInput, m.MsgSearchInput, m.ChannelNameInput, m.ChannelAvatarInput, m.QuickSwitcherQuery, m.ToastText} {
		input.Set("")
	}
	m.mediaCache = nil
	clear(m.bitmaps)
	m.localStore.SwitchScope("")
}

func (m *AppModel) activateChannelEntryLocked(entry sdk.SavedChannelEntry) {
	m.resetWorkspace()
	m.ActiveEntryID = entry.ID
	if entry.HostMode == "selfhost" {
		client := m.selfSessions[entry.ID]
		if client == nil {
			client = selfHostClient(entry, m.officialClient.DeviceID())
			m.selfSessions[entry.ID] = client
			m.bindRefresh(client, entry.ID)
		}
		m.activeClient = client.ForChannel(entry.ChannelID)
	} else {
		m.activeClient = m.officialClient.ForChannel(entry.ChannelID)
	}
	m.hydrateWorkspace()
	m.rebuildWireLocked()
}

func (m *AppModel) connectWorkspace() {
	m.saveStateLocked()
	m.bumpLocked()
	if m.activeClient.ChannelID() != "" {
		m.wire.Start(m.workspaceCtx)
	}
	if m.activeClient.BaseURL() != m.officialURL {
		// Refresh the switcher independently from the self-host's data.
		hub, client, parent := m.officialClient, m.activeClient, m.workspaceCtx
		go func() {
			ctx, cancel := context.WithTimeout(parent, 12*time.Second)
			defer cancel()
			channels, err := hub.ListOfficialMyChannels(ctx)
			if err != nil {
				return
			}
			m.onClient(client, func() {
				m.reconcileChannels(channels)
				m.saveStateLocked()
				m.bumpLocked()
			})
		}()
	}
}

func (m *AppModel) SwitchChannelEntry(entry sdk.SavedChannelEntry) {
	// A menu may have been opened before a token rotation or membership change.
	for _, current := range m.JoinedChannels {
		if current.ID != entry.ID {
			continue
		}
		if current.ID != m.ActiveEntryID {
			m.activateChannelEntryLocked(current)
			m.connectWorkspace()
		} else {
			m.MobileInChat, m.MobileTab, m.StageMode = false, "messages", "chat"
			m.ShellState.SelectSection("messages")
			m.bumpLocked()
		}
		m.RefreshWorkspaceAsync()
		return
	}
}

func (m *AppModel) Bootstrap() {
	hub := m.officialClient
	if hub.AccessToken() == "" {
		return
	}
	m.hydrateWorkspace()
	// A previously authorized self-host does not depend on the cloud
	// directory being online. A real 401 from the Hub still ends the login.
	var restored *sdk.Client
	if m.SelfUser != nil && m.activeClient.BaseURL() != m.officialURL {
		restored = m.activeClient
		m.Authenticated = true
		m.connectWorkspace()
		m.RefreshWorkspaceAsync()
	} else if len(m.Conversations) > 0 {
		m.Authenticated = true
		m.bumpLocked()
	}
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 12*time.Second)
		defer cancel()
		me, err := hub.GetMe(ctx)
		m.post(func() {
			if m.officialClient != hub || m.bgCtx.Err() != nil {
				return
			}
			if err != nil {
				var problem *sdk.APIError
				if errors.As(err, &problem) && problem.StatusCode == http.StatusUnauthorized {
					m.SignOut()
					m.ErrorMessage = "官方会话已过期，请重新登录"
				} else {
					m.ErrorMessage = "暂时无法连接官方中心，请检查网络后重试"
					if restored == nil && m.Authenticated && m.activeClient.ChannelID() != "" {
						m.refreshOnConnect = true
						m.wire.Start(m.workspaceCtx)
					}
				}
				m.bumpLocked()
				return
			}
			if me.User.ID == "" || (m.SelfUser != nil && me.User.ID != m.SelfUser.ID) {
				m.SignOut()
				return
			}
			m.SelfUser, m.Authenticated, m.ErrorMessage = &me.User, true, ""
			if m.mediaCache == nil {
				m.hydrateWorkspace()
			}
			if restored == m.activeClient {
				m.saveStateLocked()
				m.bumpLocked()
				return
			}
			m.connectWorkspace()
			m.RefreshWorkspaceAsync()
		})
	}()
}

func (m *AppModel) CompleteOfficialGitHubCodeSync(ctx context.Context, code string) error {
	var previous *sdk.Client
	m.post(func() { previous = m.officialClient })
	if previous == nil {
		return context.Canceled
	}
	// Exchange on an isolated session: cancelled browser attempts cannot revive a login.
	hub := sdk.NewClient(m.officialURL)
	hub.SetDeviceID(previous.DeviceID())
	ex, err := hub.ExchangeDesktopLoginCode(ctx, code)
	var me *sdk.AuthMeResponse
	if err == nil {
		me, err = hub.GetMe(ctx)
		if err == nil && (me.User.ID == "" || (ex.User != nil && ex.User.ID != "" && ex.User.ID != me.User.ID)) {
			err = errors.New("官方会话身份不匹配，请重新登录")
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	accepted := false
	m.post(func() {
		if ctx.Err() != nil || m.officialClient != previous {
			return
		}
		m.AuthPending, m.AuthPendingURL, m.StatusMessage = false, "", ""
		if err != nil {
			m.ErrorMessage = "登录失败: " + err.Error()
			m.bumpLocked()
			return
		}
		m.clearSessions()
		m.officialClient = hub
		m.bindRefresh(hub, "")
		m.SelfUser, m.Authenticated = &me.User, true
		m.JoinedChannels, m.OfficialChannels = nil, nil
		m.activateChannelEntryLocked(sdk.SavedChannelEntry{ChannelID: me.ChannelID})
		if me.ChannelID != "" {
			m.BaseRole = me.BaseRole
		}
		m.StatusMessage = "已通过 GitHub 官方身份登录"
		m.connectWorkspace()
		accepted = true
	})
	if err != nil {
		return err
	}
	if !accepted {
		return context.Canceled
	}
	m.RefreshWorkspaceSync(ctx)
	return nil
}

func (m *AppModel) JoinSelfHostViaOfficialSync(ctx context.Context) error {
	var rawURL, invite string
	var hub, active *sdk.Client
	m.post(func() {
		if m.JoinBusy {
			return
		}
		hub, active = m.officialClient, m.activeClient
		rawURL, invite = strings.TrimSpace(m.JoinSelfHostURL.Peek()), strings.TrimSpace(m.JoinSelfHostInvite.Peek())
		m.JoinBusy, m.ErrorMessage, m.StatusMessage = true, "", "正在申请官方授权…"
		m.bumpLocked()
	})
	if hub == nil {
		return context.Canceled
	}
	joined, err := hub.JoinSelfHostViaOfficial(ctx, hub, rawURL, invite)
	activated, accepted := false, false
	m.onClient(active, func() {
		accepted = true
		m.JoinBusy, m.StatusMessage = false, ""
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if err != nil {
			m.ErrorMessage = err.Error()
		} else if joined.Pending {
			m.StatusMessage = fmt.Sprintf("已向「%s」提交申请，等待管理员批准", joined.ChannelName)
		} else {
			entry := sdk.SavedChannelEntry{ID: "selfhost:" + joined.ServerURL + ":" + joined.ChannelID, Name: joined.ChannelName, AvatarURL: joined.AvatarURL, HostMode: "selfhost", ServerURL: joined.ServerURL, ChannelID: joined.ChannelID, SpaceID: joined.SpaceID, AccessToken: joined.AccessToken, RefreshToken: joined.RefreshToken}
			if old := m.selfSessions[entry.ID]; old != nil {
				old.SetAuth("", "", "")
			}
			delete(m.selfSessions, entry.ID)
			kept := m.JoinedChannels[:0]
			for _, existing := range m.JoinedChannels {
				if existing.ID != entry.ID {
					kept = append(kept, existing)
				}
			}
			m.JoinedChannels = append(kept, entry)
			m.activateChannelEntryLocked(entry)
			m.JoinSelfHostURL.Set("")
			m.JoinSelfHostInvite.Set("")
			m.StatusMessage = fmt.Sprintf("已接入自部署频道「%s」", entry.Name)
			m.connectWorkspace()
			activated = true
		}
		if !activated {
			m.bumpLocked()
		}
	})
	if !accepted {
		return context.Canceled
	}
	if activated {
		m.RefreshWorkspaceSync(ctx)
	}
	return err
}

func (m *AppModel) JoinSelfHostViaOfficialAsync() {
	if m.JoinBusy {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(m.bgCtx, 25*time.Second)
		defer cancel()
		_ = m.JoinSelfHostViaOfficialSync(ctx)
	}()
}

// reconcileChannels replaces only official membership. Local handoff records
// have an independent lifecycle, including when the cloud directory is empty.
func (m *AppModel) reconcileChannels(channels []sdk.OfficialChannelSummary) {
	m.OfficialChannels = channels
	entries := make([]sdk.SavedChannelEntry, 0, len(channels))
	var selected sdk.SavedChannelEntry
	for _, ch := range channels {
		entry := sdk.SavedChannelEntry{ID: "official:" + ch.ID, ChannelID: ch.ID, Name: ch.Name, AvatarURL: ch.AvatarURL, SpaceID: ch.SpaceID, HostMode: "official", ServerURL: m.officialURL}
		entries = append(entries, entry)
		if ch.ID == m.activeClient.ChannelID() {
			selected = entry
		}
	}
	for _, e := range m.JoinedChannels {
		if e.HostMode == "selfhost" && e.AccessToken != "" {
			entries = append(entries, e)
		}
	}
	m.JoinedChannels = entries
	if m.activeClient.BaseURL() != m.officialURL {
		return
	}
	if selected.ID == "" && len(channels) > 0 {
		selected = entries[0]
	}
	if selected.ChannelID != m.activeClient.ChannelID() {
		m.activateChannelEntryLocked(selected)
		m.connectWorkspace()
	} else {
		m.ActiveEntryID = selected.ID
	}
}

// Coalesce wire events while an authoritative list is still in flight.
func (m *AppModel) requestConversationRefresh() {
	if m.listLoading {
		m.listRefreshPending = true
		return
	}
	m.RefreshWorkspaceAsync()
}

func (m *AppModel) RefreshWorkspaceAsync() {
	parent := m.workspaceCtx
	go func() {
		ctx, cancel := context.WithTimeout(parent, 18*time.Second)
		defer cancel()
		m.RefreshWorkspaceSync(ctx)
	}()
}

func (m *AppModel) RefreshWorkspaceSync(ctx context.Context) {
	var hub, client *sdk.Client
	var request uint64
	m.post(func() {
		if !m.Authenticated || ctx.Err() != nil {
			return
		}
		m.workspaceRev++
		request, hub, client = m.workspaceRev, m.officialClient, m.activeClient
		m.listLoading, m.listRefreshPending = false, false
	})
	if hub == nil {
		return
	}
	var channels []sdk.OfficialChannelSummary
	var dirErr error
	cloud := client.BaseURL() == hub.BaseURL()
	if cloud {
		channels, dirErr = hub.ListOfficialMyChannels(ctx)
	}
	var userID string
	var inboxRev uint64
	var filter inboxFilter
	var boardRev, policyRev uint64
	ready := false
	m.onClient(client, func() {
		if request != m.workspaceRev || ctx.Err() != nil {
			return
		}
		if cloud && dirErr == nil {
			m.reconcileChannels(channels)
			if client != m.activeClient && ctx.Err() != nil {
				m.RefreshWorkspaceAsync()
				return
			}
			client, request = m.activeClient, m.workspaceRev
		} else if client.ChannelID() == "" {
			m.ErrorMessage = "无法获取官方频道: " + dirErr.Error()
		}
		if m.SelfUser != nil {
			userID = m.SelfUser.ID
		}
		inboxRev, boardRev = m.inboxRev, m.boardRevision()
		policyRev = m.policyRev
		clear(m.listEdits)
		m.listLoading = client.ChannelID() != ""
		filter = m.inboxFilter
		m.bumpLocked()
		ready = true
	})
	if !ready {
		return
	}
	var wg sync.WaitGroup
	var me *sdk.AuthMeResponse
	var chanResp *protocol.ChannelGetResponse
	var spaces []sdk.SpaceSummary
	var convs, dms []protocol.ConversationDto
	var convErr, dmErr, workErr error
	var inbox *sdk.InboxResponse
	var members []sdk.DirectoryMember
	var agents []protocol.AgentProfileDto
	var workViews *protocol.WorkViewsQueryResponse
	wg.Go(func() { dms, dmErr = client.ListGlobalDMs(ctx, userID) })
	if client.ChannelID() != "" {
		wg.Go(func() { me, _ = client.GetMe(ctx) })
		wg.Go(func() { chanResp, _ = client.GetChannel(ctx) })
		wg.Go(func() { spaces, _ = client.ListSpaces(ctx) })
		wg.Go(func() { convs, convErr = client.ListConversations(ctx) })
		wg.Go(func() { inbox, _ = client.ListInbox(ctx, filter.category(), filter.unread, 50, "") })
		wg.Go(func() { members, _ = client.ListDirectoryMembers(ctx, "") })
		wg.Go(func() { agents, _ = client.ListAgents(ctx) })
		wg.Go(func() { workViews, workErr = client.QueryWorkViews(ctx) })
	}
	wg.Wait()
	var convID string
	var missing []string
	m.onClient(client, func() {
		if request != m.workspaceRev {
			return
		}
		m.listLoading = false
		if m.listRefreshPending {
			m.listRefreshPending = false
			m.RefreshWorkspaceAsync()
		}
		if ctx.Err() != nil {
			return
		}
		if !m.roleFromWire && client.ChannelID() != "" {
			if me != nil && me.ChannelID == client.ChannelID() && me.User.ID == userID {
				m.BaseRole = me.BaseRole
			} else {
				for _, member := range members {
					if member.UserID == userID && member.ChannelID == client.ChannelID() {
						m.BaseRole = member.BaseRole
						break
					}
				}
			}
			m.reconcileGroupRole()
		}
		if chanResp != nil && chanResp.Channel.ID == client.ChannelID() && client.ChannelID() != "" {
			m.applyChannelUpdateLocked(chanResp.Channel)
			if p := chanResp.Policy; policyRev == m.policyRev && p.ChannelID == chanResp.Channel.ID && p.State.Valid() {
				m.setChannelReadOnly(p.State == protocol.LicenseStateReadonlyExpired)
			}
			if m.ChannelNameInput.Peek() == "" {
				m.ChannelNameInput.Set(chanResp.Channel.Name)
			}
			if m.ChannelAvatarInput.Peek() == "" && chanResp.Channel.AvatarURL != nil {
				m.ChannelAvatarInput.Set(*chanResp.Channel.AvatarURL)
			}
		}
		if spaces != nil {
			m.Spaces = spaces
		}
		if members != nil {
			m.Members = members
		}
		if agents != nil {
			m.Agents = agents
		}
		if client.ChannelID() != "" {
			m.applyBoardSnapshotLocked(client, boardRev, workViews, workErr)
		}
		if inbox != nil && m.inboxRev == inboxRev && !m.inboxBusy {
			m.applyInboxPage(inbox, false, true)
		}
		// A missing response is not an empty list. Preserve the other feed on partial failure.
		old := make(map[string]protocol.ConversationDto, len(m.Conversations))
		for _, c := range m.Conversations {
			old[c.ID] = c
			if sdk.IsGlobalDMID(c.ID) && dmErr != nil {
				dms = append(dms, c)
			}
			if !sdk.IsGlobalDMID(c.ID) && convErr != nil {
				convs = append(convs, c)
			}
		}
		if convErr != nil {
			m.ErrorMessage = "更新会话失败: " + convErr.Error()
		}
		if len(m.deletedConversations) != 0 || len(m.listEdits) != 0 {
			convs = slices.DeleteFunc(convs, func(c protocol.ConversationDto) bool {
				return m.deletedConversations[c.ID] || m.listEdits[c.ID]&conversationHidden != 0
			})
		}
		m.Conversations = append(convs, dms...)
		for i := range m.Conversations {
			c := &m.Conversations[i]
			prior := old[c.ID]
			delete(old, c.ID)
			changes := m.listEdits[c.ID]
			if changes&conversationPin != 0 {
				c.Pinned = prior.Pinned
			}
			if changes&conversationNotifications != 0 {
				c.NotificationPref, c.Muted = prior.NotificationPref, prior.Muted
				if c.Muted {
					c.MentionUnread = 0
				}
			}
			if changes&conversationMetadata != 0 || prior.UpdatedAt > c.UpdatedAt {
				c.Title, c.AvatarURL, c.Visibility, c.UpdatedAt = prior.Title, prior.AvatarURL, prior.Visibility, prior.UpdatedAt
			}
			delete(m.listEdits, c.ID)
			if prior.LastSeq > c.LastSeq {
				c.LastSeq, c.LastPreviewText, c.LastMessageAt = prior.LastSeq, prior.LastPreviewText, prior.LastMessageAt
				if !c.Muted {
					c.MentionUnread = prior.MentionUnread
				}
			}
			c.ReadSeq = max(prior.ReadSeq, c.ReadSeq)
			m.includeConfirmedSends(c)
		}
		// A creation acknowledged after the list request may not be in its snapshot yet.
		for id, changes := range m.listEdits {
			if created, ok := old[id]; ok && changes&conversationCreated != 0 {
				m.Conversations = append(m.Conversations, created)
				delete(old, id)
			}
		}
		clear(m.listEdits)
		// Successful feeds retire only conversations that actually disappeared.
		// Failed feeds and a concurrent creation were retained above.
		for id := range old {
			m.clearConversationSession(id)
		}
		m.sortConversations()
		if m.ActiveConversation() == nil {
			if m.ActiveConvID != "" {
				m.CloseLightbox()
				m.ShellState.CloseInspector()
			}
			m.saveDraft()
			m.resetConversation()
			m.MobileInChat = false
			if len(m.Conversations) > 0 {
				m.loadConversation(m.Conversations[0].ID)
			}
		}
		m.localStore.SaveConversations(m.Conversations)
		if convErr == nil && client.ChannelID() != "" && userID != "" {
			missing = m.localStore.UnlistedConversationIDs()
		}
		m.localStore.SaveWorkspaceMeta(m.Members, m.Agents, m.WorkItems, nil)
		convID = m.ActiveConvID
		m.saveStateLocked()
		m.bumpLocked()
	})
	var deleted []string
	if len(missing) != 0 {
		wg.Go(func() {
			// Missing endpoint, denied access or a failed lookup is not evidence of deletion.
			deleted, _ = client.ConfirmedConversationDeletions(ctx, userID, missing)
		})
	}
	if convID != "" {
		m.refreshMessages(ctx, client, convID)
	}
	wg.Wait()
	if len(deleted) != 0 {
		m.onClient(client, func() {
			if request != m.workspaceRev || ctx.Err() != nil || m.SelfUser == nil || m.SelfUser.ID != userID {
				return
			}
			for _, id := range deleted {
				if m.conversation(id) == nil {
					m.removeConversation(id, true, true)
				}
			}
		})
	}
}
