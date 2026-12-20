import { readFileSync } from 'node:fs'
import path from 'node:path'
import { createPinia, setActivePinia } from 'pinia'
import { beforeEach, describe, expect, it } from 'vitest'
import { useShellLayout } from '../composables/useShellLayout'
import { useWorkspaceStore } from '../stores/workspace'

describe('Home UX Elevation: Mobile Bottom Tab Bar, Prominent Contacts & Per-Channel Agent Board', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    const shell = useShellLayout()
    shell.selectMobileTab('messages')
    shell.setChannelStageMode('chat')
    shell.closeMobileChannelSheet()
  })

  it('tracks mobile bottom tabs, full-screen chat drill-down, channel sheet, and per-channel board mode cleanly', () => {
    const shell = useShellLayout()
    expect(shell.mobileTab.value).toBe('messages')
    expect(shell.mobileChatEntered.value).toBe(false)
    expect(shell.channelStageMode.value).toBe('chat')

    shell.enterMobileChat()
    expect(shell.mobileChatEntered.value).toBe(true)
    expect(shell.mobileTab.value).toBe('messages')

    shell.setChannelStageMode('board')
    expect(shell.channelStageMode.value).toBe('board')

    shell.exitMobileChat()
    expect(shell.mobileChatEntered.value).toBe(false)

    shell.selectMobileTab('contacts')
    expect(shell.mobileTab.value).toBe('contacts')
    expect(shell.mobileChatEntered.value).toBe(false)

    shell.openMobileChannelSheet()
    expect(shell.mobileChannelSheetOpen.value).toBe(true)
    expect(shell.hasOpenOverlay.value).toBe(true)
    shell.closeMobileChannelSheet()
    expect(shell.mobileChannelSheetOpen.value).toBe(false)
  })

  it('workspace store supports openChannelBoard() and openContactsHub() across home and channel scopes', () => {
    const workspace = useWorkspaceStore()

    workspace.openChannelBoard()
    expect(workspace.mainView).toBe('board')

    workspace.activeSpaceId = 'home'
    workspace.openContactsHub()
    expect(workspace.mainView).toBe('home')

    workspace.activeSpaceId = 'spc_team'
    workspace.openContactsHub()
    expect(workspace.mainView).toBe('members')
  })

  it('enforces mobile bottom tab bar, prominent contacts, per-channel Agent board, zero <select>, and zero middots', () => {
    const componentsDir = path.resolve(import.meta.dirname, '../components')
    const stylesDir = path.resolve(import.meta.dirname, '../styles')

    const mobileNavSrc = readFileSync(path.join(componentsDir, 'MobileBottomNav.vue'), 'utf8')
    const mobileMeSrc = readFileSync(path.join(componentsDir, 'MobileMeView.vue'), 'utf8')
    const boardSrc = readFileSync(path.join(componentsDir, 'ChannelAgentBoard.vue'), 'utf8')
    const mainStageSrc = readFileSync(path.join(componentsDir, 'MainStage.vue'), 'utf8')
    const railSrc = readFileSync(path.join(componentsDir, 'SpaceRail.vue'), 'utf8')
    const convSrc = readFileSync(path.join(componentsDir, 'ConvList.vue'), 'utf8')
    const shellCss = readFileSync(path.join(stylesDir, 'shell.css'), 'utf8')

    // Mobile Bottom Tab Bar (4 native tabs + channel bottom sheet)
    for (const id of [
      'mobile-bottom-nav',
      'mobile-tab-messages',
      'mobile-tab-board',
      'mobile-tab-contacts',
      'mobile-tab-me',
      'mobile-channel-sheet',
    ]) {
      expect(mobileNavSrc, `Missing ${id}`).toContain(id)
    }

    // Prominent Contacts entry on SpaceRail & ConvList
    expect(railSrc).toContain('data-testid="space-contacts"')
    expect(convSrc).toContain('data-testid="channel-members-entry"')
    expect(convSrc).toContain('data-testid="channel-board-entry"')
    expect(convSrc).toContain('data-testid="mobile-conv-channel-trigger"')

    // Per-channel Agent Task Board inline switcher + 4 columns + mobile back button
    for (const id of [
      'channel-stage-mode-switch',
      'channel-view-tab-chat',
      'channel-view-tab-board',
      'mobile-chat-back-btn',
    ]) {
      expect(mainStageSrc, `Missing ${id}`).toContain(id)
    }
    for (const id of [
      'channel-agent-board',
      'board-col-queue',
      'board-col-running',
      'board-col-review',
      'board-col-done',
      'board-mobile-status-tabs',
    ]) {
      expect(boardSrc, `Missing ${id}`).toContain(id)
    }

    // Shell mobile layout replaces left rail with bottom tab bar and full-width drill-down
    expect(shellCss).toContain("data-mobile-view='list'")
    expect(shellCss).toContain("data-mobile-view='stage'")
    expect(shellCss).toContain("data-mobile-chat='false'")

    // Zero native <select> and zero middots in new component templates
    for (const [name, src] of [
      ['MobileBottomNav.vue', mobileNavSrc],
      ['MobileMeView.vue', mobileMeSrc],
      ['ChannelAgentBoard.vue', boardSrc],
    ] as const) {
      expect(src, `Native <select> in ${name}`).not.toMatch(/<select[\s>]/i)
      const tmpl = src.match(/<template>[\s\S]*<\/template>/)?.[0] ?? ''
      expect(tmpl, `Middle dot in ${name}`).not.toContain('·')
    }
  })
})
