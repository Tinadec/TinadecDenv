import { readdirSync, readFileSync, statSync } from 'node:fs'
import path from 'node:path'
import { describe, expect, it } from 'vitest'
import type { ConversationDto } from '@denv/ui-core/generated/contracts.gen'
import {
  avatarKindForConversation,
  buildLocalChannel,
  buildLocalConversation,
  conversationHasUnread,
  conversationUnreadCount,
  formatBadgeCount,
  groupConversations,
  spaceUnreadSummary,
} from './chrome'
import {
  formatAgentStateLabel,
  formatApprovalDecisionLabel,
  formatCardKindLabel,
  formatInviteStatusLabel,
  formatPermGroupLabel,
  formatRecruitmentStatusLabel,
  formatRiskLevelLabel,
  formatRoleLabel,
  formatWorkPriorityLabel,
  formatWorkStatusLabel,
} from './labels'

function makeConv(overrides: Partial<ConversationDto> = {}): ConversationDto {
  return {
    id: 'cnv_1',
    channel_id: 'chn_alpha',
    kind: 'group',
    title: 'General',
    visibility: 'members',
    last_seq: 5,
    read_seq: 5,
    mention_unread: 0,
    last_preview_text: 'Hello',
    last_message_at: 1_700_000_000_000,
    pinned: false,
    muted: false,
    created_at: 1_699_000_000_000,
    updated_at: 1_700_000_000_000,
    ...overrides,
  }
}

describe('chrome conversation grouping & unread badges', () => {
  it('groups conversations into pinned, channels, groups, and dms sorted by recency', () => {
    const items: ConversationDto[] = [
      makeConv({ id: 'cnv_dm_old', kind: 'member_dm', title: 'Lin', last_message_at: 100 }),
      makeConv({ id: 'cnv_grp_1', kind: 'group', title: 'Eng', last_message_at: 200 }),
      makeConv({ id: 'cnv_ann', kind: 'announcement', title: 'Releases', last_message_at: 150 }),
      makeConv({ id: 'cnv_bot', kind: 'agent_dm', title: 'Coder Bot', last_message_at: 400 }),
      makeConv({ id: 'cnv_pin', kind: 'group', title: 'Pinned Sync', pinned: true, last_message_at: 50 }),
      makeConv({ id: 'cnv_grp_new', kind: 'group', title: 'Product', last_message_at: 500 }),
    ]

    const groups = groupConversations(items)
    expect(groups.map((g) => g.key)).toEqual(['pinned', 'channels', 'groups', 'dms'])
    expect(groups[0].conversations.map((c) => c.id)).toEqual(['cnv_pin'])
    expect(groups[1].conversations.map((c) => c.id)).toEqual(['cnv_ann'])
    expect(groups[2].conversations.map((c) => c.id)).toEqual(['cnv_grp_new', 'cnv_grp_1'])
    expect(groups[3].conversations.map((c) => c.id)).toEqual(['cnv_bot', 'cnv_dm_old'])
  })

  it('omits empty groups', () => {
    const groups = groupConversations([makeConv({ id: 'cnv_only', kind: 'group' })])
    expect(groups.map((g) => g.key)).toEqual(['groups'])
  })

  it('computes unread counts, mention flags, and capped badges cleanly', () => {
    const unreadConv = makeConv({ last_seq: 12, read_seq: 7, mention_unread: 0 })
    expect(conversationUnreadCount(unreadConv)).toBe(5)
    expect(conversationHasUnread(unreadConv)).toBe(true)

    const caughtUp = makeConv({ last_seq: 5, read_seq: 8, mention_unread: 0 })
    expect(conversationUnreadCount(caughtUp)).toBe(0)
    expect(conversationHasUnread(caughtUp)).toBe(false)

    const mentionOnly = makeConv({ last_seq: 5, read_seq: 5, mention_unread: 2 })
    expect(conversationHasUnread(mentionOnly)).toBe(true)

    expect(formatBadgeCount(0)).toBe('')
    expect(formatBadgeCount(9)).toBe('9')
    expect(formatBadgeCount(99)).toBe('99')
    expect(formatBadgeCount(120)).toBe('99+')
  })

  it('aggregates space unread summary while ignoring muted unread counts', () => {
    const items: ConversationDto[] = [
      makeConv({ id: 'c1', channel_id: 'chn_alpha', last_seq: 10, read_seq: 7, mention_unread: 1 }),
      makeConv({ id: 'c2', channel_id: 'chn_alpha', last_seq: 8, read_seq: 3, muted: true, mention_unread: 0 }),
      makeConv({ id: 'c3', channel_id: 'chn_beta', last_seq: 9, read_seq: 1, mention_unread: 2 }),
    ]

    expect(spaceUnreadSummary(items, 'chn_alpha')).toEqual({ unread: 3, mentions: 1 })
    expect(spaceUnreadSummary(items, 'chn_beta')).toEqual({ unread: 8, mentions: 2 })
  })

  it('maps conversation kinds to DenvAvatar entity kinds', () => {
    expect(avatarKindForConversation('agent_dm')).toBe('agent')
    expect(avatarKindForConversation('member_dm')).toBe('user')
    expect(avatarKindForConversation('group')).toBe('channel')
    expect(avatarKindForConversation('announcement')).toBe('channel')
  })
})

describe('chrome channel & conversation creation builders', () => {
  it('builds a channel bundle with a default general conversation', () => {
    const bundle = buildLocalChannel({
      name: 'Design System',
      description: 'Tokens and components',
      defaultChatStyle: 'compact',
      ownerUserId: 'usr_owner',
      now: 1_700_000_000_000,
    })

    expect(bundle.space.kind).toBe('channel')
    expect(bundle.space.name).toBe('Design System')
    expect(bundle.channel.id).toBe(bundle.space.id)
    expect(bundle.channel.description).toBe('Tokens and components')
    expect(bundle.channel.default_chat_style).toBe('compact')
    expect(bundle.defaultConversation.channel_id).toBe(bundle.channel.id)
    expect(bundle.defaultConversation.kind).toBe('group')
  })

  it('rejects blank channel or conversation names', () => {
    expect(() => buildLocalChannel({ name: '   ' })).toThrow()
    expect(() =>
      buildLocalConversation({ channelId: 'chn_alpha', title: '   ', kind: 'group' }),
    ).toThrow()
  })

  it('builds conversations with sensible default visibility by kind', () => {
    const dm = buildLocalConversation({
      channelId: 'chn_alpha',
      title: 'Ops Bot',
      kind: 'agent_dm',
      now: 1_700_000_000_000,
    })
    expect(dm.visibility).toBe('private')
    expect(dm.channel_id).toBe('chn_alpha')

    const group = buildLocalConversation({
      channelId: 'chn_alpha',
      title: 'Release Room',
      kind: 'group',
      now: 1_700_000_000_000,
    })
    expect(group.visibility).toBe('members')
  })
})

describe('chrome UI contract invariants', () => {
  const componentsDir = path.resolve(import.meta.dirname, '../components')

  it('TopBar.vue removes debug material select and theme test toggle while keeping brand & collapsible panel toggles', () => {
    const topBarSrc = readFileSync(path.join(componentsDir, 'TopBar.vue'), 'utf8')
    expect(topBarSrc).not.toContain('panel-effect-select')
    expect(topBarSrc).not.toContain('theme-toggle')
    expect(topBarSrc).not.toContain('<select')
    expect(topBarSrc).toContain('BrandLogo')
    expect(topBarSrc).toContain('TinadecCalligraphy')
    expect(topBarSrc).toContain('toggle-left-panel')
    expect(topBarSrc).toContain('toggle-right-panel')
    expect(topBarSrc).toContain('quick-switcher-trigger')
    // One search entry in the topbar — in-chat message search belongs to the
    // chat header, not a second topbar box.
    expect(topBarSrc).not.toContain('topbar-message-search-trigger')
    expect(topBarSrc).not.toContain('搜消息')
    expect(topBarSrc).toContain('offline-cache-badge')
    expect(topBarSrc).toContain('outbox-pending-badge')
  })

  it('SpaceRail.vue stays pure (Home + joined channels + Join button + settings/avatar) with zero fake add-channel dialog or directory button', () => {
    const railSrc = readFileSync(path.join(componentsDir, 'SpaceRail.vue'), 'utf8')
    expect(railSrc).toContain('DenvAvatar')
    expect(railSrc).toContain('user-avatar-menu-trigger')
    expect(railSrc).toContain('user-avatar-menu')
    expect(railSrc).toContain('user-menu-presence-group')
    expect(railSrc).toContain('user-menu-open-settings')
    expect(railSrc).toContain('user-menu-sign-out')
    expect(railSrc).toContain('add-channel-btn')
    expect(railSrc).toContain('open-join-channel')
    expect(railSrc).not.toContain('space-directory-btn')
    expect(railSrc).not.toContain('rail-new-companion-btn')
    expect(railSrc).not.toContain('add-channel-dialog')
    expect(railSrc).not.toContain('user-menu-theme-toggle')
    expect(railSrc).not.toContain('user-menu-material-')
    expect(railSrc).not.toContain('实心')
    expect(railSrc).not.toContain('磨砂')
    expect(railSrc).not.toContain('<select')

    const joinModalSrc = readFileSync(path.join(componentsDir, 'JoinChannelModal.vue'), 'utf8')
    expect(joinModalSrc).toContain('join-channel-tab-join')
    expect(joinModalSrc).toContain('join-channel-tab-create')
    expect(joinModalSrc).toContain('join-channel-input')
    expect(joinModalSrc).toContain('selfhost-create-channel-notice')
    expect(joinModalSrc).toContain('UiSelectField')
    expect(joinModalSrc).toContain('UiInput')
    expect(joinModalSrc).not.toContain('<select')
  })

  it('HomeView, AuthGateView, ShuttleMemberPickerModal, and InspectorDrawer satisfy #302 architecture contracts', () => {
    const homeSrc = readFileSync(path.join(componentsDir, 'HomeView.vue'), 'utf8')
    expect(homeSrc).toContain('home-tab-directory')
    expect(homeSrc).toContain('home-global-directory')
    expect(homeSrc).toContain('refreshGlobalDirectory')
    // The directory is one toolbar plus one roster stream: no h2/counts
    // header, no channel chip row, no card grid, no per-kind sections, no
    // middle-dot separators. Join-channel lives in the discovery tab.
    expect(homeSrc).not.toContain('gdir-title-copy')
    expect(homeSrc).not.toContain('gdir-channel-chip')
    expect(homeSrc).not.toContain('gdir-grid')
    expect(homeSrc).not.toContain('directory-humans-section')
    expect(homeSrc).not.toContain('directory-companions-section')
    expect(homeSrc).not.toContain('home-join-channel-btn')
    expect(homeSrc).not.toContain('·')

    const authSrc = readFileSync(path.join(componentsDir, 'AuthGateView.vue'), 'utf8')
    expect(authSrc).toContain('invite-landing-page')
    expect(authSrc).toContain('invite-landing-mode-register')
    expect(authSrc).toContain('invite-landing-mode-login')

    const shuttleSrc = readFileSync(path.join(componentsDir, 'ShuttleMemberPickerModal.vue'), 'utf8')
    expect(shuttleSrc).toContain('shuttle-candidate-stream')
    expect(shuttleSrc).toContain('shuttle-selected-chips')
    expect(shuttleSrc).toContain('shuttle-inline-invite-btn')
    expect(shuttleSrc).toContain('shuttle-inline-connect-office-btn')
    expect(shuttleSrc).toContain('shuttle-inline-create-companion-btn')
    // The task-style layout is one merged stream: no tabs, no section heads,
    // no second "selected" column, and no middle-dot separators anywhere.
    expect(shuttleSrc).not.toContain('shuttle-filter-tabs')
    expect(shuttleSrc).not.toContain('shuttle-humans-section')
    expect(shuttleSrc).not.toContain('shuttle-companions-section')
    expect(shuttleSrc).not.toContain('shuttle-columns')
    expect(shuttleSrc).not.toContain('·')

    const inviteSrc = readFileSync(path.join(componentsDir, 'InviteModal.vue'), 'utf8')
    expect(inviteSrc).toContain('/#/invite/')
  })

  it('ConvList.vue wires smooth group collapse, context action menu, and create/rename dialogs', () => {
    const convSrc = readFileSync(path.join(componentsDir, 'ConvList.vue'), 'utf8')
    expect(convSrc).toContain('DenvAvatar')
    expect(convSrc).toContain('conv-group-')
    expect(convSrc).toContain('grid-template-rows')
    expect(convSrc).toContain('conv-context-menu')
    expect(convSrc).toContain('conv-menu-pin')
    expect(convSrc).toContain('conv-menu-mute')
    expect(convSrc).toContain('conv-menu-read')
    expect(convSrc).toContain('conv-menu-copy-link')
    expect(convSrc).toContain('conv-menu-rename')
    expect(convSrc).toContain('conv-menu-leave')
    expect(convSrc).toContain('rename-conv-dialog')
    expect(convSrc).toContain('conv-unread-badge')
    expect(convSrc).toContain('create-conv-btn')
    expect(convSrc).toContain('create-conv-dialog')
    expect(convSrc).toContain('UiInput')
    expect(convSrc).toContain('UiSelectField')
    expect(convSrc).not.toContain('<select')
  })

  it('MainStage.vue, InspectorDrawer.vue, and SettingsPage.vue preserve view transitions, chat-kit wiring, and /admin/ link', () => {
    const mainSrc = readFileSync(path.join(componentsDir, 'MainStage.vue'), 'utf8')
    expect(mainSrc).toContain('name="stage-view"')
    expect(mainSrc).toContain('name="conv-stream"')
    expect(mainSrc).toContain('chat-search-bar')
    expect(mainSrc).toContain('id="message-stream-view"')
    expect(mainSrc).toContain(':reactions-by-msg-id=')
    expect(mainSrc).toContain(':pinned-message-ids=')
    expect(mainSrc).toContain(':quoted-message=')
    expect(mainSrc).toContain(':draft-key=')
    expect(mainSrc).toContain('@slash-command=')
    expect(mainSrc).toContain('@edit-last-own=')

    const inspectorSrc = readFileSync(path.join(componentsDir, 'InspectorDrawer.vue'), 'utf8')
    expect(inspectorSrc).toContain('name="inspector-view"')
    expect(inspectorSrc).toContain('name="inspector-tab-fade"')
    expect(inspectorSrc).toContain('is-collapsed')

    const settingsSrc = readFileSync(path.join(componentsDir, 'SettingsPage.vue'), 'utf8')
    expect(settingsSrc).toContain('href="/admin/"')
  })

  it('#317: selfhost-admin console.css enforces non-shrinking UiSelectField rules', () => {
    const appsDir = path.resolve(import.meta.dirname, '../../..')
    for (const app of ['selfhost-admin']) {
      const css = readFileSync(path.join(appsDir, app, 'src/styles/console.css'), 'utf8')
      expect(css).toContain('overflow-y: var(--ui-select-overflow-y, auto)')
      expect(css).not.toContain('overflow-y: var(--ui-select-overflow-y, visible)')
      expect(css).toContain('max-width: min(460px, calc(100vw - 16px))')
      expect(css).toMatch(/\.ui-select-option\s*\{[\s\S]*flex-shrink:\s*0/)
      expect(css).toMatch(/\.ui-select-option\s*\{[\s\S]*min-height:\s*32px/)
    }
  })

  it('Batch 1 polish contracts: zero native <select>, zero undefined --text-success, unified corner dock and modal motion', () => {
    const walkVueFiles = (dir: string): string[] => {
      const out: string[] = []
      for (const entry of readdirSync(dir)) {
        const full = path.join(dir, entry)
        if (statSync(full).isDirectory()) {
          out.push(...walkVueFiles(full))
        } else if (entry.endsWith('.vue')) {
          out.push(full)
        }
      }
      return out
    }

    const vueFiles = walkVueFiles(componentsDir)
    expect(vueFiles.length).toBeGreaterThan(10)
    for (const file of vueFiles) {
      const src = readFileSync(file, 'utf8')
      expect(src, `Native <select> found in ${path.relative(componentsDir, file)}`).not.toMatch(/<select[\s>]/i)
      expect(src, `Undefined --text-success found in ${path.relative(componentsDir, file)}`).not.toContain('--text-success')
    }

    const newCompSrc = readFileSync(path.join(componentsDir, 'NewCompanionModal.vue'), 'utf8')
    expect(newCompSrc).toMatch(/import\s*\{[\s\S]*\bBot\b[\s\S]*\}\s*from\s*'@lucide\/vue'/)
    expect(newCompSrc).toContain('name="denv-modal-pop"')

    const appSrc = readFileSync(path.resolve(import.meta.dirname, '../App.vue'), 'utf8')
    expect(appSrc).toContain('closeAllModals')
    expect(appSrc).toContain('shell-corner-dock')

    const auditedNoMiddot = [
      'AuthGateView.vue',
      'BusinessCardIsland.vue',
      'AgentPermPanel.vue',
      'P2pTransferTray.vue',
      'RtcCallOverlay.vue',
      'WorkCenterView.vue',
      'MainStage.vue',
      'InspectorDrawer.vue',
      'settings/ProfileAccountSection.vue',
    ]
    for (const rel of auditedNoMiddot) {
      const src = readFileSync(path.join(componentsDir, rel), 'utf8')
      const templateMatch = src.match(/<template>[\s\S]*<\/template>/)
      expect(templateMatch?.[0] ?? '', `Middle dot found in template of ${rel}`).not.toContain('·')
    }
  })

  it('OfficialHubPortal & /ops console enforce semantic theme tokens, theme switcher, zero <select>, and zero middots', () => {
    const portalFiles = [
      'OfficialHubPortal.vue',
      'official/OfficialPortalPanels.vue',
      'official/OfficialOpsPanels.vue',
      'official/officialHubStyles.css',
    ]
    const forbiddenTokens = ['--bg-canvas', '--bg-surface', '--bg-subtle', '--border-subtle', '--text-success', '#0d1117', '#161b22']
    for (const rel of portalFiles) {
      const src = readFileSync(path.join(componentsDir, rel), 'utf8')
      for (const bad of forbiddenTokens) {
        expect(src, `Forbidden token ${bad} found in ${rel}`).not.toContain(bad)
      }
      if (rel.endsWith('.vue')) {
        expect(src, `Native <select> found in ${rel}`).not.toMatch(/<select[\s>]/i)
        const tpl = src.match(/<template>[\s\S]*<\/template>/)?.[0] ?? ''
        expect(tpl, `Middle dot found in template of ${rel}`).not.toContain('·')
      }
    }
    const hubSrc = readFileSync(path.join(componentsDir, 'OfficialHubPortal.vue'), 'utf8')
    expect(hubSrc).toContain('useTheme')
    expect(hubSrc).toContain('official-theme-switcher')
    expect(hubSrc).toContain('cloud-workspaces')
    expect(hubSrc).toContain('ops-overview')
    expect(hubSrc).toContain('ops-audit')
  })
})

describe('domain label formatters', () => {
  it('localizes roles, work status/priority, cards, risk, approvals, invites, and perm groups', () => {
    expect(formatRoleLabel('owner', true)).toBe('拥有者')
    expect(formatRoleLabel('admin', true)).toBe('管理员')
    expect(formatRoleLabel('member', true, { hideMemberDefault: true })).toBe('')
    expect(formatRoleLabel('guest', false)).toBe('Guest')

    expect(formatWorkStatusLabel('in_progress', true)).toBe('进行中')
    expect(formatWorkStatusLabel('done', false)).toBe('Done')
    expect(formatWorkPriorityLabel('high', true)).toBe('高')
    expect(formatWorkPriorityLabel('urgent', false)).toBe('Urgent')

    expect(formatCardKindLabel('approval_card', true)).toBe('工具审批')
    expect(formatRiskLevelLabel('high', true)).toBe('高风险')
    expect(formatApprovalDecisionLabel('approved', true)).toBe('已批准')
    expect(formatRecruitmentStatusLabel('pending_approval', true)).toBe('待确认')
    expect(formatInviteStatusLabel('active', true)).toBe('有效')
    expect(formatPermGroupLabel('space_admin', true)).toBe('空间管理')
    expect(formatAgentStateLabel('active', true)).toBe('在线')
  })
})
