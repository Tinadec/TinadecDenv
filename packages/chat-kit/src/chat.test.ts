import { describe, expect, it } from 'vitest'
import type { MessageDto } from '@denv/ui-core/generated/contracts.gen'
import {
  DENV_CHARACTER_LIST,
  DENV_INK_LIST,
  defaultCharacterForSeed,
  defaultInkForSeed,
  encodeCustomImageAvatar,
  encodeVectorAvatar,
  parseCustomImageAvatarId,
  parseVectorAvatar,
  resolveDenvAvatar,
} from './avatarCatalog'
import {
  COMPACT_GROUP_WINDOW_MS,
  canGroupChatMessages,
  defaultChatLayoutForKind,
  formatQuotedMessage,
  messageAlignmentForLayout,
  resolveConversationStyleKind,
  stripMarkdownPreview,
} from './chatLayout'
import {
  completeMention,
  extractMentionedIds,
  filterMentionCandidates,
  insertMentionAtCaret,
  parseMentionToken,
  type ChatMentionCandidate,
} from './chatMentions'
import { highlightCodeHtml, parseMarkdownBlocks, renderInlineMarkdown } from './markdown'

function makeMsg(overrides: Partial<MessageDto> = {}): MessageDto {
  return {
    id: 'msg_1',
    channel_id: 'chn_alpha',
    conversation_id: 'cnv_general',
    seq: 1,
    sender_kind: 'user',
    sender_id: 'usr_peer',
    client_msg_id: 'cli_1',
    kind: 'text',
    body_text: 'hello',
    payload_json: {},
    created_at: 1_700_000_000_000,
    ...overrides,
  }
}

describe('@denv/chat-kit avatar catalog & deterministic resolution', () => {
  it('provides 20 DS-Bot silhouettes and 13 curated theme inks', () => {
    expect(DENV_CHARACTER_LIST.length).toBe(20)
    expect(DENV_INK_LIST.length).toBe(13)
  })

  it('deterministically resolves vector character & ink for unconfigured agents', () => {
    const first = resolveDenvAvatar({ id: 'agt_coder', name: 'Default Coder', kind: 'agent' })
    const second = resolveDenvAvatar({ id: 'agt_coder', name: 'Default Coder', kind: 'agent' })
    expect(first).toEqual(second)
    expect(first.kind).toBe('vector')
    if (first.kind === 'vector') {
      expect(first.shape).toBe(defaultCharacterForSeed('agt_coder'))
      expect(first.color).toBe(defaultInkForSeed('agt_coder'))
    }
  })

  it('round-trips vector:<shape>:<color> and img:<uuid> encodings', () => {
    const encoded = encodeVectorAvatar('whale', 'aurora')
    expect(encoded).toBe('vector:whale:aurora')
    expect(parseVectorAvatar(encoded)).toEqual({ shape: 'whale', color: 'aurora' })

    const uuid = '11111111-2222-4333-8444-555555555555'
    const imgKey = encodeCustomImageAvatar(uuid)
    expect(imgKey).toBe(`img:${uuid}`)
    expect(parseCustomImageAvatarId(imgKey)).toBe(uuid)
  })

  it('defaults human users to initial badge unless photo or vector preset is set', () => {
    const plainUser = resolveDenvAvatar({ id: 'usr_lin', name: '林晓', kind: 'user' })
    expect(plainUser.kind).toBe('initial')
    if (plainUser.kind === 'initial') expect(plainUser.initial).toBe('林')

    const vectorUser = resolveDenvAvatar({
      id: 'usr_lin',
      name: '林晓',
      kind: 'user',
      avatar: 'vector:kitty:rose',
    })
    expect(vectorUser).toEqual({ kind: 'vector', shape: 'kitty', color: 'rose', isDefault: false })

    const photoUser = resolveDenvAvatar({
      id: 'usr_lin',
      name: '林晓',
      kind: 'user',
      avatar: 'data:image/png;base64,iVBORw0KGgo=',
    })
    expect(photoUser.kind).toBe('image')
  })
})

describe('@denv/chat-kit GFM Markdown parser & syntax highlighter', () => {
  it('parses fenced code blocks with syntax highlighting, tables, lists, quotes, and callouts', () => {
    const sample = [
      '# Title',
      '',
      'Use `const x = 1` and **bold** text.',
      '',
      '```ts',
      'const count = 42 // answer',
      '```',
      '',
      '| Service | Status |',
      '| --- | ---: |',
      '| API | OK |',
      '',
      '> [!TIP] Fast Path',
      '> Reuse chat-kit primitives.',
      '',
      '- item one',
      '- [x] done task',
    ].join('\n')

    const blocks = parseMarkdownBlocks(sample)
    expect(blocks.some((b) => b.kind === 'code' && b.language === 'ts')).toBe(true)
    expect(blocks.some((b) => b.kind === 'table')).toBe(true)
    expect(blocks.some((b) => b.kind === 'callout' && b.callout === 'tip' && b.title === 'Fast Path')).toBe(true)
    expect(blocks.some((b) => b.kind === 'prose' && b.html.includes('<h1>Title</h1>'))).toBe(true)
    expect(blocks.some((b) => b.kind === 'prose' && b.html.includes('md-task-item'))).toBe(true)

    const highlighted = highlightCodeHtml('const msg = "hi" // note', 'ts')
    expect(highlighted).toContain('tok-keyword')
    expect(highlighted).toContain('tok-string')
    expect(highlighted).toContain('tok-comment')
  })

  it('escapes raw HTML and blocks javascript: URLs against XSS', () => {
    const inline = renderInlineMarkdown('<img src=x onerror=alert(1)> [click](javascript:alert(1))')
    expect(inline).not.toContain('<img')
    expect(inline).not.toContain('href="javascript:')
    expect(inline).toContain('&lt;img')
  })
})

describe('@denv/chat-kit dual-layout grouping & alignment rules', () => {
  it('defaults DM to bubble and Group to compact', () => {
    expect(defaultChatLayoutForKind(resolveConversationStyleKind('member_dm'))).toBe('bubble')
    expect(defaultChatLayoutForKind(resolveConversationStyleKind('agent_dm'))).toBe('bubble')
    expect(defaultChatLayoutForKind(resolveConversationStyleKind('group'))).toBe('compact')
  })

  it('enforces exact 5-minute BVA and break-kind boundaries in compact mode', () => {
    const t0 = 1_700_000_000_000
    const m1 = makeMsg({ id: 'm1', created_at: t0 })
    const m2Within = makeMsg({ id: 'm2', created_at: t0 + COMPACT_GROUP_WINDOW_MS - 1 })
    const m2Exact = makeMsg({ id: 'm2e', created_at: t0 + COMPACT_GROUP_WINDOW_MS })
    const m3Over = makeMsg({ id: 'm3', created_at: t0 + COMPACT_GROUP_WINDOW_MS + 1 })
    const mOtherSender = makeMsg({ id: 'm4', sender_id: 'usr_other', created_at: t0 + 1000 })
    const mSystem = makeMsg({ id: 'm5', kind: 'system', created_at: t0 + 1000 })

    expect(canGroupChatMessages(m1, m2Within, 'compact')).toBe(true)
    expect(canGroupChatMessages(m1, m2Exact, 'compact')).toBe(true)
    expect(canGroupChatMessages(m1, m3Over, 'compact')).toBe(false)
    expect(canGroupChatMessages(m1, mOtherSender, 'compact')).toBe(false)
    expect(canGroupChatMessages(mSystem, m2Within, 'compact')).toBe(false)
    expect(canGroupChatMessages(m1, m2Within, 'bubble')).toBe(false)
    expect(canGroupChatMessages(m1, m2Within, 'compact', { hasTopicSummary: true })).toBe(false)
  })

  it('right-aligns self only in bubble mode and formats markdown quotes', () => {
    expect(messageAlignmentForLayout('usr_self', 'usr_self', 'bubble')).toBe('end')
    expect(messageAlignmentForLayout('usr_peer', 'usr_self', 'bubble')).toBe('start')
    expect(messageAlignmentForLayout('usr_self', 'usr_self', 'compact')).toBe('start')
    expect(formatQuotedMessage('Lin', 'Line 1\nLine 2')).toBe('> **Lin**: Line 1\n\n')
  })

  it('strips raw markdown backticks and inline formatting for plain-text topic previews', () => {
    expect(
      stripMarkdownPreview('已接入 `InspectorDrawer` 与 `MainStage` 联动：放大后恢复多标签检查器。'),
    ).toBe('已接入 InspectorDrawer 与 MainStage 联动：放大后恢复多标签检查器。')

    expect(
      stripMarkdownPreview('Check **bold**, __strong__, *italic*, ~~old~~, and [Docs](https://tinadec.dev) plus ![icon](img.png)'),
    ).toBe('Check bold, strong, italic, old, and Docs plus icon')

    expect(
      stripMarkdownPreview('## Heading\n> Quote line\n- [x] `bun test`\n```ts\nconst ok = true\n```'),
    ).toBe('Heading Quote line bun test const ok = true')

    expect(stripMarkdownPreview('Unclosed `backtick')).toBe('Unclosed backtick')
    expect(stripMarkdownPreview(null)).toBe('')
    expect(stripMarkdownPreview(undefined)).toBe('')
  })
})

describe('@denv/chat-kit @mention parsing & completion', () => {
  const candidates: ChatMentionCandidate[] = [
    { id: 'agt_coder', name: 'Default Coder', kind: 'agent' },
    { id: 'agt_ops', name: 'Ops Bot', kind: 'agent' },
    { id: 'usr_lin', name: '林晓', kind: 'user' },
  ]

  it('parses active @mention tokens without triggering inside emails', () => {
    expect(parseMentionToken('hello @op', 9)).toEqual({ from: 6, query: 'op' })
    expect(parseMentionToken('user@example.com', 16)).toBeNull()
    expect(filterMentionCandidates(candidates, 'op').map((c) => c.id)).toEqual(['agt_ops'])
  })

  it('completes mentions and extracts longest-name-first addressed IDs', () => {
    const token = parseMentionToken('ping @def', 9)!
    const completed = completeMention('ping @def', 9, token, candidates[0]!)
    expect(completed.text).toBe('ping @Default Coder ')

    const inserted = insertMentionAtCaret('hi', 2, candidates[1]!)
    expect(inserted.text).toBe('hi @Ops Bot ')

    expect(extractMentionedIds('please check @Default Coder and @林晓', candidates)).toEqual([
      'agt_coder',
      'usr_lin',
    ])
  })
})
