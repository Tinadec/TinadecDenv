import { beforeEach, describe, expect, it } from 'vitest'
import type { MessageDto } from '@denv/ui-core/generated/contracts.gen'
import {
  clearAllMemoryChatDrafts,
  clearChatDraft,
  clearChatDraftsByPrefix,
  listChatDraftKeysByPrefix,
  loadChatDraft,
  saveChatDraft,
} from './chatDrafts'
import {
  CHAT_EMOJI_CATEGORIES,
  QUICK_REACTION_EMOJIS,
  insertTextAtCaret,
} from './chatEmoji'
import {
  createComposerAttachmentFromFile,
  createQuotedMessage,
  extractAttachmentsFromPayload,
  extractQuotedMessageFromPayload,
  formatAttachmentSize,
  isImageMimeOrName,
  isMessageEdited,
  isMessageRecalled,
  toPinnedMessageItem,
  toggleReactionList,
  type ChatMessageReaction,
} from './chatLayout'
import {
  extractSlashCommandArgs,
  filterSlashCommands,
  getDefaultSlashCommands,
  parseSlashCommandToken,
} from './chatSlashCommands'
import { highlightSearchInHtml, parseMarkdownBlocks, renderInlineMarkdown } from './markdown'
import avatarSfc from './DenvAvatar.vue?raw'
import composerSfc from './DenvComposer.vue?raw'
import emojiPickerSfc from './DenvEmojiPicker.vue?raw'
import mentionMenuSfc from './DenvMentionMenu.vue?raw'
import messageItemSfc from './DenvMessageItem.vue?raw'
import messageStreamSfc from './DenvMessageStream.vue?raw'
import slashMenuSfc from './DenvSlashMenu.vue?raw'
import topicPanelSfc from './DenvTopicPanel.vue?raw'
import topicSummarySfc from './DenvTopicSummaryBar.vue?raw'
import markdownRenderSfc from './MarkdownRender.vue?raw'

function makeMsg(overrides: Partial<MessageDto> = {}): MessageDto {
  return {
    id: 'msg_100',
    channel_id: 'chn_alpha',
    conversation_id: 'cnv_general',
    seq: 10,
    sender_kind: 'user',
    sender_id: 'usr_self',
    client_msg_id: 'cli_100',
    kind: 'text',
    body_text: 'Check `bun test` and **deploy** status',
    payload_json: {},
    created_at: 1_700_000_000_000,
    ...overrides,
  }
}

function createMemoryStorage(shouldThrow = false): Storage {
  const map = new Map<string, string>()
  return {
    get length() {
      return map.size
    },
    clear() {
      if (shouldThrow) throw new Error('QuotaExceeded')
      map.clear()
    },
    getItem(key: string) {
      if (shouldThrow) throw new Error('SecurityError')
      return map.has(key) ? map.get(key)! : null
    },
    key(index: number) {
      return Array.from(map.keys())[index] ?? null
    },
    removeItem(key: string) {
      if (shouldThrow) throw new Error('SecurityError')
      map.delete(key)
    },
    setItem(key: string, value: string) {
      if (shouldThrow) throw new Error('QuotaExceeded')
      map.set(key, value)
    },
  }
}

describe('@denv/chat-kit reactions, structured quotes, pinned & edit/recall helpers', () => {
  it('toggles emoji reactions cleanly for self add, increment, and self remove', () => {
    const initial: ChatMessageReaction[] = [
      { emoji: '👍', count: 2, reactedBySelf: false, userIds: ['usr_a', 'usr_b'] },
      { emoji: '🚀', count: 1, reactedBySelf: true, userIds: ['usr_self'] },
    ]

    const afterJoin = toggleReactionList(initial, '👍', 'usr_self')
    expect(afterJoin.find((r) => r.emoji === '👍')).toEqual({
      emoji: '👍',
      count: 3,
      reactedBySelf: true,
      userIds: ['usr_a', 'usr_b', 'usr_self'],
    })

    const afterRemoveSolo = toggleReactionList(afterJoin, '🚀', 'usr_self')
    expect(afterRemoveSolo.some((r) => r.emoji === '🚀')).toBe(false)

    const afterLeaveShared = toggleReactionList(afterRemoveSolo, '👍', 'usr_self')
    expect(afterLeaveShared.find((r) => r.emoji === '👍')).toEqual({
      emoji: '👍',
      count: 2,
      reactedBySelf: false,
      userIds: ['usr_a', 'usr_b'],
    })

    const afterNew = toggleReactionList(afterLeaveShared, '🎉', 'usr_self')
    expect(afterNew.find((r) => r.emoji === '🎉')).toEqual({
      emoji: '🎉',
      count: 1,
      reactedBySelf: true,
      userIds: ['usr_self'],
    })
  })

  it('builds structured quotes with stripped markdown and reads snake_case / camelCase payloads', () => {
    const msg = makeMsg({
      id: 'msg_q1',
      body_text: '## Heading\nCheck `InspectorDrawer` and **deploy** pipeline',
    })
    const quoted = createQuotedMessage(msg, '林晓', 36)
    expect(quoted.messageId).toBe('msg_q1')
    expect(quoted.authorName).toBe('林晓')
    expect(quoted.excerpt.length).toBeLessThanOrEqual(36)
    expect(quoted.excerpt).not.toContain('`')
    expect(quoted.excerpt).not.toContain('**')
    expect(quoted.excerpt.endsWith('…')).toBe(true)

    expect(
      extractQuotedMessageFromPayload({
        quoted_message: {
          message_id: 'msg_q1',
          author_name: '林晓',
          excerpt: 'Heading Check InspectorDrawer',
        },
      }),
    ).toEqual({
      messageId: 'msg_q1',
      authorName: '林晓',
      excerpt: 'Heading Check InspectorDrawer',
      senderKind: undefined,
    })

    expect(
      extractQuotedMessageFromPayload({
        quotedMessage: {
          messageId: 'msg_q2',
          authorName: 'Ops Bot',
          excerpt: 'All healthy',
          senderKind: 'agent',
        },
      }),
    ).toEqual({
      messageId: 'msg_q2',
      authorName: 'Ops Bot',
      excerpt: 'All healthy',
      senderKind: 'agent',
    })
  })

  it('builds pinned banner summaries and detects edited/recalled message payload flags', () => {
    const pinned = toPinnedMessageItem(makeMsg({ id: 'msg_pin', body_text: '**Release** `v2.1` ready' }), 'Lin')
    expect(pinned).toEqual({
      messageId: 'msg_pin',
      authorName: 'Lin',
      excerpt: 'Release v2.1 ready',
      createdAt: 1_700_000_000_000,
    })

    expect(isMessageEdited(makeMsg())).toBe(false)
    expect(isMessageEdited(makeMsg({ payload_json: { edited: true } }))).toBe(true)
    expect(isMessageEdited(makeMsg({ payload_json: { edited_at: 1_700_000_010_000 } }))).toBe(true)

    expect(isMessageRecalled(makeMsg())).toBe(false)
    expect(isMessageRecalled(makeMsg({ payload_json: { recalled: true } }))).toBe(true)
    expect(isMessageRecalled(makeMsg({ payload_json: { deleted: true } }))).toBe(true)
  })
})

describe('@denv/chat-kit attachments, emoji insertion, slash commands & drafts', () => {
  beforeEach(() => {
    clearAllMemoryChatDrafts()
  })

  it('formats attachment sizes, detects images, creates composer attachments, and extracts payloads', () => {
    expect(formatAttachmentSize(512)).toBe('512 B')
    expect(formatAttachmentSize(1536)).toBe('1.5 KB')
    expect(formatAttachmentSize(24 * 1024)).toBe('24 KB')
    expect(formatAttachmentSize(3.5 * 1024 * 1024)).toBe('3.5 MB')

    expect(isImageMimeOrName('image/png', 'shot.png')).toBe(true)
    expect(isImageMimeOrName('application/octet-stream', 'diagram.webp')).toBe(true)
    expect(isImageMimeOrName('application/pdf', 'spec.pdf')).toBe(false)

    const mockFile = new File(['hello world'], 'notes.txt', { type: 'text/plain' })
    const att = createComposerAttachmentFromFile(mockFile, 'att_test')
    expect(att.id).toBe('att_test')
    expect(att.name).toBe('notes.txt')
    expect(att.size).toBe(11)
    expect(att.isImage).toBe(false)
    expect(att.file).toBe(mockFile)

    const extracted = extractAttachmentsFromPayload({
      attachments: [
        { id: 'a1', name: 'preview.png', mime_type: 'image/png', size: 2048, url: 'https://cdn.local/p.png' },
        { id: 'a2', name: 'report.pdf', mimeType: 'application/pdf', size: 4096 },
      ],
    })
    expect(extracted).toHaveLength(2)
    expect(extracted[0]!.isImage).toBe(true)
    expect(extracted[0]!.previewUrl).toBe('https://cdn.local/p.png')
    expect(extracted[1]!.isImage).toBe(false)
  })

  it('provides curated emojis and inserts emoji accurately at caret position', () => {
    expect(QUICK_REACTION_EMOJIS.length).toBeGreaterThanOrEqual(6)
    expect(CHAT_EMOJI_CATEGORIES.length).toBeGreaterThanOrEqual(4)

    const mid = insertTextAtCaret('hello world', 5, 5, ' 🚀')
    expect(mid).toEqual({ text: 'hello 🚀 world', caret: 5 + ' 🚀'.length })

    const replaced = insertTextAtCaret('fix [bug] now', 4, 9, '✅')
    expect(replaced).toEqual({ text: 'fix ✅ now', caret: 4 + '✅'.length })
  })

  it('parses, filters, and extracts arguments for slash commands', () => {
    const zhCmds = getDefaultSlashCommands('zh-CN')
    const enCmds = getDefaultSlashCommands('en-US')
    expect(zhCmds.map((c) => c.name)).toEqual(['topic', 'work', 'agent', 'clear'])
    expect(enCmds.map((c) => c.name)).toEqual(['topic', 'work', 'agent', 'clear'])

    expect(parseSlashCommandToken('/', 1)).toEqual({ from: 0, query: '', args: '' })
    expect(parseSlashCommandToken('  /to', 5)).toEqual({ from: 2, query: 'to', args: '' })
    expect(parseSlashCommandToken('/topic hello', 6)).toEqual({ from: 0, query: 'topic', args: 'hello' })
    expect(parseSlashCommandToken('hello /topic', 12)).toBeNull()
    expect(parseSlashCommandToken('/topic hello', 12)).toBeNull()

    expect(filterSlashCommands(zhCmds, 'to').map((c) => c.name)).toEqual(['topic', 'work'])
    expect(filterSlashCommands(zhCmds, 'top').map((c) => c.name)).toEqual(['topic'])
    expect(filterSlashCommands(zhCmds, '工作').map((c) => c.name)).toEqual(['work'])
    expect(filterSlashCommands(zhCmds, 'bot').map((c) => c.name)).toEqual(['agent'])

    expect(extractSlashCommandArgs('/topic 架构讨论', 'topic')).toBe('架构讨论')
    expect(extractSlashCommandArgs('/work   Fix login bug  ', 'work')).toBe('Fix login bug')
  })

  it('finds topic-only drafts after restart and retains memory-only entries with storage blocked', () => {
    const storage = createMemoryStorage()
    const prefix = 'conv:https://a:me:channel:'
    const topic = prefix + 'alpha:topic:root'
    saveChatDraft(topic, 'draft', storage)
    saveChatDraft('conv:https://a:me:channel2:beta', 'peer', storage)
    clearAllMemoryChatDrafts()
    saveChatDraft(prefix + 'beta', 'restricted', null)
    saveChatDraft(prefix + 'gamma', 'both', storage)
    expect(listChatDraftKeysByPrefix(prefix, storage).sort()).toEqual([topic, prefix + 'beta', prefix + 'gamma'])
    expect(listChatDraftKeysByPrefix(prefix, null).sort()).toEqual([prefix + 'beta', prefix + 'gamma'])
    clearChatDraftsByPrefix(prefix, storage)
    expect(listChatDraftKeysByPrefix(prefix, storage)).toEqual([])
    expect(loadChatDraft('conv:https://a:me:channel2:beta', storage)).toBe('peer')
  })

  it('persists, isolates, and clears per-conversation drafts with safe fallback when Storage throws', () => {
    const store = createMemoryStorage(false)
    saveChatDraft('cnv_alpha', 'Unfinished message A', store)
    saveChatDraft('cnv_beta', 'Unfinished message B', store)

    expect(loadChatDraft('cnv_alpha', store)).toBe('Unfinished message A')
    expect(loadChatDraft('cnv_beta', store)).toBe('Unfinished message B')

    saveChatDraft('cnv_alpha', '   ', store)
    expect(loadChatDraft('cnv_alpha', store)).toBe('')
    expect(loadChatDraft('cnv_beta', store)).toBe('Unfinished message B')

    clearChatDraft('cnv_beta', store)
    expect(loadChatDraft('cnv_beta', store)).toBe('')

    const brokenStore = createMemoryStorage(true)
    saveChatDraft('cnv_restricted', 'Safe memory draft', brokenStore)
    expect(loadChatDraft('cnv_restricted', brokenStore)).toBe('Safe memory draft')
    clearChatDraft('cnv_restricted', brokenStore)
    expect(loadChatDraft('cnv_restricted', brokenStore)).toBe('')
  })
})

describe('@denv/chat-kit search highlighting & markdown code blocks', () => {
  it('highlights search terms inside rendered markdown without breaking HTML tags or entities', () => {
    const inline = renderInlineMarkdown('Check `<div class="foo">` & **Alpha** + alpha')
    const highlighted = highlightSearchInHtml(inline, 'alpha')
    expect(highlighted).toContain('<mark class="md-search-hit">Alpha</mark>')
    expect(highlighted).toContain('<mark class="md-search-hit">alpha</mark>')

    const tagSafe = highlightSearchInHtml('<a href="https://example.com" class="code">code &amp; amp</a>', 'amp')
    expect(tagSafe).toContain('&amp; <mark class="md-search-hit">amp</mark>')
    expect(tagSafe).not.toContain('&<mark')

    const codeBlocks = parseMarkdownBlocks('```ts\nconst ok = true\n```')
    expect(codeBlocks).toHaveLength(1)
    expect(codeBlocks[0]!.kind).toBe('code')
  })
})

describe('@denv/chat-kit SFC purity, motion tokens, f33 DOM hooks & UX contracts', () => {
  const sfcSources: Array<[string, string]> = [
    ['DenvAvatar.vue', avatarSfc],
    ['DenvComposer.vue', composerSfc],
    ['DenvEmojiPicker.vue', emojiPickerSfc],
    ['DenvMentionMenu.vue', mentionMenuSfc],
    ['DenvMessageItem.vue', messageItemSfc],
    ['DenvMessageStream.vue', messageStreamSfc],
    ['DenvSlashMenu.vue', slashMenuSfc],
    ['DenvTopicPanel.vue', topicPanelSfc],
    ['DenvTopicSummaryBar.vue', topicSummarySfc],
    ['MarkdownRender.vue', markdownRenderSfc],
  ]

  it('keeps every Vue SFC pure Props/Events with zero PWA store imports', () => {
    for (const [name, source] of sfcSources) {
      expect(source, `${name} must not import PWA stores or pinia`).not.toMatch(
        /useWorkspaceStore|from ['"].*stores\/|from ['"]pinia['"]|apps\/client-web/,
      )
    }
  })

  it('preserves f33_chat_style_switcher hooks, motion tokens, reduced-motion overrides, and full message UX', () => {
    expect(messageItemSfc).toContain('data-msg-id')
    expect(messageItemSfc).toContain('data-grouped')
    expect(messageItemSfc).toContain('data-align')
    expect(messageItemSfc).toContain('msg-author-header')
    expect(messageItemSfc).toContain('cn-bubble')
    expect(messageItemSfc).toContain('unknown-kind-fallback')
    expect(messageItemSfc).toContain('denv-message-row-in')
    expect(messageItemSfc).toContain('denv-user-msg-in')
    expect(messageItemSfc).toContain('markdown-anchor-flash')
    expect(messageItemSfc).toContain('prefers-reduced-motion: reduce')
    expect(messageItemSfc).toContain('msg-action-react')
    expect(messageItemSfc).toContain('msg-action-quote')
    expect(messageItemSfc).toContain('msg-action-copy')
    expect(messageItemSfc).toContain('msg-action-pin')
    expect(messageItemSfc).toContain('msg-action-edit')
    expect(messageItemSfc).toContain('msg-action-delete')
    expect(messageItemSfc).toContain('msg-inline-editor')
    expect(messageItemSfc).toContain('msg-reactions-row')
    expect(messageItemSfc).toContain('msg-quoted-ref')
    expect(messageItemSfc).toContain('msg-attachments')

    expect(messageStreamSfc).toContain('pinned-messages-banner')
    expect(messageStreamSfc).toContain('pinned-banner-toggle')
    expect(messageStreamSfc).toContain('scroll-to-bottom-btn')
    expect(messageStreamSfc).toContain('scrollToMessage')
    expect(messageStreamSfc).toContain('overflow-anchor: none')
    expect(messageStreamSfc).toContain('prefers-reduced-motion: reduce')
  })

  it('verifies rich composer features, animated popovers, and markdown code-block copy contracts', () => {
    expect(composerSfc).toContain('composer-quote-bar')
    expect(composerSfc).toContain('composer-quote-dismiss')
    expect(composerSfc).toContain('composer-attach-btn')
    expect(composerSfc).toContain('composer-file-input')
    expect(composerSfc).toContain('composer-attachments-strip')
    expect(composerSfc).toContain('composer-drop-overlay')
    expect(composerSfc).toContain('composer-emoji-trigger')
    expect(composerSfc).toContain('composer-slash-trigger')
    expect(composerSfc).toContain('@paste="onPaste"')
    expect(composerSfc).toContain('@drop="onDrop"')
    expect(composerSfc).toContain("emit('edit-last-own')")
    expect(composerSfc).toContain('draftKey')
    expect(composerSfc).toContain('<Transition name="denv-slide-down">')
    expect(composerSfc).toContain('prefers-reduced-motion: reduce')

    expect(mentionMenuSfc).toContain('<Transition name="denv-mention-pop">')
    expect(mentionMenuSfc).toContain('var(--bg-overlay')
    expect(emojiPickerSfc).toContain('<Transition name="denv-emoji-pop">')
    expect(emojiPickerSfc).toContain('var(--bg-overlay')
    expect(slashMenuSfc).toContain('<Transition name="denv-slash-pop">')
    expect(slashMenuSfc).toContain('var(--bg-overlay')
    expect(messageItemSfc).toContain('var(--bg-overlay')
    expect(composerSfc).toContain('resolveComposerPopoverRect')

    expect(markdownRenderSfc).toContain('markdown-code-block')
    expect(markdownRenderSfc).toContain('markdown-code-copy')
    expect(markdownRenderSfc).toContain('highlightSearchInHtml')
    expect(markdownRenderSfc).toContain('prefers-reduced-motion: reduce')
  })

  it('verifies Topic Focus transparent canvas, Focus <-> Drawer icon controls, and stream scroll hooks', () => {
    expect(topicPanelSfc).toContain('返回会话')
    expect(topicPanelSfc).toContain('切换为侧边分栏')
    expect(topicPanelSfc).toContain('切换为层级推进')
    expect(topicPanelSfc).toContain('data-testid="topic-dock-right-btn"')
    expect(topicPanelSfc).toContain('data-testid="topic-expand-focus-btn"')
    expect(topicPanelSfc).toContain("emit('open-work-item', item)")
    expect(topicPanelSfc).toMatch(/\.denv-topic-panel\.mode-focus\s*\{[\s\S]*?background:\s*transparent;/)
    expect(topicPanelSfc).toMatch(/\.denv-topic-panel\.mode-focus\s*\{[\s\S]*?border:\s*none;/)

    expect(messageStreamSfc).toContain('getScrollTop')
    expect(messageStreamSfc).toContain('setScrollTop')
  })
})
